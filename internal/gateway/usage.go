package gateway

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// usageCapture keeps a bounded, reduced copy of a buffered response (its
// skeleton: answer_skeleton.go). Payloads are never persisted or logged;
// this is used only to extract provider counters.
type usageCapture struct {
	body          []byte
	rawTextSource []byte
	estimateText  bool
	skeleton      answerSkeleton
	// tail keeps the last usageTailBytes of an embeddings answer, whose usage
	// follows every vector, for an answer whose skeleton still passes the
	// bound (Vertex AI gemini-embedding-001, 2026-11-29).
	tail      []byte
	truncated bool
	// images counts the images of an Images API answer as it streams past,
	// and prices a streamed generation by its final event.
	images *imageCounter
}

const usageTailBytes = 4 << 10

// usageCaptureLimit bounds the reduced copy. An answer's length no longer
// decides whether it fits: long text, base64 and vectors are
// dropped before the bound applies, so only an answer with megabytes of
// structure (about a thousand scored Decisions answers fit)
// passes it, and then stays unknown, never zero.
const usageCaptureLimit = 4 << 20

func newUsageCapture(state *usageState) *usageCapture {
	c := &usageCapture{estimateText: state != nil && state.valuation != nil}
	if state != nil && state.operation == "embeddings" {
		c.tail = make([]byte, 0, 2*usageTailBytes)
	}
	if state != nil && imageOperation(state.operation) {
		c.images = &imageCounter{}
	}
	return c
}

func (c *usageCapture) Write(p []byte) (int, error) {
	if c.estimateText {
		c.rawTextSource = append(c.rawTextSource, p[:min(len(p), valuationTextLimit-len(c.rawTextSource))]...)
	}
	if c.images != nil {
		c.images.write(p)
	}
	if c.tail != nil {
		if len(p) >= usageTailBytes {
			c.tail = append(c.tail[:0], p[len(p)-usageTailBytes:]...)
		} else {
			if len(c.tail)+len(p) > cap(c.tail) {
				keep := usageTailBytes - len(p)
				c.tail = append(c.tail[:0], c.tail[len(c.tail)-keep:]...)
			}
			c.tail = append(c.tail, p...)
		}
	}
	// Reduced in pieces, so one large write cannot grow the copy far past
	// its bound before it is cut.
	for rest := p; len(rest) > 0 && !c.truncated; {
		n := min(len(rest), 32<<10)
		c.body = c.skeleton.reduce(slices.Grow(c.body, n), rest[:n])
		rest = rest[n:]
		if len(c.body) > usageCaptureLimit {
			c.body, c.truncated = c.body[:usageCaptureLimit], true
		}
	}
	return len(p), nil
}

func (c *usageCapture) parse(state *usageState) {
	observeQuotaResponse(state, c.body)
	markValuationResponse(state, c.body)
	if state != nil && state.valuation != nil && state.valuation.tokens == nil {
		state.valuation.outputText = valuationText(nil, c.rawTextSource)
	}
	if state == nil {
		return
	}
	if !state.skipGenAI {
		state.genai.observeBody(c.body)
	}
	state.countAnswerTools(c.body)
	var response struct {
		Usage       usageMember `json:"usage"`
		ServiceTier any         `json:"service_tier"`
	}
	if json.Unmarshal(c.body, &response) != nil {
		usage, ok := c.tailUsage()
		if !ok || response.Usage.UnmarshalJSON(usage) != nil {
			return
		}
	}
	if tier, _, ok := reportedServiceTier(map[string]any{"service_tier": response.ServiceTier}); ok {
		state.serviceTier = tier
	}
	counters := response.Usage.counters
	state.cachedInput = cachedInputTokens(response.Usage.raw)
	state.reasoningTokens, state.cacheWriteTokens = detailTokens(response.Usage.raw)
	state.inputTokens, state.outputTokens = counters.PromptTokens, counters.CompletionTokens
	if state.inputTokens == nil {
		state.inputTokens = counters.InputTokens
	}
	if state.outputTokens == nil {
		state.outputTokens = counters.OutputTokens
	}
	if state.outputTokens == nil && state.inputTokens != nil && state.operation == "embeddings" {
		// An embedding answer reports its input (prompt_tokens and
		// total_tokens) and has no output tokens: zero, measured.
		zero := int64(0)
		state.outputTokens = &zero
	}
	if state.inputTokens == nil && (state.operation == "gemini_decisions" || state.operation == "interactions") && len(response.Usage.raw) > 0 {
		// The Decisions and Interactions APIs name their counters
		// total_*_tokens.
		var totals struct {
			Input    *int64 `json:"total_input_tokens"`
			Output   *int64 `json:"total_output_tokens"`
			Cached   *int64 `json:"total_cached_tokens"`
			Thoughts *int64 `json:"total_thought_tokens"`
		}
		if json.Unmarshal(response.Usage.raw, &totals) == nil {
			state.inputTokens, state.outputTokens = totals.Input, totals.Output
			if state.operation == "interactions" {
				state.cachedInput, state.reasoningTokens = nonNegative(totals.Cached), nonNegative(totals.Thoughts)
				if tier, present, ok := interactionTier(response.ServiceTier); present && ok {
					state.serviceTier = tier
				}
			}
		}
	}
}

// usageMember decodes an answer's "usage" member in the one pass over the
// answer that used to take two (typed counters, then the raw member for
// the cache counters), with the same result on every input: the counters
// of repeated members merge, as decoding into one struct merges them, and
// raw is the last member, as a second pass into a raw message kept it. An
// error in the counters fails the whole decode, as it did.
type usageMember struct {
	counters struct {
		PromptTokens     *int64 `json:"prompt_tokens"`
		CompletionTokens *int64 `json:"completion_tokens"`
		InputTokens      *int64 `json:"input_tokens"`
		OutputTokens     *int64 `json:"output_tokens"`
	}
	raw json.RawMessage
}

// tailUsage reads the usage member of an embeddings answer longer than the
// captured prefix from its tail: the last "usage" key, followed by an
// object. Vectors are numbers or base64 text, which hold no quote, so that
// key cannot come from inside them.
func (c *usageCapture) tailUsage() (json.RawMessage, bool) {
	if !c.truncated || c.tail == nil {
		return nil, false
	}
	at := bytes.LastIndex(c.tail, []byte(`"usage"`))
	if at < 0 {
		return nil, false
	}
	rest := bytes.TrimLeft(c.tail[at+len(`"usage"`):], " \t\r\n")
	if len(rest) == 0 || rest[0] != ':' {
		return nil, false
	}
	var usage json.RawMessage
	if json.NewDecoder(bytes.NewReader(rest[1:])).Decode(&usage) != nil || len(usage) == 0 || usage[0] != '{' {
		return nil, false
	}
	return usage, true
}

func (u *usageMember) UnmarshalJSON(b []byte) error {
	u.raw = append(u.raw[:0], b...)
	return json.Unmarshal(b, &u.counters)
}

func (c *usageCapture) parseGemini(state *usageState) {
	observeQuotaResponse(state, c.body)
	markValuationResponse(state, c.body)
	if state != nil && state.valuation != nil && state.valuation.tokens == nil {
		state.valuation.outputText = valuationText(nil, c.rawTextSource)
	}
	if state == nil {
		return
	}
	if !state.skipGenAI {
		state.genai.observeBody(c.body)
	}
	state.countAnswerTools(c.body)
	var response struct {
		Usage struct {
			PromptTokens     *int64 `json:"promptTokenCount"`
			CandidatesTokens *int64 `json:"candidatesTokenCount"`
			CachedTokens     *int64 `json:"cachedContentTokenCount"`
			ThoughtsTokens   *int64 `json:"thoughtsTokenCount"`
			ServiceTier      any    `json:"serviceTier"`
			TrafficType      any    `json:"trafficType"`
		} `json:"usageMetadata"`
	}
	if json.Unmarshal(c.body, &response) == nil {
		state.inputTokens, state.outputTokens = response.Usage.PromptTokens, response.Usage.CandidatesTokens
		state.cachedInput = nonNegative(response.Usage.CachedTokens)
		state.reasoningTokens = nonNegative(response.Usage.ThoughtsTokens)
		// The tier the answer reports, for the request log.
		usage := map[string]any{}
		for field, value := range map[string]any{"serviceTier": response.Usage.ServiceTier, "trafficType": response.Usage.TrafficType} {
			if value != nil {
				usage[field] = value
			}
		}
		if tier, ok := geminiServiceTier(usage); ok {
			state.serviceTier = tier
			t := config.QuotaTokens{ServiceTier: tier}
			if state.geminiHeader.apply(&t, usage) == "" {
				state.serviceTier = t.ServiceTier
			}
		}
	}
}

// cachedInputTokens reads the provider's prompt-cache reads from a usage
// object in the shapes the gateway forwards: OpenAI (prompt or input token
// details), Anthropic (cache_read_input_tokens) and Gemini
// (cachedContentTokenCount). Nil means the provider did not say.
func cachedInputTokens(raw json.RawMessage) *int64 {
	var u struct {
		CacheRead *int64 `json:"cache_read_input_tokens"`
		Gemini    *int64 `json:"cachedContentTokenCount"`
		Prompt    struct {
			Cached *int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
		Input struct {
			Cached *int64 `json:"cached_tokens"`
		} `json:"input_tokens_details"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &u) != nil {
		return nil
	}
	for _, v := range []*int64{u.Prompt.Cached, u.Input.Cached, u.CacheRead, u.Gemini} {
		if v := nonNegative(v); v != nil {
			return v
		}
	}
	return nil
}

// detailTokens reads the reasoning tokens (OpenAI Chat and Responses
// details, Gemini thoughtsTokenCount, the thinking_tokens of an Anthropic
// Messages answer) and the prompt-cache writes
// (Anthropic cache_creation_input_tokens, the canonical format's
// prompt_tokens_details.cache_creation_tokens that translated Claude answers
// carry, and the cache_write_tokens of OpenAI-compatible details) a
// usage object reports, for the request event. Nil means the
// provider did not say.
func detailTokens(raw json.RawMessage) (reasoning, cacheWrite *int64) {
	type promptDetails struct {
		CacheCreation *int64 `json:"cache_creation_tokens"`
		CacheWrite    *int64 `json:"cache_write_tokens"`
	}
	var u struct {
		CacheCreation *int64 `json:"cache_creation_input_tokens"`
		Thoughts      *int64 `json:"thoughtsTokenCount"`
		Completion    struct {
			Reasoning *int64 `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
		Output struct {
			Reasoning *int64 `json:"reasoning_tokens"`
			Thinking  *int64 `json:"thinking_tokens"`
		} `json:"output_tokens_details"`
		Prompt promptDetails `json:"prompt_tokens_details"`
		Input  promptDetails `json:"input_tokens_details"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &u) != nil {
		return nil, nil
	}
	// The first count above zero, or the first one given: a dialect names
	// one of them, and a zero beside another's count is not the answer.
	for _, v := range []*int64{u.Completion.Reasoning, u.Output.Reasoning, u.Output.Thinking, u.Thoughts} {
		if v := nonNegative(v); v != nil && (reasoning == nil || *v > 0) {
			reasoning = v
			if *v > 0 {
				break
			}
		}
	}
	for _, v := range []*int64{u.CacheCreation, u.Prompt.CacheCreation, u.Prompt.CacheWrite, u.Input.CacheWrite} {
		if v := nonNegative(v); v != nil {
			return reasoning, v
		}
	}
	return reasoning, nil
}

func nonNegative(v *int64) *int64 {
	if v == nil || *v < 0 {
		return nil
	}
	return v
}

// usageTokens reads the token counters of a stored answer, for the tokens a
// cache hit avoided.
func usageTokens(body []byte) (input, output *int64) {
	var response struct {
		Usage struct {
			PromptTokens     *int64 `json:"prompt_tokens"`
			CompletionTokens *int64 `json:"completion_tokens"`
			InputTokens      *int64 `json:"input_tokens"`
			OutputTokens     *int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(body, &response) != nil {
		return nil, nil
	}
	input, output = response.Usage.PromptTokens, response.Usage.CompletionTokens
	if input == nil {
		input = response.Usage.InputTokens
	}
	if output == nil {
		output = response.Usage.OutputTokens
	}
	return nonNegative(input), nonNegative(output)
}

// imageCounter counts the delivered images of an Images API answer without
// keeping it: each data item that carries a non-empty "url" or "b64_json"
// string. A JSON string cannot hold an unescaped quote, so the pattern never
// matches inside an image, a URL or a revised prompt.
type imageCounter struct {
	carry []byte
	n     int
	// events is set when the answer is server-sent events rather than one
	// JSON object; generated is the last count such a stream reported.
	started, events bool
	generated       *int
}

// imageItem is a key with the start of a non-empty string value. Its
// longest match is under imageCounterKeep bytes, so a match split across
// two writes is whole in carry+write and counted once, by the write it
// ends in.
var imageItem = lazyregexp.New(`"(?:b64_json|url)"[ \t\r\n]{0,8}:[ \t\r\n]{0,8}"[^"]`)

// generatedImages is the count a streamed Seedream generation reports in
// its image_generation.completed event. The digit run must be followed by
// another byte, so a count split across writes is read whole.
var generatedImages = lazyregexp.New(`"generated_images"[ \t\r\n]{0,8}:[ \t\r\n]{0,8}([0-9]{1,6})[^0-9]`)

const imageCounterKeep = 40

func (c *imageCounter) write(p []byte) {
	if !c.started {
		if trimmed := bytes.TrimLeft(p, " \t\r\n"); len(trimmed) > 0 {
			c.started, c.events = true, trimmed[0] != '{'
		}
	}
	buf := append(c.carry, p...)
	for _, m := range imageItem.Regexp().FindAllIndex(buf, -1) {
		if m[1] > len(c.carry) {
			c.n++
		}
	}
	if c.events {
		for _, m := range generatedImages.Regexp().FindAllSubmatchIndex(buf, -1) {
			if m[1] > len(c.carry) {
				n, _ := strconv.Atoi(string(buf[m[2]:m[3]]))
				c.generated = &n
			}
		}
	}
	if len(buf) > imageCounterKeep {
		buf = buf[len(buf)-imageCounterKeep:]
	}
	c.carry = append(c.carry[:0], buf...)
}

// mediaUnits are the priced units of the answer: images or transcribed
// seconds. A complete capture is parsed; an Images answer past the capture
// bound is counted from the stream. A streamed generation (server-sent
// events) is priced by the count its final event reports, never by its
// image events: a provider may send several partial images per image.
func (c *usageCapture) mediaUnits(capability string) *string {
	if c.images != nil && c.images.events {
		if c.images.generated == nil || *c.images.generated == 0 {
			return nil
		}
		s := strconv.Itoa(*c.images.generated)
		return &s
	}
	if !c.truncated || c.images == nil {
		return mediaUnitsOf(capability, c.body)
	}
	if c.images.n == 0 {
		return nil
	}
	s := strconv.Itoa(c.images.n)
	return &s
}
