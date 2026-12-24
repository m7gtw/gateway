package gateway

import (
	"encoding/json"

	"github.com/m7gtw/gateway/internal/tokenestimate"
)

// Keep text in request-local memory only. Bulk base64, vectors and usage
// objects are outside the text fields walked by the estimator.
const valuationTextLimit = 4 << 20

func valuationText(dst []byte, payload []byte) []byte {
	if len(dst) >= valuationTextLimit {
		return dst
	}
	var wire any
	if json.Unmarshal(payload, &wire) != nil {
		return dst
	}
	appendText := func(text string) {
		dst = append(dst, text[:min(len(text), valuationTextLimit-len(dst))]...)
	}
	var walk func(any, bool)
	walk = func(value any, text bool) {
		if len(dst) >= valuationTextLimit {
			return
		}
		switch v := value.(type) {
		case string:
			if text {
				appendText(v)
			}
		case []any:
			for _, item := range v {
				walk(item, text)
			}
		case map[string]any:
			// Walk wire fields in a stable order and skip provider IDs, roles,
			// model names, metadata, usage and multimodal binary data.
			for _, field := range []string{"instructions", "system", "systemInstruction", "prompt", "input", "messages", "contents",
				"choices", "candidates", "message", "content", "parts", "output", "outputs", "delta", "text", "output_text",
				"reasoning_content", "thinking", "tool_calls", "function", "arguments", "partial_json", "transcript"} {
				child, ok := v[field]
				if !ok {
					continue
				}
				switch field {
				case "instructions", "system", "prompt", "input", "content", "delta", "text", "output_text",
					"reasoning_content", "thinking", "arguments", "partial_json", "transcript":
					walk(child, true)
				default:
					walk(child, false)
				}
			}
		}
	}
	walk(wire, false)
	return dst
}

func (v *valuationAttempt) estimatedCounts() (int64, int64) {
	return v.inputBound + tokenestimate.Count(v.model, string(valuationText(nil, v.inputPayload))),
		v.outputBound + tokenestimate.Count(v.model, string(v.outputText))
}
