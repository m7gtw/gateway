package gateway

import (
	"encoding/json"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

// The Interactions API under a budget or a token ceiling. A
// reservation needs the request bounded before the call and the answer
// measured after it:
//
//   - the input is bounded by its bytes when it is text: a string, text
//     blocks, and turns or function results made of text; an inline PDF
//     with a closed, image-only page range adds its pages (file_inputs_quota.go);
//   - generation_config.max_output_tokens bounds the output, thoughts
//     included (measured on 2026-11-25: a limit of 24 with high thinking
//     ended at 19 thought tokens and 1 output token, status incomplete);
//   - the answer settles on its usage, read with interactionUsageTokens,
//     from the JSON object or from the stream's interaction.completed event,
//     whose status is completed or, at the output limit, incomplete.
//
// What has no bound keeps the request out of the profile: a continuation,
// whose stored history the provider adds to the input; an agent; hosted
// tools, billed per use; media other than the bounded PDF.

var quotaInteractionGeneration = []string{"max_output_tokens", "temperature", "top_p", "seed", "stop_sequences", "thinking_level", "thinking_summaries", "tool_choice"}

// quotaInteractionTier is the price tier an Interactions request asks for
// in service_tier, with the rules of quotaGeminiRequestedTier.
func quotaInteractionTier(body map[string]any) (string, bool) {
	raw, exists := body["service_tier"]
	if !exists || raw == nil {
		return "", true
	}
	name, ok := raw.(string)
	tier, known := geminiServiceTiers[strings.ToLower(name)]
	if !ok || !known {
		return "", false
	}
	if tier == "" {
		return "default", true
	}
	return tier, true
}

// quotaInteractionText accepts the text shapes of an input: a text block,
// or a list of them.
func quotaInteractionText(value any) bool {
	switch v := value.(type) {
	case string:
		return true
	case []any:
		if len(v) > config.QuotaMaxListBound {
			return false
		}
		for _, item := range v {
			block, ok := item.(map[string]any)
			if _, isText := block["text"].(string); !ok || block["type"] != "text" || !isText || !quotaKeys(block, "type", "text") {
				return false
			}
		}
		return true
	}
	return false
}

// quotaInteractionRequest is the request profile: its output ceiling, the
// shape of its estimate and, when it is outside the profile, why.
func quotaInteractionRequest(c *config.Config, body map[string]any) (int64, quotaEstimate, string) {
	var e quotaEstimate
	if !quotaKeys(body, "model", "input", "system_instruction", "tools", "generation_config", "response_format", "stream", "store", "background", "service_tier", "safety_settings", "labels") {
		if body["previous_interaction_id"] != nil {
			return 0, e, "stored_history_not_bounded"
		}
		if body["agent"] != nil {
			return 0, e, "agent_not_bounded"
		}
		return 0, e, "unsupported_parameter"
	}
	if _, ok := quotaInteractionTier(body); !ok {
		return 0, e, "unsupported_service_tier"
	}
	if stream, exists := body["stream"]; exists && stream != false {
		if stream != true || !c.Features["quota_streaming"] || !c.Features["stream_usage"] {
			return 0, e, "stream_profile_not_supported"
		}
	}
	if body["background"] == true && !backgroundInteractionsEnabled(c) {
		// Its usage arrives after the request ended: without the tracking
		// that settles it, the reservation could only be held forever.
		return 0, e, "background_tracking_disabled"
	}
	switch input := body["input"].(type) {
	case string:
		e.items = 1
	case []any:
		if len(input) < 1 || len(input) > config.QuotaMaxItemsBound {
			return 0, e, "invalid_input"
		}
		for _, item := range input {
			block, ok := item.(map[string]any)
			if !ok {
				return 0, e, "text_input_only"
			}
			switch block["type"] {
			case "text":
				if !quotaInteractionText([]any{item}) {
					return 0, e, "text_input_only"
				}
			case "user_input", "model_output":
				if !quotaKeys(block, "type", "content") || !quotaInteractionText(block["content"]) {
					return 0, e, "text_input_only"
				}
			case "function_call":
				name, named := block["name"].(string)
				if !quotaKeys(block, "type", "id", "name", "arguments", "signature") || !named || name == "" {
					return 0, e, "function_tools_only"
				}
			case "function_result":
				if !quotaKeys(block, "type", "call_id", "name", "result", "is_error") || !quotaInteractionText(block["result"]) {
					return 0, e, "text_input_only"
				}
			case "thought":
				// A thought the client echoes back: its signature, no text.
				if !quotaKeys(block, "type", "signature", "summary") {
					return 0, e, "text_input_only"
				}
			default:
				return 0, e, "media_input_not_bounded"
			}
			e.items++
		}
	default:
		return 0, e, "invalid_input"
	}
	if system, exists := body["system_instruction"]; exists {
		if _, ok := system.(string); !ok {
			return 0, e, "text_system_only"
		}
	}
	if tools, exists := body["tools"]; exists {
		list, ok := tools.([]any)
		if !ok || len(list) > config.QuotaMaxListBound || interactionHostedTools(tools) {
			return 0, e, "function_tools_only"
		}
		e.items += len(list)
		e.schemaBytes += quotaSchemaBytes(tools)
	}
	if format, exists := body["response_format"]; exists {
		e.schemaBytes += quotaSchemaBytes(format)
	}
	generation, ok := body["generation_config"].(map[string]any)
	if !ok || !quotaKeys(generation, quotaInteractionGeneration...) {
		return 0, e, "unsupported_generation_config"
	}
	output, ok := quotaOutput(generation["max_output_tokens"])
	if !ok {
		return 0, e, "output_limit_required"
	}
	return output, e, ""
}

// quotaTakeInteractionFiles sets aside the bounded document blocks of a
// decoded Interactions input, as quotaTakeGeminiFiles does for parts: an
// inline PDF (data, not a uri) whose processing names a closed range of the
// page_image layer alone.
func quotaTakeInteractionFiles(body map[string]any, d *config.FileDefaults, pageTokens int64) []int64 {
	var floors []int64
	input, _ := body["input"].([]any)
	for i, raw := range input {
		block, _ := raw.(map[string]any)
		if block == nil || block["type"] != "document" || !quotaKeys(block, "type", "data", "mime_type", "resolution", "processing") {
			continue
		}
		encoded, _ := block["data"].(string)
		if block["mime_type"] != "application/pdf" || !inlinePDF(encoded) {
			continue
		}
		var pages int64
		var ok bool
		if processing, given := block["processing"].(map[string]any); given {
			options, _ := processing["page_options"].(map[string]any)
			if processing["type"] == "static" && quotaKeys(processing, "type", "page_options") && options != nil {
				pages, ok = pageRange(options, "start_page", "end_page", "content_layers")
			}
		} else if block["processing"] == nil {
			pages, ok = pageRange(defaultPageMeta(d), "start_page", "end_page", "content_layers")
		}
		if !ok {
			continue
		}
		resolution, given := block["resolution"].(string)
		if !given && block["resolution"] != nil {
			continue
		}
		if !given && d != nil {
			resolution = d.Resolution
		}
		factor, known := filePageFactor[resolution]
		if !known || len(floors)+int(pages) > quotaMaxFilePages {
			continue
		}
		floors = append(floors, pageFloors(pages, factor, pageTokens)...)
		input[i] = map[string]any{"type": "text", "text": ""}
	}
	return floors
}

// quotaInteractionSteps accepts the steps a budget can price from the
// usage alone: thoughts, text output, client function calls and the echoed
// input. A hosted call (search, code execution) bills per use.
func quotaInteractionSteps(value any) bool {
	steps, ok := value.([]any)
	if !ok {
		return value == nil
	}
	for _, item := range steps {
		step, ok := item.(map[string]any)
		if !ok {
			return false
		}
		switch step["type"] {
		case "thought", "function_call", "user_input":
		case "model_output":
			if content, exists := step["content"]; exists && !quotaInteractionText(content) {
				// Annotated or generated media: not a text answer.
				parts, _ := content.([]any)
				for _, part := range parts {
					block, _ := part.(map[string]any)
					if block == nil || block["type"] != "text" {
						return false
					}
				}
			}
		default:
			return false
		}
	}
	return true
}

// quotaInteractionMeasurement is the budget measurement of an interaction
// object: one that ended (completed, or incomplete at its output limit),
// with priceable steps, a known tier and a usage without media split (the
// stored proof keeps none; pages reserved as images count as input).
func quotaInteractionMeasurement(body map[string]any, images bool) (config.QuotaTokens, bool) {
	var none config.QuotaTokens
	status, _ := body["status"].(string)
	// requires_action is a turn that ended in a function call for the
	// client to run: final for this request, with its usage (measured on
	// 2026-11-25, JSON and stream).
	if status != "completed" && status != "incomplete" && status != "requires_action" || !quotaInteractionSteps(body["steps"]) {
		return none, false
	}
	tokens, ok := interactionUsageTokens(body["usage"], images)
	tier, _, known := interactionTier(body["service_tier"])
	if !ok || !known || tokens.Media.Any() {
		return none, false
	}
	tokens.ServiceTier = tier
	return tokens, true
}

// interactions follows an Interactions stream for the budget: every step
// must be one a budget prices, and the terminal event carries the final
// usage.
func (q *quotaStreamObservation) interactions(body map[string]any) {
	kind, _ := body["event_type"].(string)
	interaction, _ := body["interaction"].(map[string]any)
	if model, named := interaction["model"].(string); named {
		if !config.QuotaResponseModelAllowed(q.request.reservation.UpstreamModel, model, config.QuotaResponseModelRate(q.request.reservation.Rate, q.request.reservation.UpstreamModel, q.request.reservation.ResponseModels)) || q.request.responseModel != "" && q.request.responseModel != model {
			q.invalid = true
			return
		}
		q.request.responseModel = model
	}
	switch kind {
	case "interaction.created", "interaction.status_update", "step.delta", "step.stop":
	case "step.start":
		step, _ := body["step"].(map[string]any)
		if !quotaInteractionSteps([]any{map[string]any{"type": step["type"]}}) {
			q.invalid = true
		}
	case "interaction.completed":
		tokens, ok := quotaInteractionMeasurement(interaction, q.request.images)
		if !ok || q.request.responseModel == "" {
			q.invalid = true
			return
		}
		q.tokens, q.usageSeen, q.finished, q.terminal = tokens, true, true, true
	default:
		q.invalid = true
	}
}

// interactionBackground says an Interactions body asks for background
// execution.
func interactionBackground(payload []byte) bool {
	var body struct {
		Background *bool `json:"background"`
	}
	return json.Unmarshal(payload, &body) == nil && body.Background != nil && *body.Background
}
