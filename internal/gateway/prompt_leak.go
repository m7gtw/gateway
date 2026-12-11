package gateway

import (
	"encoding/json"
	"net/http"

	"github.com/m7gtw/gateway/internal/config"
)

// notePromptLeak keeps the request's system prompts for the
// system_prompt_leak detector (system_prompt_leak_check), once the input
// stage let the body through: the body then carries the enforced system
// prompt as well as the client's own. Nothing is kept, and nothing read,
// unless the flag is on and an output guardrail of the request lists the
// detector.
func (s *Server) notePromptLeak(r *http.Request, aliases []string, capability string, body map[string]json.RawMessage) {
	c := s.current(r)
	if !c.Features[config.SystemPromptLeakFlag] || body == nil {
		return
	}
	u := usageFor(r)
	if u == nil {
		return
	}
	// Monitors count whether or not this request samples them: the draw
	// happens at the output stage.
	wanted := false
	for _, alias := range aliases {
		runs := s.policyFilter(r, c, []string{alias})
		for _, g := range s.guardrailOrder(r, c, []string{alias}) {
			wanted = wanted || g.ChecksPromptLeak() && g.AppliesTo(alias) && g.RunsAt("output") && runs(g)
		}
	}
	if !wanted {
		return
	}
	u.promptLeak = config.NewPromptLeakReference(systemPrompts(capability, body))
}

// promptLeakRails gives each guardrail that lists system_prompt_leak the
// request's system prompts to compare the answer with.
func promptLeakRails(r *http.Request, rails []config.Guardrail) []config.Guardrail {
	u := usageFor(r)
	if u == nil || u.promptLeak == nil {
		return rails
	}
	for i, g := range rails {
		if g.ChecksPromptLeak() {
			rails[i] = g.WithPromptLeak(u.promptLeak)
		}
	}
	return rails
}

// systemPrompts is the text of a request's system instructions, in each
// dialect's own place: Chat Completions system and developer messages,
// the Messages system member, the Responses instructions and system or
// developer input messages, and the Interactions system_instruction.
func systemPrompts(capability string, body map[string]json.RawMessage) []string {
	var out []string
	switch capability {
	case "chat":
		var messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		_ = json.Unmarshal(body["messages"], &messages)
		for _, m := range messages {
			if m.Role == "system" || m.Role == "developer" {
				out = appendPromptText(out, m.Content)
			}
		}
	case "messages":
		out = appendPromptText(out, body["system"])
	case "responses":
		out = appendPromptText(out, body["instructions"])
		var items []struct {
			Type    string          `json:"type"`
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		_ = json.Unmarshal(body["input"], &items)
		for _, item := range items {
			if (item.Type == "" || item.Type == "message") && (item.Role == "system" || item.Role == "developer") {
				out = appendPromptText(out, item.Content)
			}
		}
	case "interactions":
		out = appendPromptText(out, body["system_instruction"])
	}
	return out
}

// appendPromptText adds the text of a string, a list of text parts or
// blocks ({"text": ...}) or an object with such parts.
func appendPromptText(out []string, raw json.RawMessage) []string {
	if len(raw) == 0 {
		return out
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		if text != "" {
			out = append(out, text)
		}
		return out
	}
	var parts []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		for _, p := range parts {
			if p.Text != "" {
				out = append(out, p.Text)
			}
		}
		return out
	}
	var object struct {
		Parts json.RawMessage `json:"parts"`
	}
	if json.Unmarshal(raw, &object) == nil && len(object.Parts) > 0 {
		return appendPromptText(out, object.Parts)
	}
	return out
}
