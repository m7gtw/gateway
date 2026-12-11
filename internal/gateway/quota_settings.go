package gateway

import "github.com/m7gtw/gateway/internal/config"

// Effective responses include valid zeros. Keep configuration's sparse JSON
// representation unchanged for stored overrides and declarative exports.
type quotaSettingsResponse struct {
	MaxInputTokens               int64 `json:"max_input_tokens"`
	MaxOutputTokens              int64 `json:"max_output_tokens"`
	MaxItems                     int   `json:"max_items"`
	MaxTools                     int   `json:"max_tools"`
	MaxContentParts              int   `json:"max_content_parts"`
	OverrunAlertTolerancePercent int   `json:"overrun_alert_tolerance_percent"`
	OverrunAlertDedupeSeconds    int   `json:"overrun_alert_dedupe_seconds"`
}

func effectiveQuotaSettingsResponse(settings config.QuotaSettings) quotaSettingsResponse {
	s := settings.Effective()
	return quotaSettingsResponse{
		MaxInputTokens: s.MaxInputTokens, MaxOutputTokens: s.MaxOutputTokens, MaxItems: s.MaxItems,
		MaxTools: s.MaxTools, MaxContentParts: s.MaxContentParts,
		OverrunAlertTolerancePercent: s.OverrunAlertTolerancePercent,
		OverrunAlertDedupeSeconds:    s.OverrunAlertDedupeSeconds,
	}
}

// quotaShape is the size of a protected request that the quota settings
// bound (max_items, max_tools, max_content_parts): its messages, contents
// or input items; its function tools (Gemini function declarations); and
// the most parts or blocks in one of them. The parsers accept up to the
// settings' own bounds, so the reservation can hold a request to whatever
// the operator set, from YAML or the console, with no release.
func quotaShape(capability string, body map[string]any) (items, tools, parts int) {
	list := func(v any) []any { l, _ := v.([]any); return l }
	object := func(v any) map[string]any { o, _ := v.(map[string]any); return o }
	widest := func(entries []any, field string) int {
		n := 0
		for _, entry := range entries {
			n = max(n, len(list(object(entry)[field])))
		}
		return n
	}
	switch capability {
	case "chat":
		messages := list(body["messages"])
		return len(messages), len(list(body["tools"])), widest(messages, "content")
	case "messages":
		messages := list(body["messages"])
		parts = max(widest(messages, "content"), len(list(body["system"])))
		for _, message := range messages {
			// A tool result carries its own blocks.
			parts = max(parts, widest(list(object(message)["content"]), "content"))
		}
		return len(messages), len(list(body["tools"])), parts
	case "generate_content":
		contents := list(body["contents"])
		for _, tool := range list(body["tools"]) {
			tools += len(list(object(tool)["functionDeclarations"]))
		}
		return len(contents), tools, max(widest(contents, "parts"), len(list(object(body["systemInstruction"])["parts"])))
	case "interactions":
		// A turn's content and a function result's blocks are its parts.
		input := list(body["input"])
		return max(len(input), 1), len(list(body["tools"])), max(widest(input, "content"), widest(input, "result"))
	case "responses", compactDialect:
		input := list(body["input"])
		for _, tool := range list(body["tools"]) {
			// A namespace's members are tools of the request too.
			tools += 1 + len(list(object(tool)["tools"]))
		}
		return len(input), tools, widest(input, "content")
	}
	return 0, 0, 0
}
