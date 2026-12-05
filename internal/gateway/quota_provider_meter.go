package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"net/http"
	"strings"
	"sync"
)

// providerMeter carries the measurement a protocol adapter proves from the
// provider's own answer to the quota settlement (adapters, budget
// profile). The translated body the client reads names the
// alias and folds cache reads into prompt_tokens, so it cannot prove the
// billed model or price the cache; the adapter reads the native answer
// anyway, so it hands over what that answer proves and the bytes the
// client receives stay exactly what they were. A stream adapter runs on its
// own goroutine, hence the lock; a measurement that arrives after the
// request settles is simply not used, and the reservation stays held.
type providerMeter struct {
	// pinned is the requested model, the proof for a provider whose answer
	// names none.
	pinned string
	// images says the request carried images under the rate's per-image
	// ceiling, so image token details are ordinary input.
	images bool
	// media says only the valuation reads this meter and its request
	// carries media: the usage then keeps its media split, which a
	// budget measurement refuses.
	media    bool
	mu       sync.Mutex
	proven   bool
	conflict bool
	model    string
	tokens   config.QuotaTokens
}

// prove records the terminal measurement of the answer. A second, different
// proof means the adapter saw two answers, which proves neither.
func (m *providerMeter) prove(model string, t config.QuotaTokens, ok bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !ok || !t.Valid() || model == "" || m.proven && (m.model != model || m.tokens != t) {
		m.conflict = true
		return
	}
	m.proven, m.model, m.tokens = true, model, t
}

// adapterMeter is the meter of one call whose adapter translates the
// provider's answer, when a budget, a token ceiling or the valuation
// applies; nil otherwise.
func (s *Server) adapterMeter(r *http.Request, pinned string) *providerMeter {
	u := usageFor(r)
	if u == nil || u.quota == nil && u.valuation == nil {
		return nil
	}
	m := &providerMeter{pinned: pinned}
	if u.quota != nil {
		m.images = u.quota.images
		u.quota.meter = m
	}
	// Images the valuation counts as input are input to the meter too.
	m.images = m.images || u.valuation != nil && u.valuation.images
	m.media = u.quota == nil && u.valuation != nil && u.valuation.media.asked()
	u.meter = m
	return m
}

// withMedia says the meter may keep a media split; false without a meter.
func (m *providerMeter) withMedia() bool {
	return m != nil && m.media
}

// withImages says the request's images are approved; false without a meter.
func (m *providerMeter) withImages() bool {
	return m != nil && m.images
}

func (m *providerMeter) result() (string, config.QuotaTokens, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.model, m.tokens, m.proven && !m.conflict
}

// useMeter replaces the client-side observation with the adapter's proof.
func (q *quotaRequest) useMeter() {
	model, tokens, ok := q.meter.result()
	q.responseValid = ok && config.QuotaResponseModelAllowed(q.reservation.UpstreamModel, model, config.QuotaResponseModelRate(q.reservation.Rate, q.reservation.UpstreamModel, q.reservation.ResponseModels))
	q.reportedInput, q.reportedOutput, q.measured = nil, nil, nil
	if q.responseValid {
		q.responseModel = model
		q.setTokens(tokens)
	}
}

// quotaPriced says the captured rate prices every category of the
// measurement; without a rate (a token ceiling only) every token counts.
func quotaPriced(rate *config.QuotaRate, t *config.QuotaTokens) bool {
	if t == nil || !t.Valid() {
		return false
	}
	if rate == nil {
		return true
	}
	_, err := config.QuotaTokenCost(*rate, *t)
	return err == nil
}

// quotaChatProvider says whether a chat target's answer can be measured:
// natively on the openai protocol, or through the adapters that read the
// provider's own usage. SageMaker bills endpoint instance time, not
// tokens, and its container's usage has no contract; OCI bills several
// on-demand models per character, and its stream has no terminal event.
func quotaChatProvider(p *config.Provider) string {
	switch p.Protocol {
	case "openai", "bedrock", "anthropic", "gemini", "cohere":
		return ""
	}
	return "unsupported_provider"
}

// quotaNativeReasoningBound says the chat target's own output limit counts
// reasoning: Anthropic (and Claude on Bedrock) refuse a thinking budget not
// below max_tokens, Gemini counts thoughts in maxOutputTokens, Converse
// counts every generated token in maxTokens, and the Responses API counts
// reasoning in max_output_tokens. Cohere's budget is added to the
// reservation instead.
// responsesAPI says the openai target is called with the Responses API.
func quotaNativeReasoningBound(p *config.Provider, responsesAPI bool) bool {
	switch p.Protocol {
	case "anthropic", "gemini", "bedrock", "cohere":
		return true
	}
	return p.Protocol == "openai" && responsesAPI
}

// quotaEmbeddingProvider says whether an embeddings target's usage can be
// measured: natively on the openai protocol, or through the adapters that
// read each provider call's own count (embeddingMeter): Bedrock Titan and
// Cohere families, Cohere v2 and Vertex AI.
func quotaEmbeddingProvider(p *config.Provider, t config.Target) bool {
	switch {
	case p.Protocol == "openai", p.Protocol == "cohere":
		return true
	case p.VertexGemini():
		return !vertexCharacterBilled(t.Model)
	case p.Protocol == "bedrock":
		return config.BedrockEmbeddingFamily(t.Model) != ""
	}
	return false
}

// vertexCharacterBilled says a Vertex AI embedding model bills per 1,000
// characters of input (text-embedding-*, text-multilingual-embedding-*,
// textembedding-gecko*), a unit no token count measures; only the
// token-priced gemini-embedding models fit a token rate.
func vertexCharacterBilled(model string) bool {
	return !strings.HasPrefix(model, "gemini-embedding")
}

// embeddingMeter adds up the billed input tokens of the provider calls an
// embeddings adapter makes for one request (a list may take several). Every
// call must report its count; one call without it proves nothing.
type embeddingMeter struct {
	mu      sync.Mutex
	tokens  int64
	missing bool
}

func (e *embeddingMeter) add(n int64, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !ok || n < 0 || n > 100_000_000 {
		e.missing = true
		return
	}
	e.tokens += n
}

// prove hands the total to the meter once every call succeeded.
func (e *embeddingMeter) prove(m *providerMeter) {
	if m == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	m.prove(m.pinned, config.QuotaTokens{Input: e.tokens}, !e.missing)
}

// cohereBilledInput reads an /embed answer's billed units: input tokens,
// and no other billed unit (images bill apart).
func cohereBilledInput(raw []byte) (int64, bool) {
	body, err := quotaJSONObject(raw)
	meta, _ := body["meta"].(map[string]any)
	billed, ok := meta["billed_units"].(map[string]any)
	if err != nil || !ok {
		return 0, false
	}
	n, ok := quotaCount(billed["input_tokens"])
	for k, v := range billed {
		if k != "input_tokens" && nonzeroValuationDetail(v) {
			return 0, false
		}
	}
	return n, ok
}

// quotaNativeStreamUsage says the provider's stream always ends with its
// usage, so the client need not ask for a usage chunk: the adapter reads
// the native usage whatever the client asked for.
func quotaNativeStreamUsage(p *config.Provider, responsesAPI bool) bool {
	switch p.Protocol {
	case "bedrock", "anthropic", "gemini", "cohere":
		return true
	}
	return p.Protocol == "openai" && responsesAPI
}

// Bedrock Converse names no model in its answer: the model is the one in
// the request path, which the call cannot change, so the meter proves the
// requested ID. A guardrail intervention, a latency-optimized or
// non-default service tier, or a one-hour cache write bills apart.

func bedrockStopReason(v any) bool {
	switch v {
	case "end_turn", "tool_use", "max_tokens", "stop_sequence", "content_filtered", "model_context_window_exceeded":
		return true
	}
	return false
}

// bedrockUsage reads a Converse usage block: inputTokens excludes the
// cache reads and writes, reported next to it.
func bedrockUsage(value any) (config.QuotaTokens, bool) {
	var t config.QuotaTokens
	usage, ok := value.(map[string]any)
	if !ok {
		return t, false
	}
	var input, read, write, detailed5m int64
	if input, ok = quotaCount(usage["inputTokens"]); !ok {
		return t, false
	}
	if t.Output, ok = quotaCount(usage["outputTokens"]); !ok {
		return t, false
	}
	for k, v := range usage {
		switch k {
		case "inputTokens", "outputTokens", "totalTokens":
		case "cacheReadInputTokens", "cacheWriteInputTokens":
			n, ok := quotaCount(v)
			if !ok {
				return t, false
			}
			if k == "cacheReadInputTokens" {
				read = n
			} else {
				write = n
			}
		case "cacheDetails":
			// The writes by time to live: a one-hour write has its own price.
			details, ok := v.([]any)
			if !ok && v != nil {
				return t, false
			}
			for _, item := range details {
				detail, ok := item.(map[string]any)
				n, counted := quotaCount(detail["inputTokens"])
				if !ok || !counted || detail["ttl"] != "5m" && detail["ttl"] != "1h" {
					return t, false
				}
				if detail["ttl"] == "1h" {
					t.CacheWrite1h += n
				} else {
					detailed5m += n
				}
			}
		default:
			if nonzeroValuationDetail(v) {
				return t, false
			}
		}
	}
	if detailed5m+t.CacheWrite1h != write {
		// The details must account for every write: absent, empty or not
		// adding up, they leave the writes possibly one-hour writes, and
		// the split unproven.
		return t, false
	}
	t.Input, t.CacheRead, t.CacheWrite = input+read+write, read, write-t.CacheWrite1h
	if raw, exists := usage["totalTokens"]; exists {
		total, ok := quotaCount(raw)
		if !ok || total != t.Input+t.Output && total != input+t.Output {
			return t, false
		}
	}
	return t, t.Valid()
}

// bedrockExtras accepts the answer fields beside the usage that may carry a
// separate charge: a standard latency profile, the default service tier
// and no guardrail trace.
func bedrockExtras(body map[string]any) bool {
	for k, v := range body {
		switch k {
		case "output", "stopReason", "usage", "metrics", "additionalModelResponseFields":
		case "p":
			// ConverseStream pads every event with a random string so its
			// length leaks nothing; it carries no charge.
			if _, ok := v.(string); !ok {
				return false
			}
		case "trace":
			// A trace is a guardrail's assessment, billed by the guardrail.
			if v != nil {
				return false
			}
		case "performanceConfig":
			config, ok := v.(map[string]any)
			if v != nil && (!ok || !quotaKeys(config, "latency") || config["latency"] != "standard") {
				return false
			}
		case "serviceTier":
			tier, ok := v.(map[string]any)
			if v != nil && (!ok || !quotaKeys(tier, "type") || tier["type"] != "default") {
				return false
			}
		default:
			if nonzeroValuationDetail(v) {
				return false
			}
		}
	}
	return true
}

// bedrockMeasure reads a Converse answer.
func bedrockMeasure(m *providerMeter, raw []byte) {
	if m == nil {
		return
	}
	model := m.pinned
	body, err := quotaJSONObject(raw)
	if err != nil || !bedrockStopReason(body["stopReason"]) || !bedrockExtras(body) {
		m.prove(model, config.QuotaTokens{}, false)
		return
	}
	t, ok := bedrockUsage(body["usage"])
	m.prove(model, t, ok)
}

// bedrockStreamMeter follows a ConverseStream: messageStop proves the end
// of the answer, and the metadata event after it carries the usage.
type bedrockStreamMeter struct {
	stopped, measured, invalid bool
	tokens                     config.QuotaTokens
}

func (b *bedrockStreamMeter) event(kind string, payload []byte) {
	if b.invalid || kind != "messageStop" && kind != "metadata" {
		return
	}
	body, err := quotaJSONObject(payload)
	if err != nil {
		b.invalid = true
		return
	}
	if kind == "messageStop" {
		b.invalid = b.stopped || !bedrockStopReason(body["stopReason"])
		b.stopped = true
		return
	}
	t, ok := bedrockUsage(body["usage"])
	b.invalid = b.measured || !b.stopped || !ok || !bedrockExtras(body)
	b.tokens, b.measured = t, true
}

func (b *bedrockStreamMeter) prove(m *providerMeter) {
	if m != nil {
		m.prove(m.pinned, b.tokens, !b.invalid && b.stopped && b.measured)
	}
}

// anthropicMeasure reads a Messages answer of the chat adapter. Thinking
// bills as output; a server tool block bills per use.
func anthropicMeasure(m *providerMeter, raw []byte) {
	if m == nil {
		return
	}
	body, err := quotaJSONObject(raw)
	model, _ := body["model"].(string)
	blocks, _ := body["content"].([]any)
	var usage anthropicUsageMeter
	ok := err == nil && body["type"] == "message" && quotaMessagesFinish(body["stop_reason"]) && usage.apply(body["usage"], true)
	for _, block := range blocks {
		ok = ok && anthropicMeteredBlock(block)
	}
	t, valid := usage.tokens()
	m.prove(model, t, ok && valid)
}

func anthropicMeteredBlock(value any) bool {
	block, ok := value.(map[string]any)
	if !ok {
		return false
	}
	switch block["type"] {
	case "text", "thinking", "redacted_thinking", "tool_use":
		// Citations come from web search or documents the request did not send.
		return block["citations"] == nil
	}
	return false
}

// anthropicStreamMeter follows a Messages stream of the chat adapter.
type anthropicStreamMeter struct {
	usage                      anthropicUsageMeter
	model                      string
	started, finished, stopped bool
	invalid                    bool
}

func (a *anthropicStreamMeter) eventFull(data []byte) {
	if a.invalid {
		return
	}
	body, err := quotaJSONObject(data)
	if err != nil {
		a.invalid = true
		return
	}
	switch body["type"] {
	case "message_start":
		message, ok := body["message"].(map[string]any)
		a.model, _ = message["model"].(string)
		a.invalid = !ok || a.started || !a.usage.apply(message["usage"], true)
		a.started = true
	case "content_block_start":
		a.invalid = !a.started || !anthropicMeteredBlock(body["content_block"])
	case "message_delta":
		delta, ok := body["delta"].(map[string]any)
		a.invalid = !ok || !a.started || a.finished || !quotaMessagesFinish(delta["stop_reason"]) || !a.usage.apply(body["usage"], false)
		a.finished = true
	case "message_stop":
		a.invalid = !a.finished || a.stopped
		a.stopped = true
	case "error":
		a.invalid = true
	}
}

func (a *anthropicStreamMeter) prove(m *providerMeter) {
	t, ok := a.usage.tokens()
	m.prove(a.model, t, ok && !a.invalid && a.stopped)
}

// geminiMeter follows a generateContent answer, JSON or streamed: the last
// usageMetadata is the total, one candidate must finish, and a blocked
// prompt or grounding (billed per query) proves no token count.
type geminiMeter struct {
	images bool
	// media keeps the usage's media split, for the valuation alone.
	media                       bool
	model                       string
	tokens                      config.QuotaTokens
	finished, measured, invalid bool
	// tier is the tier the chunks name; two different ones prove neither.
	tier     string
	tierSeen bool
}

// Gemini sends usageMetadata on many chunks of a stream: before the
// finishing chunk it is a running count, so only usage on that chunk or
// after it is final (measured).

func (g *geminiMeter) chunkFull(raw []byte) {
	if g.invalid {
		return
	}
	body, err := quotaJSONObject(raw)
	model, _ := body["modelVersion"].(string)
	if err != nil || model == "" || g.model != "" && g.model != model || body["error"] != nil || nonzeroValuationDetail(body["promptFeedback"]) {
		g.invalid = true
		return
	}
	g.model = model
	if values, exists := body["candidates"]; exists {
		candidates, ok := values.([]any)
		if !ok || len(candidates) != 1 {
			g.invalid = true
			return
		}
		candidate, _ := candidates[0].(map[string]any)
		if candidate == nil || g.finished || nonzeroValuationDetail(candidate["groundingMetadata"]) || nonzeroValuationDetail(candidate["urlContextMetadata"]) {
			g.invalid = true
			return
		}
		if finish, exists := candidate["finishReason"]; exists && finish != "" && finish != "FINISH_REASON_UNSPECIFIED" {
			candidate = map[string]any{"finishReason": finish}
			g.invalid = !quotaGeminiCandidates([]any{candidate})
			g.finished = true
		}
	}
	if usage, exists := body["usageMetadata"]; exists {
		g.usage(usage)
	}
}

// usage records a chunk's usageMetadata.
func (g *geminiMeter) usage(usage any) {
	if !g.finished && geminiTierOnlyUsage(usage) {
		// Vertex AI names the serving tier alone on every chunk before
		// the last ({"trafficType": "ON_DEMAND_PRIORITY"}, measured
		// 2026-11-29; a review found the ON_DEMAND form): no count, so the
		// counts still have to come on the finishing chunk. Plain
		// on-demand traffic names no tier by itself and is skipped; any
		// other tier must agree with the rest of the stream.
		if geminiUnnamedTier(usage) {
			return
		}
		tier, _, _ := geminiUsageTier(usage)
		if g.tierSeen && tier != g.tier {
			g.invalid = true
			return
		}
		g.tier, g.tierSeen = tier, true
		return
	}
	t, ok := quotaGeminiUsage(usage, g.images)
	if g.media {
		t, ok = geminiUsageTokens(usage, g.images)
	}
	if !ok || t.Input < g.tokens.Input || t.Output < g.tokens.Output {
		g.invalid = true
		return
	}
	if tier, present, _ := geminiUsageTier(usage); present {
		if g.tierSeen && tier != g.tier {
			g.invalid = true
			return
		}
		g.tier, g.tierSeen = tier, true
	} else if g.tierSeen {
		t.ServiceTier = g.tier
	}
	g.tokens, g.measured = t, g.finished
}

func (g *geminiMeter) prove(m *providerMeter) {
	m.prove(g.model, g.tokens, !g.invalid && g.finished && g.measured)
}

// Cohere v2 names no model in its answer; like Bedrock, the meter proves
// the requested ID. Cohere bills billed_units, which leave out the prompt
// template its raw token counts (and their cached_tokens) include; search
// units or classifications bill apart.

func cohereFinishReason(v any) bool {
	switch v {
	case "COMPLETE", "STOP_SEQUENCE", "MAX_TOKENS", "TOOL_CALL", "ERROR_TOXIC", "ERROR_LIMIT":
		return true
	}
	return false
}

func cohereUsageTokens(value any) (config.QuotaTokens, bool) {
	var t config.QuotaTokens
	usage, ok := value.(map[string]any)
	if !ok || !quotaKeys(usage, "billed_units", "tokens", "cached_tokens") {
		return t, false
	}
	billed, ok := usage["billed_units"].(map[string]any)
	if !ok {
		return t, false
	}
	if t.Input, ok = quotaCount(billed["input_tokens"]); !ok {
		return t, false
	}
	if t.Output, ok = quotaCount(billed["output_tokens"]); !ok {
		return t, false
	}
	for k, v := range billed {
		if k != "input_tokens" && k != "output_tokens" && nonzeroValuationDetail(v) {
			return t, false
		}
	}
	return t, true
}

func cohereMeasure(m *providerMeter, raw []byte) {
	if m == nil {
		return
	}
	model := m.pinned
	body, err := quotaJSONObject(raw)
	t, ok := cohereUsageTokens(body["usage"])
	m.prove(model, t, err == nil && ok && cohereFinishReason(body["finish_reason"]))
}

// cohereStreamMeter reads the usage of message-end.
type cohereStreamMeter struct {
	tokens         config.QuotaTokens
	ended, invalid bool
}

func (c *cohereStreamMeter) event(data []byte) {
	if c.invalid {
		return
	}
	body, err := quotaJSONObject(data)
	if err != nil {
		c.invalid = true
		return
	}
	if body["type"] != "message-end" {
		return
	}
	delta, _ := body["delta"].(map[string]any)
	t, ok := cohereUsageTokens(delta["usage"])
	c.invalid = c.ended || !ok || !cohereFinishReason(delta["finish_reason"])
	c.tokens, c.ended = t, true
}

func (c *cohereStreamMeter) prove(m *providerMeter) {
	if m != nil {
		m.prove(m.pinned, c.tokens, !c.invalid && c.ended)
	}
}

// quotaResponsesUsage reads a Responses API usage: input_tokens includes
// the cache reads; reasoning is part of the output only when the total
// says so.
func quotaResponsesUsage(value any) (config.QuotaTokens, bool) {
	var t config.QuotaTokens
	usage, ok := value.(map[string]any)
	if !ok {
		return t, false
	}
	if t.Input, ok = quotaCount(usage["input_tokens"]); !ok {
		return t, false
	}
	if t.Output, ok = quotaCount(usage["output_tokens"]); !ok {
		return t, false
	}
	total, ok := quotaCount(usage["total_tokens"])
	if !ok || total != t.Input+t.Output {
		return t, false
	}
	for k, v := range usage {
		switch k {
		case "input_tokens", "output_tokens", "total_tokens":
		case "input_tokens_details":
			details, ok := v.(map[string]any)
			if v != nil && !ok {
				return t, false
			}
			for name, n := range details {
				if name == "cached_tokens" {
					if t.CacheRead, ok = quotaCount(n); !ok && n != nil {
						return t, false
					}
				} else if nonzeroValuationDetail(n) {
					return t, false
				}
			}
		case "output_tokens_details":
			details, ok := v.(map[string]any)
			if v != nil && !ok {
				return t, false
			}
			for name, n := range details {
				if name == "reasoning_tokens" {
					if r, ok := quotaCount(n); !ok && n != nil || r > t.Output {
						return t, false
					}
				} else if nonzeroValuationDetail(n) {
					return t, false
				}
			}
		default:
			if nonzeroValuationDetail(v) {
				return t, false
			}
		}
	}
	return t, t.Valid()
}

// quotaResponsesObject reads a terminal Responses API response: completed,
// or incomplete for its output limit or a content filter; only messages,
// reasoning and function calls in the output (a hosted tool call bills per
// use), a bounded service tier (it selects the price) and an
// approved model.
func quotaResponsesObject(value any) (string, config.QuotaTokens, bool) {
	var none config.QuotaTokens
	response, ok := value.(map[string]any)
	if !ok || response["object"] != "response" || response["error"] != nil {
		return "", none, false
	}
	switch response["status"] {
	case "completed":
	case "incomplete":
		details, _ := response["incomplete_details"].(map[string]any)
		if reason := details["reason"]; reason != "max_output_tokens" && reason != "content_filter" {
			return "", none, false
		}
	default:
		return "", none, false
	}
	// The tier that served the response selects the price.
	tier, _, tierOK := reportedServiceTier(response)
	if !tierOK {
		return "", none, false
	}
	items, ok := response["output"].([]any)
	if !ok {
		return "", none, false
	}
	for _, item := range items {
		output, ok := item.(map[string]any)
		if !ok {
			return "", none, false
		}
		switch output["type"] {
		case "message", "reasoning", "function_call":
		case "image_generation_call":
			// The image tool's call: its cost is the image model's
			// usage in tool_usage, read below.
			continue
		default:
			return "", none, false
		}
		if content, ok := output["content"].([]any); ok {
			for _, part := range content {
				p, _ := part.(map[string]any)
				if annotations, ok := p["annotations"].([]any); ok && len(annotations) > 0 {
					// Citations come from hosted search.
					return "", none, false
				}
			}
		}
	}
	model, _ := response["model"].(string)
	t, ok := quotaResponsesUsage(response["usage"])
	t.ServiceTier = tier
	part, partOK := responsesImageToolPart(response)
	if part != nil {
		t.Parts = &config.QuotaModelParts{List: []config.QuotaModelPart{*part}}
	}
	return model, t, ok && partOK
}

func responsesMeasure(m *providerMeter, raw []byte) {
	if m == nil {
		return
	}
	body, err := quotaJSONObject(raw)
	if err != nil {
		m.prove("", config.QuotaTokens{}, false)
		return
	}
	model, t, ok := quotaResponsesObject(body)
	m.prove(model, t, ok)
}

// responsesStreamMeter follows a Responses API stream: the model of
// response.created must stay the model of the single terminal event.
type responsesStreamMeter struct {
	model, id        string
	tokens           config.QuotaTokens
	terminal, failed bool
}

func (r *responsesStreamMeter) eventFull(data []byte) {
	if r.failed {
		return
	}
	body, err := quotaJSONObject(data)
	if err != nil {
		r.failed = true
		return
	}
	kind, _ := body["type"].(string)
	response, _ := body["response"].(map[string]any)
	switch kind {
	case "response.created", "response.in_progress":
		model, _ := response["model"].(string)
		id, _ := response["id"].(string)
		r.failed = r.terminal || model == "" || r.model != "" && r.model != model || r.id != "" && r.id != id
		r.model, r.id = model, id
	case "response.completed", "response.incomplete":
		model, t, ok := quotaResponsesObject(response)
		id, _ := response["id"].(string)
		r.failed = r.terminal || !ok || r.model != "" && model != r.model || r.id != "" && id != r.id
		r.model, r.tokens, r.terminal = model, t, true
	case "response.failed", "error":
		r.failed = true
	default:
		r.failed = r.terminal
	}
}

func (r *responsesStreamMeter) prove(m *providerMeter) {
	m.prove(r.model, r.tokens, !r.failed && r.terminal)
}

// adoptMeterTier names, in the request log, the tier a translated answer
// was served at when only the adapter's meter read it (Gemini on
// Vertex AI reports ON_DEMAND_PRIORITY in usageMetadata.trafficType, and
// the OpenAI-shaped answer the client gets carries no service_tier). Only
// a non-standard tier the meter proved is adopted; a tier the answer
// itself named is kept.
func (u *usageState) adoptMeterTier() {
	if u == nil || u.serviceTier != "" || u.meter == nil {
		return
	}
	if _, tokens, ok := u.meter.result(); ok && !config.StandardServiceTier(tokens.ServiceTier) {
		u.serviceTier = tokens.ServiceTier
	}
}
