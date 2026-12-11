package gateway

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"strconv"
	"strings"
)

func quotaCount(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	value, err := n.Int64()
	return value, err == nil && value >= 0 && value <= 100000000
}

// quotaOpenAIUsage reads an OpenAI-shaped usage object. prompt_tokens holds
// every input token; the details split out the prompt-cache reads
// (cached_tokens, or DeepSeek's prompt_cache_hit_tokens) and writes
// (cache_write_tokens or cache_creation_tokens), which a rate prices apart.
// No audio, prediction, tool unit or unknown nonzero category may become an
// ordinary text token charge.
//
// images says the request carried images under the rate's per-image
// ceiling; their image_tokens detail is then input like the rest.
func quotaOpenAIUsage(value any, embeddings, images bool) (config.QuotaTokens, bool) {
	var t config.QuotaTokens
	usage, ok := value.(map[string]any)
	if !ok {
		return t, false
	}
	if t.Input, ok = quotaCount(usage["prompt_tokens"]); !ok {
		return t, false
	}
	if !embeddings {
		if t.Output, ok = quotaCount(usage["completion_tokens"]); !ok {
			return t, false
		}
	}
	hit, miss := int64(-1), int64(-1)
	for k, v := range usage {
		switch k {
		case "prompt_tokens", "total_tokens":
		case "completion_tokens":
			if embeddings && nonzeroValuationDetail(v) {
				return t, false
			}
		case "completion_tokens_details":
			if !embeddings && reasoningWithinOutput(usage, t.Output) {
				continue
			}
			if nonzeroValuationDetail(v) {
				return t, false
			}
		case "prompt_tokens_details":
			if !quotaPromptDetails(v, &t, images) {
				return t, false
			}
		case "extra_properties":
			// Vertex AI's OpenAI-compatible endpoint names how it served
			// a partner or open model beside the counters (X15,
			// measured 2026-11-29 on openai/gpt-oss-120b-maas, synchronous
			// and in batch prediction): {"google": {"traffic_type":
			// "ON_DEMAND"}}, standard pay-as-you-go, which bills the
			// counters at the standard (or the batch API's) price. Any
			// other traffic type or member proves no price.
			if !vertexStandardTraffic(v) {
				return t, false
			}
		case "prompt_cache_hit_tokens", "prompt_cache_miss_tokens":
			n, ok := quotaCount(v)
			if !ok {
				return t, false
			}
			if k == "prompt_cache_hit_tokens" {
				hit = n
			} else {
				miss = n
			}
		default:
			if nonzeroValuationDetail(v) {
				return t, false
			}
		}
	}
	// DeepSeek splits the prompt into hits and misses at the top level; the
	// two must add up to the prompt, or the split proves nothing.
	if hit >= 0 || miss >= 0 {
		if hit < 0 || miss < 0 || hit+miss != t.Input || t.CacheRead != 0 && t.CacheRead != hit {
			return t, false
		}
		t.CacheRead = hit
	}
	if raw, exists := usage["total_tokens"]; exists {
		total, ok := quotaCount(raw)
		if !ok || total != t.Input+t.Output {
			return t, false
		}
	}
	return t, t.Valid()
}

// quotaPromptDetails reads prompt_tokens_details: the cache categories are
// parts of prompt_tokens; any other nonzero detail (audio, images billed
// apart) is a category the text rate does not price.
func quotaPromptDetails(value any, t *config.QuotaTokens, images bool) bool {
	if value == nil {
		return true
	}
	details, ok := value.(map[string]any)
	if !ok {
		return false
	}
	for k, v := range details {
		switch k {
		case "cached_tokens":
			n, ok := quotaCount(v)
			if !ok && v != nil {
				return false
			}
			t.CacheRead = n
		case "cache_write_tokens", "cache_creation_tokens", "created_cache_tokens":
			// Three spellings of the same write, all seen in OpenAI-shaped
			// answers (the last one live on an OpenAI-compatible provider).
			n, ok := quotaCount(v)
			if !ok && v != nil || t.CacheWrite != 0 && n != 0 {
				return false
			}
			t.CacheWrite += n
		case "image_tokens":
			if !images && nonzeroValuationDetail(v) {
				return false
			}
		case "multimodal_tokens":
			// Another spelling of the image detail, seen live as
			// {"image": n}; any other modality bills apart.
			modalities, ok := v.(map[string]any)
			if v != nil && !ok {
				return false
			}
			for modality, n := range modalities {
				if (modality != "image" || !images) && nonzeroValuationDetail(n) {
					return false
				}
			}
		default:
			if nonzeroValuationDetail(v) {
				return false
			}
		}
	}
	return true
}

// anthropicUsageMeter accumulates an Anthropic usage block: input_tokens
// excludes the prompt-cache reads and writes, reported next to it, and the
// cache_creation breakdown splits the one-hour writes (their own price)
// from the five-minute ones. Server tools bill per use, so they keep the
// reservation; so does a tier or a regional inference surcharge.
type anthropicUsageMeter struct {
	input, output, read, write, write5m, write1h int64
	// split says the cache_creation breakdown came: without it, writes
	// could be one-hour writes priced as five-minute ones.
	split bool
	// tier is "batch" for an answer of the Message Batches API.
	tier string
	// thinking is output_tokens_details.thinking_tokens: the part of the
	// output Claude spent thinking, a detail inside output_tokens.
	thinking int64
	// parts are the advisor iterations of usage.iterations, each
	// billed at the advisor model's rate and outside the top-level counts.
	parts []config.QuotaModelPart
}

// apply reads one usage object: the complete one of a JSON answer or of
// message_start (start), or the cumulative one of a message_delta, where
// only the output is required and every count may only grow.
func (a *anthropicUsageMeter) apply(value any, start bool) bool {
	usage, ok := value.(map[string]any)
	if !ok {
		return false
	}
	if _, exists := usage["output_tokens"]; !exists {
		return false
	}
	if _, exists := usage["input_tokens"]; start && !exists {
		return false
	}
	for k, v := range usage {
		var target *int64
		switch k {
		case "input_tokens":
			target = &a.input
		case "output_tokens":
			target = &a.output
		case "cache_read_input_tokens":
			target = &a.read
		case "cache_creation_input_tokens":
			target = &a.write
		case "cache_creation":
			five, hour, ok := anthropicWriteSplit(v)
			if !ok || !start && (five < a.write5m || hour < a.write1h) {
				return false
			}
			if v != nil {
				a.write5m, a.write1h, a.split = five, hour, true
			}
			continue
		case "service_tier", "speed":
			// Standard speed uses the approved rate. Fast mode has its
			// own premium price; unknown or malformed modes prove no cost.
			// A Message Batches result reports the batch tier,
			// priced by its own approved rate.
			if k == "service_tier" && v == config.BatchServiceTier {
				a.tier = config.BatchServiceTier
				continue
			}
			if v != nil && v != "standard" {
				return false
			}
			continue
		case "output_tokens_details":
			// The thinking tokens of an answer are inside its output
			// tokens and bill at the output price (measured 2026-11-27 on
			// a current Claude model: output 146, of which thinking 143).
			// Any other nonzero detail proves no cost.
			details, isMap := v.(map[string]any)
			if v != nil && !isMap {
				return false
			}
			for name, n := range details {
				if name != "thinking_tokens" {
					if nonzeroValuationDetail(n) {
						return false
					}
					continue
				}
				if n == nil {
					continue
				}
				count, ok := quotaCount(n)
				if !ok || !start && count < a.thinking {
					return false
				}
				a.thinking = count
			}
			continue
		case "iterations":
			// The per-iteration breakdown: the executor's message
			// iterations are summed in the top-level counts; the advisor's
			// are not, and are measured apart. Each event carries the
			// whole list so far.
			parts, ok := anthropicAdvisorIterations(v)
			if !ok {
				return false
			}
			a.parts = parts
			continue
		case "inference_geo":
			// Legacy not_available means no inference geography (null in
			// the newer analytics API), not a regional pricing category.
			if v != nil && v != "" && v != "global" && v != "not_available" {
				return false
			}
			continue
		default:
			if nonzeroValuationDetail(v) {
				return false
			}
			continue
		}
		if v == nil && !start && k != "output_tokens" {
			continue
		}
		n, ok := quotaCount(v)
		if !ok || !start && n < *target {
			return false
		}
		*target = n
	}
	// The one-hour writes are part of the cache writes, and the thinking
	// tokens part of the output.
	return a.write1h <= a.write && a.thinking <= a.output
}

// tokens is the measurement, with the cache categories inside the input.
func (a *anthropicUsageMeter) tokens() (config.QuotaTokens, bool) {
	t := config.QuotaTokens{Input: a.input + a.read + a.write, Output: a.output, CacheRead: a.read, CacheWrite: a.write5m, CacheWrite1h: a.write1h, ServiceTier: a.tier}
	if len(a.parts) > 0 {
		t.Parts = &config.QuotaModelParts{List: a.parts}
	}
	// The breakdown must account for every write: absent, empty or not
	// adding up, it proves nothing about how the writes split between the
	// five-minute and the one-hour price.
	accounted := a.write == 0 && a.write5m+a.write1h == 0 || a.split && a.write5m+a.write1h == a.write
	return t, accounted && t.Valid()
}

// anthropicWriteSplit reads the cache_creation breakdown: the five-minute
// and one-hour writes, each priced apart; any other category keeps the
// reservation.
func anthropicWriteSplit(value any) (int64, int64, bool) {
	if value == nil {
		return 0, 0, true
	}
	breakdown, ok := value.(map[string]any)
	if !ok {
		return 0, 0, false
	}
	var five, hour int64
	for k, v := range breakdown {
		switch k {
		case "ephemeral_5m_input_tokens":
			if five, ok = quotaCount(v); !ok {
				return 0, 0, false
			}
		case "ephemeral_1h_input_tokens":
			if hour, ok = quotaCount(v); !ok {
				return 0, 0, false
			}
		default:
			if nonzeroValuationDetail(v) {
				return 0, 0, false
			}
		}
	}
	return five, hour, true
}

// quotaJSONResponse measures a JSON answer of a profile. images says the
// request carried images under the rate's per-image ceiling.
func quotaJSONResponse(profile, model string, body map[string]any, rate *config.QuotaRate, images bool) (config.QuotaTokens, bool) {
	var none config.QuotaTokens
	if profile == "" {
		profile = "chat"
	}
	// A Responses object always carries "error", null when it succeeded.
	if v, exists := body["error"]; exists && (profile != "responses" || v != nil) {
		return none, false
	}
	if _, exists := body["errors"]; exists {
		return none, false
	}
	if profile == "gemini_decisions" {
		// A Decisions answer names no model; its one target is the alias's.
		return geminiDecisionMeasurement(body)
	}
	if profile == "interactions" {
		if actual, ok := body["model"].(string); !ok || !config.QuotaResponseModelAllowed(model, actual, rate) {
			return none, false
		}
		return quotaInteractionMeasurement(body, images)
	}
	field := "model"
	if profile == "generate_content" {
		field = "modelVersion"
	}
	if actual, ok := body[field].(string); !ok || !config.QuotaResponseModelAllowed(model, actual, rate) {
		return none, false
	}
	if !quotaAnswerFields(profile, body) {
		return none, false
	}
	switch profile {
	case "chat":
		choices, ok := body["choices"].([]any)
		if !ok || len(choices) != 1 {
			return none, false
		}
		choice, ok := choices[0].(map[string]any)
		if !ok || choice["index"] != json.Number("0") || !quotaChatFinish(choice["finish_reason"]) {
			return none, false
		}
		if !quotaChatMessage(choice["message"]) {
			return none, false
		}
		tokens, ok := quotaOpenAIUsage(body["usage"], false, images)
		tokens.ServiceTier, _, _ = reportedServiceTier(body)
		return tokens, ok
	case "messages":
		if body["type"] != "message" || body["role"] != "assistant" || !quotaMessagesFinish(body["stop_reason"]) {
			return none, false
		}
		blocks, ok := body["content"].([]any)
		if !ok || len(blocks) < 1 {
			return none, false
		}
		for _, value := range blocks {
			if !quotaMessagesBlock(value) {
				return none, false
			}
		}
		var meter anthropicUsageMeter
		if !meter.apply(body["usage"], true) {
			return none, false
		}
		return meter.tokens()
	case "generate_content":
		if !quotaGeminiCandidates(body["candidates"]) {
			return none, false
		}
		return quotaGeminiUsage(body["usageMetadata"], images)
	case "responses":
		_, tokens, ok := quotaResponsesObject(body)
		return tokens, ok
	case "embeddings":
		values, ok := body["data"].([]any)
		if !ok || len(values) < 1 || len(values) > 128 || body["object"] != "list" {
			return none, false
		}
		for i, item := range values {
			embedding, ok := item.(map[string]any)
			if !ok || embedding["object"] != "embedding" || embedding["index"] != json.Number(strconv.Itoa(i)) {
				return none, false
			}
			switch vector := embedding["embedding"].(type) {
			case string:
				if vector == "" {
					return none, false
				}
			case []any:
				if len(vector) < 1 {
					return none, false
				}
				for _, v := range vector {
					if _, ok := v.(json.Number); !ok {
						return none, false
					}
				}
			default:
				return none, false
			}
		}
		t, ok := quotaOpenAIUsage(body["usage"], true, false)
		// An embedding reads no prompt cache.
		return t, ok && t.CacheRead == 0 && t.CacheWrite == 0
	}
	return none, false
}

// quotaCompactionMeasurement measures the answer of POST
// /v1/responses/compact: a response.compaction object
// (https://developers.openai.com/api/reference/resources/responses/methods/compact)
// with the Responses usage counters. Its output is the compacted window:
// the encrypted compaction item and the items the provider kept from the
// window it was sent, none of them a new hosted tool call, so the usage
// alone prices it. The answer names no model in the provider's reference;
// one that names a model must name an approved one.
func quotaCompactionMeasurement(model string, body map[string]any, rate *config.QuotaRate) (config.QuotaTokens, bool) {
	var none config.QuotaTokens
	if body["object"] != "response.compaction" || body["error"] != nil {
		return none, false
	}
	if _, exists := body["errors"]; exists {
		return none, false
	}
	if actual, named := body["model"]; named {
		if name, ok := actual.(string); !ok || !config.QuotaResponseModelAllowed(model, name, rate) {
			return none, false
		}
	}
	items, ok := body["output"].([]any)
	if !ok {
		return none, false
	}
	compacted := false
	for _, value := range items {
		item, ok := value.(map[string]any)
		if !ok {
			return none, false
		}
		kind, ok := item["type"].(string)
		if !ok || kind == "" {
			return none, false
		}
		compacted = compacted || kind == "compaction"
	}
	if !compacted {
		// A compaction without its compaction item is not one.
		return none, false
	}
	tier, _, tierOK := reportedServiceTier(body)
	if !tierOK {
		return none, false
	}
	tokens, ok := quotaResponsesUsage(body["usage"])
	tokens.ServiceTier = tier
	return tokens, ok
}

// quotaAnswerFields rejects an answer field that may carry a separate
// charge (a tier, audio, hosted tool output). The usage is left to the
// profile's own counter parser, which splits the cache categories the
// generic walker would refuse; a Messages answer is checked field by
// field, since its tool-use blocks are ordinary output there.
func quotaAnswerFields(profile string, body map[string]any) bool {
	switch profile {
	case "generate_content", "responses":
		// A Responses object echoes the request's own settings; its
		// output items and tier are checked by quotaResponsesObject.
		return true
	case "messages":
		for k, v := range body {
			switch k {
			case "id", "type", "role", "model", "content", "stop_reason", "stop_sequence", "usage":
			default:
				if nonzeroValuationDetail(v) {
					return false
				}
			}
		}
		return true
	}
	nodes := 0
	for k, v := range body {
		if k == "service_tier" && profile == "chat" {
			// The tier the provider reports selects the price; a
			// name that is not a bounded tier leaves the profile.
			if _, _, ok := reportedServiceTier(body); !ok {
				return false
			}
			continue
		}
		if k != "usage" && valuationProfileValue(map[string]any{k: v}, 0, &nodes, true) != "" {
			return false
		}
	}
	return true
}

// quotaChatMessage accepts the assistant message of a final choice: text,
// a refusal, reasoning the usage proves, and function tool calls, which are
// output tokens like any other. A tool-only answer has null content.
func quotaChatMessage(value any) bool {
	message, ok := value.(map[string]any)
	if !ok || message["role"] != "assistant" {
		return false
	}
	for k, v := range message {
		switch k {
		case "role":
		case "content", "refusal", "reasoning", "reasoning_content":
			if _, text := v.(string); v != nil && !text {
				return false
			}
		case "tool_calls":
			if v != nil && !quotaFunctionCalls(v, false) {
				return false
			}
		case "annotations":
			// Citations come from hosted search, billed per call.
			if list, ok := v.([]any); v != nil && (!ok || len(list) > 0) {
				return false
			}
		default:
			if v != nil {
				return false
			}
		}
	}
	// An answer cut by its output limit while reasoning has reasoning and
	// no content yet; the usage still proves what it billed.
	_, text := message["content"].(string)
	_, refusal := message["refusal"].(string)
	_, reasoning := message["reasoning"].(string)
	_, reasoningContent := message["reasoning_content"].(string)
	return text || refusal || reasoning || reasoningContent || message["tool_calls"] != nil
}

// quotaFunctionCalls accepts a list of function tool calls: complete ones
// in an answer, or the partial fragments of a stream delta (delta), which
// carry an index and may omit the ID, type and name after the first.
func quotaFunctionCalls(value any, delta bool) bool {
	calls, ok := value.([]any)
	if !ok || len(calls) < 1 || len(calls) > 128 {
		return false
	}
	for _, item := range calls {
		call, ok := item.(map[string]any)
		if !ok || !quotaKeys(call, "index", "id", "type", "function") {
			return false
		}
		if kind, exists := call["type"]; (exists || !delta) && kind != "function" {
			return false
		}
		if _, ok := call["id"].(string); !ok && (!delta || call["id"] != nil) {
			return false
		}
		// A whole answer's call has no index; Maritaca AI writes it as
		// null (measured 2026-11-29), which says the same.
		if index, exists := call["index"]; delta || exists && index != nil {
			if _, ok := quotaCount(index); !ok {
				return false
			}
		}
		function, ok := call["function"].(map[string]any)
		if !ok && (!delta || call["function"] != nil) || !quotaKeys(function, "name", "arguments") {
			return false
		}
		for _, field := range []string{"name", "arguments"} {
			if _, text := function[field].(string); !text && (!delta || function[field] != nil) {
				return false
			}
		}
	}
	return true
}

func quotaChatFinish(value any) bool {
	return value == "stop" || value == "length" || value == "content_filter" || value == "tool_calls"
}

// quotaThinkingBlock accepts a Claude thinking block: the thinking text
// (empty when the display omits it) with its signature, or a redacted
// block's opaque data. Its tokens are output tokens of the answer that
// wrote it. opening is the block as a stream starts it, where the
// signature arrives later in its own delta.
func quotaThinkingBlock(block map[string]any, opening bool) bool {
	switch block["type"] {
	case "thinking":
		_, text := block["thinking"].(string)
		_, signed := block["signature"].(string)
		if _, exists := block["signature"]; !exists && opening {
			signed = true
		}
		return quotaKeys(block, "type", "thinking", "signature") && text && signed
	case "redacted_thinking":
		_, data := block["data"].(string)
		return quotaKeys(block, "type", "data") && data
	}
	return false
}

// quotaMessagesBlock accepts a text, a thinking or a client tool-use block
// of a Messages answer; server tools stay out of the profile.
func quotaMessagesBlock(value any) bool {
	block, ok := value.(map[string]any)
	if !ok {
		return false
	}
	switch block["type"] {
	case "thinking", "redacted_thinking":
		return quotaThinkingBlock(block, false)
	case "text":
		if !quotaKeys(block, "type", "text", "citations") || block["citations"] != nil {
			return false
		}
		_, ok := block["text"].(string)
		return ok
	case "tool_use":
		_, id := block["id"].(string)
		_, name := block["name"].(string)
		_, input := block["input"].(map[string]any)
		return quotaKeys(block, "type", "id", "name", "input", "caller") && id && name && input && quotaDirectCaller(block)
	case "server_tool_use", "advisor_tool_result":
		// The advisor's call and its result: their tokens are the
		// advisor iterations of the usage.
		return quotaAdvisorBlock(block)
	}
	return false
}

func quotaMessagesFinish(value any) bool {
	return value == "end_turn" || value == "max_tokens" || value == "stop_sequence" || value == "refusal" || value == "tool_use" || value == "model_context_window_exceeded"
}
func quotaGeminiCandidates(value any) bool {
	candidates, ok := value.([]any)
	if !ok || len(candidates) != 1 {
		return false
	}
	candidate, ok := candidates[0].(map[string]any)
	if !ok {
		return false
	}
	if index, exists := candidate["index"]; exists && index != json.Number("0") {
		return false
	}
	switch candidate["finishReason"] {
	case "STOP", "MAX_TOKENS", "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII":
	default:
		return false
	}
	if content, exists := candidate["content"]; exists && !quotaGeminiEmptyContent(content) && !quotaGeminiContent(content, false, true) {
		return false
	}
	return true
}

// quotaGeminiEmptyContent is the content of an answer that produced no part:
// a real gemini-3.5-flash-lite answer that ends at MAX_TOKENS with no text
// returns "content": {}. Its usageMetadata still has to prove the
// output, by the rule that a total closing on the prompt is zero.
func quotaGeminiEmptyContent(value any) bool {
	content, ok := value.(map[string]any)
	if !ok || !quotaKeys(content, "role") {
		return false
	}
	role, exists := content["role"]
	return !exists || role == "model"
}

// quotaGeminiUsage is geminiUsageTokens for a budget measurement: media
// tokens are refused, because the measurement proof the budget stores
// keeps no media split, so they keep the reservation as before.
func quotaGeminiUsage(value any, images bool) (config.QuotaTokens, bool) {
	t, ok := geminiUsageTokens(value, images)
	if !ok || t.Media.Any() {
		return config.QuotaTokens{}, false
	}
	return t, true
}

// geminiUsageTokens reads usageMetadata: the prompt count includes the
// context-cache reads, thoughts bill as output, and a tool-use prompt
// (grounding, code execution) has no per-token text price.
//
// The tier it reports (serviceTier, trafficType) selects the price set.
// The modality details split the prompt and the candidates
// by modality: audio, video and non-approved image input, and image and
// audio output, are media tokens, each priced at its own price or left
// unknown; the text share is the count minus the other modalities when
// the details list no TEXT entry (derived, as the provider bills it). A
// count the answer omits is zero (proto3 JSON omits zero values), and the
// total must then add up; the prompt count is required. Only
// impossible numbers refuse: a negative or malformed count, details that
// exceed or, with a TEXT entry, do not add up to their count, a modality
// listed twice, or a total that does not add up.
//
// images says the request carried images under the rate's per-image
// ceiling: an IMAGE modality in the prompt is then input like the text.
func geminiUsageTokens(value any, images bool) (config.QuotaTokens, bool) {
	var t config.QuotaTokens
	usage, ok := value.(map[string]any)
	if !ok {
		return t, false
	}
	if !quotaKeys(usage, "promptTokenCount", "candidatesTokenCount", "thoughtsTokenCount", "totalTokenCount", "cachedContentTokenCount", "toolUsePromptTokenCount", "promptTokensDetails", "candidatesTokensDetails", "cacheTokensDetails", "toolUsePromptTokensDetails", "trafficType", "serviceTier") {
		return t, false
	}
	if t.ServiceTier, ok = geminiServiceTier(usage); !ok {
		return t, false
	}
	for _, field := range []string{"toolUsePromptTokenCount", "toolUsePromptTokensDetails"} {
		if nonzeroValuationDetail(usage[field]) {
			return t, false
		}
	}
	count := func(field string) (int64, bool, bool) {
		raw, exists := usage[field]
		if !exists {
			return 0, false, true
		}
		n, ok := quotaCount(raw)
		return n, true, ok
	}
	prompt, promptReported, ok1 := count("promptTokenCount")
	candidates, candidatesReported, ok2 := count("candidatesTokenCount")
	thoughts, _, ok3 := count("thoughtsTokenCount")
	cached, _, ok4 := count("cachedContentTokenCount")
	total, totalReported, ok5 := count("totalTokenCount")
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 {
		return t, false
	}
	promptDetails, _, ok := geminiModalities(usage["promptTokensDetails"])
	if !ok {
		return t, false
	}
	candidateDetails, _, ok := geminiModalities(usage["candidatesTokensDetails"])
	if !ok {
		return t, false
	}
	cacheDetails, cacheListed, ok := geminiModalities(usage["cacheTokensDetails"])
	if !ok {
		return t, false
	}
	if !promptReported || !candidatesReported && !totalReported {
		// Nothing proves the prompt, or that the output was zero (a
		// candidate cut before any text reports no candidate count, and
		// the total then says so).
		return t, false
	}
	if !cacheListed && cached > 0 {
		// Unlisted cache reads are text, or images priced as text input:
		// with other modalities in the prompt, which one was cached is
		// not proven.
		cacheDetails = geminiModalityCounts{"TEXT": cached}
	}
	promptText, ok := promptDetails.text(prompt)
	if !ok {
		return t, false
	}
	if _, ok := candidateDetails.text(candidates); !ok {
		return t, false
	}
	_, cacheTextListed := cacheDetails["TEXT"]
	cacheText, ok := cacheDetails.text(cached)
	if !ok || cached > prompt || cacheListed && cacheText > promptText {
		return t, false
	}
	if totalReported && total != prompt+candidates+thoughts {
		return t, false
	}
	// The cache holds what the prompt sent: per modality, no more.
	for modality, n := range cacheDetails {
		if modality == "TEXT" {
			continue
		}
		if n > promptDetails[modality] {
			return t, false
		}
	}
	promptImages := promptDetails["IMAGE"]
	if images {
		// Approved images bill as input tokens at the input price.
		promptImages = 0
	}
	switch {
	case promptDetails["DOCUMENT"] > 0 || cacheDetails["DOCUMENT"] > 0:
		// Documents have no per-token price of their own here.
		return t, false
	case cacheDetails["AUDIO"] > 0 || cacheDetails["VIDEO"] > 0 || !images && cacheDetails["IMAGE"] > 0:
		// A cached media token has no cache price of its own here.
		return t, false
	case (!cacheListed || !cacheTextListed) && cacheText > 0 && (promptImages > 0 || promptDetails["AUDIO"] > 0 || promptDetails["VIDEO"] > 0):
		// Cache reads the breakdown does not name as text are text only
		// by derivation: beside media in the prompt, which modality was
		// cached is not proven.
		return t, false
	case candidateDetails["VIDEO"] > 0 || candidateDetails["DOCUMENT"] > 0:
		return t, false
	}
	t.Input, t.CacheRead, t.Output = prompt, cached, candidates+thoughts
	t.Media = config.QuotaMediaTokens{InputAudio: promptDetails["AUDIO"], InputImage: promptImages, InputVideo: promptDetails["VIDEO"], OutputImage: candidateDetails["IMAGE"], OutputAudio: candidateDetails["AUDIO"]}
	return t, t.Valid()
}

// geminiTierOnlyUsage is the usageMetadata of a stream chunk that reports
// no count at all, only the tier that serves the stream (measured on
// Vertex AI: every chunk before the last carries {"trafficType":
// "ON_DEMAND"} alone). It is not a running count and proves no tokens; the
// counts still have to come on the finishing chunk.
func geminiTierOnlyUsage(value any) bool {
	usage, ok := value.(map[string]any)
	if !ok || len(usage) == 0 || !quotaKeys(usage, "trafficType", "serviceTier") {
		return false
	}
	_, _, valid := geminiUsageTier(usage)
	return valid
}

// geminiUnnamedTier is a usage that reports plain on-demand traffic and no
// serviceTier: it names no tier by itself, since serviceTier is what names
// the tier of on-demand traffic.
func geminiUnnamedTier(value any) bool {
	usage, _ := value.(map[string]any)
	traffic, _ := usage["trafficType"].(string)
	return usage["serviceTier"] == nil && strings.EqualFold(traffic, "ON_DEMAND")
}

// geminiChunkFinishes says whether a stream chunk carries a candidate's
// finish reason: the chunk whose usage is final.
func geminiChunkFinishes(chunk map[string]any) bool {
	candidates, _ := chunk["candidates"].([]any)
	for _, item := range candidates {
		candidate, _ := item.(map[string]any)
		if finish, exists := candidate["finishReason"]; exists && finish != "" && finish != "FINISH_REASON_UNSPECIFIED" {
			return true
		}
	}
	return false
}

// geminiTrafficTiers maps a Gemini trafficType to the tier it bills at.
// ON_DEMAND is pay-as-you-go, whatever its tier: serviceTier then names
// it. The flex names are the ones Vertex AI and the Gemini API report.
var geminiTrafficTiers = map[string]string{
	"ON_DEMAND":              "",
	"ON_DEMAND_PRIORITY":     "priority",
	"ON_DEMAND_FLEX":         "flex",
	"FLEX":                   "flex",
	"BATCH":                  "batch",
	"PROVISIONED_THROUGHPUT": config.ProvisionedServiceTier,
}

// geminiServiceTiers maps a Gemini serviceTier to the tier it bills at.
var geminiServiceTiers = map[string]string{"standard": "", "flex": "flex", "priority": "priority", "batch": "batch"}

// geminiServiceTier is the tier a Gemini usage reports: its
// serviceTier, or the tier its trafficType bills at. Both may be present
// and must then agree; an unknown name, or two that disagree, prove no
// price.
func geminiServiceTier(usage map[string]any) (string, bool) {
	read := func(field string, names map[string]string, fold func(string) string) (string, bool, bool) {
		raw, exists := usage[field]
		if !exists || raw == nil {
			return "", false, true
		}
		name, isString := raw.(string)
		if !isString {
			return "", false, false
		}
		tier, known := names[fold(name)]
		return tier, true, known
	}
	served, hasTier, ok := read("serviceTier", geminiServiceTiers, strings.ToLower)
	if !ok {
		return "", false
	}
	traffic, hasTraffic, ok := read("trafficType", geminiTrafficTiers, strings.ToUpper)
	if !ok {
		return "", false
	}
	switch {
	case !hasTraffic || traffic == "":
		// No traffic type, or ON_DEMAND: pay-as-you-go in serviceTier's
		// tier (standard when it names none).
		return served, true
	case !hasTier || served == "" && traffic == config.ProvisionedServiceTier:
		// A traffic type that names the tier, or provisioned throughput
		// labelled with the standard tier.
		return traffic, true
	}
	return served, served == traffic
}

// geminiUsageTier is the tier a Gemini usage names and whether
// it names one at all: a serviceTier or trafficType that is present and
// not null. ok is false for a name geminiServiceTier refuses. A stream
// whose chunks name two different tiers proves neither price.
func geminiUsageTier(value any) (tier string, present, ok bool) {
	usage, isMap := value.(map[string]any)
	if !isMap {
		return "", false, false
	}
	tier, ok = geminiServiceTier(usage)
	return tier, usage["serviceTier"] != nil || usage["trafficType"] != nil, ok
}

// geminiModalityCounts is a modality breakdown, by modality name.
type geminiModalityCounts map[string]int64

func (m geminiModalityCounts) sum() int64 {
	n := int64(0)
	for _, count := range m {
		n += count
	}
	return n
}

// text is the text share of a count with this breakdown: the TEXT entry,
// which the entries must then add up with, or, without one, what the
// other modalities leave. false for details that exceed their count.
func (m geminiModalityCounts) text(count int64) (int64, bool) {
	sum := m.sum()
	if text, listed := m["TEXT"]; listed {
		return text, sum == count
	}
	return count - sum, sum <= count
}

// geminiModalities reads a modality breakdown (promptTokensDetails and the
// like): listed says it is present, ok that it is well formed. A
// modality listed twice is refused.
func geminiModalities(value any) (geminiModalityCounts, bool, bool) {
	if value == nil {
		return nil, false, true
	}
	details, ok := value.([]any)
	if !ok || len(details) > 8 {
		return nil, false, false
	}
	out := geminiModalityCounts{}
	for _, item := range details {
		detail, ok := item.(map[string]any)
		if !ok || !quotaKeys(detail, "modality", "tokenCount") {
			return nil, false, false
		}
		modality, _ := detail["modality"].(string)
		switch modality {
		case "TEXT", "IMAGE", "AUDIO", "VIDEO", "DOCUMENT":
		default:
			return nil, false, false
		}
		n := int64(0)
		if raw, exists := detail["tokenCount"]; exists {
			if n, ok = quotaCount(raw); !ok {
				return nil, false, false
			}
		}
		if _, seen := out[modality]; seen {
			// One entry per modality: a repeated one is either a
			// contradiction or a split this reader cannot tell from a
			// duplicate.
			return nil, false, false
		}
		out[modality] = n
	}
	return out, true, true
}

// reasoningWithinOutput reports whether an OpenAI-style usage proves that its
// reasoning tokens are part of completion_tokens, so they bill at the output
// rate like any other output token: the only nonzero detail is
// reasoning_tokens, no larger than the output, and total_tokens is present
// and equals input plus output (checked by the caller). A provider that bills
// reasoning on top of the output reports a larger total and stays refused.
func reasoningWithinOutput(usage map[string]any, output int64) bool {
	if _, ok := usage["total_tokens"]; !ok {
		return false
	}
	details, ok := usage["completion_tokens_details"].(map[string]any)
	if !ok {
		return false
	}
	for k, v := range details {
		if k == "reasoning_tokens" {
			if n, ok := quotaCount(v); !ok || n > output {
				return false
			}
			continue
		}
		if nonzeroValuationDetail(v) {
			return false
		}
	}
	return true
}

// vertexStandardTraffic reports usage.extra_properties of a Vertex AI
// OpenAI-compatible answer that names standard pay-as-you-go and nothing
// else: {"google": {"traffic_type": "ON_DEMAND"}}.
func vertexStandardTraffic(v any) bool {
	extra, ok := v.(map[string]any)
	if !ok || len(extra) != 1 {
		return false
	}
	google, ok := extra["google"].(map[string]any)
	if !ok || len(google) != 1 {
		return false
	}
	traffic, ok := google["traffic_type"].(string)
	return ok && strings.EqualFold(traffic, "ON_DEMAND")
}
