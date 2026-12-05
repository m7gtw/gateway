package gateway

import (
	"bytes"
	"encoding/json"
	"strconv"

	"github.com/m7gtw/gateway/internal/config"
)

// zaiConnection says whether a provider connection gets the Z.ai adapter:
// an openai-protocol connection created from the zai preset.
func zaiConnection(p *config.Provider) bool {
	return p != nil && p.Protocol == "openai" && p.Preset == "zai"
}

// Z.ai output limit (2026-11-29). The Z.ai (GLM) API reads
// only max_tokens and silently ignores max_completion_tokens: glm-4.7-flashx
// asked for max_completion_tokens 5 answered 425 tokens with finish_reason
// stop. The gateway writes max_completion_tokens itself (the Responses and
// Messages translations, an output ceiling or a target's max_output_tokens),
// and a budget reserves the limit it names, so on Z.ai none of them bounded
// the answer. The zai preset sends the limit as max_tokens instead: the
// smaller of the two when a body names both, so the tighter limit always
// wins. Max_tokens bounds the reasoning too (a 5-token limit ended with
// reasoning_tokens 5 and finish_reason length).

// zaiOutputLimit renames max_completion_tokens to max_tokens in a Chat
// Completions body bound for Z.ai. A body without it, or one that is not a
// JSON object with numeric limits, is returned unchanged.
func zaiOutputLimit(payload []byte) []byte {
	if !bytes.Contains(payload, []byte(`"max_completion_tokens"`)) {
		return payload
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(payload, &body) != nil || body == nil {
		return payload
	}
	completion, ok := zaiLimit(body["max_completion_tokens"])
	if !ok {
		return payload
	}
	limit := completion
	if raw, present := body["max_tokens"]; present && string(raw) != "null" {
		tokens, ok := zaiLimit(raw)
		if !ok {
			return payload
		}
		limit = min(limit, tokens)
	}
	delete(body, "max_completion_tokens")
	body["max_tokens"] = json.RawMessage(strconv.FormatInt(limit, 10))
	out, err := json.Marshal(body)
	if err != nil {
		return payload
	}
	return out
}

// zaiLimit reads a positive integer output limit.
func zaiLimit(raw json.RawMessage) (int64, bool) {
	n, err := strconv.ParseInt(string(bytes.TrimSpace(raw)), 10, 64)
	return n, err == nil && n > 0
}

// Z.ai thinking and tool streaming. Z.ai documents two
// request fields of its own: thinking ({"type": "enabled" | "disabled"},
// optionally "clear_thinking") switches reasoning on or off, and tool_stream
// streams function-call arguments as they are written. Neither changes what
// a token costs: reasoning is billed as output inside completion_tokens, and
// max_tokens bounds it (a 5-token limit ended at reasoning_tokens 5). The
// budget profile refused both as unknown fields and the valuation refused
// thinking, so a request that turned thinking off was refused under a budget
// and never valued. On a Z.ai connection, a well-formed setting is set aside
// before the profile reads the body; any other shape still refuses.

// zaiThinkingSetting accepts Z.ai's thinking object.
func zaiThinkingSetting(value any) bool {
	setting, ok := value.(map[string]any)
	if !ok || !quotaKeys(setting, "type", "clear_thinking") {
		return false
	}
	if kind := setting["type"]; kind != "enabled" && kind != "disabled" {
		return false
	}
	if clear, exists := setting["clear_thinking"]; exists && clear != true && clear != false {
		return false
	}
	return true
}

// zaiWithoutOwnFields removes a well-formed thinking and tool_stream from a
// decoded Chat Completions body, in place.
func zaiWithoutOwnFields(body map[string]any) {
	if value, exists := body["thinking"]; exists && zaiThinkingSetting(value) {
		delete(body, "thinking")
	}
	if value, exists := body["tool_stream"]; exists && (value == true || value == false) {
		delete(body, "tool_stream")
	}
}

// zaiValuationPayload is the body the valuation profile reads for a Z.ai
// send: without a well-formed thinking setting or tool_stream.
func zaiValuationPayload(payload []byte) []byte {
	if !bytes.Contains(payload, []byte(`"thinking"`)) && !bytes.Contains(payload, []byte(`"tool_stream"`)) {
		return payload
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	var body map[string]any
	if decoder.Decode(&body) != nil || body == nil {
		return payload
	}
	zaiWithoutOwnFields(body)
	out, err := json.Marshal(body)
	if err != nil {
		return payload
	}
	return out
}
