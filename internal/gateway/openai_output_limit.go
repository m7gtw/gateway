package gateway

import (
	"bytes"
	"encoding/json"
	"math"
	"net/url"
	"strconv"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

// OpenAI output limit (2026-12-06). On Chat Completions, OpenAI's current
// models refuse max_tokens: gpt-5.4-mini answered 400 unsupported_parameter
// ("'max_tokens' is not supported with this model. Use
// 'max_completion_tokens' instead") to an agent app that sends the older
// name, as many OpenAI-compatible clients do because other servers read only
// that one. OpenAI documents max_completion_tokens as the replacement on
// every chat model, so on a connection to OpenAI itself the gateway sends the
// limit under that name: the smaller of the two when a body names both, so
// the tighter limit always wins. Any other openai-protocol connection keeps
// the field as the client wrote it, because a compatible server may read
// only max_tokens.

// openaiConnection says whether a provider connection is OpenAI's own API:
// an openai-protocol connection created from the openai preset, or one
// without a preset whose base URL is api.openai.com or a regional host
// under it.
func openaiConnection(p *config.Provider) bool {
	if p == nil || p.Protocol != "openai" {
		return false
	}
	if p.Preset != "" {
		return p.Preset == "openai"
	}
	u, err := url.Parse(p.BaseURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "api.openai.com" || strings.HasSuffix(host, ".api.openai.com")
}

// openaiOutputLimit renames max_tokens to max_completion_tokens in a Chat
// Completions body bound for OpenAI. A body without it, or one that is not a
// JSON object with numeric limits, is returned unchanged.
func openaiOutputLimit(payload []byte) []byte {
	if !bytes.Contains(payload, []byte(`"max_tokens"`)) {
		return payload
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(payload, &body) != nil || body == nil {
		return payload
	}
	limit, ok := openaiLimit(body["max_tokens"])
	if !ok {
		return payload
	}
	if raw, present := body["max_completion_tokens"]; present && string(raw) != "null" {
		completion, ok := openaiLimit(raw)
		if !ok {
			return payload
		}
		limit = min(limit, completion)
	}
	delete(body, "max_tokens")
	body["max_completion_tokens"] = json.RawMessage(strconv.FormatInt(limit, 10))
	out, err := json.Marshal(body)
	if err != nil {
		return payload
	}
	return out
}

// openaiLimit reads a positive output limit written as any JSON number with a
// whole value (7, 7.0, 7e2), the forms a budget admits.
func openaiLimit(raw json.RawMessage) (int64, bool) {
	if n, ok := zaiLimit(raw); ok {
		return n, true
	}
	f, err := strconv.ParseFloat(string(bytes.TrimSpace(raw)), 64)
	if err != nil || f < 1 || f > 1e15 || f != math.Trunc(f) {
		return 0, false
	}
	return int64(f), true
}
