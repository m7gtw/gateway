package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// These bounds affect observation only. Every received byte is still forwarded.
const (
	streamUsageMaxEventBytes    = 256 << 10
	streamUsageMaxObservedBytes = 32 << 20
	streamUsageMaxEvents        = 100000
)

// streamUsageResult contains provider-reported counters, never estimates. A
// reported terminal response may itself be incomplete/failed (e.g. token cap).
// Status describes measurement, not the cause or HTTP success of a generation.
type streamUsageResult struct {
	Status       string `json:"status"`
	Profile      string `json:"profile"`
	Termination  string `json:"termination,omitempty"`
	InputTokens  *int64 `json:"input_tokens,omitempty"`
	OutputTokens *int64 `json:"output_tokens,omitempty"`
	// CachedInputTokens are the provider's prompt-cache reads.
	CachedInputTokens *int64 `json:"cached_input_tokens,omitempty"`
	// ServiceTier is the tier the stream reported serving it.
	ServiceTier string `json:"service_tier,omitempty"`
	// readErr is the provider read error behind a read_error termination.
	readErr error
	// clientGone is set when the client left before the stream's end and
	// the rest was read without writing it: the measurement may be
	// reported while the delivery still failed. drained is how many provider
	// bytes were read after the client left.
	clientGone bool
	drained    int64
	// reasoning and cacheWrite feed the request event only; they
	// are not part of the serialized result.
	reasoning, cacheWrite *int64
	// genai is the identity and finish reasons the events reported,
	// kept whatever the measurement status.
	genai genAIResponse
	// toolCalls are the tool calls the answer made (query_tool_fields);
	// nil when they were not counted.
	toolCalls *int
}

// copyStreamWithUsage forwards before observing, has no reader goroutine or
// read-ahead queue, and retains at most one bounded SSE event. The caller owns
// src.Close and the transport context; cancellation unblocks a network read via
// that context. A writer failure stops reading immediately, unless the
// stream may be settled after its client left (stream_drain.go): the rest is
// then read, observed and never written.
func copyStreamWithUsage(ctx context.Context, w http.ResponseWriter, src io.Reader, profile string, valuation *valuationAttempt, quota ...*quotaRequest) streamUsageResult {
	return copyStreamFiltered(ctx, w, src, profile, valuation, nil, quota...)
}

// copyStreamFiltered is copyStreamWithUsage with an optional filter of
// the injected usage. The observer always reads the provider's
// bytes; the client receives what the filter lets through, one complete
// event at a time, so the filter holds at most the event being received.
func copyStreamFiltered(ctx context.Context, w http.ResponseWriter, src io.Reader, profile string, valuation *valuationAttempt, filter streamFilter, quota ...*quotaRequest) streamUsageResult {
	observer := newStreamUsageObserver(profile)
	observer.envelope = codeAssistEnvelope(ctx)
	if u, _ := ctx.Value(usageContextKey{}).(*usageState); u != nil {
		observer.tools.on = u.tools.count
	}
	observer.valuation = valuation
	// A translated answer is measured by its adapter (providerMeter), not
	// from the canonical chunks that name the alias.
	if len(quota) > 0 && quota[0] != nil && quota[0].meter == nil {
		observer.quota = &quotaStreamObservation{request: quota[0]}
		quota[0].stream = observer.quota
	}
	pooled := copyBuffers.Get().(*[]byte)
	defer copyBuffers.Put(pooled)
	buffer := *pooled
	stall := newWriteStall(w, ctx)
	// With stream_settle_on_disconnect, a stream that is measured for
	// a reservation or a valuation is read to its end after its client left.
	// linger is nil without the flag, and nothing below changes.
	var reserved *quotaRequest
	if len(quota) > 0 {
		reserved = quota[0]
	}
	var linger *clientLinger
	if l := clientLingerFrom(ctx); l != nil {
		// Measured here, or by the adapter that translates it (its meter):
		// the same test the provider call was armed with. A stream nobody
		// measures gives the context up, and the client's disconnect ends it.
		if (reserved != nil || valuation != nil || streamMeasured(ctx)) && l.arm() {
			linger = l
		}
		defer l.disarm()
	}
	draining := false
	var drained int64
	drainLimit := streamDrainLimit(reserved)
	// abandoned ends a drain that could not reach the provider's end: the
	// delivery failed and nothing was measured, so the reservation is held.
	abandoned := func() streamUsageResult {
		result := observer.finish("client_write_error")
		result.clientGone, result.drained = true, drained
		return result
	}
	// end delivers what the filter still holds (only an event the provider
	// never finished) before the stream's outcome is decided: bytes that
	// cannot reach the client are a failed delivery, as they would have
	// been without the filter. After a cancellation nothing is written: the
	// filter never holds a complete event, so a terminal event the observer
	// saw already reached the client.
	end := func(interruption string) streamUsageResult {
		if filter != nil {
			// A filter holding the final usage event learns the
			// measured end first, from a copy: the observer's own finish
			// below stays the only one that changes state.
			if settler, ok := filter.(streamSettler); ok && interruption == "" && settler.awaitsEnd() {
				settler.settle(observer.preview())
			}
			if tail := filter.flush(); len(tail) > 0 {
				// An ingress translator that took the tail (a guardrail's
				// error event) as its stream's end answers that it
				// stopped: the client got that end in its dialect.
				if written, err := stall.write(w, tail); (err != nil || written != len(tail)) && !errors.Is(err, errTranslationStopped) {
					noteTimeout(ctx, err)
					return observer.finish("client_write_error")
				}
			}
		}
		return observer.finish(interruption)
	}
	// drainedEnd is the end of a stream read past its client: the provider's
	// end is measured as usual, and the delivery is still a failed one.
	drainedEnd := func() streamUsageResult {
		result := observer.finish("")
		result.clientGone, result.drained = true, drained
		return result
	}
	for {
		if ctx.Err() != nil {
			if draining {
				// A clock or the emergency stop ended the read.
				if observer.terminal {
					return drainedEnd()
				}
				return abandoned()
			}
			if observer.terminal {
				// A filter holding the final events still
				// delivers them; a failed write is a failed delivery.
				if settler, ok := filter.(streamSettler); ok && settler.awaitsEnd() {
					return end("")
				}
				return observer.finish("")
			}
			result := observer.finish("cancelled")
			result.readErr = context.Cause(ctx)
			return result
		}
		if !draining && linger.clientLeft() {
			draining = true
		}
		n, readErr := src.Read(buffer)
		if n > 0 {
			if !draining && linger.clientLeft() {
				draining = true
			}
			if !draining {
				out := buffer[:n]
				if filter != nil {
					out = filter.feed(out)
				}
				if len(out) > 0 {
					written, writeErr := stall.write(w, out)
					noteTimeout(ctx, writeErr)
					if writeErr != nil || written != len(out) {
						if linger == nil || ctx.Err() != nil {
							return observer.finish("client_write_error")
						}
						// The client is gone or stopped reading: stop
						// writing and read the provider to its end.
						draining = true
					}
				}
			}
			observer.write(buffer[:n])
			if draining {
				drained += int64(n)
				if drained > drainLimit || observer.status != "" {
					// Past the reservation's bound, or nothing left to
					// measure: stop paying attention to this stream.
					return abandoned()
				}
			}
		}
		if ctx.Err() != nil {
			if draining {
				if observer.terminal {
					return drainedEnd()
				}
				return abandoned()
			}
			if observer.terminal {
				// A filter holding the final events still
				// delivers them; a failed write is a failed delivery.
				if settler, ok := filter.(streamSettler); ok && settler.awaitsEnd() {
					return end("")
				}
				return observer.finish("")
			}
			result := observer.finish("cancelled")
			result.readErr = context.Cause(ctx)
			return result
		}
		if readErr != nil {
			if draining {
				// As for a delivered stream: the provider's end, or a clock
				// that won after the terminal event; any other read error
				// proves no end.
				if readErr == io.EOF || observer.terminal && winningClock(readErr) != nil {
					return drainedEnd()
				}
				return abandoned()
			}
			if readErr == io.EOF {
				return end("")
			}
			if observer.terminal && winningClock(readErr) != nil {
				return end("")
			}
			result := end("read_error")
			if result.Status == "read_error" {
				result.readErr = readErr
			}
			return result
		}
	}
}

// preview is what finish("") would report, computed on copies: the
// observer, its valuation and its quota observation are left as they are.
func (o *streamUsageObserver) preview() (streamUsageResult, *valuationAttempt) {
	shadow := *o
	shadow.quota = nil
	var valuation *valuationAttempt
	if o.valuation != nil {
		copied := *o.valuation
		valuation = &copied
		shadow.valuation = valuation
	}
	return shadow.finish(""), valuation
}

type streamUsageObserver struct {
	quota *quotaStreamObservation
	// valuation, when the stream is valued, records why an event leaves
	// the text profile: a priced category, a hosted tool or a
	// response model other than the rate's.
	valuation                    *valuationAttempt
	profile, status, termination string
	// envelope: each event wraps the profile's event in a Code Assist
	// envelope, opened before it is read (codeAssistInner).
	envelope                     bool
	line, data                   []byte
	event                        string
	firstLine, afterCR, hasData  bool
	observed, events             int
	terminal, seenStart          bool
	input, output                *int64
	cached                       *int64
	reasoningTokens, writeTokens *int64
	messageID                    string
	geminiSeen, geminiFinished   [64]bool
	geminiBlocked                bool
	// geminiFinal says the last usage came on or after the finishing chunk
	// (or after a blocked prompt): before it, usage is a running count.
	geminiFinal bool
	// valuedGeminiFinished says the valuation saw the finishing chunk.
	valuedGeminiFinished bool
	// cacheRead and cacheWrite record that the stream reported the prompt
	// cache counters a published cache price requires, zero included.
	cacheRead, cacheWrite bool
	// valued is the stream's usage split by category, for the valuation;
	// valuedAnthropic accumulates a Messages stream's usage.
	valued          *config.QuotaTokens
	valuedAnthropic anthropicUsageMeter
	// tier is the service tier the stream's events report: every
	// chat chunk, and a Responses stream's terminal response. Two
	// different tiers in one stream prove neither.
	tier                string
	tierSeen, tierClash bool
	genai               genAIResponse
	// tools counts the answer's tool calls (query_tool_fields).
	tools toolCallCounter
	// media empties the inline media blobs of a Gemini stream as it is
	// observed, so an event with a generated image fits the event bound
	// and its usage is read.
	media *geminiSSEReducer
	// skeleton cuts the long texts and number lists of every event as it
	// is observed, so an event is measured whatever its length.
	skeleton         answerSSESkeleton
	rawValuationLine []byte
}

// noteGeminiTier records the tier a Gemini usage names, when it names one:
// every chunk of a stream carries its usage, and two chunks
// that name different tiers prove neither price (service_tier_conflict).
func (o *streamUsageObserver) noteGeminiTier(usage any, valid bool) {
	if !valid {
		return
	}
	if tier, present, _ := geminiUsageTier(usage); present {
		o.noteTier(tier)
	}
}

// noteTier records the tier one event reports.
func (o *streamUsageObserver) noteTier(tier string) {
	if o.tierSeen && o.tier != tier {
		o.tierClash = true
	}
	o.tier, o.tierSeen = tier, true
}

// valueEvent checks one stream event the way markValuationResponse checks
// a JSON answer: the walker over every field, the response model against
// the frozen rate, and the cache counters a cache price requires.
func (o *streamUsageObserver) valueEvent(data []byte) {
	v := o.valuation
	if v == nil || v.reason != "" || len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) || v.rate != nil && (store.MediaUnits[v.rate.Unit] || v.rate.Unit == store.ImageTokenUnit) {
		return
	}
	// Most events of an answer are text deltas, proven from their bytes
	// without building the tree below.
	if o.valueInertEvent(data) {
		return
	}
	o.valueDecodedEvent(data)
}

// valueDecodedEvent is valueEvent over the decoded event, for every event
// valueInertEvent does not prove.
func (o *streamUsageObserver) valueDecodedEvent(data []byte) {
	v := o.valuation
	var event any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&event) != nil {
		v.reason = "response_profile_unavailable"
		return
	}
	object, _ := event.(map[string]any)
	// A Messages stream names its model and first usage inside message,
	// a Responses stream inside response.
	inner, _ := object["message"].(map[string]any)
	response, _ := object["response"].(map[string]any)
	if o.profile == "interactions" {
		response, _ = object["interaction"].(map[string]any)
	}
	for _, body := range []map[string]any{object, inner, response} {
		if body == nil || v.rate == nil && !v.revalueEnabled {
			continue
		}
		for _, field := range []string{"model", "modelVersion"} {
			if actual, ok := body[field].(string); ok && actual != "" && !v.acceptModel(actual) {
				v.reason = "response_model_mismatch"
				return
			}
		}
		if v.rate != nil || v.revalueEnabled {
			read, write := valuationCacheCounters(body)
			o.cacheRead, o.cacheWrite = o.cacheRead || read, o.cacheWrite || write
			v.cacheReadReported, v.cacheWriteReported = o.cacheRead, o.cacheWrite
		}
	}
	nodes := 0
	answer := v.takeGeminiOutputMedia(o.profile, valuationAnswer(o.valuedEvent(object, event)))
	// An event whose usage cannot be valued (a Gemini flex or provisioned
	// tier, an image modality, an inconsistent total...) leaves the attempt
	// unknown. The walk below still names a more specific reason it finds,
	// but must not clear this one, or an earlier running count would
	// become the measurement.
	unresolved := v.reason
	defer func() {
		if v.reason == "" {
			v.reason = unresolved
		}
	}()
	if o.profile == "responses" {
		// A Responses event carries the tier inside its response.
		if wrapper, ok := answer.(map[string]any); ok {
			if inner, ok := wrapper["response"].(map[string]any); ok {
				rest, _, _, tierOK := takeServiceTier(o.profile, inner)
				if !tierOK {
					v.reason = "billing_tier_unresolved"
					return
				}
				wrapper = maps.Clone(wrapper)
				wrapper["response"] = rest
				answer = wrapper
			}
		}
	} else {
		rest, _, _, tierOK := takeServiceTier(o.profile, answer)
		if !tierOK {
			v.reason = "billing_tier_unresolved"
			return
		}
		answer = rest
	}
	if o.profile == "messages" {
		answer = valuationMessagesThinking(answer, false)
	}
	// A priced tool model's blocks and events are valued from its usage;
	// an event that is wholly its own has nothing else to walk.
	if answer = valuationWithoutToolModels(o.profile, answer); answer == nil {
		return
	}
	v.reason = valuationProfileValue(answer, 0, &nodes, true)
}

// valuedEvent takes the usage out of a stream event into the valuation's
// measurement (a running count keeps being replaced; the stream's own
// termination says when it is final) and returns the rest to walk.
func (o *streamUsageObserver) valuedEvent(object map[string]any, event any) any {
	v := o.valuation
	if object == nil {
		return event
	}
	rest := maps.Clone(object)
	var tokens config.QuotaTokens
	ok, found := true, false
	switch o.profile {
	case "chat":
		if usage := object["usage"]; usage != nil {
			delete(rest, "usage")
			tokens, ok = quotaOpenAIUsage(usage, false, v.images)
			found = true
		}
	case "generate_content":
		finishes := geminiChunkFinishes(object)
		if usage, exists := object["usageMetadata"]; exists && !finishes && !o.valuedGeminiFinished && geminiTierOnlyUsage(usage) {
			// The tier alone, on a chunk before the finish: noted,
			// and the measurement still waits for the chunk that carries
			// the counts. On the finishing chunk, or after it, it stays
			// unresolved, as the budget measurement refuses it.
			delete(rest, "usageMetadata")
			o.noteGeminiTier(usage, !geminiUnnamedTier(usage))
		} else if exists {
			delete(rest, "usageMetadata")
			tokens, ok = geminiUsageTokens(usage, v.images)
			found = true
			o.noteGeminiTier(usage, ok)
		}
		o.valuedGeminiFinished = o.valuedGeminiFinished || finishes
	case "messages":
		message, _ := object["message"].(map[string]any)
		applied := false
		switch {
		case object["type"] == "message_start" && message != nil:
			inner := maps.Clone(message)
			delete(inner, "usage")
			rest["message"] = inner
			ok = o.valuedAnthropic.apply(message["usage"], true)
			tokens, found = o.valuedAnthropicTokens(ok)
			applied = true
		case object["type"] == "message_delta":
			delete(rest, "usage")
			ok = o.valuedAnthropic.apply(object["usage"], false)
			tokens, found = o.valuedAnthropicTokens(ok)
			applied = true
		}
		// Usage that reads but does not account for its cache writes (no
		// breakdown, or one that does not add up) proves no split between
		// the write prices: unknown, not the previous event's count,
		// as the budget measurement refuses it.
		if applied && !found {
			ok = false
		}
	case "interactions":
		// Only the completed interaction carries the final usage.
		if interaction, isMap := object["interaction"].(map[string]any); isMap && interaction["usage"] != nil {
			inner := maps.Clone(interaction)
			delete(inner, "usage")
			delete(inner, "service_tier")
			rest["interaction"] = inner
			tokens, ok = interactionUsageTokens(interaction["usage"], v.images)
			found = true
		}
	case "responses":
		if response, isMap := object["response"].(map[string]any); isMap && response["usage"] != nil {
			inner := maps.Clone(response)
			delete(inner, "usage")
			rest["response"] = inner
			tokens, ok = quotaResponsesUsage(response["usage"])
			found = true
			// The image tool's own usage, at the image model's rate.
			if part, partOK := responsesImageToolPart(response); !partOK {
				ok = false
			} else if part != nil {
				tokens.Parts = &config.QuotaModelParts{List: []config.QuotaModelPart{*part}}
			}
		}
	}
	if !ok {
		v.reason = "specialized_usage_unresolved"
		return event
	}
	if found {
		o.valued = &tokens
	}
	return rest
}

func (o *streamUsageObserver) valuedAnthropicTokens(ok bool) (config.QuotaTokens, bool) {
	if !ok {
		return config.QuotaTokens{}, false
	}
	t, valid := o.valuedAnthropic.tokens()
	return t, valid
}

func newStreamUsageObserver(profile string) *streamUsageObserver {
	o := &streamUsageObserver{profile: profile, firstLine: true}
	if profile == "generate_content" {
		o.media = &geminiSSEReducer{}
	}
	switch profile {
	case "chat", "responses", "messages", "generate_content", "interactions":
	default:
		o.status = "unsupported"
	}
	return o
}
func (o *streamUsageObserver) invalidate(status string) {
	if o.status == "" {
		o.status = status
	}
	o.line = nil
	o.data = nil
	o.input = nil
	o.output = nil
}
func (o *streamUsageObserver) write(p []byte) {
	if o.valuation != nil {
		o.valuation.outputBound = max(o.valuation.outputBound, int64(o.observed)+int64(len(p)))
	}
	if o.status != "" {
		return
	}
	if len(p) > streamUsageMaxObservedBytes-o.observed {
		o.invalidate("limit_exceeded")
		return
	}
	o.observed += len(p)
	for _, b := range p {
		if o.status != "" {
			return
		}
		if o.afterCR {
			o.afterCR = false
			if b == '\n' {
				continue
			}
		}
		if b == '\r' || b == '\n' {
			o.consumeLine()
			if b == '\r' {
				o.afterCR = true
			}
			continue
		}
		if o.media != nil {
			kept, ok := o.media.keep(b)
			if !ok {
				// An inline media blob, observed empty.
				continue
			}
			b = kept
		}
		if len(o.line) >= streamUsageMaxEventBytes {
			o.invalidate("limit_exceeded")
			return
		}
		if o.valuation != nil && len(o.rawValuationLine) < streamUsageMaxEventBytes && len(o.valuation.outputText) < valuationTextLimit {
			o.rawValuationLine = append(o.rawValuationLine, b)
		}
		o.line = o.skeleton.reduce(o.line, b)
	}
}
func (o *streamUsageObserver) consumeLine() {
	line := o.line
	o.line = nil
	if o.valuation != nil {
		if raw, ok := bytes.CutPrefix(o.rawValuationLine, []byte("data:")); ok && !bytes.Contains(raw, []byte(`"response.completed"`)) {
			if o.envelope {
				raw = codeAssistInner(raw)
			}
			o.valuation.outputText = valuationText(o.valuation.outputText, raw)
		}
		o.rawValuationLine = o.rawValuationLine[:0]
	}
	if o.media != nil {
		o.media.endLine(len(line) == 0)
	}
	o.skeleton.endLine(len(line) == 0)
	if o.firstLine {
		line = bytes.TrimPrefix(line, []byte{0xef, 0xbb, 0xbf})
		o.firstLine = false
	}
	if len(line) == 0 {
		if o.hasData {
			o.events++
			if o.events > streamUsageMaxEvents {
				o.invalidate("limit_exceeded")
				return
			}
			o.consumeEvent()
		}
		o.data = nil
		o.event = ""
		o.hasData = false
		return
	}
	if line[0] == ':' {
		return
	}
	field, value, found := bytes.Cut(line, []byte(":"))
	if !found {
		value = nil
	}
	if len(value) > 0 && value[0] == ' ' {
		value = value[1:]
	}
	switch string(field) {
	case "event":
		if len(value) > 128 {
			o.invalidate("limit_exceeded")
			return
		}
		o.event = string(value)
	case "data":
		if len(o.data)+len(value)+1 > streamUsageMaxEventBytes {
			o.invalidate("limit_exceeded")
			return
		}
		if o.hasData {
			o.data = append(o.data, '\n')
		}
		o.data = append(o.data, value...)
		o.hasData = true
	}
}
func (o *streamUsageObserver) consumeEvent() {
	data := bytes.TrimSpace(o.data)
	if o.envelope {
		// A Code Assist event: the Gemini answer is its response member.
		data = codeAssistInner(data)
	}
	if o.quota != nil {
		o.quota.observe(data, o.event)
	}
	o.valueEvent(data)
	if len(data) == 0 {
		return
	}
	if bytes.Equal(data, []byte("[DONE]")) {
		if o.profile == "interactions" {
			// The Interactions API closes with "done" after its terminal
			// event; before one, it proves no complete answer.
			if !o.terminal {
				o.invalidate("invalid")
			}
			return
		}
		if o.profile != "chat" {
			o.invalidate("invalid")
			return
		}
		o.terminal = true
		o.termination = "done"
		return
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal(data, &envelope) != nil || envelope == nil {
		o.invalidate("invalid")
		return
	}
	var kind string
	if raw, ok := envelope["type"]; ok && json.Unmarshal(raw, &kind) != nil {
		o.invalidate("invalid")
		return
	}
	// A named event and its JSON discriminator must agree when both exist.
	if o.event != "" && o.event != "message" && kind != "" && o.event != kind {
		o.invalidate("invalid")
		return
	}
	if o.event == "error" || kind == "error" || nonNullStreamField(envelope["error"]) {
		o.invalidate("provider_error")
		return
	}
	o.genai.observeStreamEvent(o.profile, kind, envelope)
	o.tools.observe(o.profile, kind, envelope)
	switch o.profile {
	case "chat":
		o.consumeChat(envelope)
	case "responses":
		o.consumeResponses(envelope, kind)
	case "messages":
		o.consumeMessages(envelope, kind)
	case "generate_content":
		o.consumeGemini(envelope)
	case "interactions":
		o.consumeInteractions(envelope)
	}
}

// streamTier records the service tier an event reports. A tier that is
// not a bounded name proves no tier, like two different ones; the token
// counters stay valid either way.
func (o *streamUsageObserver) streamTier(raw json.RawMessage) bool {
	if !nonNullStreamField(raw) {
		return true
	}
	var tier string
	if json.Unmarshal(raw, &tier) != nil || tier == "" || !config.ValidServiceTier(tier) {
		o.tierClash = true
		return true
	}
	o.noteTier(tier)
	return true
}

func nonNullStreamField(raw json.RawMessage) bool {
	return len(raw) > 0 && string(bytes.TrimSpace(raw)) != "null"
}
func streamCount(raw json.RawMessage) (*int64, error) {
	if !nonNullStreamField(raw) {
		return nil, nil
	}
	var value int64
	if json.Unmarshal(raw, &value) != nil || value < 0 {
		return nil, errors.New("invalid reported counter")
	}
	return &value, nil
}
func streamUsageFields(raw json.RawMessage, inputName, outputName string) (*int64, *int64, error) {
	if !nonNullStreamField(raw) {
		return nil, nil, nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, nil, errors.New("invalid usage object")
	}
	input, err := streamCount(fields[inputName])
	if err != nil {
		return nil, nil, err
	}
	output, err := streamCount(fields[outputName])
	return input, output, err
}
func sameStreamCount(a, b *int64) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}
func (o *streamUsageObserver) consumeChat(envelope map[string]json.RawMessage) {
	if o.terminal {
		o.invalidate("invalid")
		return
	}
	if !o.streamTier(envelope["service_tier"]) {
		return
	}
	if !nonNullStreamField(envelope["usage"]) {
		return
	}
	// Usage belongs on the usage-only chunk, or on the chunk that finishes
	// every choice (some providers send it there and repeat it); on any
	// other chunk it would be a running count.
	var choices []struct {
		FinishReason json.RawMessage `json:"finish_reason"`
	}
	if json.Unmarshal(envelope["choices"], &choices) != nil || choices == nil {
		o.invalidate("invalid")
		return
	}
	for _, choice := range choices {
		if !nonNullStreamField(choice.FinishReason) {
			o.invalidate("invalid")
			return
		}
	}
	input, output, err := streamUsageFields(envelope["usage"], "prompt_tokens", "completion_tokens")
	if err != nil {
		o.invalidate("invalid")
		return
	}
	if o.input != nil && (!sameStreamCount(input, o.input) || !sameStreamCount(output, o.output)) {
		o.invalidate("invalid")
		return
	}
	o.input, o.output = input, output
	o.noteCached(envelope["usage"])
}

func (o *streamUsageObserver) noteCached(raw json.RawMessage) {
	if c := cachedInputTokens(raw); c != nil {
		o.cached = c
	}
	if reasoning, write := detailTokens(raw); reasoning != nil || write != nil {
		if reasoning != nil {
			o.reasoningTokens = reasoning
		}
		if write != nil {
			o.writeTokens = write
		}
	}
}
func (o *streamUsageObserver) consumeResponses(envelope map[string]json.RawMessage, kind string) {
	terminal := kind == "response.completed" || kind == "response.incomplete" || kind == "response.failed"
	if !terminal {
		if o.terminal {
			o.invalidate("invalid")
		}
		return
	}
	var response struct {
		ID          string          `json:"id"`
		Status      string          `json:"status"`
		Usage       json.RawMessage `json:"usage"`
		ServiceTier json.RawMessage `json:"service_tier"`
	}
	if json.Unmarshal(envelope["response"], &response) != nil || response.ID == "" || response.Status != strings.TrimPrefix(kind, "response.") {
		o.invalidate("invalid")
		return
	}
	if !o.streamTier(response.ServiceTier) {
		return
	}
	input, output, err := streamUsageFields(response.Usage, "input_tokens", "output_tokens")
	if err != nil {
		o.invalidate("invalid")
		return
	}
	if o.terminal && (o.messageID != response.ID || o.termination != kind || !sameStreamCount(o.input, input) || !sameStreamCount(o.output, output)) {
		o.invalidate("invalid")
		return
	}
	o.messageID = response.ID
	o.input, o.output = input, output
	o.noteCached(response.Usage)
	o.terminal = true
	o.termination = kind
}
func (o *streamUsageObserver) consumeMessages(envelope map[string]json.RawMessage, kind string) {
	switch kind {
	case "ping":
		return
	case "message_start":
		var message struct {
			ID    string          `json:"id"`
			Usage json.RawMessage `json:"usage"`
		}
		if json.Unmarshal(envelope["message"], &message) != nil || message.ID == "" || o.terminal {
			o.invalidate("invalid")
			return
		}
		input, _, err := streamUsageFields(message.Usage, "input_tokens", "output_tokens")
		if err != nil {
			o.invalidate("invalid")
			return
		}
		if o.seenStart && (o.messageID != message.ID || !sameStreamCount(o.input, input)) {
			o.invalidate("invalid")
			return
		}
		o.seenStart = true
		o.messageID = message.ID
		o.input = input
		o.noteCached(message.Usage)
	case "message_delta":
		if !o.seenStart || o.terminal {
			o.invalidate("invalid")
			return
		}
		input, output, err := streamUsageFields(envelope["usage"], "input_tokens", "output_tokens")
		if err != nil {
			o.invalidate("invalid")
			return
		}
		if input != nil {
			if o.input != nil && *input < *o.input {
				o.invalidate("invalid")
				return
			}
			o.input = input
		}
		if output != nil {
			if o.output != nil && *output < *o.output {
				o.invalidate("invalid")
				return
			}
			o.output = output
		}
		o.noteCached(envelope["usage"])
	case "message_stop":
		if !o.seenStart {
			o.invalidate("invalid")
			return
		}
		o.terminal = true
		o.termination = "message_stop"
	default:
		if o.terminal {
			o.invalidate("invalid")
		}
	}
}
func (o *streamUsageObserver) consumeGemini(envelope map[string]json.RawMessage) {
	var candidates []struct {
		Index        *int   `json:"index"`
		FinishReason string `json:"finishReason"`
	}
	if raw := envelope["candidates"]; nonNullStreamField(raw) && json.Unmarshal(raw, &candidates) != nil {
		o.invalidate("invalid")
		return
	}
	var chunkSeen [64]bool
	for _, candidate := range candidates {
		index := 0
		if candidate.Index != nil {
			index = *candidate.Index
		}
		if index < 0 || index >= len(o.geminiSeen) {
			o.invalidate("limit_exceeded")
			return
		}

		if chunkSeen[index] {
			o.invalidate("invalid")
			return
		}
		chunkSeen[index] = true
		o.geminiSeen[index] = true
		if candidate.FinishReason != "" && candidate.FinishReason != "FINISH_REASON_UNSPECIFIED" {
			o.geminiFinished[index] = true
		}
	}
	var feedback struct {
		BlockReason string `json:"blockReason"`
	}
	if raw := envelope["promptFeedback"]; nonNullStreamField(raw) {
		if json.Unmarshal(raw, &feedback) != nil {
			o.invalidate("invalid")
			return
		}
		o.geminiBlocked = o.geminiBlocked || (feedback.BlockReason != "" && feedback.BlockReason != "BLOCK_REASON_UNSPECIFIED")
	}
	if !nonNullStreamField(envelope["usageMetadata"]) {
		return
	}
	o.geminiFinal = o.geminiBlocked || o.geminiFinished[0]
	input, output, err := streamUsageFields(envelope["usageMetadata"], "promptTokenCount", "candidatesTokenCount")
	if err != nil {
		o.invalidate("invalid")
		return
	}
	if input != nil && output == nil && !o.geminiBlocked && geminiOmittedCandidates(envelope["usageMetadata"]) {
		// Gemini omits candidatesTokenCount when nothing was generated
		// (for example when maxOutputTokens is spent on reasoning). The
		// non-streamed path counts that as zero once the usage adds up;
		// the stream must agree instead of reporting usage as missing. A
		// blocked prompt keeps its previous handling.
		zero := int64(0)
		output = &zero
	}
	if o.output != nil && output != nil && *output < *o.output {
		o.invalidate("invalid")
		return
	}
	o.input, o.output = input, output
	o.noteCached(envelope["usageMetadata"])
}
func (o *streamUsageObserver) finish(interruption string) (result streamUsageResult) {
	result = streamUsageResult{Profile: o.profile, Termination: o.termination, genai: o.genai}
	if o.tools.on && o.tools.seen {
		n := o.tools.calls
		result.toolCalls = &n
	}
	if v := o.valuation; v != nil && v.reason == "" && v.rate != nil && (v.rate.CacheReadCounterRequired && !o.cacheRead || v.rate.CacheWriteCounterRequired && !o.cacheWrite) {
		v.reason = "cache_usage_unreported"
	}
	defer func() {
		// Only a reported stream proves its last usage is final.
		if v := o.valuation; v != nil && v.reason == "" && result.Status == "reported" {
			if o.tierClash {
				v.reason = "service_tier_conflict"
				return
			}
			if o.valued != nil {
				tokens := *o.valued
				if o.profile != "generate_content" || o.tierSeen {
					// A Gemini usage names its own tier; a tier
					// an earlier chunk named still holds when the final
					// usage names none.
					tokens.ServiceTier = o.tier
				}
				v.tokens = &tokens
				v.proveMedia()
			}
		}
	}()
	defer func() {
		if o.quota != nil {
			o.quota.finish(result)
		}
	}()
	if interruption != "" {
		result.Status = interruption
		return result
	}
	if o.status != "" {
		result.Status = o.status
		return result
	}
	// SSE requires an empty line to dispatch an event. An unfinished data line at
	// EOF is not a final event, even when it happens to contain parseable JSON.
	if o.hasData || len(o.line) > 0 {
		result.Status = "incomplete"
		return result
	}
	if o.profile == "generate_content" {
		seen, finished := false, true
		for i := range o.geminiSeen {
			if o.geminiSeen[i] {
				seen = true
				finished = finished && o.geminiFinished[i]
			}
		}
		o.terminal = (o.geminiBlocked || (seen && finished)) && o.geminiFinal
		if o.terminal {
			o.termination = "eof_after_finish"
			result.Termination = o.termination
		}
	}
	if !o.terminal {
		result.Status = "incomplete"
		return result
	}
	if o.input == nil || o.output == nil {
		result.Status = "missing"
		return result
	}
	result.Status = "reported"
	result.InputTokens, result.OutputTokens, result.CachedInputTokens = o.input, o.output, o.cached
	result.reasoning, result.cacheWrite = o.reasoningTokens, o.writeTokens
	if !o.tierClash {
		result.ServiceTier = o.tier
	}
	if o.profile == "generate_content" && o.valued != nil && !o.tierClash && !o.tierSeen {
		// The tier of the last valued usage, for the request log.
		result.ServiceTier = o.valued.ServiceTier
	}
	return result
}

// geminiOmittedCandidates reports a usageMetadata object that leaves out
// candidatesTokenCount and is otherwise a valid, closing Gemini usage (the
// same rules the non-streamed path and budgets apply), so the omitted count
// is a proven zero rather than an unknown.
func geminiOmittedCandidates(raw json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	if _, present := fields["candidatesTokenCount"]; present {
		return false
	}
	if _, present := fields["totalTokenCount"]; !present {
		return false
	}
	var usage any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&usage) != nil {
		return false
	}
	_, ok := geminiUsageTokens(usage, false)
	return ok
}
