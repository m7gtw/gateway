package gateway

import (
	"encoding/json"

	"github.com/m7gtw/gateway/internal/config"
)

// Extensions are preserved by the proxy but do not inherit permission for
// adaptive routing. Keep the initial profile explicit and text/stateless.
func latencyRequestEligible(capability string, body map[string]json.RawMessage) bool {
	var fields []string
	switch capability {
	case "chat":
		fields = []string{"model", "messages", "temperature", "top_p", "max_tokens", "max_completion_tokens", "n", "stop", "stream", "presence_penalty", "frequency_penalty", "logit_bias", "logprobs", "top_logprobs", "seed", "user"}
	case "embeddings":
		fields = []string{"model", "input", "encoding_format", "dimensions", "user"}
	case "moderations":
		fields = []string{"model", "input"}
	case "rerank":
		fields = []string{"model", "query", "documents", "top_n", "return_documents", "max_chunks_per_doc"}
	default:
		return false
	}
	allowed := map[string]bool{}
	for _, key := range fields {
		allowed[key] = true
	}
	for key := range body {
		if !allowed[key] {
			return false
		}
	}
	if raw, ok := body["stream"]; ok {
		var stream *bool
		if json.Unmarshal(raw, &stream) != nil || stream == nil || *stream {
			return false
		}
	}
	if capability != "chat" {
		if !config.LatencyRoutingCapability(capability) {
			return false
		}
		if capability == "rerank" {
			return latencyString(body["query"]) && latencyTextInput(body["documents"])
		}
		return latencyTextInput(body["input"])
	}
	var messages []map[string]json.RawMessage
	if json.Unmarshal(body["messages"], &messages) != nil || len(messages) == 0 {
		return false
	}
	for _, message := range messages {
		for key := range message {
			if key != "role" && key != "content" && key != "name" {
				return false
			}
		}
		var role string
		if json.Unmarshal(message["role"], &role) != nil || (role != "system" && role != "user" && role != "assistant") || !latencyString(message["content"]) {
			return false
		}
	}
	return true
}

// The initial profile intentionally excludes multimodal objects and token-ID
// arrays; those need their own interpretation and sampling contract.
func latencyString(raw json.RawMessage) bool {
	var text *string
	return json.Unmarshal(raw, &text) == nil && text != nil
}
func latencyTextInput(raw json.RawMessage) bool {
	if latencyString(raw) {
		return true
	}
	var many []json.RawMessage
	if json.Unmarshal(raw, &many) != nil || len(many) == 0 {
		return false
	}
	for _, value := range many {
		if !latencyString(value) {
			return false
		}
	}
	return true
}
