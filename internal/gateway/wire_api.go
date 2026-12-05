package gateway

import (
	"bytes"
	"encoding/json"
	"log/slog"

	"github.com/m7gtw/gateway/internal/config"
)

// Per-request OpenAI wire API. An openai target with api: auto is
// called with Chat Completions unless the attempt's body needs the
// Responses API, which on current OpenAI reasoning models is the case for:
//
//   - reasoning_effort in its object form ({effort, summary}), which only a
//     request parameter policy sets and only Responses carries;
//   - reasoning_effort "max", which Chat Completions refuses with 400 on the
//     models that Responses accepts it for;
//   - function tools together with a reasoning effort other than "none",
//     which Chat Completions refuses with 400 ("use /v1/responses").
//
// Responses is chosen only when the existing Chat→Responses encoder carries
// the whole body: a field it would refuse, or that unsupported_parameters:
// drop would remove, keeps Chat Completions, so auto never loses a field
// the client sent. Anything else, including what is ambiguous, keeps Chat
// Completions, the behavior of a target without api.

// Wire API reasons, logged as wire_api_reason on an auto target's attempt.
// The set is closed so the log and the request event stay bounded.
const (
	wireReasonEffortObject       = "reasoning_effort_object"
	wireReasonEffortMax          = "reasoning_effort_max"
	wireReasonToolsWithReasoning = "tools_with_reasoning_effort"
	wireReasonNoNeed             = "chat_completions_sufficient"
	wireReasonNotTranslatable    = "responses_translation_refused"
)

// wirePlan is the wire API one attempt uses on an openai target.
type wirePlan struct {
	// openai says the attempt goes to an openai-protocol target; the other
	// fields are meaningless otherwise.
	openai bool
	// responses selects the Responses API instead of Chat Completions.
	responses bool
	// auto says the target chose per request; reason is why.
	auto   bool
	reason string
	// cacheDropped says the attempt's body lost the client's prompt cache
	// marks, which its target cannot use.
	cacheDropped bool
}

// api is the wire API name, empty for a target of another protocol.
func (p wirePlan) api() string {
	switch {
	case !p.openai:
		return ""
	case p.responses:
		return config.TargetAPIResponses
	}
	return config.TargetAPIChatCompletions
}

// attrs are the upstream_attempt attributes of the plan. Only an auto
// target adds them: the attempt log of every other target keeps its fields
// and their order (a product surface, request_log_golden_test.go); its API
// is the configured one, and the span and the request event carry it.
func (p wirePlan) attrs(attrs []slog.Attr) []slog.Attr {
	if !p.openai || !p.auto {
		return attrs
	}
	return append(attrs, slog.String("wire_api", p.api()), slog.String("wire_api_reason", p.reason))
}

// planChatAttempt applies target t's request parameter policy to the
// canonical body for one attempt and picks the attempt's wire API. Every
// caller that needs the attempt's body or API (the attempt itself, the
// quota payload, the quota profile) goes through here, so they agree.
//
// A target that cannot use prompt cache marks starts from a body
// without them, so the policy, the wire API choice and the quota see what
// is sent; cacheDropped then reports the removal.
func planChatAttempt(c *config.Config, m *config.Model, t config.Target, protocol, ingress string, body map[string]json.RawMessage) (map[string]json.RawMessage, parameterReport, wirePlan) {
	source, dropped := promptCacheSource(protocol, t, ingress, body)
	out, report, plan := planChatWire(c, m, t, protocol, ingress, source)
	if !dropped && plan.responses {
		// A chat client's own marks reach Chat Completions; the Responses
		// API has no such member.
		out, dropped = withoutPromptCache(out)
	}
	plan.cacheDropped = dropped
	return out, report, plan
}

func planChatWire(c *config.Config, m *config.Model, t config.Target, protocol, ingress string, body map[string]json.RawMessage) (map[string]json.RawMessage, parameterReport, wirePlan) {
	if protocol != "openai" {
		out, report := chatAttemptParameters(c, m, t, protocol, false, body)
		return out, report, wirePlan{}
	}
	switch t.EffectiveAPI(ingress) {
	case config.TargetAPIResponses:
		out, report := chatAttemptParameters(c, m, t, protocol, true, body)
		return out, report, wirePlan{openai: true, responses: true}
	case config.TargetAPIAuto:
	default:
		out, report := chatAttemptParameters(c, m, t, protocol, false, body)
		return out, report, wirePlan{openai: true}
	}
	// The policy is applied as for the Responses API first: a policy
	// object effort only survives there, and the decision must see it.
	candidate, report := chatAttemptParameters(c, m, t, protocol, true, body)
	reason := wireReasonNoNeed
	if report.err == nil {
		if need := responsesNeed(candidate, report.effortObject); need != "" {
			reason = wireReasonNotTranslatable
			if len(report.unsupported) == 0 && responsesTranslatable(candidate, t.Model, report.effortObject) {
				return candidate, report, wirePlan{openai: true, responses: true, auto: true, reason: need}
			}
		}
	}
	out, report := chatAttemptParameters(c, m, t, protocol, false, body)
	return out, report, wirePlan{openai: true, auto: true, reason: reason}
}

// responsesNeed is the rule of the table that sends the body to the
// Responses API, or empty when Chat Completions can carry it.
func responsesNeed(body map[string]json.RawMessage, policyEffortObject bool) string {
	raw, ok := body["reasoning_effort"]
	if !ok || string(raw) == "null" {
		return ""
	}
	var effort string
	if json.Unmarshal(raw, &effort) != nil {
		// Only the policy's object is the Responses form; a client object
		// keeps Chat Completions and its established refusal.
		if policyEffortObject {
			return wireReasonEffortObject
		}
		return ""
	}
	if effort == "max" {
		return wireReasonEffortMax
	}
	if effort != "none" && hasFunctionTools(body["tools"]) {
		return wireReasonToolsWithReasoning
	}
	return ""
}

// hasFunctionTools reports a non-empty tools array with a function tool.
func hasFunctionTools(raw json.RawMessage) bool {
	var tools []struct {
		Type string `json:"type"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &tools) != nil {
		return false
	}
	for _, tool := range tools {
		if tool.Type == "function" {
			return true
		}
	}
	return false
}

// responsesTranslatable dry-runs the Chat→Responses encoder on the body the
// attempt would send (Gemini signatures removed, as the attempt does). The
// encoder refuses unknown top-level fields but reads messages, tools and
// response_format through structs, which would ignore a member it does not
// know (a message name, a tool's extra member); auto only takes Responses
// when every such member is one the encoder carries.
func responsesTranslatable(body map[string]json.RawMessage, model string, effortObject bool) bool {
	if bare, changed := withoutGeminiSignatures(body); changed {
		body = bare
	}
	if !responsesCarriesEveryMember(body) {
		return false
	}
	_, err := responsesChatRequestWith(body, model, false, effortObject)
	return err == nil
}

// responsesCarriesEveryMember checks the nested members the Chat→Responses
// encoder maps; anything else would be lost there.
func responsesCarriesEveryMember(body map[string]json.RawMessage) bool {
	var messages []map[string]json.RawMessage
	if json.Unmarshal(body["messages"], &messages) != nil {
		return false
	}
	for _, m := range messages {
		if !onlyMembers(m, "role", "content", "tool_calls", "tool_call_id") {
			return false
		}
		if raw, ok := m["content"]; ok && len(raw) > 0 && raw[0] == '[' {
			var parts []map[string]json.RawMessage
			if json.Unmarshal(raw, &parts) != nil {
				return false
			}
			for _, part := range parts {
				if !onlyMembers(part, "type", "text", "image_url") || !nestedOnly(part["image_url"], "url", "detail") {
					return false
				}
			}
		}
		if raw, ok := m["tool_calls"]; ok && string(raw) != "null" {
			var calls []map[string]json.RawMessage
			if json.Unmarshal(raw, &calls) != nil {
				return false
			}
			for _, call := range calls {
				// index is a stream artifact a client keeps when it
				// replays accumulated deltas; it carries nothing.
				if !onlyMembers(call, "id", "type", "function", "index") || !nestedOnly(call["function"], "name", "arguments") {
					return false
				}
			}
		}
	}
	if raw, ok := body["tools"]; ok && string(raw) != "null" {
		var tools []map[string]json.RawMessage
		if json.Unmarshal(raw, &tools) != nil {
			return false
		}
		for _, tool := range tools {
			if !onlyMembers(tool, "type", "function") || !nestedOnly(tool["function"], "name", "description", "parameters", "strict") {
				return false
			}
		}
	}
	if raw, ok := body["response_format"]; ok && string(raw) != "null" {
		var format map[string]json.RawMessage
		if json.Unmarshal(raw, &format) != nil || !onlyMembers(format, "type", "json_schema") || !nestedOnly(format["json_schema"], "name", "description", "schema", "strict") {
			return false
		}
	}
	return true
}

// onlyMembers reports an object whose members are all named, or empty: a
// null, "", [] or {} carries nothing to lose (an SDK that replays an
// assistant message sends refusal: null and annotations: []).
func onlyMembers(object map[string]json.RawMessage, names ...string) bool {
	for name, raw := range object {
		if emptyMember(raw) {
			continue
		}
		known := false
		for _, n := range names {
			known = known || n == name
		}
		if !known {
			return false
		}
	}
	return true
}

func emptyMember(raw json.RawMessage) bool {
	switch string(bytes.TrimSpace(raw)) {
	case "null", `""`, "[]", "{}":
		return true
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return false
	}
	switch v := v.(type) {
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	}
	return false
}

// nestedOnly reports an absent or null member, or an object with only the
// given members.
func nestedOnly(raw json.RawMessage, names ...string) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return true
	}
	var object map[string]json.RawMessage
	return json.Unmarshal(raw, &object) == nil && onlyMembers(object, names...)
}

// responsesWirePath is the path of an attempt on the Responses API. A
// target with api: responses keeps paths.chat there (the path that serves
// its chat traffic). An auto target sends Chat Completions to paths.chat,
// so its Responses calls use paths.responses, or /responses.
func responsesWirePath(t config.Target, wire wirePlan) string {
	key := "chat"
	if wire.auto {
		key = "responses"
	}
	if path := t.Paths[key]; path != "" {
		return path
	}
	return "/responses"
}

// quotaWire is the plan of a quota-protected chat attempt: its API,
// and whether the request parameter policy set an effort object.
type quotaWire struct {
	responses, policyEffortObject bool
}

// quotaResponsesEffort reads the effort of a Responses attempt for the
// quota profile: the policy's object form ({effort, summary}) counts as its
// effort, since the summary is output inside max_output_tokens. A client's
// object keeps its established refusal.
func quotaResponsesEffort(body map[string]any) map[string]any {
	object, ok := body["reasoning_effort"].(map[string]any)
	if !ok || !quotaKeys(object, "effort", "summary") {
		return body
	}
	if summary, present := object["summary"]; present {
		if _, text := summary.(string); !text {
			return body
		}
	}
	out := make(map[string]any, len(body))
	for k, v := range body {
		out[k] = v
	}
	if effort, present := object["effort"]; present {
		out["reasoning_effort"] = effort
	} else {
		delete(out, "reasoning_effort")
	}
	return out
}
