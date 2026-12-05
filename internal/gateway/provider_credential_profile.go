package gateway

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
)

// This is an eligibility proof, not input validation or conversion. An unknown
// member/shape uses the primary unchanged. The final wire body is bounded and
// parsed with duplicate rejection at every depth before inspecting fields.
func credentialChatEligible(p *config.Provider, raw []byte) bool {
	if len(raw) == 0 || int64(len(raw)) > p.CredentialSelectionBodyLimit() {
		return false
	}
	b, err := boundedJSONObject(raw, 16, 1<<16)
	if err != nil {
		return false
	}
	switch p.Protocol {
	case "openai":
		return credentialOpenAIChat(b)
	case "anthropic":
		return credentialAnthropicChat(b)
	case "gemini":
		return !p.VertexGemini() && credentialGeminiChat(b)
	}
	return false
}

type credentialFieldCheck func(any) bool

func credentialObject(value any, fields map[string]credentialFieldCheck) bool {
	obj, ok := value.(map[string]any)
	if !ok {
		return false
	}
	for name, value := range obj {
		check := fields[name]
		if check == nil || !check(value) {
			return false
		}
	}
	return true
}
func credentialString(v any) bool { _, ok := v.(string); return ok }
func credentialNumber(v any) bool { _, ok := v.(json.Number); return ok }
func credentialBool(v any) bool   { _, ok := v.(bool); return ok }
func credentialFalse(v any) bool  { b, ok := v.(bool); return ok && !b }
func credentialStrings(v any) bool {
	if credentialString(v) {
		return true
	}
	values, ok := v.([]any)
	if !ok {
		return false
	}
	for _, value := range values {
		if !credentialString(value) {
			return false
		}
	}
	return true
}
func credentialList(v any, check credentialFieldCheck) bool {
	items, ok := v.([]any)
	if !ok || len(items) == 0 {
		return false
	}
	for _, item := range items {
		if !check(item) {
			return false
		}
	}
	return true
}
func credentialRole(roles ...string) credentialFieldCheck {
	return func(v any) bool {
		for _, role := range roles {
			if v == role {
				return true
			}
		}
		return false
	}
}
func credentialTextBlock(value any) bool {
	obj, ok := value.(map[string]any)
	return ok && obj["type"] == "text" && credentialString(obj["text"]) && credentialObject(obj, map[string]credentialFieldCheck{
		"type": credentialRole("text"), "text": credentialString,
		"cache_control": func(v any) bool {
			return credentialObject(v, map[string]credentialFieldCheck{"type": credentialRole("ephemeral"), "ttl": credentialRole("5m", "1h")})
		},
	})
}
func credentialTextContent(v any) bool {
	return credentialString(v) || credentialList(v, credentialTextBlock)
}
func credentialMessages(v any, roles ...string) bool {
	return credentialList(v, func(v any) bool {
		obj, ok := v.(map[string]any)
		return ok && credentialRole(roles...)(obj["role"]) && credentialTextContent(obj["content"]) && credentialObject(obj, map[string]credentialFieldCheck{"role": credentialRole(roles...), "content": credentialTextContent, "name": credentialString})
	})
}
func credentialOpenAIChat(b map[string]any) bool {
	if !credentialString(b["model"]) || !credentialMessages(b["messages"], "system", "developer", "user", "assistant") {
		return false
	}
	return credentialObject(b, map[string]credentialFieldCheck{
		"model": credentialString, "messages": func(v any) bool { return credentialMessages(v, "system", "developer", "user", "assistant") },
		"stream": credentialBool, "stream_options": func(v any) bool {
			return credentialObject(v, map[string]credentialFieldCheck{"include_usage": credentialBool})
		},
		"temperature": credentialNumber, "top_p": credentialNumber, "max_tokens": credentialNumber, "max_completion_tokens": credentialNumber,
		"n": credentialNumber, "seed": credentialNumber, "presence_penalty": credentialNumber, "frequency_penalty": credentialNumber,
		"logprobs": credentialBool, "top_logprobs": credentialNumber, "stop": credentialStrings, "user": credentialString,
		"reasoning_effort": credentialString, "service_tier": credentialString, "store": credentialFalse,
		"response_format": func(v any) bool {
			return credentialObject(v, map[string]credentialFieldCheck{"type": credentialRole("text", "json_object")})
		},
	})
}
func credentialAnthropicChat(b map[string]any) bool {
	if !credentialString(b["model"]) || !credentialMessages(b["messages"], "user", "assistant") {
		return false
	}
	return credentialObject(b, map[string]credentialFieldCheck{
		"model": credentialString, "messages": func(v any) bool { return credentialMessages(v, "user", "assistant") },
		"system": credentialTextContent, "stream": credentialBool, "max_tokens": credentialNumber,
		"temperature": credentialNumber, "top_p": credentialNumber, "top_k": credentialNumber, "stop_sequences": credentialStrings,
		"metadata": func(v any) bool {
			return credentialObject(v, map[string]credentialFieldCheck{"user_id": credentialString})
		},
		"thinking": func(v any) bool {
			return credentialObject(v, map[string]credentialFieldCheck{"type": credentialRole("enabled", "disabled"), "budget_tokens": credentialNumber})
		},
	})
}
func credentialGeminiParts(v any) bool {
	return credentialList(v, func(v any) bool {
		obj, ok := v.(map[string]any)
		return ok && credentialString(obj["text"]) && credentialObject(v, map[string]credentialFieldCheck{"text": credentialString})
	})
}
func credentialGeminiChat(b map[string]any) bool {
	contents := func(v any) bool {
		return credentialList(v, func(v any) bool {
			obj, ok := v.(map[string]any)
			return ok && credentialRole("user", "model")(obj["role"]) && credentialGeminiParts(obj["parts"]) && credentialObject(v, map[string]credentialFieldCheck{"role": credentialRole("user", "model"), "parts": credentialGeminiParts})
		})
	}
	if !contents(b["contents"]) {
		return false
	}
	return credentialObject(b, map[string]credentialFieldCheck{
		"contents": contents,
		"systemInstruction": func(v any) bool {
			return credentialObject(v, map[string]credentialFieldCheck{"parts": credentialGeminiParts})
		},
		"generationConfig": func(v any) bool {
			return credentialObject(v, map[string]credentialFieldCheck{
				"temperature": credentialNumber, "topP": credentialNumber, "topK": credentialNumber, "maxOutputTokens": credentialNumber,
				"stopSequences": credentialStrings, "seed": credentialNumber, "presencePenalty": credentialNumber, "frequencyPenalty": credentialNumber,
				"responseMimeType": credentialRole("text/plain", "application/json"),
				"thinkingConfig": func(v any) bool {
					return credentialObject(v, map[string]credentialFieldCheck{"thinkingBudget": credentialNumber, "thinkingLevel": credentialString, "includeThoughts": credentialBool})
				},
			})
		},
	})
}
