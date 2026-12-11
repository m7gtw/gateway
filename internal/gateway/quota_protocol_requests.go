package gateway

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"slices"
	"strings"
)

// quotaEstimate bounds what a request can bill as input, before the call.
// Byte-level tokenizers emit at least one byte per token, so the request
// bytes bound its text; tool schemas count twice, since chat templates
// re-serialize them with indentation; each framed item (a message, a tool,
// a tool call, a tool result) gets 1024 tokens for its template; and 4096
// covers a provider's fixed preamble, such as the system prompt a provider
// adds when tools are present.
type quotaEstimate struct {
	items       int
	schemaBytes int
	// images are counted, not estimated: each adds the per-image input
	// ceiling the approved rate declares, or the provider's own formula
	// for its dimensions when that is larger, at reservation.
	images    int64
	imageList []quotaImage
	// completionLimit says a chat request bounded its output with
	// max_completion_tokens, which counts reasoning by the OpenAI contract;
	// max_tokens may not on a third-party model.
	completionLimit bool
	// toolReferences are the tools a Messages request's tool results
	// name by reference: each must be declared in the request.
	toolReferences []string
	// toolModels are the provider tools that name a model, whose
	// worst case quotaToolModelParts adds to the reservation.
	toolModels []quotaToolModel
}

// addImage counts one image of the request.
func (e *quotaEstimate) addImage(img quotaImage) {
	e.images++
	e.imageList = append(e.imageList, img)
}

// quotaInputAllowance is the fixed part of every token input estimate. It
// is also the lower bound the quota precheck asks about (precheckQuota),
// since no rewrite of the request text can take it away.
const quotaInputAllowance = 4096

func (e quotaEstimate) inputTokens(payload []byte) int64 {
	return int64(len(payload)) + int64(e.schemaBytes) + 1024*int64(e.items) + quotaInputAllowance
}

func quotaKeys(body map[string]any, keys ...string) bool {
	allowed := map[string]bool{}
	for _, k := range keys {
		allowed[k] = true
	}
	for k := range body {
		if !allowed[k] {
			return false
		}
	}
	return true
}
func quotaOutput(value any) (int64, bool) {
	n, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	v, err := n.Int64()
	// The parsers accept up to the setting's own bound; the reservation
	// holds the request to quotas.settings.max_output_tokens and to the
	// maximum its approved rate declares (output_limit).
	return v, err == nil && v >= 1 && v <= config.QuotaMaxOutputTokensBound
}
func quotaStreamAllowed(c *config.Config, body map[string]any, chat bool, injected ...bool) bool {
	stream, exists := body["stream"]
	if exists && stream != false && stream != true {
		return false
	}
	if stream == true {
		if !c.Features["quota_streaming"] || !c.Features["stream_usage"] {
			return false
		}
		if chat {
			options, ok := body["stream_options"].(map[string]any)
			if len(injected) > 0 && injected[0] {
				// stream_usage: inject sets include_usage itself:
				// the client may leave it out, null or false, as the
				// injection does. Besides it, only include_obfuscation,
				// which changes padding, not tokens.
				raw, present := body["stream_options"]
				if !present || raw == nil {
					return true
				}
				if !ok {
					return false
				}
				for name, value := range options {
					switch {
					case name == "include_usage" && (value == nil || value == true || value == false):
					case name == "include_obfuscation" && (value == true || value == false):
					default:
						return false
					}
				}
				return true
			}
			return ok && len(options) == 1 && options["include_usage"] == true
		}
	} else if _, exists := body["stream_options"]; exists {
		return false
	}
	return true
}

// quotaSchemaBytes is the size of a JSON value as the client sent it, near
// enough: re-encoding a decoded value never makes it longer than the
// client's own spacing allowed, and the payload bytes already count once.
func quotaSchemaBytes(value any) int {
	b, _ := json.Marshal(value)
	return len(b)
}

// quotaChatFields are the Chat Completions fields an agent sends that
// change only how many tokens the answer has, never what a token costs.
var quotaChatFields = []string{"model", "messages", "max_tokens", "max_completion_tokens", "stream", "stream_options", "temperature", "top_p", "seed", "stop", "n", "store", "user", "presence_penalty", "frequency_penalty",
	"tools", "tool_choice", "parallel_tool_calls", "response_format", "reasoning_effort", "service_tier"}

// quotaChatRequest checks a chat request. nativeUsage is a provider whose
// stream always ends with its usage, read by the adapter; on any other the
// client must ask for the usage chunk, unless the alias injects it
// (stream_usage: inject).
func quotaChatRequest(c *config.Config, body map[string]any, nativeUsage, injectUsage bool) (int64, quotaEstimate, string) {
	var e quotaEstimate
	if !quotaKeys(body, quotaChatFields...) {
		return 0, e, "unsupported_parameter"
	}
	if _, ok := requestedServiceTier(body); !ok {
		return 0, e, "unsupported_service_tier"
	}
	if options, ok := body["stream_options"].(map[string]any); nativeUsage && ok && (len(options) != 1 || options["include_usage"] != true && options["include_usage"] != false) {
		return 0, e, "stream_profile_not_supported"
	}
	if !quotaStreamAllowed(c, body, !nativeUsage, injectUsage) {
		return 0, e, "stream_profile_not_supported"
	}
	if n, ok := body["n"]; ok && n != json.Number("1") {
		return 0, e, "multiple_choices_not_supported"
	}
	raw, exists := body["max_completion_tokens"]
	if _, both := body["max_tokens"]; exists && both {
		return 0, e, "ambiguous_output_limit"
	}
	e.completionLimit = exists
	if !exists {
		raw = body["max_tokens"]
	}
	output, ok := quotaOutput(raw)
	if !ok {
		return 0, e, "output_limit_required"
	}
	if tools, exists := body["tools"]; exists {
		count, ok := quotaChatTools(tools)
		if !ok {
			return 0, e, "function_tools_only"
		}
		e.items += count
		e.schemaBytes += quotaSchemaBytes(tools)
	}
	if !quotaChatToolChoice(body["tool_choice"]) {
		return 0, e, "unsupported_tool_choice"
	}
	if v, exists := body["parallel_tool_calls"]; exists && v != true && v != false {
		return 0, e, "unsupported_parameter"
	}
	if format, exists := body["response_format"]; exists {
		if !quotaResponseFormat(format) {
			return 0, e, "unsupported_response_format"
		}
		e.schemaBytes += quotaSchemaBytes(format)
	}
	if effort, exists := body["reasoning_effort"]; exists && !quotaReasoningEffort(effort) {
		return 0, e, "unsupported_reasoning_effort"
	}
	items, reason := quotaChatMessages(body["messages"], &e)
	if reason != "" {
		return 0, e, reason
	}
	e.items += items
	return output, e, ""
}

// quotaReasoningEffort accepts the named efforts. Reasoning is billed as
// output, inside the output limit; the answer must still prove it
// (reasoningWithinOutput) before it settles.
func quotaReasoningEffort(value any) bool {
	switch value {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max":
		return true
	}
	return false
}

// quotaChatTools accepts function tools only. A hosted tool (web search,
// file search, code interpreter) is billed per call or per session, which
// no token rate prices.
func quotaChatTools(value any) (int, bool) {
	tools, ok := value.([]any)
	if !ok || len(tools) < 1 || len(tools) > config.QuotaMaxListBound {
		return 0, false
	}
	for _, item := range tools {
		tool, ok := item.(map[string]any)
		// A prompt cache mark settles at the cache write and read
		// prices the answer reports, or keeps the reservation.
		if !ok || !quotaKeys(tool, "type", "function", "cache_control") || tool["type"] != "function" || !quotaAnthropicCache(tool) {
			return 0, false
		}
		function, ok := tool["function"].(map[string]any)
		if !ok || !quotaKeys(function, "name", "description", "parameters", "strict") {
			return 0, false
		}
		if name, ok := function["name"].(string); !ok || name == "" {
			return 0, false
		}
		if description, exists := function["description"]; exists {
			if _, ok := description.(string); !ok {
				return 0, false
			}
		}
		if parameters, exists := function["parameters"]; exists {
			if _, ok := parameters.(map[string]any); !ok {
				return 0, false
			}
		}
		if strict, exists := function["strict"]; exists && strict != true && strict != false {
			return 0, false
		}
	}
	return len(tools), true
}

func quotaChatToolChoice(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case string:
		return v == "none" || v == "auto" || v == "required"
	case map[string]any:
		function, ok := v["function"].(map[string]any)
		if !ok || !quotaKeys(v, "type", "function") || v["type"] != "function" || !quotaKeys(function, "name") {
			return false
		}
		name, ok := function["name"].(string)
		return ok && name != ""
	}
	return false
}

// quotaResponseFormat accepts text, JSON mode and structured outputs: they
// constrain the answer's tokens, not their price. The schema is input the
// provider renders into the prompt, so it is counted like a tool schema.
func quotaResponseFormat(value any) bool {
	format, ok := value.(map[string]any)
	if !ok {
		return false
	}
	switch format["type"] {
	case "text", "json_object":
		return len(format) == 1
	case "json_schema":
		schema, ok := format["json_schema"].(map[string]any)
		if !ok || !quotaKeys(format, "type", "json_schema") || !quotaKeys(schema, "name", "description", "schema", "strict") {
			return false
		}
		if name, ok := schema["name"].(string); !ok || name == "" {
			return false
		}
		if s, exists := schema["schema"]; exists {
			if _, ok := s.(map[string]any); !ok {
				return false
			}
		}
		if strict, exists := schema["strict"]; exists && strict != true && strict != false {
			return false
		}
		return true
	}
	return false
}

// quotaChatMessages accepts the messages of an agent loop: text (a string
// or text parts), assistant turns with function tool calls, and the tool
// results that answer them. It returns the number of framed items.
func quotaChatMessages(value any, images *quotaEstimate) (int, string) {
	messages, ok := value.([]any)
	if !ok || len(messages) < 1 || len(messages) > config.QuotaMaxItemsBound {
		return 0, "text_messages_only"
	}
	items := 0
	for _, item := range messages {
		msg, ok := item.(map[string]any)
		if !ok {
			return 0, "text_messages_only"
		}
		if name, exists := msg["name"]; exists {
			if _, ok := name.(string); !ok {
				return 0, "text_messages_only"
			}
		}
		items++
		// A message-level prompt cache mark is accepted on every
		// role, as the Anthropic Messages profile accepts it on blocks.
		if !quotaAnthropicCache(msg) {
			return 0, "text_messages_only"
		}
		msg = quotaWithoutMember(msg, "cache_control")
		switch msg["role"] {
		case "system", "developer", "user":
			if !quotaKeys(msg, "role", "content", "name") {
				return 0, "text_messages_only"
			}
			if reason := quotaChatContent(msg["content"], false, images); reason != "" {
				return 0, reason
			}
		case "assistant":
			if !quotaKeys(msg, "role", "content", "name", "tool_calls", "refusal", "reasoning_content", "model_id") {
				return 0, "text_messages_only"
			}
			// model_id is the label a client keeps on its own history for
			// the model that wrote the message (Grok CLI): a string
			// like name, which the request's bytes bound.
			for _, field := range []string{"refusal", "reasoning_content", "model_id"} {
				if _, text := msg[field].(string); msg[field] != nil && !text {
					return 0, "text_messages_only"
				}
			}
			calls := msg["tool_calls"]
			if calls != nil {
				if !quotaFunctionCalls(calls, false) {
					return 0, "function_tools_only"
				}
				items += len(calls.([]any))
			}
			if reason := quotaChatContent(msg["content"], calls != nil, nil); reason != "" {
				return 0, reason
			}
		case "tool":
			if !quotaKeys(msg, "role", "content", "tool_call_id") {
				return 0, "text_messages_only"
			}
			if id, ok := msg["tool_call_id"].(string); !ok || id == "" {
				return 0, "text_messages_only"
			}
			if reason := quotaChatContent(msg["content"], false, nil); reason != "" {
				return 0, reason
			}
		default:
			return 0, "text_messages_only"
		}
	}
	return items, ""
}

// quotaChatContent accepts a string or a list of text parts; an assistant
// turn that only calls tools may have none. A user or system turn (images
// non-nil) may also carry images: their tokens depend on the model's own
// tiling (one provider bills the same picture at 85 or 2,833 base tokens on
// two models of the same family) and a remote image's size is unknown
// before the provider fetches it, so only a ceiling the operator approves
// on the rate bounds them; they are counted here and reserved at that
// ceiling. Audio and files keep the request out of the profile.
func quotaChatContent(value any, optional bool, images *quotaEstimate) string {
	switch v := value.(type) {
	case nil:
		if optional {
			return ""
		}
	case string:
		return ""
	case []any:
		if len(v) < 1 || len(v) > config.QuotaMaxListBound {
			break
		}
		for _, item := range v {
			part, ok := item.(map[string]any)
			if !ok || !quotaAnthropicCache(part) {
				return "text_messages_only"
			}
			part = quotaWithoutMember(part, "cache_control")
			switch part["type"] {
			case "text":
				if _, ok := part["text"].(string); !ok || len(part) != 2 {
					return "text_messages_only"
				}
			case "image_url":
				image, ok := part["image_url"].(map[string]any)
				url, _ := image["url"].(string)
				img, inspectable := quotaImageReference(url)
				if images == nil || !ok || !inspectable || len(part) != 2 || !quotaKeys(image, "url", "detail") {
					return "media_input_not_bounded"
				}
				images.addImage(img)
			case "input_audio", "file":
				return "media_input_not_bounded"
			default:
				return "text_messages_only"
			}
		}
		return ""
	}
	return "text_messages_only"
}

// quotaMessagesFields are the Anthropic Messages fields of a text or
// client-tool conversation.
var quotaMessagesFields = []string{"model", "messages", "max_tokens", "stream", "system", "temperature", "top_p", "top_k", "stop_sequences", "metadata", "tools", "tool_choice", "thinking", "output_config", "context_management"}

func quotaMessagesRequest(c *config.Config, body map[string]any) (int64, quotaEstimate, string) {
	var e quotaEstimate
	if !quotaKeys(body, quotaMessagesFields...) {
		return 0, e, "unsupported_parameter"
	}
	if !quotaStreamAllowed(c, body, false) {
		return 0, e, "stream_profile_not_supported"
	}
	// Claude's thinking is output inside max_tokens, billed as output
	// tokens: the reservation already bounds it, and the valuation reads
	// the same setting (valuationMessagesThinking).
	if thinking, exists := body["thinking"]; exists {
		if setting, ok := thinking.(map[string]any); !ok || !valuationThinkingSetting(setting) {
			return 0, e, "unsupported_parameter"
		}
	}
	if output, exists := body["output_config"]; exists {
		items, schema, ok := quotaMessagesOutputConfig(output)
		if !ok {
			return 0, e, "unsupported_parameter"
		}
		e.items += items
		e.schemaBytes += schema
	}
	if management, exists := body["context_management"]; exists && !quotaMessagesContextManagement(management) {
		return 0, e, "unsupported_parameter"
	}
	if system, exists := body["system"]; exists {
		if _, ok := system.(string); !ok && !quotaAnthropicTextBlocks(system) {
			return 0, e, "text_system_only"
		}
	}
	if tools, exists := body["tools"]; exists {
		// An advisor tool is reserved for both models below; the
		// other tools are client tools.
		list, _ := tools.([]any)
		client := make([]any, 0, len(list))
		for _, item := range list {
			if tool, ok := item.(map[string]any); ok && tool["model"] != nil {
				ref, reason := quotaAdvisorTool(tool)
				if reason != "" {
					return 0, e, reason
				}
				e.toolModels = append(e.toolModels, ref)
				e.items++
				e.schemaBytes += quotaSchemaBytes(tool)
				continue
			}
			client = append(client, item)
		}
		if list == nil || len(client) > 0 {
			count, ok := quotaAnthropicTools(client)
			if list == nil {
				count, ok = quotaAnthropicTools(tools)
			}
			if !ok {
				return 0, e, "client_tools_only"
			}
			e.items += count
			e.schemaBytes += quotaSchemaBytes(client)
		}
	}
	if !quotaAnthropicToolChoice(body["tool_choice"]) {
		return 0, e, "unsupported_tool_choice"
	}
	messages, ok := body["messages"].([]any)
	if !ok || len(messages) < 1 || len(messages) > config.QuotaMaxItemsBound {
		return 0, e, "text_messages_only"
	}
	for _, item := range messages {
		msg, ok := item.(map[string]any)
		if !ok || !quotaKeys(msg, "role", "content", "output_config") || msg["role"] != "user" && msg["role"] != "assistant" && msg["role"] != "system" {
			return 0, e, "text_messages_only"
		}
		// A system turn may set the effort for the turns after it
		// (the Claude Code CLI sends it on its system turn). Like the
		// top-level effort it changes how much the model writes, inside
		// max_tokens; nothing else of output_config belongs on a turn,
		// and no other role carries it.
		effortOnly := false
		if settings, exists := msg["output_config"]; exists {
			config, isMap := settings.(map[string]any)
			name, _ := config["effort"].(string)
			if msg["role"] != "system" || !isMap || len(config) != 1 || !claudeAdaptiveEffort[name] {
				return 0, e, "text_messages_only"
			}
			effortOnly = true
		}
		if msg["role"] == "system" {
			// An operator instruction inside the conversation: text the
			// request's bytes bound, like the top-level system. A turn
			// that only sets the effort may have no text at all.
			if empty, isList := msg["content"].([]any); effortOnly && isList && len(empty) == 0 {
				e.items++
				continue
			}
			if _, text := msg["content"].(string); !text && !quotaAnthropicTextBlocks(msg["content"]) {
				return 0, e, "text_messages_only"
			}
			blocks, _ := msg["content"].([]any)
			e.items += 1 + len(blocks)
			continue
		}
		items, ok := quotaAnthropicContent(msg["content"], msg["role"] == "assistant", &e)
		if !ok {
			return 0, e, "text_messages_only"
		}
		e.items += 1 + items
	}
	if !quotaDeclaredReferences(body["tools"], &e) {
		return 0, e, "client_tools_only"
	}
	output, ok := quotaOutput(body["max_tokens"])
	if !ok {
		return 0, e, "output_limit_required"
	}
	return output, e, ""
}

// quotaCacheMarked reports a chat body with a prompt cache mark on a
// message, a content part or a tool.
func quotaCacheMarked(body map[string]any) bool {
	marked := func(v any) bool {
		object, ok := v.(map[string]any)
		return ok && object["cache_control"] != nil
	}
	messages, _ := body["messages"].([]any)
	for _, m := range messages {
		if marked(m) {
			return true
		}
		if object, ok := m.(map[string]any); ok {
			parts, _ := object["content"].([]any)
			for _, part := range parts {
				if marked(part) {
					return true
				}
			}
		}
	}
	tools, _ := body["tools"].([]any)
	for _, tool := range tools {
		if marked(tool) {
			return true
		}
	}
	return false
}

// quotaWithoutMember is object without one member, the same map when it is
// absent.
func quotaWithoutMember(object map[string]any, name string) map[string]any {
	if _, ok := object[name]; !ok {
		return object
	}
	out := make(map[string]any, len(object)-1)
	for k, v := range object {
		if k != name {
			out[k] = v
		}
	}
	return out
}

// quotaAnthropicCache accepts a five-minute or one-hour cache breakpoint;
// each write settles at its own approved price, or keeps the reservation.
func quotaAnthropicCache(block map[string]any) bool {
	value, exists := block["cache_control"]
	if !exists {
		return true
	}
	control, ok := value.(map[string]any)
	return ok && control["type"] == "ephemeral" && quotaKeys(control, "type", "ttl") && (control["ttl"] == nil || control["ttl"] == "5m" || control["ttl"] == "1h")
}

func quotaAnthropicTextBlocks(value any) bool {
	blocks, ok := value.([]any)
	if !ok || len(blocks) < 1 || len(blocks) > config.QuotaMaxListBound {
		return false
	}
	for _, item := range blocks {
		block, ok := item.(map[string]any)
		if !ok || block["type"] != "text" || !quotaKeys(block, "type", "text", "cache_control") || !quotaAnthropicCache(block) {
			return false
		}
		if _, ok := block["text"].(string); !ok {
			return false
		}
	}
	return true
}

// quotaAnthropicContent accepts a message's text, the assistant's client
// tool calls and the user's tool results, and counts the framed blocks.
func quotaAnthropicContent(value any, assistant bool, images *quotaEstimate) (int, bool) {
	if _, ok := value.(string); ok {
		return 0, true
	}
	blocks, ok := value.([]any)
	if !ok || len(blocks) < 1 || len(blocks) > config.QuotaMaxListBound {
		return 0, false
	}
	for _, item := range blocks {
		block, ok := item.(map[string]any)
		if !ok || !quotaAnthropicCache(block) {
			return 0, false
		}
		switch block["type"] {
		case "text":
			if !quotaAnthropicTextBlocks([]any{block}) {
				return 0, false
			}
		case "image":
			// A user's image, reserved at the rate's per-image ceiling.
			source, ok := block["source"].(map[string]any)
			img, inspectable := quotaAnthropicImageSource(source)
			if assistant || !ok || !quotaKeys(block, "type", "source", "cache_control") || !inspectable {
				return 0, false
			}
			images.addImage(img)
		case "tool_use":
			_, id := block["id"].(string)
			_, name := block["name"].(string)
			_, input := block["input"].(map[string]any)
			if !assistant || !quotaKeys(block, "type", "id", "name", "input", "cache_control", "caller") || !id || !name || !input || !quotaDirectCaller(block) {
				return 0, false
			}
		case "thinking", "redacted_thinking":
			// An earlier turn's thinking sent back: input the answer's
			// counters include, bounded by the request's bytes like text.
			if !assistant || block["cache_control"] != nil || !quotaThinkingBlock(block, false) {
				return 0, false
			}
		case "tool_result":
			_, id := block["tool_use_id"].(string)
			if assistant || !quotaKeys(block, "type", "tool_use_id", "content", "is_error", "cache_control") || !id {
				return 0, false
			}
			if v, exists := block["is_error"]; exists && v != true && v != false {
				return 0, false
			}
			if content, exists := block["content"]; exists {
				if _, ok := content.(string); !ok {
					before := len(images.toolReferences)
					rest, ok := quotaToolReferences(content, images)
					// References alone, text alone or both; an empty
					// list stays refused, as before.
					if !ok || len(rest) == 0 && len(images.toolReferences) == before || len(rest) > 0 && !quotaAnthropicTextBlocks(rest) {
						return 0, false
					}
				}
			}
		default:
			return 0, false
		}
	}
	return len(blocks), true
}

// quotaToolReferences takes the tool_reference blocks out of a tool
// result's content and returns the other blocks. A reference is what a
// client's own tool search answers with (reproduced with the Claude
// Code CLI: {"type": "tool_reference", "tool_name": ...}): the provider
// puts the named tool's definition into the context. The names are kept
// for the request to check against its declared tools.
func quotaToolReferences(content any, e *quotaEstimate) ([]any, bool) {
	blocks, ok := content.([]any)
	if !ok {
		return nil, false
	}
	rest := make([]any, 0, len(blocks))
	for _, item := range blocks {
		block, isMap := item.(map[string]any)
		if !isMap || block["type"] != "tool_reference" {
			rest = append(rest, item)
			continue
		}
		name, named := block["tool_name"].(string)
		if e == nil || !named || name == "" || !quotaKeys(block, "type", "tool_name") || len(e.toolReferences) >= config.QuotaMaxListBound {
			return nil, false
		}
		e.toolReferences = append(e.toolReferences, name)
	}
	return rest, true
}

// quotaDeclaredReferences bounds the tool references of a Messages
// request: each must name a tool the same request declares, whose
// definition is then in the request's bytes, and each reference is counted
// as another copy of that definition (an item and its schema bytes). A
// reference to a tool the request does not declare would load a definition
// the bytes do not bound, and is refused.
func quotaDeclaredReferences(tools any, e *quotaEstimate) bool {
	if len(e.toolReferences) == 0 {
		return true
	}
	declared := map[string]int{}
	list, _ := tools.([]any)
	for _, item := range list {
		if tool, ok := item.(map[string]any); ok {
			if name, ok := tool["name"].(string); ok {
				// Of two tools with one name, the larger definition.
				declared[name] = max(declared[name], quotaSchemaBytes(tool))
			}
		}
	}
	for _, name := range e.toolReferences {
		size, ok := declared[name]
		if !ok {
			return false
		}
		e.items++
		e.schemaBytes += size
	}
	return true
}

// quotaAnthropicTools accepts client tools the caller runs itself. An
// Anthropic-defined tool type (web search, code execution, computer use)
// is either billed per use or adds a preamble the gateway cannot bound.
func quotaAnthropicTools(value any) (int, bool) {
	tools, ok := value.([]any)
	if !ok || len(tools) < 1 || len(tools) > config.QuotaMaxListBound {
		return 0, false
	}
	for _, item := range tools {
		tool, ok := item.(map[string]any)
		if !ok || !quotaKeys(tool, "type", "name", "description", "input_schema", "cache_control", "defer_loading", "eager_input_streaming") || !quotaAnthropicCache(tool) {
			return 0, false
		}
		// Eager input streaming (OpenCode and pi set it) sends a tool
		// call's input as it is generated instead of buffering it: how
		// the answer is delivered, not what it holds or costs.
		if v, exists := tool["eager_input_streaming"]; exists && v != true && v != false {
			return 0, false
		}
		// A deferred tool is a declaration the model loads later or never:
		// the request's bytes bound it either way.
		if v, exists := tool["defer_loading"]; exists && v != true && v != false {
			return 0, false
		}
		if kind, exists := tool["type"]; exists && kind != "custom" {
			return 0, false
		}
		if name, ok := tool["name"].(string); !ok || name == "" {
			return 0, false
		}
		if _, ok := tool["input_schema"].(map[string]any); !ok {
			return 0, false
		}
		if description, exists := tool["description"]; exists {
			if _, ok := description.(string); !ok {
				return 0, false
			}
		}
	}
	return len(tools), true
}

// quotaDirectCaller says a tool-use block was called by the model itself
// (no caller, or the direct one). A call made from inside a server tool,
// such as code execution, belongs to a tool that bills per use.
func quotaDirectCaller(block map[string]any) bool {
	caller, exists := block["caller"]
	if !exists {
		return true
	}
	object, ok := caller.(map[string]any)
	return ok && len(object) == 1 && object["type"] == "direct"
}

// quotaMessagesOutputConfig accepts the output settings that change only
// how many tokens the answer has, never what a token costs: the effort,
// and a JSON schema the answer must follow, which is input counted like a
// client tool's schema (one framed item and its bytes). A task budget and
// any other setting stay outside the profile.
func quotaMessagesOutputConfig(value any) (items, schemaBytes int, ok bool) {
	settings, isMap := value.(map[string]any)
	if !isMap || !quotaKeys(settings, "effort", "format") {
		return 0, 0, false
	}
	if effort, exists := settings["effort"]; exists {
		// The levels the chat adapter sends: every one is output inside
		// max_tokens, so a level added there stays inside this bound.
		if name, _ := effort.(string); !claudeAdaptiveEffort[name] {
			return 0, 0, false
		}
	}
	if format, exists := settings["format"]; exists {
		object, isMap := format.(map[string]any)
		schema, hasSchema := object["schema"].(map[string]any)
		if !isMap || !quotaKeys(object, "type", "schema") || object["type"] != "json_schema" || !hasSchema {
			return 0, 0, false
		}
		return 1, quotaSchemaBytes(schema), true
	}
	return 0, 0, true
}

// quotaMessagesContextManagement accepts the one context edit Claude Code
// sends on every call: clear_thinking_20251015 keeping all thinking, which
// changes nothing in the request. An edit that clears content changes what
// the prompt cache holds, and compaction runs a second, separately billed
// generation: those stay outside the profile.
func quotaMessagesContextManagement(value any) bool {
	management, ok := value.(map[string]any)
	edits, isList := management["edits"].([]any)
	if !ok || !quotaKeys(management, "edits") || !isList || len(edits) > config.QuotaMaxListBound {
		return false
	}
	for _, item := range edits {
		edit, ok := item.(map[string]any)
		if !ok || len(edit) != 2 || edit["type"] != "clear_thinking_20251015" || edit["keep"] != "all" {
			return false
		}
	}
	return true
}

func quotaAnthropicToolChoice(value any) bool {
	if value == nil {
		return true
	}
	choice, ok := value.(map[string]any)
	if !ok || !quotaKeys(choice, "type", "name", "disable_parallel_tool_use") {
		return false
	}
	if v, exists := choice["disable_parallel_tool_use"]; exists && v != true && v != false {
		return false
	}
	switch choice["type"] {
	case "auto", "any", "none":
		_, named := choice["name"]
		return !named
	case "tool":
		name, ok := choice["name"].(string)
		return ok && name != ""
	}
	return false
}

// quotaGeminiRequestedTier is the price tier a generateContent request
// asks for in serviceTier: an explicit standard is "default",
// so the reservation holds the standard prices alone, and flex, priority
// and batch name their tier; no tier is "", which reserves at the highest
// approved tier like a chat request without one. A name Gemini does not
// document is refused.
func quotaGeminiRequestedTier(body map[string]any) (string, bool) {
	raw, exists := body["serviceTier"]
	if !exists || raw == nil {
		return "", true
	}
	name, ok := raw.(string)
	if !ok {
		return "", false
	}
	tier, known := geminiServiceTiers[strings.ToLower(name)]
	if !known {
		return "", false
	}
	if tier == "" {
		return "default", true
	}
	return tier, true
}

func quotaGeminiRequest(body map[string]any) (int64, quotaEstimate, string) {
	var e quotaEstimate
	if !quotaKeys(body, "contents", "systemInstruction", "generationConfig", "safetySettings", "tools", "toolConfig", "serviceTier") {
		return 0, e, "unsupported_parameter"
	}
	if _, ok := quotaGeminiRequestedTier(body); !ok {
		return 0, e, "unsupported_service_tier"
	}
	contents, ok := body["contents"].([]any)
	if !ok || len(contents) < 1 || len(contents) > config.QuotaMaxItemsBound {
		return 0, e, "invalid_contents"
	}
	for _, item := range contents {
		if !quotaGeminiContent(item, false, false, &e) {
			return 0, e, "text_contents_only"
		}
		e.items += len(item.(map[string]any)["parts"].([]any))
	}
	if system, exists := body["systemInstruction"]; exists && !quotaGeminiContent(system, true, false) {
		return 0, e, "text_system_only"
	}
	if tools, exists := body["tools"]; exists {
		count, ok := quotaGeminiTools(tools)
		if !ok {
			return 0, e, "function_tools_only"
		}
		e.items += count
		e.schemaBytes += quotaSchemaBytes(tools)
	}
	if config, exists := body["toolConfig"]; exists && !quotaGeminiToolConfig(config) {
		return 0, e, "unsupported_tool_config"
	}
	generation, ok := body["generationConfig"].(map[string]any)
	if !ok || !quotaKeys(generation, "maxOutputTokens", "temperature", "topP", "topK", "stopSequences", "candidateCount", "responseMimeType", "responseSchema", "responseJsonSchema", "seed", "thinkingConfig") {
		return 0, e, "unsupported_generation_config"
	}
	if thinking, exists := generation["thinkingConfig"]; exists && !quotaGeminiThinking(thinking) {
		return 0, e, "unsupported_generation_config"
	}
	if count, exists := generation["candidateCount"]; exists && count != json.Number("1") {
		return 0, e, "multiple_candidates_not_supported"
	}
	if mime, exists := generation["responseMimeType"]; exists && mime != "text/plain" && mime != "application/json" {
		return 0, e, "text_response_only"
	}
	for _, field := range []string{"responseSchema", "responseJsonSchema"} {
		if schema, exists := generation[field]; exists {
			e.schemaBytes += quotaSchemaBytes(schema)
		}
	}
	output, ok := quotaOutput(generation["maxOutputTokens"])
	if !ok {
		return 0, e, "output_limit_required"
	}
	e.items += len(contents)
	return output, e, ""
}

// quotaGeminiThinking admits the thinking setting of a Gemini request
// (Gemini CLI sends includeThoughts and a level on every call).
// Thoughts are output: maxOutputTokens includes them, the answer counts
// them in thoughtsTokenCount and they bill at the output price, so the
// reservation bounds them. The setting says how much the model thinks
// (a level, or a token budget) and whether the answer shows it; any other
// field is refused.
func quotaGeminiThinking(value any) bool {
	settings, ok := value.(map[string]any)
	if !ok || !quotaKeys(settings, "includeThoughts", "thinkingLevel", "thinkingBudget") {
		return false
	}
	if v, exists := settings["includeThoughts"]; exists && v != true && v != false {
		return false
	}
	if v, exists := settings["thinkingLevel"]; exists {
		level, _ := v.(string)
		switch strings.ToLower(level) {
		case "minimal", "low", "medium", "high":
		default:
			return false
		}
	}
	if v, exists := settings["thinkingBudget"]; exists {
		// -1 is the documented "let the model decide".
		if n, ok := v.(json.Number); !ok || !quotaWholeNumber(n, -1) {
			return false
		}
	}
	return true
}

// quotaWholeNumber is a whole JSON number no smaller than min.
func quotaWholeNumber(n json.Number, min int64) bool {
	i, err := n.Int64()
	return err == nil && i >= min
}

// quotaGeminiContent accepts text parts and the function calls and
// responses of a tool loop. An answer (answer) may carry the thought
// signature Gemini attaches to its parts; a request may echo it back. A
// user's content (images non-nil) may carry images, inline or by URI,
// counted for the rate's per-image ceiling.
func quotaGeminiContent(value any, system, answer bool, images ...*quotaEstimate) bool {
	content, ok := value.(map[string]any)
	if !ok || !quotaKeys(content, "role", "parts") {
		return false
	}
	if role, exists := content["role"]; exists && role != "user" && role != "model" && !(system && role == "system") {
		return false
	}
	parts, ok := content["parts"].([]any)
	if !ok || len(parts) < 1 || len(parts) > config.QuotaMaxListBound {
		return false
	}
	for _, item := range parts {
		part, ok := item.(map[string]any)
		if img, inspectable := quotaGeminiImage(part); ok && len(images) == 1 && images[0] != nil && len(part) == 1 && inspectable {
			images[0].addImage(img)
			continue
		}
		if !ok || !quotaKeys(part, "text", "functionCall", "functionResponse", "thoughtSignature", "thought") {
			return false
		}
		if thought, exists := part["thought"]; exists {
			// A thought the answer shows (Gemini CLI asks for them
			// with includeThoughts) is a text part marked as one. It is
			// the model's own output, counted in thoughtsTokenCount; a
			// request does not carry the mark.
			if _, isText := part["text"].(string); !answer || !isText || thought != true && thought != false {
				return false
			}
		}
		if signature, exists := part["thoughtSignature"]; exists {
			if _, ok := signature.(string); !ok || system {
				return false
			}
		}
		kinds := 0
		if _, ok := part["text"].(string); ok {
			kinds++
		}
		for _, field := range []string{"functionCall", "functionResponse"} {
			call, exists := part[field]
			if !exists {
				continue
			}
			fields, ok := call.(map[string]any)
			name, named := fields["name"].(string)
			if system || !ok || !named || name == "" || !quotaKeys(fields, "id", "name", "args", "response") || field == "functionResponse" && answer {
				return false
			}
			kinds++
		}
		if kinds != 1 {
			return false
		}
	}
	return true
}

// quotaGeminiImage is an image part: inline data or a file URI with an
// image MIME type. Video, audio and documents bill by their own rules.
//
// Only inline data counts, and only when its bytes are the image its MIME
// type declares: a fileData URI carries a client-declared type the gateway
// cannot check before Gemini fetches the file, which Gemini then bills by
// its real type (a video or a PDF is not bounded by an image ceiling).
func quotaGeminiImage(part map[string]any) (quotaImage, bool) {
	data, ok := part["inlineData"].(map[string]any)
	if !ok || !quotaKeys(data, "mimeType", "data") {
		return quotaImage{}, false
	}
	mime, _ := data["mimeType"].(string)
	encoded, _ := data["data"].(string)
	return quotaInlineImage(mime, encoded)
}

// quotaImageReference accepts an image a chat or Responses request points
// to: a data URL whose bytes are the image its MIME type declares, or an
// https URL. Those image fields accept images only (OpenAI's image input,
// Anthropic's image source), so the provider bills a URL as an image, by
// the image rules the rate's ceiling bounds; the translating adapters take
// data URLs only. Any other scheme is refused.
func quotaImageReference(url string) (quotaImage, bool) {
	if rest, ok := strings.CutPrefix(url, "data:"); ok {
		mime, encoded, found := strings.Cut(rest, ";base64,")
		if !found {
			return quotaImage{}, false
		}
		return quotaInlineImage(mime, encoded)
	}
	return quotaImage{url: true}, strings.HasPrefix(url, "https://") && len(url) > len("https://")
}

// quotaAnthropicImageSource accepts a Messages image source: base64 data
// whose bytes match its media type, or a URL Anthropic fetches as an image.
func quotaAnthropicImageSource(source map[string]any) (quotaImage, bool) {
	switch source["type"] {
	case "base64":
		mime, _ := source["media_type"].(string)
		encoded, _ := source["data"].(string)
		if !quotaKeys(source, "type", "media_type", "data") {
			return quotaImage{}, false
		}
		return quotaInlineImage(mime, encoded)
	case "url":
		url, _ := source["url"].(string)
		if !quotaKeys(source, "type", "url") || strings.HasPrefix(url, "data:") {
			return quotaImage{}, false
		}
		return quotaImageReference(url)
	}
	return quotaImage{}, false
}

// quotaGeminiTools accepts function declarations; grounding, code
// execution, URL context and the other built-in tools bill per use.
func quotaGeminiTools(value any) (int, bool) {
	tools, ok := value.([]any)
	if !ok || len(tools) < 1 || len(tools) > 16 {
		return 0, false
	}
	count := 0
	for _, item := range tools {
		tool, ok := item.(map[string]any)
		if !ok || len(tool) != 1 {
			return 0, false
		}
		declarations, ok := tool["functionDeclarations"].([]any)
		if !ok || len(declarations) < 1 || len(declarations) > config.QuotaMaxListBound {
			return 0, false
		}
		for _, d := range declarations {
			declaration, ok := d.(map[string]any)
			if !ok || !quotaKeys(declaration, "name", "description", "parameters", "parametersJsonSchema", "response", "responseJsonSchema") {
				return 0, false
			}
			if name, ok := declaration["name"].(string); !ok || name == "" {
				return 0, false
			}
		}
		count += len(declarations)
	}
	return count, true
}

func quotaGeminiToolConfig(value any) bool {
	toolConfig, ok := value.(map[string]any)
	if !ok || len(toolConfig) != 1 {
		return false
	}
	calling, ok := toolConfig["functionCallingConfig"].(map[string]any)
	if !ok || !quotaKeys(calling, "mode", "allowedFunctionNames") {
		return false
	}
	switch calling["mode"] {
	case nil, "AUTO", "ANY", "NONE", "VALIDATED":
	default:
		return false
	}
	if names, exists := calling["allowedFunctionNames"]; exists {
		list, ok := names.([]any)
		if !ok || len(list) > config.QuotaMaxListBound {
			return false
		}
		for _, n := range list {
			if _, ok := n.(string); !ok {
				return false
			}
		}
	}
	return true
}

// quotaResponsesFields are the Responses API fields of a stateless agent
// turn. previous_response_id and conversation are left out: the provider
// bills the stored turns again as input, which this request's bytes do not
// bound; so are background mode, prompt templates and hosted tools.
var quotaResponsesFields = []string{"model", "input", "instructions", "max_output_tokens", "stream", "store", "temperature", "top_p", "tools", "tool_choice",
	"parallel_tool_calls", "max_tool_calls", "text", "reasoning", "metadata", "user", "safety_identifier", "prompt_cache_key", "truncation", "include", "service_tier", "client_metadata"}

// quotaResponsesOptions checks the shape of the Responses options a budget
// admits with responses_cache_options, as OpenAI's API reference
// defines them and the real API accepted them (2026-11-29):
//
//   - prompt_cache_options: prewarm (a boolean), comparison_response_id (a
//     response ID or null), mode (implicit or explicit) and ttl. Only the
//     default 30m lifetime: a 12h cache write is a billed category whose
//     price the reservation does not hold.
//   - background_options: completion_window (soonest, 2h or 8h) and
//     continuation_id (an opaque ID), only with background true. The 2h and
//     8h windows bill at a discount, so the standard reservation covers them.
//   - access_programs: an object with only cyber (standard, daybreak_blue or
//     daybreak_red); it selects safeguards, never a price. The real API
//     refuses the list of names this check used to require.
func quotaResponsesOptions(body map[string]any) bool {
	oneOf := func(o map[string]any, key string, values ...string) bool {
		v, present := o[key]
		if !present {
			return true
		}
		text, isText := v.(string)
		return isText && slices.Contains(values, text)
	}
	if v, ok := body["prompt_cache_options"]; ok {
		o, isObject := v.(map[string]any)
		if !isObject || !quotaKeys(o, "prewarm", "comparison_response_id", "mode", "ttl") {
			return false
		}
		if p, ok := o["prewarm"]; ok && p != true && p != false {
			return false
		}
		if id, ok := o["comparison_response_id"]; ok && id != nil {
			text, isText := id.(string)
			if !isText || text == "" || len(text) > 128 {
				return false
			}
		}
		if !oneOf(o, "mode", "implicit", "explicit") || !oneOf(o, "ttl", "30m") {
			return false
		}
	}
	if v, ok := body["background_options"]; ok {
		o, isObject := v.(map[string]any)
		if !isObject || body["background"] != true || !quotaKeys(o, "completion_window", "continuation_id") || !oneOf(o, "completion_window", "soonest", "2h", "8h") {
			return false
		}
		if id, ok := o["continuation_id"]; ok {
			text, isText := id.(string)
			if !isText || text == "" || len(text) > 256 {
				return false
			}
		}
	}
	if v, ok := body["access_programs"]; ok {
		o, isObject := v.(map[string]any)
		if !isObject || !quotaKeys(o, "cyber") || !oneOf(o, "cyber", "standard", "daybreak_blue", "daybreak_red") {
			return false
		}
	}
	return true
}

// quotaClientMetadata admits the identifiers a coding agent sends beside
// its turn (Codex CLI: session, thread, turn and window IDs). They
// label the request and are not model input: a flat object of at most 64
// string values, which the request's bytes bound anyway.
func quotaClientMetadata(value any) bool {
	fields, ok := value.(map[string]any)
	if !ok || len(fields) > 64 {
		return false
	}
	for _, v := range fields {
		if _, ok := v.(string); !ok {
			return false
		}
	}
	return true
}

// quotaResponsesFunctionTool is one client function tool of a Responses
// request.
func quotaResponsesFunctionTool(item any) bool {
	tool, ok := item.(map[string]any)
	if !ok || tool["type"] != "function" || !quotaKeys(tool, "type", "name", "description", "parameters", "strict") {
		return false
	}
	name, ok := tool["name"].(string)
	return ok && name != ""
}

// quotaCompactionFields are the members of a compaction request a budget
// admits: the provider's reference
// (https://developers.openai.com/api/reference/resources/responses/methods/compact)
// lists these and an image setting, previous_response_id and the prompt
// cache options. A stored previous response brings input the request
// does not carry, and the image setting changes how images are counted:
// neither can be bounded from the body.
var quotaCompactionFields = []string{"model", "input", "instructions", "prompt_cache_key", "prompt_cache_retention", "safety_identifier", "service_tier"}

// quotaCompactionRequest is the budget profile of POST
// /v1/responses/compact. The request carries no output limit: the
// compacted window is bounded by the most the model writes in one answer,
// the max_output_tokens of the target's approved rate, which the
// reservation holds. Without it the request is refused
// (output_limit_required), as an unbounded Responses request is.
func quotaCompactionRequest(c *config.Config, t config.Target, body map[string]any) (int64, quotaEstimate, string) {
	var e quotaEstimate
	if !quotaKeys(body, quotaCompactionFields...) {
		return 0, e, "unsupported_parameter"
	}
	if _, ok := requestedServiceTier(body); !ok {
		return 0, e, "unsupported_service_tier"
	}
	if v, exists := body["prompt_cache_retention"]; exists && v != "in_memory" && v != "24h" {
		return 0, e, "unsupported_parameter"
	}
	if instructions, exists := body["instructions"]; exists {
		if _, ok := instructions.(string); !ok {
			return 0, e, "text_messages_only"
		}
	}
	output := int64(targetOutputMaximum(c, t))
	if output < 1 {
		return 0, e, "output_limit_required"
	}
	if reason := quotaResponsesInput(body["input"], &e); reason != "" {
		return 0, e, reason
	}
	return output, e, ""
}

func quotaResponsesRequest(c *config.Config, body map[string]any) (int64, quotaEstimate, string) {
	var e quotaEstimate
	fields := quotaResponsesFields
	if backgroundResponsesEnabled(c) {
		// Background mode: the reservation settles when the stored
		// response ends; it is never streamed and always stored.
		if v, exists := body["background"]; exists {
			if v != true && v != false && v != nil {
				return 0, e, "unsupported_parameter"
			}
			if v == true && body["stream"] == true {
				return 0, e, "stream_profile_not_supported"
			}
			if v == true && body["store"] == false {
				return 0, e, "unsupported_parameter"
			}
		}
		fields = append(fields[:len(fields):len(fields)], "background")
	}
	if c.Features["responses_cache_options"] {
		// OpenAI's prompt cache, background and access-program options
		// change neither the input this request carries nor its output limit.
		if !quotaResponsesOptions(body) {
			return 0, e, "unsupported_parameter"
		}
		fields = append(fields[:len(fields):len(fields)], "prompt_cache_options", "access_programs")
		if backgroundResponsesEnabled(c) {
			fields = append(fields, "background_options")
		}
	}
	if !quotaKeys(body, fields...) {
		return 0, e, "unsupported_parameter"
	}
	if _, ok := requestedServiceTier(body); !ok {
		return 0, e, "unsupported_service_tier"
	}
	if !quotaStreamAllowed(c, body, false) {
		return 0, e, "stream_profile_not_supported"
	}
	output, ok := quotaOutput(body["max_output_tokens"])
	if !ok {
		return 0, e, "output_limit_required"
	}
	if v, exists := body["truncation"]; exists && v != "disabled" {
		// Automatic truncation drops input the request carried, which the
		// estimate still bounds, but it is not the request as sent.
		return 0, e, "unsupported_parameter"
	}
	if v, exists := body["include"]; exists {
		list, ok := v.([]any)
		if !ok || len(list) > 1 || len(list) == 1 && list[0] != "reasoning.encrypted_content" {
			return 0, e, "unsupported_parameter"
		}
	}
	if instructions, exists := body["instructions"]; exists {
		if _, ok := instructions.(string); !ok {
			return 0, e, "text_messages_only"
		}
	}
	if v, exists := body["client_metadata"]; exists && !quotaClientMetadata(v) {
		return 0, e, "unsupported_parameter"
	}
	if tools, exists := body["tools"]; exists {
		list, ok := tools.([]any)
		if !ok || len(list) < 1 || len(list) > config.QuotaMaxListBound {
			return 0, e, "function_tools_only"
		}
		framed := 0
		for _, item := range list {
			if quotaResponsesFunctionTool(item) {
				framed++
				continue
			}
			if tool, ok := item.(map[string]any); ok && tool["type"] == "image_generation" {
				// The image tool, reserved for both models below:
				// max_tool_calls bounds how many images it makes.
				ref, reason := quotaImageGenerationTool(tool)
				if reason != "" {
					return 0, e, reason
				}
				limit, bounded := quotaCount(body["max_tool_calls"])
				if !bounded || limit < 1 || limit > toolModelMaxCalls {
					return 0, e, "tool_model_calls_required"
				}
				ref.calls = limit
				e.toolModels = append(e.toolModels, ref)
				framed++
				continue
			}
			// A namespace (Codex CLI) groups client function tools
			// under one name: each member is a function tool the client
			// runs itself, framed and counted like a top-level one. A
			// namespace holds functions only, never another namespace or
			// a hosted tool.
			group, ok := item.(map[string]any)
			if !ok || group["type"] != "namespace" || !quotaKeys(group, "type", "name", "description", "tools") {
				return 0, e, "function_tools_only"
			}
			if name, ok := group["name"].(string); !ok || name == "" {
				return 0, e, "function_tools_only"
			}
			if d, exists := group["description"]; exists {
				if _, ok := d.(string); !ok {
					return 0, e, "function_tools_only"
				}
			}
			members, ok := group["tools"].([]any)
			if !ok || len(members) < 1 || len(members) > config.QuotaMaxListBound {
				return 0, e, "function_tools_only"
			}
			for _, member := range members {
				if !quotaResponsesFunctionTool(member) {
					return 0, e, "function_tools_only"
				}
			}
			framed += 1 + len(members)
		}
		if framed > config.QuotaMaxListBound {
			return 0, e, "function_tools_only"
		}
		e.items += framed
		e.schemaBytes += quotaSchemaBytes(tools)
	}
	switch choice := body["tool_choice"].(type) {
	case nil:
	case string:
		if choice != "none" && choice != "auto" && choice != "required" {
			return 0, e, "unsupported_tool_choice"
		}
	case map[string]any:
		if choice["type"] == "image_generation" && len(choice) == 1 && len(e.toolModels) > 0 {
			// Forces the image tool the request declares.
			break
		}
		if name, ok := choice["name"].(string); !ok || name == "" || choice["type"] != "function" || len(choice) != 2 {
			return 0, e, "unsupported_tool_choice"
		}
	default:
		return 0, e, "unsupported_tool_choice"
	}
	if v, exists := body["parallel_tool_calls"]; exists && v != true && v != false {
		return 0, e, "unsupported_parameter"
	}
	if text, exists := body["text"]; exists {
		settings, ok := text.(map[string]any)
		if !ok || !quotaKeys(settings, "format", "verbosity") {
			return 0, e, "unsupported_response_format"
		}
		if format, exists := settings["format"]; exists {
			f, ok := format.(map[string]any)
			if !ok || f["type"] != "text" && f["type"] != "json_object" && f["type"] != "json_schema" || !quotaKeys(f, "type", "name", "schema", "strict", "description") {
				return 0, e, "unsupported_response_format"
			}
			e.schemaBytes += quotaSchemaBytes(format)
		}
	}
	if reasoning, exists := body["reasoning"]; exists {
		settings, ok := reasoning.(map[string]any)
		if !ok || !quotaKeys(settings, "effort", "summary") || settings["effort"] != nil && !quotaReasoningEffort(settings["effort"]) || !valuationReasoningSummary(settings["summary"]) {
			return 0, e, "unsupported_reasoning_effort"
		}
	}
	if reason := quotaResponsesInput(body["input"], &e); reason != "" {
		return 0, e, reason
	}
	return output, e, ""
}

// quotaResponsesInput checks the input of a Responses or compaction
// request, a string or a list of stateless items, and counts its items.
func quotaResponsesInput(value any, e *quotaEstimate) string {
	switch input := value.(type) {
	case string:
		e.items++
	case []any:
		if len(input) < 1 || len(input) > config.QuotaMaxItemsBound {
			return "text_messages_only"
		}
		for _, item := range input {
			if reason := quotaResponsesItem(item, e); reason != "" {
				return reason
			}
		}
		e.items += len(input)
	default:
		return "text_messages_only"
	}
	return ""
}

// quotaResponsesItem accepts an input item of a stateless tool loop: a
// message with text parts, a function call and its output, and a reasoning
// item handed back with its encrypted content.
func quotaResponsesItem(value any, images *quotaEstimate) string {
	item, ok := value.(map[string]any)
	if !ok {
		return "text_messages_only"
	}
	switch item["type"] {
	case nil, "message":
		if !quotaKeys(item, "type", "role", "content", "id", "status", "phase") {
			return "text_messages_only"
		}
		if phase, exists := item["phase"]; exists {
			// The label an answer's message carries (Codex CLI sends
			// its earlier messages back with it): commentary before a tool
			// call or the final answer. It is the assistant's own, and
			// changes nothing the request's bytes do not bound.
			if item["role"] != "assistant" || phase != "commentary" && phase != "final_answer" && phase != nil {
				return "text_messages_only"
			}
		}
		switch item["role"] {
		case "user", "assistant", "system", "developer":
		default:
			return "text_messages_only"
		}
		if _, ok := item["content"].(string); ok {
			return ""
		}
		parts, ok := item["content"].([]any)
		if !ok || len(parts) < 1 || len(parts) > config.QuotaMaxListBound {
			return "text_messages_only"
		}
		for _, p := range parts {
			part, ok := p.(map[string]any)
			if !ok {
				return "text_messages_only"
			}
			switch part["type"] {
			case "input_text", "output_text":
				if _, ok := part["text"].(string); !ok || !quotaKeys(part, "type", "text", "annotations", "logprobs") {
					return "text_messages_only"
				}
				if v, exists := part["logprobs"]; exists {
					// An answer's text part comes back with the empty list
					// it was given; log probabilities themselves
					// are a priced category the profile refuses.
					if list, ok := v.([]any); part["type"] != "output_text" || !ok || len(list) != 0 {
						return "text_messages_only"
					}
				}
			case "input_image":
				url, _ := part["image_url"].(string)
				img, inspectable := quotaImageReference(url)
				if images == nil || item["role"] != "user" || !inspectable || !quotaKeys(part, "type", "image_url", "detail") {
					return "media_input_not_bounded"
				}
				images.addImage(img)
			case "input_file", "input_audio":
				return "media_input_not_bounded"
			default:
				return "text_messages_only"
			}
		}
	case "function_call":
		_, id := item["call_id"].(string)
		_, name := item["name"].(string)
		_, args := item["arguments"].(string)
		if !id || !name || !args || !quotaKeys(item, "type", "id", "call_id", "name", "arguments", "status") {
			return "function_tools_only"
		}
	case "function_call_output":
		_, id := item["call_id"].(string)
		_, output := item["output"].(string)
		if !id || !output || !quotaKeys(item, "type", "id", "call_id", "output", "status") {
			return "function_tools_only"
		}
	case "compaction":
		// The window a compaction returned, handed back: like reasoning,
		// stateless only with its encrypted content, which the request's
		// bytes bound.
		if content, ok := item["encrypted_content"].(string); !ok || content == "" || !quotaKeys(item, "type", "id", "encrypted_content", "created_by") {
			return "stored_state_not_bounded"
		}
	case "reasoning":
		// Only the encrypted content makes the item stateless: by ID alone
		// the provider loads the stored reasoning and bills it as input
		// these bytes do not bound, like item_reference.
		if content, ok := item["encrypted_content"].(string); !ok || content == "" || !quotaKeys(item, "type", "id", "summary", "encrypted_content", "content") {
			return "stored_state_not_bounded"
		}
		// The answer's reasoning item carries an empty content list, and
		// a client may hand the item back as it came (pi). Content
		// that is not empty is reasoning text the profile does not know.
		if v, exists := item["content"]; exists {
			if list, ok := v.([]any); !ok || len(list) != 0 {
				return "stored_state_not_bounded"
			}
		}
	default:
		return "function_tools_only"
	}
	return ""
}

// quotaEmbeddingRequest checks an embeddings request. A translated
// provider (Bedrock, Cohere, Vertex) also takes input_type, the task hint
// its adapter passes on; it changes the vectors, not the price.
func quotaEmbeddingRequest(body map[string]any, translated bool) (quotaEstimate, string) {
	var e quotaEstimate
	if !quotaKeys(body, "model", "input", "dimensions", "encoding_format", "user", "input_type") || !translated && body["input_type"] != nil {
		return e, "unsupported_parameter"
	}
	if hint, exists := body["input_type"]; exists {
		if _, ok := hint.(string); !ok {
			return e, "unsupported_parameter"
		}
	}
	if format, ok := body["encoding_format"]; ok && format != "float" && format != "base64" {
		return e, "unsupported_encoding"
	}
	switch input := body["input"].(type) {
	case string:
		if input != "" {
			e.items = 1
			return e, ""
		}
	case []any:
		if len(input) < 1 || len(input) > 128 {
			break
		}
		for _, item := range input {
			s, ok := item.(string)
			if !ok || s == "" {
				return e, "text_inputs_only"
			}
		}
		e.items = len(input)
		return e, ""
	}
	return e, "text_inputs_only"
}
