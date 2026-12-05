package gateway

import (
	"crypto/rand"
	"math/big"
	"net/http"
	"slices"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Monitor-mode guardrails. A guardrail with mode: monitor evaluates
// the request text and the non-streaming answer as its monitor_action
// (block or mask) would, but never rewrites, blocks or refuses anything and
// adds nothing the client sees: it only records what would have happened,
// in the request event (outcome would_block or would_mask), the
// gateway_guardrail_findings_total metric and an Info log line, never with
// the matched text. sample_percent bounds how many requests pay for the
// evaluation; the draw uses crypto/rand, so a client cannot steer its
// requests around the sample.

// guardrailSampled reports whether a guardrail runs at this stage of this
// request: always for mask and block, sample_percent of the time for a
// monitor.
func (s *Server) guardrailSampled(g config.Guardrail) bool {
	if !g.Monitor() {
		return true
	}
	percent := g.Sample()
	switch {
	case percent >= 100:
		return true
	case percent <= 0:
		return false
	case s.monitorSample != nil:
		return s.monitorSample(percent)
	}
	n, err := rand.Int(rand.Reader, big.NewInt(100))
	return err == nil && n.Int64() < int64(percent)
}

// recordMonitor notes what a monitor guardrail found at a stage. An empty
// outcome is derived from the findings: would_block or would_mask when it
// found something, passed otherwise.
func (s *Server) recordMonitor(r *http.Request, g config.Guardrail, stage, outcome string, findings int) {
	if outcome == "" {
		outcome = "passed"
		if findings > 0 {
			outcome = g.MonitorOutcome()
		}
	}
	noteGuardrailMode(r, g.ID, stage, outcome, findings, true)
	if findings == 0 || (outcome != "would_block" && outcome != "would_mask") {
		return
	}
	s.metrics.Guardrail(g.ID, outcome, findings)
	if s.log != nil {
		s.log.InfoContext(r.Context(), "guardrail_monitor", "request_id", requestIDOf(r), "guardrail_id", g.ID, "stage", stage, "outcome", outcome, "findings", findings)
	}
}

// runMonitoredChecks runs the provider monitors of the input stage on the
// text the enforcing provider checks would see (after local masking). A
// failed check records error_allowed, whatever on_error says: a monitor
// never refuses a request.
func (s *Server) runMonitoredChecks(r *http.Request, monitored []config.Guardrail, texts []string, aliases []string, stage string) {
	for _, g := range monitored {
		call := guardCall{requestID: requestIDOf(r), traceID: telemetry.FromContext(r.Context()).TraceID}
		if i := slices.IndexFunc(aliases, g.AppliesTo); i >= 0 {
			call.alias = aliases[i]
		}
		if u := usageFor(r); u != nil {
			call.caller, call.team, call.endUser = u.caller, u.team, u.endUser
		}
		// Each provider check is timed on its own.
		spanGuardrailMark(r)
		n, err := s.checkSafety(r.Context(), g, texts, call)
		if err != nil {
			if s.log != nil {
				s.log.WarnContext(r.Context(), "guardrail_provider_failed", "request_id", requestIDOf(r), "guardrail", g.ID, "stage", stage, "mode", "monitor", "error", upstreamCause(err))
			}
			noteGuardrailMode(r, g.ID, stage, "error_allowed", 0, true)
			continue
		}
		s.recordMonitor(r, g, stage, "", n)
	}
}

// enforcingGuardrails reports whether any guardrail in the list masks or
// blocks. Answers with only monitors take the ordinary relay path, so the
// client, the semantic cache and live evaluation capture see the answer
// exactly as without them; monitorAnswer then evaluates the copy.
func enforcingGuardrails(rails []config.Guardrail) bool {
	return slices.ContainsFunc(rails, func(g config.Guardrail) bool { return !g.Monitor() })
}

// answerTap keeps a copy of a relayed answer for the output monitors, up to
// the size the guarded path inspects.
type answerTap struct {
	buf      []byte
	overflow bool
}

func (a *answerTap) Write(p []byte) (int, error) {
	if !a.overflow {
		if len(a.buf)+len(p) > guardedAnswerLimit {
			a.overflow, a.buf = true, nil
		} else {
			a.buf = append(a.buf, p...)
		}
	}
	return len(p), nil
}

// monitorAnswer evaluates the output monitors on an answer already sent to
// the client. complete is false when the copy stopped early or the answer
// was larger than the inspection limit: the monitors then record
// error_allowed. Nothing is written to the client.
func (s *Server) monitorAnswer(r *http.Request, monitors []config.Guardrail, capability string, body []byte, complete bool) {
	var local, external []config.Guardrail
	for _, g := range monitors {
		if g.Provider != nil {
			external = append(external, g)
		} else {
			local = append(local, g)
		}
	}
	findings := map[string]int{}
	ok := complete
	if ok {
		var monitorFindings map[string]int
		_, _, _, monitorFindings, ok = scanAnswerMonitored(local, capability, body)
		for id, n := range monitorFindings {
			findings[id] = n
		}
	}
	var texts []string
	if ok && len(external) > 0 {
		texts, ok = answerTexts(capability, body)
	}
	outcomes := map[string]string{}
	if ok {
		for _, g := range external {
			n, _, err := s.checkSafetyVerdict(r.Context(), g, texts, s.guardCallFor(r, g, "output"))
			if err != nil {
				outcomes[g.ID] = "error_allowed"
				if s.log != nil {
					s.log.WarnContext(r.Context(), "guardrail_provider_failed", "request_id", requestIDOf(r), "guardrail", g.ID, "stage", "output", "mode", "monitor", "error", upstreamCause(err))
				}
				continue
			}
			findings[g.ID] = n
		}
	}
	for _, g := range monitors {
		outcome := outcomes[g.ID]
		if !ok {
			outcome = "error_allowed"
		}
		s.recordMonitor(r, g, "output", outcome, findings[g.ID])
	}
}
