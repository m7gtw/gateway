package gateway

import (
	"maps"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Budgets and token ceilings for provider tools that name a model.
//
// The Anthropic advisor (advisor_20260301) and the OpenAI Responses
// image_generation tool make the provider call a second model inside the
// request. A protected request with such a tool reserves the worst case of
// every model it reaches, each at its own approved rate, and settles each
// part the answer reports with that rate:
//
//   - calls: the advisor's max_uses, the image tool's max_tool_calls; a
//     tool the provider may call without limit cannot be bounded, so the
//     request must name the cap (the provider's own default is unlimited);
//   - one prompt of any model in the request is at most
//     C = I + P + (calls+1)*O + advisor output, where I is the request's
//     input estimate, O its output limit and P the allowance for the
//     tool's own system prompt, which the provider adds and the request's
//     bytes do not show (measured 2026-11-29: about 1,000 tokens for the
//     executor and 1,600 for the advisor);
//   - the request's own model runs calls+1 iterations, each reading at
//     most C and writing at most O: the first is the admission's own input
//     and output, the rest an executor part at the same rate;
//   - each advisor call reads at most C and writes at most its max_tokens
//     (or, without one, the advisor model's output maximum the approved
//     rate declares: the provider's documented default is the model's cap);
//   - each image call reads at most C of text and every image the request
//     carries or an earlier call made (at the image model's
//     image_input_tokens ceiling), and makes one image (at its
//     image_output_tokens ceiling) plus its partial images (100 output
//     tokens each); the request's model may read each generated image
//     back, at its own rate's image ceiling.
//
// A part whose model has no approved rate is refused under a budget
// (tool_model_rate_required): its cost could not be bounded.

// toolModelPromptAllowance is P above.
const toolModelPromptAllowance = 4096

// toolModelMaxCalls bounds a tool's call cap; GPT Image reservations hold
// at most ten images.
const toolModelMaxCalls = 10

// quotaToolModel is one tool of a protected request that names a model.
type quotaToolModel struct {
	kind, name string
	calls      int64
	// maxTokens is the advisor's own output limit, 0 when it names none.
	maxTokens int64
	// partialImages is an image tool's partial images per call.
	partialImages int64
}

// quotaAdvisorTool reads an advisor tool of a Messages request: its
// options must bound it (max_uses) and change nothing else it bills.
func quotaAdvisorTool(tool map[string]any) (quotaToolModel, string) {
	ref := quotaToolModel{kind: "advisor"}
	kind, _ := tool["type"].(string)
	if !strings.HasPrefix(kind, "advisor_") || !quotaKeys(tool, "type", "name", "model", "max_uses", "max_tokens", "caching") {
		return ref, "client_tools_only"
	}
	if name, ok := tool["name"].(string); !ok || name == "" {
		return ref, "client_tools_only"
	}
	ref.name, _ = tool["model"].(string)
	uses, exists := tool["max_uses"]
	if !exists {
		return ref, "tool_model_calls_required"
	}
	calls, ok := quotaCount(uses)
	if !ok || calls < 1 || calls > toolModelMaxCalls {
		return ref, "tool_model_calls_required"
	}
	ref.calls = calls
	if raw, exists := tool["max_tokens"]; exists {
		limit, ok := quotaOutput(raw)
		if !ok || limit < advisorMinimumOutput {
			return ref, "unsupported_parameter"
		}
		ref.maxTokens = limit
	}
	if caching, exists := tool["caching"]; exists {
		// The advisor's own prompt cache: its writes and reads are in the
		// advisor's iterations, priced by category.
		settings, ok := caching.(map[string]any)
		if !ok || !quotaKeys(settings, "type", "ttl") || settings["type"] != "ephemeral" || settings["ttl"] != nil && settings["ttl"] != "5m" && settings["ttl"] != "1h" {
			return ref, "unsupported_parameter"
		}
	}
	return ref, ""
}

// quotaImageGenerationTool reads an image_generation tool of a Responses
// request. Its size and quality select the image's cost, which the image
// rate's image_output_tokens ceiling bounds whatever they are; an input
// mask or a stream of more than three partial images leaves the profile.
func quotaImageGenerationTool(tool map[string]any) (quotaToolModel, string) {
	ref := quotaToolModel{kind: "image_generation"}
	if !quotaKeys(tool, "type", "model", "size", "quality", "output_format", "output_compression", "background", "moderation", "partial_images", "input_fidelity") {
		return ref, "function_tools_only"
	}
	ref.name, _ = tool["model"].(string)
	if format, exists := tool["output_format"]; exists && format != "png" && format != "jpeg" && format != "webp" {
		return ref, "unsupported_image_variant"
	}
	if partial, exists := tool["partial_images"]; exists {
		count, ok := quotaCount(partial)
		if !ok || count > 3 {
			return ref, "partial_images_unsupported"
		}
		ref.partialImages = count
	}
	return ref, ""
}

// quotaToolModelParts is the worst case of the parts of an admission whose
// request carries tools that name a model (see above).
func quotaToolModelParts(c *config.Config, provider *config.Provider, a store.QuotaAdmission, requestImages int64, tools []quotaToolModel) ([]store.QuotaPart, string) {
	var calls, advisorOutput int64
	type resolved struct {
		ref    quotaToolModel
		target config.Target
		output int64
	}
	var list []resolved
	for _, ref := range tools {
		named, _ := c.ResolveModel(ref.name)
		if named == nil {
			return nil, "tool_model_not_reservable"
		}
		target, ok := toolTarget(named, provider.ID)
		if !ok {
			return nil, "tool_model_not_reservable"
		}
		r := resolved{ref: ref, target: target}
		if ref.kind == "advisor" {
			r.output = ref.maxTokens
			if max := int64(targetOutputMaximum(c, target)); r.output == 0 || max > 0 && max < r.output {
				// The provider's default is the model's own maximum, and
				// it refuses a larger limit.
				r.output = max
			}
			if r.output <= 0 {
				return nil, "advisor_max_tokens_required"
			}
			advisorOutput += ref.calls * r.output
		}
		calls += ref.calls
		list = append(list, r)
	}
	if calls > toolModelMaxCalls {
		return nil, "tool_model_calls_required"
	}
	if a.InputTokens > config.QuotaMaxInputTokensBound || a.OutputTokens > config.QuotaMaxOutputTokensBound {
		return nil, "input_limit"
	}
	prompt := a.InputTokens + toolModelPromptAllowance + (calls+1)*a.OutputTokens + advisorOutput
	images := int64(0)
	parts := []store.QuotaPart{}
	for _, r := range list {
		p := store.QuotaPart{Kind: r.ref.kind, ProviderID: provider.ID, UpstreamModel: r.target.Model, Connection: a.Connection, InputTokens: r.ref.calls * prompt}
		switch r.ref.kind {
		case "advisor":
			p.OutputTokens = r.ref.calls * r.output
		case "image_generation":
			// Call k reads the request's images and the k-1 made before it.
			p.Images = r.ref.calls*requestImages + r.ref.calls*(r.ref.calls-1)/2
			p.ImageOutputs = r.ref.calls
			p.OutputTokens = r.ref.calls * r.ref.partialImages * 100
			images += r.ref.calls
		}
		parts = append(parts, p)
	}
	executor := store.QuotaPart{Kind: "executor", ProviderID: a.ProviderID, UpstreamModel: a.UpstreamModel, Connection: a.Connection, InputTokens: (calls+1)*prompt - a.InputTokens, OutputTokens: calls * a.OutputTokens}
	if images > 0 {
		// Each later iteration may read every image made before it.
		executor.Images = images * (images + 1) / 2
	}
	return append([]store.QuotaPart{executor}, parts...), ""
}

// anthropicAdvisorIterations reads usage.iterations: message
// iterations are the executor's, already summed in the top-level counts;
// each advisor_message iteration is a part at the advisor model's rate,
// read with the same strict usage parser (cache reads, writes split by
// time to live, thinking inside the output). Any other iteration type
// proves no cost.
func anthropicAdvisorIterations(value any) ([]config.QuotaModelPart, bool) {
	if value == nil {
		return nil, true
	}
	list, ok := value.([]any)
	if !ok || len(list) > 64 {
		return nil, false
	}
	var parts []config.QuotaModelPart
	for _, item := range list {
		iteration, ok := item.(map[string]any)
		if !ok {
			return nil, false
		}
		switch iteration["type"] {
		case "message":
			continue
		case "advisor_message":
		default:
			return nil, false
		}
		model, _ := iteration["model"].(string)
		if model == "" {
			return nil, false
		}
		usage := make(map[string]any, len(iteration))
		for k, v := range iteration {
			if k != "type" && k != "model" {
				usage[k] = v
			}
		}
		var meter anthropicUsageMeter
		if !meter.apply(usage, true) || len(meter.parts) > 0 {
			return nil, false
		}
		tokens, ok := meter.tokens()
		if !ok || tokens.ServiceTier != "" {
			return nil, false
		}
		parts = append(parts, config.QuotaModelPart{Kind: "advisor", Model: model, Tokens: tokens})
	}
	return parts, true
}

// quotaAdvisorBlock accepts the advisor's blocks of a Messages answer: the
// server_tool_use that calls it (its input is empty) and the result, plain
// or encrypted advice, or an error; nothing in them bills apart.
func quotaAdvisorBlock(block map[string]any) bool {
	switch block["type"] {
	case "server_tool_use":
		_, id := block["id"].(string)
		input, isMap := block["input"].(map[string]any)
		return block["name"] == "advisor" && id && isMap && len(input) == 0 && quotaKeys(block, "type", "id", "name", "input", "caller") && quotaDirectCaller(block)
	case "advisor_tool_result":
		_, id := block["tool_use_id"].(string)
		content, ok := block["content"].(map[string]any)
		if !id || !ok || !quotaKeys(block, "type", "tool_use_id", "content") {
			return false
		}
		switch content["type"] {
		case "advisor_result":
			_, text := content["text"].(string)
			return text && quotaKeys(content, "type", "text", "stop_reason")
		case "advisor_redacted_result":
			_, encrypted := content["encrypted_content"].(string)
			return encrypted && quotaKeys(content, "type", "encrypted_content", "stop_reason")
		case "advisor_tool_result_error":
			_, code := content["error_code"].(string)
			return code && quotaKeys(content, "type", "error_code")
		}
	}
	return false
}

// responsesImageToolPart reads the image_generation tool's usage of a
// terminal Responses object: tool_usage.image_gen, the image model's
// own text and image tokens, outside the response's usage. The model is
// the one the response's tools echo names. Nil without image tokens; ok is
// false when the usage, or any other nonzero hosted tool counter, proves
// no cost.
func responsesImageToolPart(response map[string]any) (*config.QuotaModelPart, bool) {
	raw, exists := response["tool_usage"]
	if !exists || raw == nil {
		return nil, true
	}
	usage, ok := raw.(map[string]any)
	if !ok {
		return nil, false
	}
	var part *config.QuotaModelPart
	for name, value := range usage {
		if name != "image_gen" {
			if nonzeroValuationDetail(value) {
				return nil, false
			}
			continue
		}
		if !nonzeroValuationDetail(value) {
			continue
		}
		tokens, ok := imageToolTokens(value)
		if !ok {
			return nil, false
		}
		model := ""
		tools, _ := response["tools"].([]any)
		for _, item := range tools {
			if tool, _ := item.(map[string]any); tool["type"] == "image_generation" {
				if name, _ := tool["model"].(string); name != "" {
					if model != "" && model != name {
						return nil, false
					}
					model = name
				}
			}
		}
		if model == "" {
			return nil, false
		}
		part = &config.QuotaModelPart{Kind: "image_generation", Model: model, Tokens: tokens}
	}
	return part, true
}

// imageToolTokens reads one image_gen usage: input and output tokens, each
// split into text and image tokens that must add up.
func imageToolTokens(value any) (config.QuotaTokens, bool) {
	var t config.QuotaTokens
	usage, ok := value.(map[string]any)
	if !ok || !quotaKeys(usage, "input_tokens", "input_tokens_details", "output_tokens", "output_tokens_details", "total_tokens") {
		return t, false
	}
	if t.Input, ok = quotaCount(usage["input_tokens"]); !ok {
		return t, false
	}
	if t.Output, ok = quotaCount(usage["output_tokens"]); !ok {
		return t, false
	}
	if total, ok := quotaCount(usage["total_tokens"]); !ok || total != t.Input+t.Output {
		return t, false
	}
	split := func(raw any, whole int64) (int64, bool) {
		if raw == nil {
			return 0, whole == 0
		}
		details, ok := raw.(map[string]any)
		if !ok || !quotaKeys(details, "image_tokens", "text_tokens") {
			return 0, false
		}
		image, okImage := quotaCount(details["image_tokens"])
		text, okText := quotaCount(details["text_tokens"])
		return image, okImage && okText && image+text == whole
	}
	if t.Media.InputImage, ok = split(usage["input_tokens_details"], t.Input); !ok {
		return t, false
	}
	if t.Media.OutputImage, ok = split(usage["output_tokens_details"], t.Output); !ok {
		return t, false
	}
	return t, t.Valid()
}

// toolModelTool says a tool definition names a model the gateway prices:
// an advisor on Messages, image_generation on Responses.
func toolModelTool(profile string, value any) bool {
	tool, ok := value.(map[string]any)
	if !ok {
		return false
	}
	kind, _ := tool["type"].(string)
	switch profile {
	case "messages":
		return strings.HasPrefix(kind, "advisor_") && tool["model"] != nil
	case "responses":
		return kind == "image_generation"
	}
	return false
}

// toolModelItem says a Messages block or Responses item is the call of a
// priced tool model or its result: its cost is that model's usage,
// valued apart, so the walker does not read it as a hosted charge.
func toolModelItem(profile string, value any) bool {
	item, ok := value.(map[string]any)
	if !ok {
		return false
	}
	switch profile {
	case "messages":
		return item["type"] == "server_tool_use" && item["name"] == "advisor" || item["type"] == "advisor_tool_result"
	case "responses":
		return item["type"] == "image_generation_call"
	}
	return false
}

// valuationWithoutToolModels copies a Messages or Responses request,
// answer or stream event without what a priced tool model adds:
// its tool definitions, its calls and results, the image tool's events
// and counters. The rest is walked as before. nil means the whole stream
// event is the tool model's own.
func valuationWithoutToolModels(profile string, value any) any {
	object, ok := value.(map[string]any)
	if !ok || profile != "messages" && profile != "responses" {
		return value
	}
	if kind, _ := object["type"].(string); profile == "responses" && strings.HasPrefix(kind, "response.image_generation_call.") {
		return nil
	}
	if toolModelItem(profile, object["content_block"]) || toolModelItem(profile, object["item"]) {
		return nil
	}
	out := maps.Clone(object)
	// Read before the tools echo, which names the image model, is dropped.
	_, imageUsageRead := responsesImageToolPart(object)
	filter := func(key string, keep func(any) bool) {
		list, ok := out[key].([]any)
		if !ok {
			return
		}
		kept := make([]any, 0, len(list))
		for _, item := range list {
			if keep(item) {
				kept = append(kept, item)
			}
		}
		if len(kept) == 0 && key == "tools" {
			delete(out, key)
			return
		}
		out[key] = kept
	}
	filter("tools", func(item any) bool { return !toolModelTool(profile, item) })
	filter("content", func(item any) bool { return !toolModelItem(profile, item) })
	filter("output", func(item any) bool { return !toolModelItem(profile, item) })
	if profile == "responses" {
		if imageUsageRead {
			// Read apart (responsesImageToolPart); any other counter stays.
			delete(out, "tool_usage")
		}
		if choice, _ := out["tool_choice"].(map[string]any); choice["type"] == "image_generation" {
			delete(out, "tool_choice")
		}
		delete(out, "max_tool_calls")
		if nested, ok := out["response"].(map[string]any); ok {
			out["response"] = valuationWithoutToolModels(profile, nested)
		}
	}
	if profile == "messages" {
		if message, ok := out["message"].(map[string]any); ok {
			out["message"] = valuationWithoutToolModels(profile, message)
		}
	}
	return out
}
