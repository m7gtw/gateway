package gateway

import (
	"bytes"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
)

// quotaStreamObservation retains identities/counters only. It sees bounded,
// dispatched SSE events after their bytes have been forwarded to the client.
type quotaStreamObservation struct {
	request                                         *quotaRequest
	invalid, terminal, finished, started, usageSeen bool
	id                                              string
	tokens                                          config.QuotaTokens
	anthropic                                       anthropicUsageMeter
	responses                                       responsesStreamMeter
	blockOpen                                       bool
	blockType                                       string
	nextBlock                                       int64
	tier                                            string
	tierSeen                                        bool
}

func (q *quotaStreamObservation) observe(data []byte, event string) {
	if q.invalid {
		return
	}
	data = bytes.TrimSpace(data)
	if bytes.Equal(data, []byte("[DONE]")) && q.request.profile == "interactions" {
		// The Interactions API closes with "done" after its terminal event.
		if !q.terminal {
			q.invalid = true
		}
		return
	}
	if bytes.Equal(data, []byte("[DONE]")) {
		// Some providers send the terminator twice; a repeat adds nothing,
		// while any other event after it still invalidates the stream.
		if q.terminal && q.request.profile == "chat" {
			return
		}
		if q.request.profile != "chat" || !q.finished || !q.usageSeen {
			q.invalid = true
		}
		q.terminal = true
		return
	}
	body, err := quotaJSONObject(data)
	if err != nil {
		q.invalid = true
		return
	}
	if q.terminal {
		q.invalid = true
		return
	}
	if _, exists := body["error"]; exists {
		q.invalid = true
		return
	}
	if event != "" && event != "message" {
		discriminator := "type"
		if q.request.profile == "interactions" {
			discriminator = "event_type"
		}
		if kind, ok := body[discriminator].(string); !ok || kind != event {
			q.invalid = true
			return
		}
	}
	if q.request.profile == "chat" && !quotaAnswerFields("chat", body) {
		q.invalid = true
		return
	}
	switch q.request.profile {
	case "responses":
		q.responses.event(data)
	case "chat":
		q.chat(body)
	case "messages":
		q.messages(body)
	case "generate_content":
		q.gemini(body)
	case "interactions":
		q.interactions(body)
	default:
		q.invalid = true
	}
}
func (q *quotaStreamObservation) identity(body map[string]any, modelField, idField string) bool {
	model, ok := body[modelField].(string)
	if !ok || !config.QuotaResponseModelAllowed(q.request.reservation.UpstreamModel, model, config.QuotaResponseModelRate(q.request.reservation.Rate, q.request.reservation.UpstreamModel, q.request.reservation.ResponseModels)) || (q.request.responseModel != "" && q.request.responseModel != model) {
		return false
	}
	q.request.responseModel = model
	if idField != "" {
		id, ok := body[idField].(string)
		if !ok || id == "" || (q.id != "" && id != q.id) {
			return false
		}
		q.id = id
	}
	return true
}
func (q *quotaStreamObservation) chat(body map[string]any) {
	if !q.identity(body, "model", "id") || body["object"] != "chat.completion.chunk" {
		q.invalid = true
		return
	}
	choices, ok := body["choices"].([]any)
	if !ok {
		q.invalid = true
		return
	}
	// Every chunk names the tier that serves the stream; two
	// different tiers prove neither.
	if tier, present, valid := reportedServiceTier(body); !valid || present && q.tierSeen && tier != q.tier {
		q.invalid = true
		return
	} else if present {
		q.tier, q.tierSeen = tier, true
	}
	if usage := body["usage"]; usage != nil {
		tokens, ok := quotaOpenAIUsage(usage, false, q.request.images)
		tokens.ServiceTier = q.tier
		// Some providers also put the usage on the chunk that finishes the
		// choice, then repeat it on the usage-only chunk. Both are the final
		// count; usage on a chunk that does not finish stays invalid, since it
		// would be a running count.
		if len(choices) == 1 && !q.finished {
			q.chatChoice(choices[0])
			if q.invalid {
				return
			}
		}
		if !ok || len(choices) > 1 || !q.finished || q.usageSeen && tokens != q.tokens {
			q.invalid = true
			return
		}
		q.tokens, q.usageSeen = tokens, true
		return
	}
	if len(choices) != 1 || q.finished {
		q.invalid = true
		return
	}
	q.chatChoice(choices[0])
}

// chatChoice reads the single choice of a chat chunk.
func (q *quotaStreamObservation) chatChoice(raw any) {
	choice, ok := raw.(map[string]any)
	if !ok || choice["index"] != json.Number("0") {
		q.invalid = true
		return
	}
	delta, ok := choice["delta"].(map[string]any)
	// Reasoning text is output the final usage counts (reasoningWithinOutput
	// proves it there), so it may stream next to the content; so are the
	// fragments of function tool calls.
	if !ok || !quotaKeys(delta, "role", "content", "refusal", "reasoning", "reasoning_content", "tool_calls") {
		q.invalid = true
		return
	}
	if role, exists := delta["role"]; exists && role != "assistant" {
		q.invalid = true
		return
	}
	for _, field := range []string{"content", "refusal", "reasoning", "reasoning_content"} {
		if v, exists := delta[field]; exists && v != nil {
			if _, ok := v.(string); !ok {
				q.invalid = true
				return
			}
		}
	}
	if calls := delta["tool_calls"]; calls != nil && !quotaFunctionCalls(calls, true) {
		q.invalid = true
		return
	}
	if finish := choice["finish_reason"]; finish != nil {
		if !quotaChatFinish(finish) {
			q.invalid = true
			return
		}
		q.finished = true
	}
}
func (q *quotaStreamObservation) messages(body map[string]any) {
	switch body["type"] {
	case "ping":
		return
	case "message_start":
		message, ok := body["message"].(map[string]any)
		if !ok || q.started || !q.identity(message, "model", "id") || message["role"] != "assistant" || message["type"] != "message" || !quotaAnswerFields("messages", message) {
			q.invalid = true
			return
		}
		content, ok := message["content"].([]any)
		if !ok || len(content) != 0 || !q.anthropic.apply(message["usage"], true) {
			q.invalid = true
			return
		}
		q.started = true
	case "content_block_start":
		block, ok := body["content_block"].(map[string]any)
		index, indexOK := quotaCount(body["index"])
		if !q.started || q.finished || q.blockOpen || !indexOK || index != q.nextBlock || !ok {
			q.invalid = true
			return
		}
		// A tool-use block starts with an empty input that the deltas fill.
		if input, isMap := block["input"].(map[string]any); block["type"] == "tool_use" && (!isMap || len(input) != 0 || !quotaMessagesBlock(block)) {
			q.invalid = true
			return
		}
		// A thinking block starts empty; its signature comes in a delta.
		if kind := block["type"]; kind == "thinking" || kind == "redacted_thinking" {
			if !quotaThinkingBlock(block, true) {
				q.invalid = true
				return
			}
		} else if kind != "tool_use" && !quotaMessagesBlock(block) {
			q.invalid = true
			return
		}
		q.blockOpen = true
		q.blockType, _ = block["type"].(string)
	case "content_block_delta":
		delta, ok := body["delta"].(map[string]any)
		index, indexOK := quotaCount(body["index"])
		if !q.started || q.finished || !q.blockOpen || !indexOK || index != q.nextBlock || !ok {
			q.invalid = true
			return
		}
		field := "text"
		switch {
		case q.blockType == "text" && delta["type"] == "text_delta":
		case (q.blockType == "tool_use" || q.blockType == "server_tool_use") && delta["type"] == "input_json_delta":
			// A server tool's input streams like a client tool's; the
			// advisor's is empty.
			field = "partial_json"
		case q.blockType == "thinking" && delta["type"] == "thinking_delta":
			field = "thinking"
		case q.blockType == "thinking" && delta["type"] == "signature_delta":
			field = "signature"
		default:
			q.invalid = true
			return
		}
		fields := 2
		if estimate, exists := delta["estimated_tokens"]; exists && field == "thinking" {
			// A running estimate of the thinking, for display: the final
			// usage is what is measured.
			if _, count := quotaCount(estimate); estimate != nil && !count {
				q.invalid = true
				return
			}
			fields = 3
		}
		if _, ok := delta[field].(string); !ok || len(delta) != fields {
			q.invalid = true
		}
	case "content_block_stop":
		index, indexOK := quotaCount(body["index"])
		if !q.started || q.finished || !q.blockOpen || !indexOK || index != q.nextBlock {
			q.invalid = true
			return
		}
		q.blockOpen = false
		q.nextBlock++
	case "message_delta":
		delta, deltaOK := body["delta"].(map[string]any)
		if !q.started || q.finished || q.blockOpen || !deltaOK || !quotaMessagesFinish(delta["stop_reason"]) || !q.anthropic.apply(body["usage"], false) {
			q.invalid = true
			return
		}
		// A context edit the provider applied changed the prompt: the
		// profile admits only the edit that applies none, as the JSON
		// answer's check does (quotaAnswerFields).
		if nonzeroValuationDetail(body["context_management"]) {
			q.invalid = true
			return
		}
		q.finished, q.usageSeen = true, true
	case "message_stop":
		if !q.started || !q.finished || !q.usageSeen {
			q.invalid = true
		}
		q.terminal = true
	default:
		q.invalid = true
	}
}
func (q *quotaStreamObservation) gemini(body map[string]any) {
	if !q.identity(body, "modelVersion", "") {
		q.invalid = true
		return
	}
	if values, exists := body["candidates"]; exists {
		candidates, ok := values.([]any)
		if !ok || len(candidates) != 1 || q.finished {
			q.invalid = true
			return
		}
		candidate, ok := candidates[0].(map[string]any)
		if !ok {
			q.invalid = true
			return
		}
		if content, exists := candidate["content"]; exists && !quotaGeminiEmptyContent(content) && !quotaGeminiContent(content, false, true) {
			q.invalid = true
			return
		}
		if finish, exists := candidate["finishReason"]; exists && finish != "" && finish != "FINISH_REASON_UNSPECIFIED" {
			if !quotaGeminiCandidates(values) {
				q.invalid = true
				return
			}
			q.finished = true
		}
	}
	if usage, exists := body["usageMetadata"]; exists && !q.finished && geminiTierOnlyUsage(usage) {
		// A chunk before the finish that names the tier and no count: the
		// tier must agree with the others, and the counts are still owed.
		// On the finishing chunk the same usage proves nothing, as before.
		// Plain on-demand traffic without a serviceTier names no tier
		// yet: the finishing chunk may still add one.
		if tier, present, _ := geminiUsageTier(usage); present && !geminiUnnamedTier(usage) {
			if q.tierSeen && tier != q.tier {
				q.invalid = true
				return
			}
			q.tier, q.tierSeen = tier, true
		}
	} else if exists {
		tokens, ok := quotaGeminiUsage(usage, q.request.images)
		if !ok || tokens.Input < q.tokens.Input || tokens.Output < q.tokens.Output {
			q.invalid = true
			return
		}
		// Chunks that name two different tiers prove neither,
		// and a tier one named holds for a later usage that names none.
		if tier, present, _ := geminiUsageTier(usage); present {
			if q.tierSeen && tier != q.tier {
				q.invalid = true
				return
			}
			q.tier, q.tierSeen = tier, true
		} else if q.tierSeen {
			tokens.ServiceTier = q.tier
		}
		// Before the finishing chunk the usage is a running count; only
		// usage on that chunk or after it is final.
		q.tokens, q.usageSeen = tokens, q.finished
	}
}
func (q *quotaStreamObservation) finish(result streamUsageResult) {
	if q.request.profile == "generate_content" {
		q.terminal = q.finished
	}
	if q.request.profile == "messages" && !q.invalid {
		var ok bool
		if q.tokens, ok = q.anthropic.tokens(); !ok {
			q.invalid = true
		}
	}
	if q.request.profile == "responses" {
		// The terminal response carries the whole answer and its usage.
		r := q.responses
		q.terminal, q.usageSeen, q.tokens = r.terminal, r.terminal, r.tokens
		q.invalid = q.invalid || r.failed || !config.QuotaResponseModelAllowed(q.request.reservation.UpstreamModel, r.model, config.QuotaResponseModelRate(q.request.reservation.Rate, q.request.reservation.UpstreamModel, q.request.reservation.ResponseModels))
		q.request.responseModel = r.model
	}
	q.request.responseValid = !q.invalid && q.terminal && q.usageSeen && result.Status == "reported"
	if q.request.responseValid {
		q.request.setTokens(q.tokens)
	}
}
