package gateway

import (
	"context"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Compliance testing: run the
// configured guardrails, local patterns and provider checks alike, over one
// sample text in the order given, as a request would meet them. Masks feed
// the next guardrail; every guardrail reports its own outcome, so a dataset
// run can count false positives and false negatives per guardrail. The text
// is not stored or logged; provider guardrails are billed as usual.

type guardrailOutcome struct {
	ID        string  `json:"id"`
	Kind      string  `json:"kind"`
	Mode      string  `json:"mode"`
	Outcome   string  `json:"outcome"` // blocked, masked, allowed, error, would_block, would_mask
	Findings  int     `json:"findings"`
	LatencyMS float64 `json:"latency_ms"`
}

const complianceMaxGuardrails = 10

func (s *Server) testGuardrails(w http.ResponseWriter, r *http.Request) {
	// A test changes nothing, so it needs neither guardrail_management nor
	// storage; the session must still carry CSRF, since it can spend.
	if !s.requireSession(w, r, true) {
		return
	}
	if c := s.current(r); !c.Features["guardrails"] || !c.Features["guardrail_compliance"] {
		problem(w, 404, "feature_disabled", "Guardrail compliance testing is disabled")
		return
	}
	var input struct {
		GuardrailIDs []string `json:"guardrail_ids"`
		Text         string   `json:"text"`
	}
	if !decodeCanonical(w, r, &input, map[string]map[string]bool{"guardrail_ids": nil, "text": nil}) {
		return
	}
	if input.Text == "" || len(input.Text) > 8<<10 {
		problem(w, 400, "invalid_request", "Sample text is 1 byte to 8 KiB")
		return
	}
	if len(input.GuardrailIDs) == 0 || len(input.GuardrailIDs) > complianceMaxGuardrails {
		problem(w, 400, "invalid_request", "Choose one to ten guardrails")
		return
	}
	c := s.current(r)
	byID := map[string]config.Guardrail{}
	for _, g := range c.Guardrails {
		byID[g.ID] = g
	}
	seen := map[string]bool{}
	chosen := make([]config.Guardrail, 0, len(input.GuardrailIDs))
	for _, id := range input.GuardrailIDs {
		g, ok := byID[id]
		if !ok || seen[id] {
			problem(w, 400, "invalid_request", "Unknown or repeated guardrail: "+id)
			return
		}
		seen[id] = true
		chosen = append(chosen, g)
	}
	session, _ := s.readSession(r)
	requestID := "gc" + corekit.RandomHex(15)
	call := s.complianceCall(r, session, requestID)
	verdict, triggered, text, results := s.runGuardrailStack(r.Context(), chosen, input.Text, call)
	out := map[string]any{"verdict": verdict, "results": results, "request_id": requestID}
	if triggered != "" {
		out["triggered_by"] = triggered
	}
	if verdict != "blocked" {
		out["output"] = text
	}
	s.log.InfoContext(r.Context(), "guardrail_compliance", "request_id", requestID, "guardrails", len(results), "verdict", verdict)
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, 200, out)
}

// complianceCall is the caller provider guardrails see for console tests:
// an internal key named after the console user, as Ask AI does.
func (s *Server) complianceCall(r *http.Request, session adminSession, requestID string) guardCall {
	caller := &config.Key{ID: "console-compliance", Principal: "console-compliance:" + corekit.ConsoleActor(session), Kind: "service_account"}
	return guardCall{caller: caller, requestID: requestID, traceID: telemetry.FromContext(r.Context()).TraceID, console: true}
}

// runGuardrailStack runs the guardrails in order over one text, as a
// request would meet them; the evaluator reuses it.
func (s *Server) runGuardrailStack(ctx context.Context, chosen []config.Guardrail, input string, call guardCall) (string, string, string, []guardrailOutcome) {
	text := input
	verdict, triggered := "allowed", ""
	results := make([]guardrailOutcome, 0, len(chosen))
	for _, g := range chosen {
		started := time.Now()
		res := guardrailOutcome{ID: g.ID, Kind: "pattern", Mode: g.Mode, Outcome: "allowed"}
		if g.Provider != nil {
			res.Kind, res.Mode = g.Provider.Type, "block"
			if g.Monitor() {
				res.Mode = "monitor"
			}
			// An answer-only guardrail is tested the way it reads answers:
			// no Prompt Shields, Bedrock OUTPUT, Lakera assistant.
			stageCall := call
			if !g.RunsAt("input") {
				stageCall.stage = "output"
			}
			var n int
			var err error
			masked := text
			if g.MasksWithProvider() {
				// A Presidio mask rewrites the text for the guardrails after
				// it, as on a real request.
				res.Mode = g.Mode
				var m presidioMasked
				if m, err = s.presidioMask(ctx, g, []string{text}, nil, nil); err == nil {
					n, masked = m.findings, m.texts[0]
				}
			} else {
				n, err = s.checkSafety(ctx, g, []string{text}, stageCall)
			}
			switch {
			case g.Monitor() && err != nil:
				// A monitor never decides the verdict.
				res.Outcome = "error"
				s.log.WarnContext(ctx, "guardrail_compliance_failed", "request_id", call.requestID, "guardrail", g.ID, "error", err)
			case g.Monitor() && n > 0:
				res.Outcome, res.Findings = g.MonitorOutcome(), n
			case err != nil:
				res.Outcome = "error"
				s.log.WarnContext(ctx, "guardrail_compliance_failed", "request_id", call.requestID, "guardrail", g.ID, "error", err)
				// on_error decides, as on a real request.
				if g.Provider.FailureMode() != "allow" && verdict != "blocked" {
					verdict, triggered = "blocked", g.ID
				}
			case n > 0 && g.MasksWithProvider():
				res.Outcome, res.Findings, text = "masked", n, masked
			case n > 0:
				res.Outcome, res.Findings = "blocked", n
				if verdict != "blocked" {
					verdict, triggered = "blocked", g.ID
				}
			}
		} else {
			out, hits := g.Scan(text)
			for _, v := range hits {
				res.Findings += v
			}
			if res.Findings > 0 {
				if g.Monitor() {
					// Recorded, never applied: the text and verdict stay.
					res.Outcome = g.MonitorOutcome()
				} else if g.Mode == "block" {
					res.Outcome = "blocked"
					if verdict != "blocked" {
						verdict, triggered = "blocked", g.ID
					}
				} else {
					res.Outcome, text = "masked", out
				}
			}
		}
		res.LatencyMS = float64(time.Since(started).Microseconds()) / 1000
		results = append(results, res)
	}
	if verdict == "allowed" && text != input {
		verdict = "masked"
	}
	return verdict, triggered, text, results
}
