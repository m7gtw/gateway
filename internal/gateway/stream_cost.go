package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/m7gtw/gateway/internal/config"
)

// In-band stream cost (server.response_headers.stream_cost). A
// streamed answer's cost is otherwise sent as the X-Gateway-Cost-USD HTTP
// trailer, which a browser's fetch cannot read. With the option on, the
// stream's final usage event also carries it as a top-level member:
//
//	"gateway_cost_usd": "0.000123"
//
// The value is the one the trailer carries, from the same function, and the
// unknown rule is the same: the member is absent whenever the cost is not
// known. Nothing is ever estimated, and the member is written only after the
// provider's stream ended cleanly: the final usage event (and what follows
// it) is held until then, within a bound, and released unchanged otherwise.

const streamCostMember = "gateway_cost_usd"

// streamCostHoldBytes bounds what is held after the final usage event; a
// stream that keeps sending past it is released without the member.
const streamCostHoldBytes = 2 * streamUsageMaxEventBytes

// streamSettler is a stream filter that needs the stream's measured end
// before it releases what it holds.
type streamSettler interface {
	settle(streamUsageResult, *valuationAttempt)
	// awaitsEnd says whether settle is wanted, so a stream without the
	// in-band cost never computes the preview.
	awaitsEnd() bool
}

func (f *costTailFilter) awaitsEnd() bool { return true }

func (c *filterChain) awaitsEnd() bool {
	for _, f := range []streamFilter{c.first, c.second} {
		if s, ok := f.(streamSettler); ok && s.awaitsEnd() {
			return true
		}
	}
	return false
}

type costTailFilter struct {
	profile string
	cost    func(streamUsageResult, *valuationAttempt) (string, bool)
	// event is the event being received; usage is the held final usage
	// event and after what followed it.
	event, usage, after, out []byte
	lineLen                  int
	afterCR, afterBlankCR    bool
	blankHeld, passthrough   bool
	holding, settled         bool
	// end is the measured end handed to settle, applied at flush: a filter
	// before this one in a chain may release the final event only then.
	end      *streamUsageResult
	measured *valuationAttempt
	// injected says the member was added, for the log.
	injected bool
}

func newCostTailFilter(profile string, cost func(streamUsageResult, *valuationAttempt) (string, bool)) *costTailFilter {
	if profile != "chat" && profile != "responses" && profile != "messages" {
		return nil
	}
	return &costTailFilter{profile: profile, cost: cost}
}

// streamCostWanted reports whether this request's stream carries the
// in-band cost.
func streamCostWanted(c *config.Config, r *http.Request) bool {
	return c.Server.ResponseHeaders.StreamCost && c.Server.ResponseHeaders.Cost && inferencePath(r.URL.Path) && !isInternalCall(r)
}

func (f *costTailFilter) feed(p []byte) []byte {
	f.out = f.out[:0]
	for _, b := range p {
		if f.afterBlankCR {
			f.afterBlankCR = false
			if b == '\n' {
				// The LF of a CRLF blank line goes where its event went.
				if f.blankHeld {
					f.after = append(f.after, b)
				} else {
					f.out = append(f.out, b)
				}
				continue
			}
		}
		if f.afterCR {
			f.afterCR = false
			if b == '\n' {
				f.add(b)
				continue
			}
		}
		f.add(b)
		if b != '\r' && b != '\n' {
			f.lineLen++
			if !f.passthrough && len(f.event) > streamUsageMaxEventBytes {
				f.release()
				f.out = append(f.out, f.event...)
				f.event = f.event[:0]
				f.passthrough = true
			}
			continue
		}
		blank := f.lineLen == 0
		f.lineLen = 0
		if blank {
			held := f.endEvent()
			if b == '\r' {
				f.afterBlankCR, f.blankHeld = true, held
			}
			continue
		}
		if b == '\r' {
			f.afterCR = true
		}
	}
	return f.out
}

func (f *costTailFilter) add(b byte) {
	if f.passthrough {
		f.out = append(f.out, b)
		return
	}
	f.event = append(f.event, b)
}

// release forwards what is held, unchanged.
func (f *costTailFilter) release() {
	if !f.holding {
		return
	}
	f.out = append(append(f.out, f.usage...), f.after...)
	f.usage, f.after, f.holding = f.usage[:0], f.after[:0], false
}

// endEvent decides one complete event and reports whether it is held.
func (f *costTailFilter) endEvent() bool {
	if f.passthrough {
		f.passthrough = false
		return false
	}
	event := f.event
	f.event = nil
	if f.finalUsage(event) {
		// A later usage event replaces an earlier one as the final one.
		f.release()
		f.usage, f.holding = withoutCostMember(event), true
		return true
	}
	if f.holding {
		if !f.closing(event) || len(f.usage)+len(f.after)+len(event) > streamCostHoldBytes {
			// Not the final usage event after all (or past the bound): what
			// was held goes now, unchanged, and holding stops.
			f.release()
			f.out = append(f.out, event...)
			return false
		}
		f.after = append(f.after, event...)
		return true
	}
	f.out = append(f.out, event...)
	return false
}

// closing says whether an event may follow the final usage event: Chat's
// [DONE], Messages' message_stop and ping, and data-less events (comments,
// keepalives). Any other event means the stream goes on.
func (f *costTailFilter) closing(event []byte) bool {
	skip := 0
	if bytes.HasPrefix(event, []byte{0xef, 0xbb, 0xbf}) {
		skip = 3
	}
	lines := sseDataLines(event, skip)
	if len(lines) == 0 {
		return true
	}
	data := bytes.TrimSpace(event[lines[0].start:lines[len(lines)-1].end])
	switch f.profile {
	case "chat":
		return string(data) == "[DONE]"
	case "messages":
		var v struct {
			Type string `json:"type"`
		}
		return json.Unmarshal(data, &v) == nil && (v.Type == "message_stop" || v.Type == "ping")
	}
	return false
}

// withoutCostMember removes a gateway_cost_usd the upstream wrote itself:
// only this gateway's valuation may reach the client under that name.
func withoutCostMember(event []byte) []byte {
	start, end, ok := eventJSON(event)
	if !ok || !bytes.Contains(event[start:end], []byte(`"`+streamCostMember+`"`)) {
		return event
	}
	edited, ok := withoutJSONMember(event[start:end], streamCostMember)
	if !ok {
		return event
	}
	out := make([]byte, 0, len(event))
	out = append(out, event[:start]...)
	out = append(out, edited...)
	return append(out, event[end:]...)
}

// streamCostHeader tells a client that this gateway writes gateway_cost_usd
// on its streams' final usage event (and strips an upstream one), so a
// client trusts the member only when the header is present.
const streamCostHeader = "X-Gateway-Stream-Cost"

// declareStreamCost sets streamCostHeader where the filter will run: the
// option on and streams observed (stream_usage).
func declareStreamCost(c *config.Config, r *http.Request, h http.Header) {
	if streamCostWanted(c, r) && c.Features["stream_usage"] {
		h.Set(streamCostHeader, streamCostMember)
	}
}

// eventJSON is the JSON object of an event with exactly one data line.
func eventJSON(event []byte) (start, end int, ok bool) {
	skip := 0
	if bytes.HasPrefix(event, []byte{0xef, 0xbb, 0xbf}) {
		skip = 3
	}
	lines := sseDataLines(event, skip)
	if len(lines) != 1 {
		return 0, 0, false
	}
	value := event[lines[0].start:lines[0].end]
	trimmed := bytes.TrimSpace(value)
	if len(trimmed) < 2 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return 0, 0, false
	}
	offset := bytes.Index(value, trimmed)
	return lines[0].start + offset, lines[0].start + offset + len(trimmed), true
}

// finalUsage says whether the event is the dialect's final usage event:
// the usage-only Chat chunk, the terminal Responses event, or the Messages
// message_delta that carries the output count.
func (f *costTailFilter) finalUsage(event []byte) bool {
	start, end, ok := eventJSON(event)
	if !ok {
		return false
	}
	var v struct {
		Type     string          `json:"type"`
		Usage    json.RawMessage `json:"usage"`
		Choices  json.RawMessage `json:"choices"`
		Response *struct {
			Usage json.RawMessage `json:"usage"`
		} `json:"response"`
	}
	if json.Unmarshal(event[start:end], &v) != nil {
		return false
	}
	present := func(raw json.RawMessage) bool {
		return len(raw) > 0 && string(raw) != "null"
	}
	switch f.profile {
	case "chat":
		// The usage-only chunk, or a provider's usage on the finishing chunk.
		return present(v.Usage)
	case "responses":
		return (v.Type == "response.completed" || v.Type == "response.incomplete") && v.Response != nil && present(v.Response.Usage)
	case "messages":
		return v.Type == "message_delta" && present(v.Usage)
	}
	return false
}

// settle is called once the provider's stream ended cleanly, before flush;
// flush then adds the cost to the held usage event when it is known.
func (f *costTailFilter) settle(result streamUsageResult, valuation *valuationAttempt) {
	f.end, f.measured = &result, valuation
}

func (f *costTailFilter) inject() {
	if f.settled || f.end == nil || !f.holding || f.passthrough || len(f.event) > 0 {
		return
	}
	f.settled = true
	result, valuation := *f.end, f.measured
	amount, known := f.cost(result, valuation)
	if !known {
		return
	}
	start, end, ok := eventJSON(f.usage)
	if !ok {
		return
	}
	obj := f.usage[start:end]
	member := []byte(`"` + streamCostMember + `":` + strconv.Quote(amount))
	edited := make([]byte, 0, len(f.usage)+len(member)+1)
	edited = append(edited, f.usage[:start]...)
	edited = append(edited, obj[:len(obj)-1]...)
	if len(bytes.TrimSpace(obj[1:len(obj)-1])) > 0 {
		edited = append(edited, ',')
	}
	edited = append(edited, member...)
	edited = append(edited, '}')
	edited = append(edited, f.usage[end:]...)
	f.usage = edited
	f.injected = true
}

// flush releases everything still held: the (possibly settled) usage event,
// what followed it and an event the provider never finished.
func (f *costTailFilter) flush() []byte {
	f.out = f.out[:0]
	f.inject()
	f.release()
	f.out = append(f.out, f.event...)
	f.event = f.event[:0]
	return f.out
}

// settle forwards to the members of a chain that hold a final event.
func (c *filterChain) settle(result streamUsageResult, valuation *valuationAttempt) {
	for _, f := range []streamFilter{c.first, c.second} {
		if s, ok := f.(streamSettler); ok {
			s.settle(result, valuation)
		}
	}
}

// streamCostFor is the trailer's cost (the whole request's valuation) for a stream whose end the
// observer has measured but not yet handed to the request: the measurement
// is applied to copies, so the request's own state is untouched, and it is
// valued exactly as the request will be recorded (inputsFor, requestValuation).
func streamCostFor(c *config.Config, u *usageState, result streamUsageResult, observed *valuationAttempt) (string, bool) {
	if u == nil || !c.Features["usage_valuation"] || u.valuation == nil {
		return "", false
	}
	v := *u.valuation
	if observed != nil {
		v = *observed
	}
	// As the request will be recorded: a translated stream from its
	// adapter's meter, a covered one with no amount.
	rate, reason, tokens := u.inputsFor(&v)
	counts := streamCounts{input: u.inputTokens, output: u.outputTokens, cached: u.cachedInput, tier: u.serviceTier}
	if result.Status == "reported" {
		counts = streamCounts{input: result.InputTokens, output: result.OutputTokens, cached: result.CachedInputTokens, tier: result.ServiceTier}
	}
	event := countsEvent(http.StatusOK, counts, u.mediaUnits, v.imageTokens, tokens)
	event, estimate := u.prepareValuation(&v, event, reason)
	return costAmount(u.composeLines(event, estimate.evaluate(event, rate, reason)))
}
