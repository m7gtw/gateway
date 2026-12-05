package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/extensions"
)

// Guardrail hook for extension plugins (extension_guardrails). A
// guardrail with provider type extension sends the texts it would send an
// external service - after local masking - with the stage, model alias and
// calling team, to the active version of the named plugin. The plugin
// answers allow, deny or redact. Redact is applied on the input stage, before
// any external service sees the text; on the output stage (and in streamed
// windows) a redact verdict withholds the answer like a block, because the
// answer schema is not rewritten there.

type extensionVerdict struct {
	Action string   `json:"action"`
	Texts  []string `json:"texts"`
	Reason string   `json:"reason"`
}

var clientForced = map[string]bool{extensions.StatusInputTooLarge: true, extensions.StatusRefusedGlobal: true, extensions.StatusRefusedTeam: true,
	extensions.StatusTimeout: true, extensions.StatusMemoryLimit: true, extensions.StatusOutputLimit: true}

var errExtensionVerdict = errors.New("extension verdict is outside the guardrail schema")

// extensionGuardrail runs the plugin. notApplicable is a team-owned plugin
// asked about another team's request: the guardrail does not apply.
func (s *Server) extensionGuardrail(ctx context.Context, g config.Guardrail, texts []string, call guardCall) (extensionVerdict, bool, error) {
	c := s.config.Load()
	if !c.Features["extension_guardrails"] || !c.Features["extensions"] {
		return extensionVerdict{}, false, errExtensionUnavailable{"disabled"}
	}
	stage := "input"
	if call.output() {
		stage = "output"
	}
	input, _ := json.Marshal(map[string]any{"hook": "guardrail", "stage": stage, "texts": texts, "model": call.alias, "team_id": call.team})
	keyID := ""
	if call.caller != nil {
		keyID = call.caller.ID
	}
	out, notApplicable, err := s.runExtension(ctx, c, extensionCall{id: g.Provider.Extension, team: call.team, keyID: keyID, hook: "guardrail_" + stage, requestID: call.requestID, input: input, verdict: guardrailVerdictLabel})
	// Outcomes the client can force - more text, more parallel requests,
	// text that takes longer or more memory to check - never fail open,
	// whatever on_error says (as an oversized answer on output).
	var unavailable errExtensionUnavailable
	if errors.As(err, &unavailable) && clientForced[unavailable.reason] {
		return extensionVerdict{}, false, fmt.Errorf("%w: %s", errGuardrailTextTooLarge, unavailable.reason)
	}
	if err != nil || notApplicable {
		return extensionVerdict{}, notApplicable, err
	}
	var v extensionVerdict
	dec := json.NewDecoder(strings.NewReader(string(out.Output)))
	dec.DisallowUnknownFields()
	if dec.Decode(&v) != nil || dec.More() {
		return v, false, errExtensionVerdict
	}
	if v.Reason != "" && !safetyLabel.MatchString(v.Reason) {
		return v, false, errExtensionVerdict
	}
	switch v.Action {
	case "allow", "deny":
		if len(v.Texts) > 0 {
			return v, false, errExtensionVerdict
		}
	case "redact":
		if len(v.Texts) != len(texts) {
			return v, false, errExtensionVerdict
		}
	default:
		return v, false, errExtensionVerdict
	}
	return v, false, nil
}

func guardrailVerdictLabel(output []byte) string {
	var v struct {
		Action string `json:"action"`
	}
	if json.Unmarshal(output, &v) != nil || (v.Action != "allow" && v.Action != "deny" && v.Action != "redact") {
		return "invalid"
	}
	return v.Action
}

// checkExtensionSafety adapts the plugin to the block-only provider path
// (output, streamed windows, monitors): deny and redact count as a finding.
func (s *Server) checkExtensionSafety(ctx context.Context, g config.Guardrail, texts []string, call guardCall) (int, []string, error) {
	v, notApplicable, err := s.extensionGuardrail(ctx, g, texts, call)
	if err != nil || notApplicable || v.Action == "allow" {
		return 0, nil, err
	}
	label := v.Reason
	if label == "" {
		label = v.Action
	}
	return 1, []string{label}, nil
}

// applyExtensionInput runs the enforcing extension guardrails of the input
// stage, in order, before the external checks: a deny answers 400, a redact
// rewrites the request text in place. It returns the external guardrails
// still to run and false when the response was written.
func (s *Server) applyExtensionInput(w http.ResponseWriter, r *http.Request, aliases []string, capability string, body map[string]json.RawMessage, rewritten map[string]json.RawMessage, scan *guardScan, external []config.Guardrail) ([]config.Guardrail, bool) {
	rest := external[:0:0]
	var plugins []config.Guardrail
	for _, g := range external {
		if g.Provider.Type == "extension" {
			plugins = append(plugins, g)
		} else {
			rest = append(rest, g)
		}
	}
	for _, g := range plugins {
		call := s.guardCallFor(r, g, "input")
		if i := slices.IndexFunc(aliases, g.AppliesTo); i >= 0 {
			call.alias = aliases[i]
		}
		spanGuardrailMark(r)
		v, notApplicable, err := s.extensionGuardrail(r.Context(), g, scan.collected, call)
		if notApplicable {
			noteGuardrail(r, g.ID, "input", "not_applicable", 0)
			continue
		}
		if err != nil {
			// Text above the plugin's input bound is never let through:
			// the client chooses its length (as with on output).
			if g.Provider.FailureMode() != "allow" || errors.Is(err, errGuardrailTextTooLarge) || clientCanceled(r.Context()) || stoppedByPanic(r.Context()) {
				noteGuardrail(r, g.ID, "input", "unavailable", 0)
				s.failAs(w, r, "guardrail_provider_failed", 503, "guardrail_unavailable", "A required guardrail could not check the request", err, slog.String("guardrail", g.ID), slog.String("stage", "input"))
				return nil, false
			}
			s.log.WarnContext(r.Context(), "guardrail_provider_failed", "guardrail", g.ID, "stage", "input", "error", err)
			noteGuardrail(r, g.ID, "input", "error_allowed", 0)
			continue
		}
		switch v.Action {
		case "deny":
			scan.total[g.ID]++
			noteGuardrail(r, g.ID, "input", "blocked", scan.total[g.ID])
			s.guardrailBlocked(w, r, g.ID, scan.total)
			return nil, false
		case "redact":
			changed := 0
			for i := range v.Texts {
				if v.Texts[i] != scan.collected[i] {
					changed++
				}
			}
			if changed == 0 {
				noteGuardrail(r, g.ID, "input", "passed", 0)
				continue
			}
			if !replaceInputTexts(capability, body, rewritten, scan, v.Texts) {
				noteGuardrail(r, g.ID, "input", "unavailable", 0)
				s.failAs(w, r, "guardrail_provider_failed", 503, "guardrail_unavailable", "A required guardrail could not check the request", errExtensionVerdict, slog.String("guardrail", g.ID), slog.String("stage", "input"))
				return nil, false
			}
			scan.total[g.ID] += changed
			noteGuardrail(r, g.ID, "input", "masked", changed)
		default:
			noteGuardrail(r, g.ID, "input", "passed", 0)
		}
	}
	return rest, true
}

// replaceInputTexts walks the request again, as the scan saw it, putting
// each replacement where its text came from: only text values change, never
// a role, a tool call or the message structure. It is false when the walk
// does not meet exactly one replacement per collected text.
func replaceInputTexts(capability string, body, rewritten map[string]json.RawMessage, scan *guardScan, texts []string) bool {
	current := map[string]json.RawMessage{}
	for k, raw := range body {
		current[k] = raw
	}
	if scan.changed {
		for k, raw := range rewritten {
			current[k] = raw
		}
	}
	replay := &guardScan{total: map[string]int{}, replace: texts}
	out, ok := walkGuardedInput(capability, current, replay)
	if !ok || replay.next != len(texts) || len(texts) != len(scan.collected) {
		return false
	}
	for k, raw := range out {
		rewritten[k] = raw
	}
	scan.collected = append([]string{}, texts...)
	scan.changed = true
	return true
}
