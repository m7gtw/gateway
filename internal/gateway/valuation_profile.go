package gateway

import (
	"bytes"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"maps"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// This profile proves only a text token estimate, JSON or streamed, with
// function tools the client runs itself. It does not guess costs for hosted
// tools, cache, media, stateful continuations or selected tiers.
//
// With images, an image part the gateway can inspect (as the budget profiles
// do) is left out of the walk: the provider bills it as input tokens in the
// prompt counter, which the answer's usage then proves.
func valuationRequestProfile(capability string, payload []byte, images bool) string {
	switch capability {
	case "chat", "messages", "responses", "generate_content", "decisions", "systemone":
	case "gemini_decisions":
		// Every input modality has one documented price, and the answer's
		// usage counts the input: nothing to walk.
		return ""
	case "interactions":
		// The Interactions API has its own request shape.
		reason, _ := valuationInteractionProfile(payload, images)
		return reason
	case "embeddings":
		// Text in, vectors out: the answer's usage counts the input tokens
		// and an embedding produces no output tokens.
		return ""
	case "images", "audio_speech", "audio_transcriptions", "video":
		// Media is priced per counted unit, not by the request's tokens
		//; the count is taken from the request or the answer.
		return ""
	default:
		return "unsupported_operation"
	}
	var body any
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	if decoder.Decode(&body) != nil {
		return "non_json_request"
	}
	if object, ok := body.(map[string]any); ok && capability == "responses" && object["prompt"] != nil {
		// A stored prompt may carry hosted tools the request does not show.
		return "non_text_or_stateful_profile"
	}
	if images {
		body = valuationWithoutImages(body)
	}
	if object, ok := body.(map[string]any); ok && (capability == "chat" || capability == "responses") {
		// The tier a chat or Responses request asks for is not a price
		// category: the tier the answer reports selects the price.
		if _, valid := requestedServiceTier(object); !valid {
			return "billing_tier_unresolved"
		}
		object = maps.Clone(object)
		delete(object, "service_tier")
		body = object
	}
	if object, ok := body.(map[string]any); ok && capability == "responses" {
		// The reasoning setting of a Responses request (Codex CLI
		// sends effort and summary on every call) is not a price category:
		// reasoning tokens are inside the answer's output_tokens, and the
		// answer's own details are checked when it is valued. Any other
		// shape of the setting stays, and the walker refuses it.
		if settings, ok := object["reasoning"].(map[string]any); ok && quotaKeys(settings, "effort", "summary") &&
			(settings["effort"] == nil || quotaReasoningEffort(settings["effort"])) && valuationReasoningSummary(settings["summary"]) {
			object = maps.Clone(object)
			delete(object, "reasoning")
			body = object
		}
	}
	if capability == "messages" {
		body = valuationMessagesThinking(body, true)
		// A JSON schema the answer must follow is input text, like a
		// function tool's: its property names (an "image", a "file") are
		// not media. The budget profile counts it the same way.
		if object, ok := body.(map[string]any); ok {
			if settings, ok := object["output_config"].(map[string]any); ok && settings["format"] != nil {
				if _, _, valid := quotaMessagesOutputConfig(settings); valid {
					object, settings = maps.Clone(object), maps.Clone(settings)
					delete(settings, "format")
					object["output_config"] = settings
					body = object
				}
			}
		}
	}
	// A tool that names a model is valued apart, at that model's rate.
	body = valuationWithoutToolModels(capability, body)
	nodes := 0
	return valuationProfileValue(body, 0, &nodes, false)
}

// valuationMessagesThinking copies a Messages request or answer without
// what Claude's thinking adds to it, so the walker does not refuse it:
// the request's thinking setting (adaptive, enabled with a budget, or
// disabled) and the text of thinking blocks and thinking deltas. Thinking
// has no price of its own on the Messages API: the tokens Claude thinks
// are billed as output tokens and are inside the answer's output_tokens
// whatever the display setting shows, and a thinking block sent back on a
// later turn is inside that turn's input counters
// (https://platform.claude.com/docs/en/build-with-claude/extended-thinking,
// "Pricing"). Claude Code sends the setting on every call (measured
// 2026-11-27), so without this no call of the Claude Agent SDK was valued.
// Any other shape of the setting stays, and the walker refuses it.
func valuationMessagesThinking(value any, request bool) any {
	out, _ := withoutMessagesThinking(value, request)
	return out
}

// withoutMessagesThinking returns the copy and whether anything was left
// out; an untouched value is returned as it came, not copied.
func withoutMessagesThinking(value any, top bool) (any, bool) {
	switch v := value.(type) {
	case map[string]any:
		var out map[string]any
		edit := func() map[string]any {
			if out == nil {
				out = maps.Clone(v)
			}
			return out
		}
		for key, item := range v {
			if key == "thinking" {
				setting, isSetting := item.(map[string]any)
				_, isText := item.(string)
				if top && isSetting && valuationThinkingSetting(setting) || isText && (v["type"] == "thinking" || v["type"] == "thinking_delta") {
					delete(edit(), key)
					continue
				}
			}
			if changed, ok := withoutMessagesThinking(item, false); ok {
				edit()[key] = changed
			}
		}
		if out != nil {
			return out, true
		}
	case []any:
		var out []any
		for i, item := range v {
			if changed, ok := withoutMessagesThinking(item, false); ok {
				if out == nil {
					out = append([]any(nil), v...)
				}
				out[i] = changed
			}
		}
		if out != nil {
			return out, true
		}
	}
	return value, false
}

// valuationThinkingSetting is a Messages thinking setting whose every field
// is known: the mode, a token budget and what the answer displays.
func valuationThinkingSetting(setting map[string]any) bool {
	switch setting["type"] {
	case "adaptive", "enabled", "disabled":
	default:
		return false
	}
	for key, item := range setting {
		switch key {
		case "type":
		case "budget_tokens":
			if _, ok := item.(json.Number); !ok {
				return false
			}
		case "display":
			if _, ok := item.(string); !ok {
				return false
			}
		case "block_binding":
			// What the provider does with a thinking block handed back
			// from another conversation (OpenCode sends drop_block):
			// refuse the request, or leave the block out, unbilled.
			// Neither adds input the request's bytes do not bound.
			binding, ok := item.(map[string]any)
			if !ok || len(binding) != 1 || binding["prefix_mismatch_behavior"] != "error" && binding["prefix_mismatch_behavior"] != "drop_block" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// valuationRequestedTier is the tier a chat or Responses request asks for.
func valuationRequestedTier(capability string, payload []byte) string {
	if capability != "chat" && capability != "responses" && capability != "generate_content" {
		return ""
	}
	var body map[string]any
	if json.Unmarshal(payload, &body) != nil {
		return ""
	}
	if capability == "generate_content" {
		// A Gemini request names its tier in serviceTier: an
		// answer that reports none then proves neither price. A name this
		// gateway does not map is a tier no rate prices.
		raw, exists := body["serviceTier"]
		if !exists || raw == nil {
			return ""
		}
		name, _ := raw.(string)
		if tier, known := geminiServiceTiers[strings.ToLower(name)]; known {
			return tier
		}
		return "unmapped"
	}
	tier, _ := requestedServiceTier(body)
	return tier
}

// takeServiceTier separates the tier an OpenAI-dialect answer reports at
// its top level (a chat completion or chunk, or a Responses object) from
// the rest the walker checks. ok is false for a tier that is not a bounded
// name, which leaves the profile.
func takeServiceTier(profile string, answer any) (rest any, tier string, present, ok bool) {
	object, isMap := answer.(map[string]any)
	if !isMap || profile != "chat" && profile != "responses" {
		return answer, "", false, true
	}
	tier, present, ok = reportedServiceTier(object)
	if !present || !ok {
		return answer, tier, present, ok
	}
	copy := maps.Clone(object)
	delete(copy, "service_tier")
	return copy, tier, true, true
}

// valuationMediaItem says a part or item type is media or a file, which
// the text profile does not price. The stream scan (valueInertEvent)
// declines the same types.
func valuationMediaItem(kind string) bool {
	switch kind {
	case "image_url", "input_image", "image", "input_audio", "audio", "video", "input_video", "file", "input_file":
		return true
	}
	return false
}

// valuationHostedItem says an item type is a call the provider runs and
// bills per use: a Responses hosted call (web_search_call,
// code_interpreter_call, mcp_call and the like, every *_call but the
// client's function_call), and a Messages server tool use or its result.
func valuationHostedItem(kind string) bool {
	switch {
	case kind == "function_call":
		return false
	case strings.HasSuffix(kind, "_call"), strings.HasPrefix(kind, "mcp_"), kind == "server_tool_use", strings.HasSuffix(kind, "_tool_result") && kind != "tool_result":
		return true
	}
	return false
}

// valuationWithoutImages copies a request without its inspectable image
// parts: chat image_url and Responses input_image parts, Messages image
// blocks, and Gemini inlineData images.
func valuationWithoutImages(value any) any {
	switch v := value.(type) {
	case map[string]any:
		copy := make(map[string]any, len(v))
		for key, item := range v {
			copy[key] = valuationWithoutImages(item)
		}
		return copy
	case []any:
		kept := make([]any, 0, len(v))
		for _, item := range v {
			if !valuationImagePart(item) {
				kept = append(kept, valuationWithoutImages(item))
			}
		}
		return kept
	}
	return value
}

// valuationCacheMark accepts an ephemeral cache mark with the five-minute or
// one-hour time to live, the two the answer's usage prices apart.
func valuationCacheMark(value any) bool {
	mark, ok := value.(map[string]any)
	return ok && quotaAnthropicCache(map[string]any{"cache_control": mark})
}

func valuationImagePart(value any) bool {
	part, ok := value.(map[string]any)
	if !ok {
		return false
	}
	switch part["type"] {
	case "image_url":
		image, _ := part["image_url"].(map[string]any)
		url, _ := image["url"].(string)
		_, ok := quotaImageReference(url)
		return ok && quotaKeys(part, "type", "image_url", "cache_control") && quotaAnthropicCache(part) && quotaKeys(image, "url", "detail")
	case "input_image":
		url, _ := part["image_url"].(string)
		_, ok := quotaImageReference(url)
		return ok && quotaKeys(part, "type", "image_url", "detail")
	case "image":
		source, _ := part["source"].(map[string]any)
		_, ok := quotaAnthropicImageSource(source)
		return ok && quotaKeys(part, "type", "source", "cache_control")
	}
	if _, inline := part["inlineData"]; inline && len(part) == 1 {
		_, ok := quotaGeminiImage(part)
		return ok
	}
	return false
}

func valuationProfileValue(value any, depth int, nodes *int, response bool) string {
	*nodes++
	if depth > 32 || *nodes > 50000 {
		return "profile_limit"
	}
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			if response && valuationOutputText(key, item) {
				continue
			}
			if response && key == "usage" && (valuationReasoningSubset(item) || valuationResponsesUsage(item)) {
				continue
			}
			// A Gemini part's thought signature is an opaque token the
			// client sends back; the thoughts bill in thoughtsTokenCount.
			if _, signature := item.(string); response && key == "thoughtSignature" && signature {
				continue
			}
			// The mark on a text part that shows a thought: the
			// thought's tokens are in thoughtsTokenCount, billed as output.
			if _, mark := item.(bool); response && key == "thought" && mark {
				continue
			}
			// A function tool call is output text the client runs itself,
			// counted in the output tokens (and, in a request, input text of
			// the turn that answers it); a hosted call is not one.
			if key == "tool_calls" && (quotaFunctionCalls(item, false) || quotaFunctionCalls(item, true)) {
				continue
			}
			// Function tool declarations are input text; their schemas may
			// name properties such as "image" that are not media.
			if !response && key == "tools" && valuationFunctionTools(item) {
				continue
			}
			switch key {
			case "stream":
				// A stream is valued from its proven terminal usage
				// (streamUsageObserver checks every event like an answer).
				if _, ok := item.(bool); !ok {
					return "stream_unvalued"
				}
			case "tool_choice", "parallel_tool_calls":
				// Steer which function the model calls; a hosted tool is
				// refused where it is declared.
			case "cache_control":
				// A prompt cache mark prices as cache writes and
				// reads, which the answer reports by category and by time
				// to live: the valuation prices each, or stays unknown.
				if item != nil && (response || !valuationCacheMark(item)) {
					return "non_text_or_stateful_profile"
				}
				continue
			case "tools", "functions", "tool_calls", "function_call", "previous_response_id", "conversation", "cachedContent", "thinking", "reasoning", "audio", "image", "image_url", "input_audio", "video", "file", "file_data", "inlineData", "fileData", "assets":
				if item != nil {
					return "non_text_or_stateful_profile"
				}
			case "tool_usage":
				// Hosted tools a Responses answer used bill per call.
				if nonzeroValuationDetail(item) {
					return "specialized_usage_unresolved"
				}
			case "service_tier":
				// null is no tier at all, as when the field is omitted.
				if item != nil && item != "default" {
					return "billing_tier_unresolved"
				}
			case "modalities", "responseModalities":
				values, ok := item.([]any)
				if !ok {
					return "non_text_modality"
				}
				for _, m := range values {
					if m != "text" && m != "TEXT" {
						return "non_text_modality"
					}
				}
			case "type":
				if kind, ok := item.(string); ok {
					if valuationMediaItem(kind) {
						return "non_text_or_stateful_profile"
					}
					if valuationHostedItem(kind) {
						// A hosted call bills per use, whatever the echoed
						// tools list shows (the budget path refuses it too).
						return "non_text_or_stateful_profile"
					}
				}
			case "role":
				if item == "function" {
					return "non_text_or_stateful_profile"
				}
			}
			if response && (strings.Contains(strings.ToLower(key), "cache") || strings.Contains(strings.ToLower(key), "audio") || strings.Contains(strings.ToLower(key), "image") || strings.Contains(strings.ToLower(key), "reasoning") || strings.Contains(strings.ToLower(key), "thought")) && nonzeroValuationDetail(item) {
				return "specialized_usage_unresolved"
			}
			if reason := valuationProfileValue(item, depth+1, nodes, response); reason != "" {
				return reason
			}
		}
	case []any:
		for _, item := range v {
			if reason := valuationProfileValue(item, depth+1, nodes, response); reason != "" {
				return reason
			}
		}
	}
	return ""
}

// valuationUsage separates the usage of an answer whose dialect splits its
// input by category, so the walker checks the rest and valuationTokens the
// counters; other answers are walked whole.
func valuationUsage(profile string, answer any) (any, any, bool) {
	object, ok := answer.(map[string]any)
	field := map[string]string{"chat": "usage", "messages": "usage", "responses": "usage", "generate_content": "usageMetadata", "gemini_decisions": "usage", "interactions": "usage"}[profile]
	if !ok || field == "" {
		return answer, nil, false
	}
	rest := maps.Clone(object)
	delete(rest, field)
	return rest, object[field], true
}

// valuationTokens splits a usage object by category, with the same strict
// parsers as the budget measurement: an OpenAI prompt includes its cache
// reads, an Anthropic input excludes them, Gemini's prompt includes its
// cached content, and Responses input includes its cache reads.
func valuationTokens(profile string, usage any, images bool) (config.QuotaTokens, bool) {
	switch profile {
	case "chat":
		return quotaOpenAIUsage(usage, false, images)
	case "messages":
		var meter anthropicUsageMeter
		if !meter.apply(usage, true) {
			return config.QuotaTokens{}, false
		}
		return meter.tokens()
	case "generate_content":
		return geminiUsageTokens(usage, images)
	case "responses":
		return quotaResponsesUsage(usage)
	case "gemini_decisions":
		return geminiDecisionUsage(usage)
	case "interactions":
		return interactionUsageTokens(usage, images)
	}
	return config.QuotaTokens{}, false
}

// valuationAnswer is an answer without the request settings a Responses
// object echoes in every answer and event ("tools", "reasoning"): they are
// configuration, not billed categories. Hosted tools in the echo still
// leave the profile, and the output items and usage are checked as usual.
func valuationAnswer(value any) any {
	object, ok := value.(map[string]any)
	if !ok {
		return value
	}
	if nested, ok := object["response"].(map[string]any); ok {
		copy := maps.Clone(object)
		copy["response"] = valuationAnswer(nested)
		return copy
	}
	// A compaction (POST /v1/responses/compact) echoes the same settings.
	if object["object"] != "response" && object["object"] != "response.compaction" {
		return value
	}
	copy := maps.Clone(object)
	if tools, ok := copy["tools"].([]any); ok && (len(tools) == 0 || valuationFunctionTools(tools)) {
		delete(copy, "tools")
	}
	// The reasoning echo names where the reasoning came from and how it ran
	// (measured live: {"context": "current_turn", "mode":
	// "standard"} on every answer): this turn's own reasoning at the
	// standard mode is inside output_tokens. Any other context or mode
	// stays, and the walker refuses it.
	if settings, ok := copy["reasoning"].(map[string]any); ok && quotaKeys(settings, "effort", "summary", "generate_summary", "context", "mode") &&
		(settings["context"] == nil || settings["context"] == "current_turn") && (settings["mode"] == nil || settings["mode"] == "standard") {
		delete(copy, "reasoning")
	}
	// The prompt cache retention is a setting echo, not a priced category:
	// in memory, or the 24 hours an organization without zero data
	// retention gets by default, which the
	// provider's caching guide lists with no cache-write charge. Where
	// cache writes are billed, the usage reports them (cache_write_tokens),
	// and a nonzero count there keeps the answer unresolved. Any other
	// retention stays unresolved.
	if retention, exists := copy["prompt_cache_retention"]; exists && (retention == nil || retention == "in_memory" || retention == "24h") {
		delete(copy, "prompt_cache_retention")
	}
	// The cache key the request named, echoed: it routes the request to a
	// cache and prices nothing.
	if key, exists := copy["prompt_cache_key"]; exists {
		if _, isString := key.(string); isString || key == nil {
			delete(copy, "prompt_cache_key")
		}
	}
	// The image context setting a Responses answer now echoes on every
	// response, image or not (measured live: {"context_compression":
	// "disabled"}), is a setting, not a priced category: generated or input
	// images are output items and usage counters, which the walker checks.
	if settings, ok := copy["image"].(map[string]any); ok && quotaKeys(settings, "context_compression") {
		if _, isString := settings["context_compression"].(string); isString || settings["context_compression"] == nil {
			delete(copy, "image")
		}
	}
	// Hosted-tool counters all at zero bill nothing.
	if usage, exists := copy["tool_usage"]; exists && !nonzeroValuationDetail(usage) {
		delete(copy, "tool_usage")
	}
	// Before it completes, a response reports the tier it was asked for
	// ("auto"); the terminal response names the tier that billed it, which
	// the walker checks.
	if status := copy["status"]; status == "queued" || status == "in_progress" {
		if _, isString := copy["service_tier"].(string); isString {
			// The tier the request asked for, echoed; the terminal response
			// reports the tier that served it.
			delete(copy, "service_tier")
		}
	}
	return copy
}

// valuationResponsesUsage is a Responses usage whose only special detail
// is reasoning inside the output, proven by the total, and no cache read.
func valuationResponsesUsage(item any) bool {
	t, ok := quotaResponsesUsage(item)
	return ok && t.CacheRead == 0
}

// valuationFunctionTools accepts a tool list of client-run functions in any
// dialect: Chat and Responses `type: function`, Messages tools with an input
// schema, Gemini function declarations. Hosted and provider-defined tools
// bill per use.
func valuationFunctionTools(value any) bool {
	tools, ok := value.([]any)
	if !ok || len(tools) == 0 {
		return false
	}
	for _, item := range tools {
		tool, ok := item.(map[string]any)
		if !ok {
			return false
		}
		_, declarations := tool["functionDeclarations"].([]any)
		_, schema := tool["input_schema"].(map[string]any)
		switch {
		case tool["type"] == "function":
		case tool["type"] == "namespace":
			// A namespace groups function tools under one name
			// (Codex CLI); a member that is anything else leaves the profile.
			members, ok := tool["tools"].([]any)
			if !ok || len(members) == 0 {
				return false
			}
			for _, member := range members {
				if m, ok := member.(map[string]any); !ok || m["type"] != "function" {
					return false
				}
			}
		case declarations && len(tool) == 1:
		case schema && (tool["type"] == nil || tool["type"] == "custom"):
		default:
			return false
		}
	}
	return true
}

// valuationReasoningSummary is the summary a Responses request may ask of
// its reasoning: absent, null or one of the documented words. A summary
// is output text, inside output_tokens.
func valuationReasoningSummary(v any) bool {
	switch v {
	case nil, "auto", "concise", "detailed", "none":
		return true
	}
	return false
}

func nonzeroValuationDetail(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case json.Number:
		return x != "0"
	case bool:
		return x
	case string:
		return x != "" && x != "0"
	case map[string]any:
		for _, a := range x {
			if nonzeroValuationDetail(a) {
				return true
			}
		}
	case []any:
		for _, a := range x {
			if nonzeroValuationDetail(a) {
				return true
			}
		}
	default:
		return true
	}
	return false
}

// Called on a bounded JSON response prefix; no response content survives the
// request. Malformed/truncated JSON cannot become a known amount.
func markValuationResponse(state *usageState, payload []byte) {
	if state == nil || state.valuation == nil || state.valuation.reason != "" || state.meter != nil {
		// A translated answer is valued from its adapter's meter.
		return
	}
	if state.valuation.rate != nil && (store.MediaUnits[state.valuation.rate.Unit] || state.valuation.rate.Unit == store.ImageTokenUnit) {
		// A media answer is audio or a list of images: its units are counted
		// apart, not read from a text-token profile.
		return
	}
	var response any
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	if decoder.Decode(&response) != nil {
		state.valuation.reason = "response_profile_unavailable"
		return
	}
	if object, ok := response.(map[string]any); ok && (state.valuation.rate != nil || state.valuation.revalueEnabled) {
		for _, field := range []string{"model", "modelVersion"} {
			if actual, ok := object[field].(string); ok && actual != "" && !state.valuation.acceptModel(actual) {
				attempt := state.valuation
				attempt.reason = "response_model_mismatch"
				// Parse the already bounded answer without its rejected rate.
				// Keep the proof separate from the frozen attempt valuation.
				if suffix, ok := strings.CutPrefix(actual, attempt.model); attempt.revalueEnabled && ok && valuationSnapshot.MatchString(suffix) {
					proof := *attempt
					proof.rate, proof.reason, proof.tokens = nil, "", nil
					state.valuation = &proof
					markValuationResponse(state, payload)
					state.valuation = attempt
					if proof.reason == "" && !proof.responseModelConflict {
						attempt.revalueTokens = proof.tokens
						attempt.cacheReadReported, attempt.cacheWriteReported = proof.cacheReadReported, proof.cacheWriteReported
					}
				}
				return
			}
		}
	}
	nodes := 0
	rest, tier, _, tierOK := takeServiceTier(state.valuation.profile, valuationAnswer(response))
	if !tierOK {
		state.valuation.reason = "billing_tier_unresolved"
		return
	}
	if object, ok := rest.(map[string]any); ok && state.valuation.profile == "interactions" {
		// Read below, in Gemini's names; the walk sees the rest.
		copy := maps.Clone(object)
		delete(copy, "service_tier")
		rest = copy
	}
	answer, usage, split := valuationUsage(state.valuation.profile, state.valuation.takeGeminiOutputMedia(state.valuation.profile, rest))
	if state.valuation.profile == "gemini_decisions" {
		// A Decisions answer is typed scores, never generated text or tool
		// output: its usage alone prices it, and a blocked or
		// incomplete answer proves nothing.
		if object, _ := answer.(map[string]any); object == nil || object["answers"] == nil {
			state.valuation.reason = "decision_answer_unproven"
			return
		}
		if feedback, ok := answer.(map[string]any)["prompt_feedback"].(map[string]any); ok && feedback["block_reason"] != nil {
			state.valuation.reason = "decision_answer_unproven"
			return
		}
	} else {
		if state.valuation.profile == "messages" {
			answer = valuationMessagesThinking(answer, false)
		}
		answer = valuationWithoutToolModels(state.valuation.profile, answer)
		state.valuation.reason = valuationProfileValue(answer, 0, &nodes, true)
	}
	if split && state.valuation.reason == "" {
		tokens, ok := valuationTokens(state.valuation.profile, usage, state.valuation.images)
		if !ok {
			state.valuation.reason = "specialized_usage_unresolved"
			return
		}
		if state.valuation.profile == "chat" || state.valuation.profile == "responses" {
			// The OpenAI dialects name the tier beside the usage; the
			// others inside it (Gemini).
			tokens.ServiceTier = tier
		}
		if object, _ := response.(map[string]any); state.valuation.profile == "responses" && object != nil {
			// The image tool's own usage, at the image model's rate.
			part, ok := responsesImageToolPart(object)
			if !ok {
				state.valuation.reason = "specialized_usage_unresolved"
				return
			}
			if part != nil {
				tokens.Parts = &config.QuotaModelParts{List: []config.QuotaModelPart{*part}}
			}
		}
		if state.valuation.profile == "interactions" {
			// An interaction names its tier beside the usage, in Gemini's
			// own names.
			object, _ := response.(map[string]any)
			named, _, known := interactionTier(object["service_tier"])
			if !known {
				state.valuation.reason = "billing_tier_unresolved"
				return
			}
			tokens.ServiceTier = named
		}
		if state.valuation.profile == "generate_content" {
			if reason := state.geminiHeader.apply(&tokens, usage); reason != "" {
				state.valuation.reason = reason
				return
			}
		}
		state.valuation.tokens = &tokens
		state.valuation.proveMedia()
	}
	if state.valuation.reason == "" {
		v := state.valuation
		if v.revalueEnabled || v.rate != nil && (v.rate.CacheReadCounterRequired || v.rate.CacheWriteCounterRequired || v.rate.Confidence == higherOfDisagreeing) {
			v.cacheReadReported, v.cacheWriteReported = valuationCacheCounters(response)
		}
		if v.rate != nil && (v.rate.CacheReadCounterRequired && !v.cacheReadReported || v.rate.CacheWriteCounterRequired && !v.cacheWriteReported) {
			state.valuation.reason = "cache_usage_unreported"
		}
	}
}

func valuationTieredPrice(raw json.RawMessage) bool {
	var prices map[string]any
	if json.Unmarshal(raw, &prices) != nil {
		return false
	}
	for key, value := range prices {
		lower := strings.ToLower(key)
		if lower == "cache_creation_input_token_cost_above_1hr" {
			// The one-hour cache write price, not a context tier.
			continue
		}
		if _, _, tier := serviceTierKey(lower); tier {
			// A service tier's price, read by costMapServiceTiers, which
			// drops a tier whose context threshold it cannot place.
			continue
		}
		if (strings.Contains(lower, "above") || strings.Contains(lower, "tier") || strings.Contains(lower, "threshold") || strings.Contains(lower, "long_context") || strings.Contains(lower, "context_over")) && nonzeroValuationDetail(value) {
			return true
		}
	}
	return false
}

// Published read/write prices indicate additional billing categories. A provider
// omitting the corresponding counter has not proved those categories are zero.
//
// A write price published as zero is the exception: it says the provider has
// no separate cache-write charge, so the answer needs no write counter. Z.ai
// (both catalogs list cache_write 0 for every GLM model) never reports one,
// and every answer stayed unknown with cache_usage_unreported. Where writes
// sit outside the input count (Anthropic, Bedrock), zero-priced writes add
// nothing; where they sit inside it (the OpenAI dialects), they are billed as
// the input the provider reported, as the provider bills them.
func valuationCacheRequirements(raw json.RawMessage) (read, write bool) {
	var prices map[string]json.RawMessage
	if json.Unmarshal(raw, &prices) != nil {
		return
	}
	for key, value := range prices {
		lower := strings.ToLower(key)
		if strings.Contains(lower, "cache_write") || strings.Contains(lower, "cache_creation") {
			write = write || !zeroPublishedPrice(value)
		} else if strings.Contains(lower, "cached") || strings.Contains(lower, "cache_read") {
			read = true
		}
	}
	return
}

// zeroPublishedPrice says whether a catalog price is exactly zero, written as
// a JSON number or a decimal string. Anything else (a nonzero value, an
// object, text that is not a number) is not zero.
func zeroPublishedPrice(raw json.RawMessage) bool {
	text := strings.TrimSpace(string(raw))
	if unquoted, err := strconv.Unquote(text); err == nil {
		text = strings.TrimSpace(unquoted)
	}
	value, err := strconv.ParseFloat(text, 64)
	return err == nil && value == 0
}

func valuationCacheCounters(response any) (read, write bool) {
	object, ok := response.(map[string]any)
	if !ok {
		return
	}
	// A counter is reported when present, zero or not: the valuation now
	// prices a nonzero one by category.
	counted := func(value any) bool { _, ok := value.(json.Number); return ok }
	if usage, ok := object["usage"].(map[string]any); ok {
		for _, field := range []string{"cache_read_input_tokens", "cached_tokens", "prompt_cache_hit_tokens"} {
			read = read || counted(usage[field])
		}
		for _, field := range []string{"cache_creation_input_tokens", "cache_write_tokens"} {
			write = write || counted(usage[field])
		}
		for _, field := range []string{"prompt_tokens_details", "input_tokens_details"} {
			if details, ok := usage[field].(map[string]any); ok {
				read = read || counted(details["cached_tokens"])
				for _, spelling := range []string{"cache_write_tokens", "cache_creation_tokens", "created_cache_tokens"} {
					write = write || counted(details[spelling])
				}
			}
		}
	}
	if usage, ok := object["usageMetadata"].(map[string]any); ok {
		// Gemini's JSON omits zero-valued counters (proto3 JSON mapping), so
		// a usage that counts the prompt reports a cache read of zero by
		// leaving cachedContentTokenCount out; seen live on every Gemini 3
		// answer without a cache hit.
		read = read || counted(usage["cachedContentTokenCount"]) || counted(usage["promptTokenCount"])
	}
	return
}

// mediaUnitsOf counts a media answer for its price: the images in
// data[], or the seconds an OpenAI-shaped transcription reports in usage or
// duration. Nil when the answer does not say.
func mediaUnitsOf(capability string, body []byte) *string {
	var answer struct {
		Data []struct {
			URL     string `json:"url"`
			B64JSON string `json:"b64_json"`
		} `json:"data"`
		Duration *float64 `json:"duration"`
		Usage    struct {
			Type    string   `json:"type"`
			Seconds *float64 `json:"seconds"`
		} `json:"usage"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return nil
	}
	switch capability {
	case "images":
		n := 0
		for _, d := range answer.Data {
			if d.URL != "" || d.B64JSON != "" {
				n++
			}
		}
		if n == 0 {
			return nil
		}
		s := strconv.Itoa(n)
		return &s
	case "audio_transcriptions":
		seconds := answer.Duration
		if answer.Usage.Type == "duration" && answer.Usage.Seconds != nil {
			seconds = answer.Usage.Seconds
		}
		if seconds == nil || *seconds < 0 || math.IsNaN(*seconds) || math.IsInf(*seconds, 0) {
			return nil
		}
		s := strconv.FormatFloat(*seconds, 'f', -1, 64)
		return &s
	}
	return nil
}

// speechCharacters counts the characters a speech request asks to say.
func speechCharacters(fields map[string]json.RawMessage) *string {
	var input string
	if json.Unmarshal(fields["input"], &input) != nil || input == "" {
		return nil
	}
	s := strconv.Itoa(utf8.RuneCountInString(input))
	return &s
}

// valuationOutputText is the reasoning text of an OpenAI-style answer
// ("reasoning" or "reasoning_content" on a message or delta): output the
// provider already counts in completion_tokens, not a separate category.
func valuationOutputText(key string, item any) bool {
	_, text := item.(string)
	return text && (key == "reasoning" || key == "reasoning_content")
}

// valuationReasoningSubset is a usage object whose only special detail is
// reasoning inside the output (reasoningWithinOutput); its other fields still
// go through the counters' own checks.
func valuationReasoningSubset(item any) bool {
	usage, ok := item.(map[string]any)
	if !ok {
		return false
	}
	output, ok := quotaCount(usage["completion_tokens"])
	if !ok || !reasoningWithinOutput(usage, output) {
		return false
	}
	input, inputOK := quotaCount(usage["prompt_tokens"])
	total, totalOK := quotaCount(usage["total_tokens"])
	if !inputOK || !totalOK || total != input+output {
		return false
	}
	for k, v := range usage {
		switch k {
		case "prompt_tokens", "completion_tokens", "total_tokens", "completion_tokens_details":
		default:
			if nonzeroValuationDetail(v) {
				return false
			}
		}
	}
	return true
}
