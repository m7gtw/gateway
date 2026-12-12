package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"hash"
	"hash/fnv"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
)

// Streaming output guardrails. With features.guardrail_streaming on,
// the output guardrails of an alias inspect a streamed answer instead of
// refusing it. The boundary is the client's SSE dialect after every
// translation the gateway does: OpenAI Chat Completions chunks (which also
// carry every translated provider and every ingress translated through the
// canonical chat format: Messages, Responses and generateContent), native
// Anthropic Messages events and native OpenAI Responses events. Native
// Gemini generateContent and realtime keep being refused.
//
// The guard sits between the provider bytes and the client, after the
// usage observer: the observer reads every provider byte, so the usage the
// provider reports is recorded exactly whatever the guard does. The guard
// frames complete SSE events (a multi-byte character or an event split
// across reads is reassembled before anything is decided), takes the
// generated text out of each one and holds the events while text is
// pending. When window_bytes of new text arrived (at a sentence end, or at
// twice the window), the held text is checked with the last holdback_bytes
// already released before it: local guardrails per output channel, then
// the provider guardrails on everything generated. Events that passed are
// released in order, except the last holdback_bytes of text, which stay
// held and are checked again with the next window, so a finding that
// straddles a window is caught before any of it is sent. A local finding
// that starts in text already released cannot be masked any more and ends
// the stream instead.
//
// A finding of a blocking guardrail, a required check that failed, a text
// a service cannot take, or an event above max_held_bytes ends the stream:
// nothing held is sent, the provider is still read to its end without
// forwarding (so its usage is exact), and the client then gets one error
// event in its dialect. No uninspected generated text reaches the client.

// streamSegment is one piece of generated text in an event: visible text of
// an output channel (the only text local guardrails mask, as for a JSON
// answer), or any other generated text (reasoning, refusals, tool call
// arguments, transcripts, unknown fields), checked by provider guardrails.
type streamSegment struct {
	channel string
	text    string
	// local marks visible text the event carries outside a maskable delta
	// (non-JSON data, content parts, a done event that differs from its
	// deltas): local guardrails scan it too, and any finding ends the
	// stream, since it cannot be rewritten.
	local bool
	// stray marks a value the guard does not know (a field outside the
	// dialect's known ones, an event, block, item or part of an unlisted
	// type): local guardrails scan it as well, and any finding ends the
	// stream, as it withholds a JSON answer. A stream cannot take
	// back what it sent, so this does not wait for a mask on the visible
	// text: the value may come before the text it repeats.
	stray bool
	// tool names the tool call whose arguments this delta continues
	// (guardrail_tool_calls): local guardrails read the call's text with
	// the tail already released, its JSON escapes decoded, and any finding
	// ends the stream, since partial JSON is never rewritten in flight.
	tool string
	// toolText, when set, is the whole of a tool call's arguments an event
	// repeats (a done event, a finished item): local guardrails read it
	// alone, and any finding ends the stream. It adds no text to the event:
	// provider guardrails read the event whole already.
	toolText string
}

type heldEvent struct {
	raw      []byte
	name     string
	data     []byte
	segments []streamSegment
}

func (e heldEvent) textBytes() int {
	n := 0
	for _, s := range e.segments {
		n += len(s.text)
	}
	return n
}

type streamGuard struct {
	s        *Server
	r        *http.Request
	dialect  string
	settings config.GuardrailStreaming
	rails    []config.Guardrail
	// Enforcing local and provider guardrails; monitors evaluate the
	// whole streamed answer once it ended and never hold it.
	local, external     []config.Guardrail
	localMon, externMon []config.Guardrail
	enforcing           bool
	// together (guardrail_concurrent_checks): the provider checks that only
	// block read a window at once.
	together bool

	// SSE framing of the provider bytes.
	event   []byte
	lineLen int
	afterCR bool
	started bool

	held      []heldEvent
	heldBytes int
	fresh     int
	lastRune  rune
	windows   int

	// Text already released, last holdback bytes: the context of the next
	// check.
	releasedVisible map[string]string
	releasedAll     string
	// toolCalls (guardrail_tool_calls): local guardrails read tool-call
	// arguments; releasedTool is the released tail of each tool call.
	toolCalls    bool
	releasedTool map[string]string
	// Running hashes of the Responses output_text deltas, so a done event
	// that repeats them is not checked twice and one that differs is.
	deltaHash map[string]hash.Hash64
	deltaLen  map[string]int
	// logprobs marks chat channels whose chunks carry token logprobs: they
	// repeat the text token by token, so a mask cannot rewrite them and a
	// mask finding ends the stream instead.
	logprobs map[string]bool
	// maskResponses (guardrail_stream_responses_mask): a mask
	// finding on a native Responses stream rewrites its deltas, and the
	// done events and terminal response that repeat them are aligned with
	// what was released, instead of ending the stream. releasedText is the
	// whole text released per Responses channel, masked; masked marks the
	// channels a mask changed.
	maskResponses bool
	releasedText  map[string]*strings.Builder
	masked        map[string]bool

	total      map[string]int
	outcomes   map[string]string
	checked    map[string]bool
	blocked    string
	categories []string
	stopped    bool
	stopCode   string
	terminal   []byte
	flushed    bool

	// What the monitors evaluate at the end: visible text per channel as
	// the provider generated it, and everything released, bounded.
	monVisible  map[string]*strings.Builder
	monOrder    []string
	monAll      strings.Builder
	monBytes    int
	monOverflow bool

	out []byte
}

// newStreamGuard returns the guard of a streamed answer, or nil when no
// output guardrail inspects it.
func (s *Server) newStreamGuard(r *http.Request, alias, dialect string) *streamGuard {
	c := s.current(r)
	if !c.Features["guardrail_streaming"] || !c.Features["guardrails"] {
		return nil
	}
	rails := s.answerGuardrails(r, alias)
	if len(rails) == 0 {
		return nil
	}
	// A streamed answer's output guardrails span the relay.
	spanGuardrailMark(r)
	g := &streamGuard{s: s, r: r, dialect: dialect, settings: c.GuardrailStreaming, rails: rails,
		releasedVisible: map[string]string{}, deltaHash: map[string]hash.Hash64{}, deltaLen: map[string]int{}, logprobs: map[string]bool{},
		total: map[string]int{}, outcomes: map[string]string{}, checked: map[string]bool{}, monVisible: map[string]*strings.Builder{},
		toolCalls: guardToolCalls(c), releasedTool: map[string]string{}, together: c.Features[config.ConcurrentChecksFlag]}
	if dialect == "responses" && c.Features["guardrail_stream_responses_mask"] {
		g.maskResponses, g.releasedText, g.masked = true, map[string]*strings.Builder{}, map[string]bool{}
	}
	for _, rail := range rails {
		switch {
		case rail.Monitor() && rail.Provider != nil:
			g.externMon = append(g.externMon, rail)
		case rail.Monitor():
			g.localMon = append(g.localMon, rail)
		case rail.Provider != nil:
			g.external = append(g.external, rail)
		default:
			g.local = append(g.local, rail)
		}
	}
	g.enforcing = len(g.local)+len(g.external) > 0
	return g
}

// reservation is the stream room the guard may hold: the held events and
// one rewrite of them, and the monitors' copy.
func (g *streamGuard) reservation() int64 {
	n := int64(0)
	if g.enforcing {
		n += 2 * int64(g.settings.MaxHeld())
	}
	if len(g.localMon)+len(g.externMon) > 0 {
		n += guardedAnswerLimit
	}
	return n
}

// ended reports whether the guard ended the stream with its own error
// event: the stream needs no interruption event after it.
func (g *streamGuard) ended() bool { return g != nil && g.stopped }

// feed takes provider bytes and returns what the client receives now; the
// result is valid until the next call. With monitors only, the bytes go out
// unchanged and a copy is framed for the evaluation at the end.
func (g *streamGuard) feed(p []byte) []byte {
	g.out = g.out[:0]
	if !g.enforcing {
		g.frame(p)
		return p
	}
	if g.stopped {
		return nil
	}
	// Events released before a stop in this same read were checked.
	g.frame(p)
	return g.out
}

// flush is the end of the provider stream (or its read error): an
// unfinished last event is inspected like a complete one, everything still
// held is checked and released, or the error event of a stopped stream is
// written.
func (g *streamGuard) flush() []byte {
	g.flushed = true
	g.out = g.out[:0]
	if !g.enforcing {
		if len(g.event) > 0 {
			g.observe(g.event)
			g.event = nil
		}
		return nil
	}
	// An event the provider never finished is not an event (SSE dispatches
	// only at a blank line): it is dropped, never released unread.
	g.event = nil
	if !g.stopped {
		g.check(true)
	}
	if g.stopped {
		return append(g.out[:0], g.terminal...)
	}
	return g.out
}

// frame splits provider bytes into SSE events, as the observer and the
// usage filter do: a line ends at CR, LF or CRLF, an event at a blank line.
func (g *streamGuard) frame(p []byte) {
	for _, b := range p {
		if g.stopped && g.enforcing {
			return
		}
		g.event = append(g.event, b)
		if b == '\n' && g.afterCR {
			// The LF of a CRLF whose CR already ended the line.
			g.afterCR = false
			continue
		}
		g.afterCR = b == '\r'
		if b != '\r' && b != '\n' {
			g.lineLen++
			if len(g.event) > g.settings.MaxHeld() {
				if g.enforcing {
					g.stop("limit")
					return
				}
				// A monitor cannot see this event whole; it already went out.
				g.monOverflow, g.event = true, g.event[:0]
			}
			continue
		}
		blank := g.lineLen == 0
		g.lineLen = 0
		if !blank {
			continue
		}
		raw := g.event
		g.event = nil
		if g.enforcing {
			g.accept(raw)
		} else {
			g.observe(raw)
		}
	}
}

// parse reads the event name and data of one raw event.
func (g *streamGuard) parse(raw []byte) heldEvent {
	ev := heldEvent{raw: raw}
	body := raw
	if !g.started {
		g.started = true
		body = bytes.TrimPrefix(body, []byte{0xef, 0xbb, 0xbf})
	}
	var data [][]byte
	for len(body) > 0 {
		i := bytes.IndexAny(body, "\r\n")
		line := body
		if i >= 0 {
			line, body = body[:i], body[i+1:]
		} else {
			body = nil
		}
		if len(line) == 0 || line[0] == ':' {
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "data":
			data = append(data, value)
		case "event":
			ev.name = string(value)
		}
	}
	if data != nil {
		ev.data = bytes.Join(data, []byte("\n"))
	}
	return ev
}

// observe collects a monitors-only stream's text.
func (g *streamGuard) observe(raw []byte) {
	ev := g.parse(raw)
	ev.segments = g.extract(ev)
	g.collect(ev, true)
}

// collect keeps what the monitors evaluate: visible text as the provider
// generated it (generated), and everything the client received (released;
// for a monitors-only stream the two are the same events).
func (g *streamGuard) collect(ev heldEvent, generated bool) {
	if len(g.localMon)+len(g.externMon) == 0 || g.monOverflow {
		return
	}
	for _, seg := range ev.segments {
		channel := seg.channel
		if channel == "" && seg.tool != "" && g.toolCalls {
			// A local monitor reads tool calls as the enforcing ones do.
			channel = "tool " + seg.tool
		}
		if generated && channel != "" {
			b := g.monVisible[channel]
			if b == nil {
				b = &strings.Builder{}
				g.monVisible[channel] = b
				g.monOrder = append(g.monOrder, channel)
			}
			b.WriteString(seg.text)
			g.monBytes += len(seg.text)
		}
		if !g.enforcing || !generated {
			g.monAll.WriteString(seg.text)
			g.monBytes += len(seg.text)
		}
		if g.monBytes > guardedAnswerLimit {
			g.monOverflow = true
			return
		}
	}
}

// accept takes one complete event of an enforced stream.
func (g *streamGuard) accept(raw []byte) {
	ev := g.parse(raw)
	ev.segments = g.extract(ev)
	g.collect(ev, true)
	n := ev.textBytes()
	if len(g.held) == 0 && n == 0 {
		// Nothing is pending: an event without generated text goes out at
		// once, so the role chunk or message_start is not delayed. A
		// Responses done event that repeats masked deltas carries no new
		// text, but must carry the masked text.
		if g.maskResponses {
			if aligned, ok := g.alignResponses(ev); ok {
				raw = aligned
			} else {
				g.stop("limit")
				return
			}
		}
		g.out = append(g.out, raw...)
		return
	}
	g.held = append(g.held, ev)
	g.heldBytes += len(raw)
	g.fresh += n
	for i := len(ev.segments) - 1; i >= 0; i-- {
		if t := ev.segments[i].text; t != "" {
			g.lastRune, _ = utf8.DecodeLastRuneInString(t)
			break
		}
	}
	switch {
	case g.terminalEvent(ev):
		// The answer is complete: nothing more will extend the window.
		g.check(true)
	case g.heldBytes > g.settings.MaxHeld(), g.windowReady():
		// Checked early rather than holding more; the held-back tail stays.
		g.check(false)
	}
}

// terminalEvent is the dialect's end of the answer.
func (g *streamGuard) terminalEvent(ev heldEvent) bool {
	data := bytes.TrimSpace(ev.data)
	if bytes.Equal(data, []byte("[DONE]")) {
		return true
	}
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(data, &head) != nil {
		return false
	}
	switch head.Type {
	case "message_stop", "response.completed", "response.incomplete", "response.failed":
		return true
	}
	return false
}

func (g *streamGuard) windowReady() bool {
	window := g.settings.Window()
	if g.fresh < window {
		return false
	}
	if !g.settings.SentenceBoundary() || g.fresh >= 2*window {
		return true
	}
	switch g.lastRune {
	case '.', '!', '?', '\n', ';', ':', '。', '！', '？', '…':
		return true
	}
	return false
}

// check inspects every held event and releases what passed. all releases
// everything (end of stream, held limit, a masked window); otherwise the
// last holdback bytes of text stay held.
func (g *streamGuard) check(final bool) {
	g.fresh = 0
	pending := false
	for _, ev := range g.held {
		pending = pending || ev.textBytes() > 0
	}
	if !pending {
		g.release(len(g.held))
		return
	}
	g.windows++
	// Local guardrails, per output channel, on the released context and
	// the held text.
	var order []string
	text := map[string]string{}
	for _, ev := range g.held {
		for _, seg := range ev.segments {
			if seg.channel == "" {
				continue
			}
			if _, ok := text[seg.channel]; !ok {
				order = append(order, seg.channel)
			}
			text[seg.channel] += seg.text
		}
	}
	for _, rail := range g.local {
		g.checked[rail.ID] = true
	}
	for _, ev := range g.held {
		for _, seg := range ev.segments {
			if !seg.local && !seg.stray {
				continue
			}
			for _, rail := range g.local {
				if _, hits := rail.Scan(seg.text); len(hits) > 0 {
					for _, v := range hits {
						g.total[rail.ID] += v
					}
					g.block(rail.ID, nil)
					return
				}
			}
		}
	}
	if g.toolCalls && g.checkToolCalls() {
		return
	}
	changed := map[string]bool{}
	for _, ch := range order {
		context := g.releasedVisible[ch]
		current := context + text[ch]
		for _, rail := range g.local {
			out, hits := rail.Scan(current)
			n := 0
			for _, v := range hits {
				n += v
			}
			if n == 0 {
				continue
			}
			g.total[rail.ID] += n
			// A native Responses stream repeats its text in done events and
			// its terminal response: without guardrail_stream_responses_mask
			// they are not rewritten, so a finding ends the stream. A finding
			// in text already released cannot be masked.
			if rail.Mode == "block" || g.dialect == "responses" && !g.maskResponses || g.logprobs[ch] || !strings.HasPrefix(out, context) {
				g.block(rail.ID, nil)
				return
			}
			current, changed[ch] = out, true
		}
		text[ch] = current[len(context):]
	}
	// Provider guardrails, on everything generated in order, after masking.
	if len(g.external) > 0 {
		joined := func() string {
			var b strings.Builder
			b.WriteString(g.releasedAll)
			written := map[string]bool{}
			for _, ev := range g.held {
				for _, seg := range ev.segments {
					switch {
					case seg.channel != "" && changed[seg.channel]:
						if !written[seg.channel] {
							b.WriteString(text[seg.channel])
							written[seg.channel] = true
						}
					default:
						b.WriteString(seg.text)
					}
				}
			}
			return b.String()
		}
		ctx := g.r.Context()
		for i := 0; i < len(g.external); {
			// With guardrail_concurrent_checks the checks that only block
			// read the window together.
			group := g.external[i : i+blockRun(g.external[i:], g.together)]
			i += len(group)
			if rail := group[0]; rail.MasksWithProvider() {
				// A Presidio mask rewrites the held text; the checks after
				// it read what it left.
				if g.maskPresidio(ctx, rail, order, text, changed) {
					return
				}
				continue
			}
			callFor := func(rail config.Guardrail) guardCall {
				call := g.s.guardCallFor(g.r, rail, "output")
				call.requestID += ".w" + strconv.Itoa(g.windows)
				return call
			}
			settle := func(rail config.Guardrail, n int, labels []string, err error) bool {
				g.checked[rail.ID] = true
				if err != nil {
					return g.providerFailed(ctx, rail, err)
				}
				if n > 0 {
					g.total[rail.ID] += n
					g.block(rail.ID, labels)
					return true
				}
				return false
			}
			window := []string{joined()}
			ended := false
			if len(group) > 1 {
				g.s.checkTogether(ctx, group, window, callFor, func(k, n int, labels []string, err error) bool {
					ended = settle(group[k], n, labels, err)
					return ended
				})
			} else {
				n, labels, err := g.s.checkSafetyVerdict(ctx, group[0], window, callFor(group[0]))
				ended = settle(group[0], n, labels, err)
			}
			if ended {
				return
			}
		}
	}
	if len(changed) > 0 {
		g.rewrite(text, changed)
		if g.stopped {
			return
		}
	}
	n := len(g.held)
	if !final {
		// The held-back tail is checked again with the next window, masked
		// or not; only a queue over its byte bound goes out whole.
		if n = g.releasable(); n == 0 && g.heldBytes > g.settings.MaxHeld() {
			n = len(g.held)
		}
	}
	g.release(n)
}

// providerFailed records a provider check that could not answer and
// reports whether it ended the stream: text above the service's bound
// always does, any other failure by the guardrail's on_error.
func (g *streamGuard) providerFailed(ctx context.Context, rail config.Guardrail, err error) bool {
	cause := upstreamCause(err)
	g.s.log.WarnContext(ctx, "guardrail_provider_failed", "request_id", requestIDOf(g.r), "guardrail", rail.ID, "stage", "output", "stream", true, "error", cause)
	switch {
	case errors.Is(err, errGuardrailTextTooLarge):
		g.outcomes[rail.ID] = "unavailable"
		g.stop("limit")
		return true
	case rail.Provider.FailureMode() != "allow" || errors.Is(err, errGuardrailCheckPanicked) || clientCanceled(ctx) || stoppedByPanic(ctx):
		g.outcomes[rail.ID] = "unavailable"
		g.stop("unavailable")
		return true
	}
	g.outcomes[rail.ID] = "error_allowed"
	return false
}

// maskPresidio runs a Presidio mask on the window: each output channel's
// released context with its held text, and the held text no delta can
// carry rewritten (reasoning, a tool call, a done event that differs), in
// one analysis. A finding in a channel's held text is replaced there, as a
// local mask does; one that starts in text already sent, or outside a
// channel, ends the stream, and so does any finding where a local mask
// could not rewrite either (a native Responses stream without
// guardrail_stream_responses_mask, token logprobs). It reports whether the
// stream ended.
func (g *streamGuard) maskPresidio(ctx context.Context, rail config.Guardrail, order []string, text map[string]string, changed map[string]bool) bool {
	texts := make([]string, 0, len(order)+1)
	for _, ch := range order {
		texts = append(texts, g.releasedVisible[ch]+text[ch])
	}
	var rest strings.Builder
	for _, ev := range g.held {
		for _, seg := range ev.segments {
			if seg.channel == "" {
				rest.WriteString(seg.text)
			}
		}
	}
	masked, err := g.s.presidioMask(ctx, rail, append(texts, rest.String()), requestVault(g.r), nil)
	g.checked[rail.ID] = true
	if err != nil {
		return g.providerFailed(ctx, rail, err)
	}
	if masked.findings == 0 {
		return false
	}
	g.total[rail.ID] += masked.findings
	if masked.first[len(order)] >= 0 {
		g.block(rail.ID, []string{rewriteNotApplicable})
		return true
	}
	for i, ch := range order {
		if masked.first[i] < 0 {
			continue
		}
		context := g.releasedVisible[ch]
		if g.dialect == "responses" && !g.maskResponses || g.logprobs[ch] || masked.first[i] < utf8.RuneCountInString(context) {
			g.block(rail.ID, masked.labels)
			return true
		}
		text[ch], changed[ch] = masked.texts[i][len(context):], true
	}
	return false
}

// releasable is how many held events may go out: all but the shortest
// suffix that holds holdback bytes of text.
func (g *streamGuard) releasable() int {
	keep := g.settings.Holdback()
	if keep == 0 {
		return len(g.held)
	}
	sum := 0
	for i := len(g.held) - 1; i >= 0; i-- {
		sum += g.held[i].textBytes()
		if sum >= keep {
			return i
		}
	}
	return 0
}

func (g *streamGuard) release(n int) {
	keep := g.settings.Context()
	for _, ev := range g.held[:n] {
		raw := ev.raw
		if g.maskResponses {
			aligned, ok := g.alignResponses(ev)
			if !ok {
				// Unreachable for events extract parsed; never send the
				// original of a masked answer.
				g.stop("limit")
				return
			}
			raw = aligned
		}
		g.out = append(g.out, raw...)
		g.heldBytes -= len(ev.raw)
		for _, seg := range ev.segments {
			if seg.channel != "" {
				g.releasedVisible[seg.channel] = textTail(g.releasedVisible[seg.channel]+seg.text, keep)
				if g.maskResponses {
					b := g.releasedText[seg.channel]
					if b == nil {
						b = &strings.Builder{}
						g.releasedText[seg.channel] = b
					}
					b.WriteString(seg.text)
				}
			}
			if seg.tool != "" {
				g.releasedTool[seg.tool] = textTail(g.releasedTool[seg.tool]+seg.text, keep)
			}
			g.releasedAll = textTail(g.releasedAll+seg.text, keep)
		}
		if g.enforcing {
			g.collect(ev, false)
		}
	}
	g.held = append(g.held[:0], g.held[n:]...)
	if len(g.held) == 0 {
		g.heldBytes = 0
	}
}

// checkToolCalls reads the tool-call arguments of the held events with the
// local guardrails (guardrail_tool_calls): each call's held deltas with its
// tail already released, and the whole arguments an event repeats. Partial
// JSON is never rewritten in flight, so a finding of a mask ends the stream
// as a block's does. It reports whether the stream ended.
func (g *streamGuard) checkToolCalls() bool {
	var calls []string
	text := map[string]string{}
	for _, ev := range g.held {
		for _, seg := range ev.segments {
			if seg.toolText != "" && g.toolFinding(seg.toolText) {
				return true
			}
			if seg.tool == "" {
				continue
			}
			if _, ok := text[seg.tool]; !ok {
				calls = append(calls, seg.tool)
			}
			text[seg.tool] += seg.text
		}
	}
	for _, call := range calls {
		if g.toolFinding(g.releasedTool[call] + text[call]) {
			return true
		}
	}
	return false
}

// toolFinding scans one tool call's text, its JSON escapes decoded, and
// ends the stream on the first finding of an enforcing local guardrail.
func (g *streamGuard) toolFinding(text string) bool {
	decoded := toolCallText(text)
	for _, rail := range g.local {
		_, hits := rail.Scan(decoded)
		n := 0
		for _, v := range hits {
			n += v
		}
		if n > 0 {
			g.total[rail.ID] += n
			g.block(rail.ID, nil)
			return true
		}
	}
	return false
}

// textTail is the last n bytes of s, starting at a character boundary.
func textTail(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s
}

func (g *streamGuard) block(id string, labels []string) {
	g.blocked, g.categories = id, labels
	g.stop("blocked")
}

// stop ends the stream: nothing held goes out, nothing more is forwarded,
// and the error event waits for the provider's end (flush).
func (g *streamGuard) stop(reason string) {
	if g.stopped {
		return
	}
	g.stopped = true
	g.held, g.heldBytes, g.event = nil, 0, nil
	code, message := "guardrail_output_unavailable", "The answer could not be inspected by output guardrails"
	switch reason {
	case "blocked":
		code, message = "guardrail_blocked_output", "The answer was blocked by guardrail "+g.blocked
		for _, rail := range g.rails {
			if rail.ID == g.blocked && rail.OutputRefusal() != "" {
				message = rail.OutputRefusal()
			}
		}
	case "unavailable":
		code, message = "guardrail_unavailable", "A required guardrail could not check the answer"
	}
	g.stopCode = code
	g.terminal = guardStreamEvent(g.dialect, code, message)
}

// guardStreamEvent is the error event that ends a guarded stream, in the
// client's dialect, like the gateway's own interruption event.
func guardStreamEvent(dialect, code, message string) []byte {
	var event []byte
	switch dialect {
	case "messages":
		kind := "api_error"
		if code == "guardrail_unavailable" {
			kind = "overloaded_error"
		}
		b, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]string{"type": kind, "message": message}})
		event = append(append([]byte("event: error\ndata: "), b...), "\n\n"...)
	case "responses":
		b, _ := json.Marshal(map[string]any{"type": "error", "code": code, "message": message, "param": nil})
		event = append(append([]byte("event: error\ndata: "), b...), "\n\n"...)
	default:
		kind := "server_error"
		if code == "guardrail_blocked_output" {
			kind = "content_filter"
		}
		b, _ := json.Marshal(map[string]any{"error": map[string]any{"message": message, "type": kind, "param": nil, "code": code}})
		event = append(append([]byte("data: "), b...), "\n\n"...)
	}
	return event
}

// rewrite puts each masked channel's text into its first held event and
// empties the channel's text in the later ones; every other field of every
// event stays as the provider sent it.
func (g *streamGuard) rewrite(text map[string]string, changed map[string]bool) {
	if g.maskResponses {
		for ch := range changed {
			g.masked[ch] = true
		}
	}
	assigned := map[string]bool{}
	for i := range g.held {
		ev := &g.held[i]
		touched := false
		values := map[string]string{}
		for j := range ev.segments {
			seg := &ev.segments[j]
			if seg.channel == "" || !changed[seg.channel] {
				continue
			}
			value := ""
			if !assigned[seg.channel] {
				value, assigned[seg.channel] = text[seg.channel], true
			}
			seg.text, values[seg.channel], touched = value, value, true
		}
		if !touched {
			continue
		}
		data, ok := g.rewriteData(ev.data, values)
		if !ok {
			// Unreachable for events extract parsed; never send the original.
			g.stop("limit")
			return
		}
		old := ev.raw
		ev.data = data
		ev.raw = rebuildEvent(ev.raw, data)
		g.heldBytes += len(ev.raw) - len(old)
	}
}

func (g *streamGuard) rewriteData(data []byte, values map[string]string) ([]byte, bool) {
	var doc map[string]json.RawMessage
	if json.Unmarshal(data, &doc) != nil {
		return nil, false
	}
	switch g.dialect {
	case "messages":
		var delta map[string]json.RawMessage
		if json.Unmarshal(doc["delta"], &delta) != nil {
			return nil, false
		}
		var index int
		_ = json.Unmarshal(doc["index"], &index)
		value, ok := values["m"+strconv.Itoa(index)]
		if !ok {
			return nil, false
		}
		delta["text"], _ = json.Marshal(value)
		doc["delta"], _ = json.Marshal(delta)
	case "responses":
		value, ok := values[responsesChannel(doc)]
		if !ok {
			return nil, false
		}
		doc["delta"], _ = json.Marshal(value)
	default:
		var choices []map[string]json.RawMessage
		if json.Unmarshal(doc["choices"], &choices) != nil {
			return nil, false
		}
		for _, choice := range choices {
			var index int
			_ = json.Unmarshal(choice["index"], &index)
			value, ok := values["c"+strconv.Itoa(index)]
			if !ok {
				continue
			}
			var delta map[string]json.RawMessage
			if json.Unmarshal(choice["delta"], &delta) != nil {
				return nil, false
			}
			delta["content"], _ = json.Marshal(value)
			choice["delta"], _ = json.Marshal(delta)
		}
		doc["choices"], _ = json.Marshal(choices)
	}
	out, err := json.Marshal(doc)
	return out, err == nil
}

// rebuildEvent keeps the event's other lines and replaces its data lines
// with one line of the new data.
func rebuildEvent(raw, data []byte) []byte {
	var out []byte
	wrote := false
	for len(raw) > 0 {
		i := bytes.IndexAny(raw, "\r\n")
		line := raw
		if i >= 0 {
			line, raw = raw[:i], raw[i+1:]
		} else {
			raw = nil
		}
		if len(line) == 0 {
			continue
		}
		if bytes.HasPrefix(bytes.TrimPrefix(line, []byte{0xef, 0xbb, 0xbf}), []byte("data:")) {
			if !wrote {
				out = append(append(append(out, "data: "...), data...), '\n')
				wrote = true
			}
			continue
		}
		out = append(append(out, line...), '\n')
	}
	return append(out, '\n')
}

// extract takes the generated text out of one event.
func (g *streamGuard) extract(ev heldEvent) []streamSegment {
	data := bytes.TrimSpace(ev.data)
	if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
		return nil
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(data, &doc) != nil {
		// Not JSON: whatever it says reaches the client, so the provider
		// guardrails read it as it is.
		return []streamSegment{{text: string(data), local: true}}
	}
	var segs []streamSegment
	// localText is visible text that is not a maskable delta.
	localText := func(raw json.RawMessage) {
		var text string
		if json.Unmarshal(raw, &text) == nil {
			if text != "" {
				segs = append(segs, streamSegment{text: text, local: true})
			}
			return
		}
		if trimmed := strings.TrimSpace(string(raw)); trimmed != "" && trimmed != "null" && trimmed != "[]" && trimmed != `""` {
			segs = append(segs, streamSegment{text: string(mustJSON(json.RawMessage(trimmed))), local: true})
		}
	}
	other := func(raw json.RawMessage) {
		var text string
		if json.Unmarshal(raw, &text) == nil {
			if text != "" {
				segs = append(segs, streamSegment{text: text})
			}
			return
		}
		if trimmed := strings.TrimSpace(string(raw)); trimmed != "" && trimmed != "null" && trimmed != "{}" && trimmed != "[]" && trimmed != `""` {
			segs = append(segs, streamSegment{text: string(mustJSON(json.RawMessage(trimmed)))})
		}
	}
	stray := func(raw json.RawMessage) {
		before := len(segs)
		other(raw)
		for i := before; i < len(segs); i++ {
			segs[i].stray = true
		}
	}
	// tool is a delta of a tool call's arguments, the call named call:
	// provider guardrails read it like other text, the local ones as the
	// call's text.
	tool := func(raw json.RawMessage, call string) {
		before := len(segs)
		other(raw)
		for i := before; i < len(segs); i++ {
			segs[i].tool = call
		}
	}
	// wholeTool is a tool call's whole arguments, repeated by an event that
	// provider guardrails already read whole.
	wholeTool := func(raw json.RawMessage) {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			if !carriesValue(raw) {
				return
			}
			text = string(raw)
		}
		if strings.TrimSpace(text) != "" {
			segs = append(segs, streamSegment{toolText: text})
		}
	}
	switch g.dialect {
	case "messages":
		var kind string
		_ = json.Unmarshal(doc["type"], &kind)
		switch kind {
		case "content_block_delta":
			var delta map[string]json.RawMessage
			_ = json.Unmarshal(doc["delta"], &delta)
			var deltaType string
			_ = json.Unmarshal(delta["type"], &deltaType)
			var index int
			_ = json.Unmarshal(doc["index"], &index)
			switch deltaType {
			case "text_delta":
				var text string
				if json.Unmarshal(delta["text"], &text) == nil && text != "" {
					segs = append(segs, streamSegment{channel: "m" + strconv.Itoa(index), text: text})
				}
			case "thinking_delta":
				other(delta["thinking"])
			case "input_json_delta":
				tool(delta["partial_json"], "m"+strconv.Itoa(index))
			case "signature_delta":
			default:
				// A citation's cited text, or a new delta type.
				stray(mustJSON(delta))
			}
		case "content_block_start":
			var block map[string]json.RawMessage
			_ = json.Unmarshal(doc["content_block"], &block)
			var blockType string
			_ = json.Unmarshal(block["type"], &blockType)
			switch blockType {
			case "text":
				localText(block["text"])
				stray(unknownFields(block, textBlockFields))
			case "thinking":
				other(block["thinking"])
			case "redacted_thinking":
			case "tool_use", "server_tool_use":
				var index int
				_ = json.Unmarshal(doc["index"], &index)
				tool(block["input"], "m"+strconv.Itoa(index))
			default:
				stray(mustJSON(block))
			}
		case "message_start":
			var message map[string]json.RawMessage
			_ = json.Unmarshal(doc["message"], &message)
			localText(message["content"])
		case "message_delta", "message_stop", "content_block_stop", "ping", "error":
		default:
			// A new event type: whatever it carries is checked.
			stray(mustJSON(doc))
		}
	case "responses":
		var kind string
		_ = json.Unmarshal(doc["type"], &kind)
		switch {
		case kind == "response.output_text.delta":
			var text string
			if json.Unmarshal(doc["delta"], &text) == nil && text != "" {
				ch := responsesChannel(doc)
				if lp := strings.TrimSpace(string(doc["logprobs"])); lp != "" && lp != "null" && lp != "[]" {
					// Token logprobs repeat the text: a mask cannot rewrite
					// them, so a mask finding ends the stream.
					g.logprobs[ch] = true
				}
				g.noteDelta(ch, text)
				segs = append(segs, streamSegment{channel: ch, text: text})
			}
		case kind == "response.audio.delta" || kind == "response.output_audio.delta":
			// Base64 audio; its transcript arrives in its own deltas.
		case kind == "response.function_call_arguments.delta" || kind == "response.custom_tool_call_input.delta" || kind == "response.mcp_call_arguments.delta":
			var item int
			_ = json.Unmarshal(doc["output_index"], &item)
			tool(doc["delta"], "r"+strconv.Itoa(item))
		case strings.HasSuffix(kind, ".delta"):
			other(doc["delta"])
		case kind == "response.output_text.done":
			var text string
			if json.Unmarshal(doc["text"], &text) == nil && !g.repeats(responsesChannel(doc), text) {
				localText(doc["text"])
			}
		case kind == "response.content_part.added" || kind == "response.content_part.done":
			var part map[string]json.RawMessage
			_ = json.Unmarshal(doc["part"], &part)
			var partType, text string
			_ = json.Unmarshal(part["type"], &partType)
			_ = json.Unmarshal(part["text"], &text)
			switch {
			case partType == "output_text":
				if !g.repeats(responsesChannel(doc), text) {
					localText(part["text"])
				}
				stray(unknownFields(part, textBlockFields))
			case partType == "refusal" && kind == "response.content_part.added":
			case partType == "refusal" || partType == "reasoning_text" || partType == "summary_text":
				other(mustJSON(part))
			default:
				stray(mustJSON(part))
			}
		case kind == "response.created" || kind == "response.in_progress" || kind == "response.queued" || kind == "response.output_item.added" || kind == "error":
		case kind == "response.output_item.done" && g.maskResponses:
			// With masking in place, a message item is checked
			// like the completed response: only text that differs from its
			// deltas is new, so provider guardrails never read the unmasked
			// repeat of masked text.
			segs = append(segs, g.responsesItem(doc["item"], doc["output_index"])...)
		case strings.HasSuffix(kind, ".done"):
			// Tool arguments, reasoning and refusal text repeat their
			// deltas, but nothing proves it: they are checked again.
			if kind != "response.output_item.done" {
				other(mustJSON(doc))
				switch kind {
				case "response.function_call_arguments.done", "response.mcp_call_arguments.done":
					wholeTool(doc["arguments"])
				case "response.custom_tool_call_input.done":
					wholeTool(doc["input"])
				}
				break
			}
			// A finished item: one of a type the guard does not know (a
			// hosted tool's result) is a stray value, and so is what a
			// message's text parts carry beside their text.
			var item map[string]json.RawMessage
			_ = json.Unmarshal(doc["item"], &item)
			switch stringField(item, "type") {
			case "message":
				other(mustJSON(doc))
				for _, seg := range g.responsesItem(doc["item"], doc["output_index"]) {
					if seg.stray {
						segs = append(segs, seg)
					}
				}
			case "function_call", "custom_tool_call", "reasoning":
				other(mustJSON(doc))
				wholeTool(item["arguments"])
				wholeTool(item["input"])
			default:
				stray(mustJSON(doc))
			}
		case kind == "response.completed" || kind == "response.incomplete" || kind == "response.failed":
			var response struct {
				Output []json.RawMessage `json:"output"`
			}
			_ = json.Unmarshal(doc["response"], &response)
			var fields map[string]json.RawMessage
			_ = json.Unmarshal(doc["response"], &fields)
			stray(unknownFields(fields, responsesAnswerFields))
			for i, item := range response.Output {
				// Items already came whole in their output_item.done; only
				// message text that differs from its deltas is new here.
				var head struct {
					Type string `json:"type"`
				}
				if json.Unmarshal(item, &head) == nil && head.Type == "message" {
					segs = append(segs, g.responsesItem(item, json.RawMessage(strconv.Itoa(i)))...)
				}
			}
		default:
			// A new event type (an annotation added to a part, a hosted
			// tool's progress): whatever it carries is checked.
			stray(mustJSON(doc))
		}
	default:
		top := map[string]json.RawMessage{}
		for k, v := range doc {
			switch k {
			case "id", "object", "created", "model", "system_fingerprint", "service_tier", "choices", "usage", "error", "provider", "obfuscation":
			default:
				top[k] = v
			}
		}
		if len(top) > 0 {
			stray(mustJSON(top))
		}
		var choices []map[string]json.RawMessage
		_ = json.Unmarshal(doc["choices"], &choices)
		for _, choice := range choices {
			var index int
			_ = json.Unmarshal(choice["index"], &index)
			if text, ok := choice["text"]; ok {
				localText(text)
			}
			if lp := strings.TrimSpace(string(choice["logprobs"])); lp != "" && lp != "null" {
				g.logprobs["c"+strconv.Itoa(index)] = true
			}
			extra := map[string]json.RawMessage{}
			for k, v := range choice {
				switch k {
				case "index", "delta", "finish_reason", "logprobs", "text":
				default:
					extra[k] = v
				}
			}
			if len(extra) > 0 {
				stray(mustJSON(extra))
			}
			var delta map[string]json.RawMessage
			if json.Unmarshal(choice["delta"], &delta) != nil || delta == nil {
				continue
			}
			rest := map[string]json.RawMessage{}
			for k, v := range delta {
				switch k {
				case "role", "content", "refusal", "reasoning_content", "reasoning", "audio", "tool_calls", "function_call", "name", "tool_call_id":
				default:
					rest[k] = v
				}
			}
			var content string
			if raw, ok := delta["content"]; ok {
				if json.Unmarshal(raw, &content) == nil {
					if content != "" {
						segs = append(segs, streamSegment{channel: "c" + strconv.Itoa(index), text: content})
					}
				} else {
					// Content parts cannot be masked in place: their text
					// is scanned, and a local finding ends the stream.
					localText(raw)
				}
			}
			other(delta["refusal"])
			other(delta["reasoning_content"])
			other(delta["reasoning"])
			var audio struct {
				Transcript json.RawMessage `json:"transcript"`
			}
			if json.Unmarshal(delta["audio"], &audio) == nil {
				other(audio.Transcript)
			}
			var calls []map[string]json.RawMessage
			_ = json.Unmarshal(delta["tool_calls"], &calls)
			for position, c := range calls {
				// A call's later deltas name it by its index only.
				call := strconv.Itoa(position)
				if raw, ok := c["index"]; ok {
					call = strings.TrimSpace(string(raw))
				}
				var function struct {
					Name      json.RawMessage `json:"name"`
					Arguments json.RawMessage `json:"arguments"`
				}
				_ = json.Unmarshal(c["function"], &function)
				tool(function.Arguments, "c"+strconv.Itoa(index)+":"+call)
				var custom struct {
					Input json.RawMessage `json:"input"`
				}
				_ = json.Unmarshal(c["custom"], &custom)
				tool(custom.Input, "c"+strconv.Itoa(index)+":"+call)
			}
			var legacy struct {
				Arguments json.RawMessage `json:"arguments"`
			}
			if json.Unmarshal(delta["function_call"], &legacy) == nil {
				tool(legacy.Arguments, "c"+strconv.Itoa(index)+":f")
			}
			if len(rest) > 0 {
				stray(mustJSON(rest))
			}
		}
	}
	return segs
}

func responsesChannel(doc map[string]json.RawMessage) string {
	var item, part int
	_ = json.Unmarshal(doc["output_index"], &item)
	_ = json.Unmarshal(doc["content_index"], &part)
	return "r" + strconv.Itoa(item) + ":" + strconv.Itoa(part)
}

func (g *streamGuard) noteDelta(ch, text string) {
	h := g.deltaHash[ch]
	if h == nil {
		h = fnv.New64a()
		g.deltaHash[ch] = h
	}
	_, _ = h.Write([]byte(text))
	g.deltaLen[ch] += len(text)
}

// repeats reports whether text is exactly what the channel's deltas said.
func (g *streamGuard) repeats(ch, text string) bool {
	h := g.deltaHash[ch]
	if h == nil {
		return text == ""
	}
	other := fnv.New64a()
	_, _ = other.Write([]byte(text))
	return g.deltaLen[ch] == len(text) && other.Sum64() == h.Sum64()
}

// responsesItem is the text of a finished Responses item that its deltas
// did not already carry: message text that differs from them, and items of
// any type without deltas (hosted tool results and new types), whole.
func (g *streamGuard) responsesItem(raw, outputIndex json.RawMessage) []streamSegment {
	var item map[string]json.RawMessage
	if json.Unmarshal(raw, &item) != nil {
		return nil
	}
	var kind string
	_ = json.Unmarshal(item["type"], &kind)
	var index int
	_ = json.Unmarshal(outputIndex, &index)
	switch kind {
	case "message":
		var parts []map[string]json.RawMessage
		_ = json.Unmarshal(item["content"], &parts)
		var segs []streamSegment
		for i, p := range parts {
			var partType, text string
			_ = json.Unmarshal(p["type"], &partType)
			switch partType {
			case "output_text":
				_ = json.Unmarshal(p["text"], &text)
				if !g.repeats("r"+strconv.Itoa(index)+":"+strconv.Itoa(i), text) {
					segs = append(segs, streamSegment{text: text, local: true})
				}
				if extra := unknownFields(p, textBlockFields); extra != nil {
					segs = append(segs, streamSegment{text: string(extra), stray: true})
				}
			case "refusal":
				// Its deltas carried it.
			default:
				segs = append(segs, streamSegment{text: string(mustJSON(p)), stray: true})
			}
		}
		if extra := unknownFields(item, responsesMessageFields); extra != nil {
			segs = append(segs, streamSegment{text: string(extra), stray: true})
		}
		return segs
	case "function_call", "custom_tool_call", "reasoning":
		segs := []streamSegment{{text: string(mustJSON(item))}}
		for _, field := range []string{"arguments", "input"} {
			var text string
			if json.Unmarshal(item[field], &text) == nil && strings.TrimSpace(text) != "" {
				segs = append(segs, streamSegment{toolText: text})
			}
		}
		return segs
	}
	return []streamSegment{{text: string(mustJSON(item)), stray: true}}
}

// finish records what each guardrail did once the stream ended: the request
// event, metrics, the block alert and log, and the monitors' evaluation of
// the whole answer. complete is true when the provider stream ended (EOF or
// its own error) rather than the client leaving.
func (g *streamGuard) finish() {
	if g == nil {
		return
	}
	r := g.r
	complete := g.flushed
	for _, rail := range g.rails {
		if rail.Monitor() {
			continue
		}
		outcome := g.outcomes[rail.ID]
		switch {
		case rail.ID == g.blocked:
			outcome = "blocked"
		case outcome != "":
		case g.stopped && g.blocked == "":
			// The stream ended because it could not be checked.
			outcome = "unavailable"
		case !g.checked[rail.ID] || !complete:
			outcome = "incomplete"
		case g.total[rail.ID] > 0:
			outcome = "masked"
		default:
			outcome = "passed"
		}
		noteGuardrail(r, rail.ID, "output", outcome, g.total[rail.ID])
	}
	for id, n := range g.total {
		outcome := "masked"
		if id == g.blocked {
			outcome = "blocked"
		}
		g.s.metrics.Guardrail(id, outcome, n)
	}
	if g.blocked != "" {
		model := ""
		if u := usageFor(r); u != nil {
			model = u.model
		}
		detail := map[string]string{"model": model, "stage": "output", "stream": "true"}
		if len(g.categories) > 0 {
			detail["categories"] = strings.Join(g.categories, ",")
		}
		g.s.recordAlertEvent(g.s.current(r), "guardrail_blocked", g.blocked, detail, time.Minute)
		g.s.log.InfoContext(r.Context(), "guardrail_blocked_output", "request_id", requestIDOf(r), "guardrail_id", g.blocked, "stage", "output", "stream", true, "categories", strings.Join(g.categories, ","), "action", "stream_error")
	} else if g.stopped {
		g.s.log.LogAttrs(r.Context(), slog.LevelWarn, "guardrail_stream_ended", slog.String("request_id", requestIDOf(r)), slog.String("code", g.stopCode))
	}
	g.runMonitors(complete && !g.stopped && !g.monOverflow)
}

func (g *streamGuard) runMonitors(ok bool) {
	monitors := append(append([]config.Guardrail{}, g.localMon...), g.externMon...)
	if len(monitors) == 0 {
		return
	}
	r := g.r
	findings := map[string]int{}
	outcomes := map[string]string{}
	if ok {
		for _, rail := range g.localMon {
			for _, ch := range g.monOrder {
				_, hits := rail.Scan(g.monVisible[ch].String())
				for _, v := range hits {
					findings[rail.ID] += v
				}
			}
		}
		text := g.monAll.String()
		for _, rail := range g.externMon {
			n, _, err := g.s.checkSafetyVerdict(r.Context(), rail, []string{text}, g.s.guardCallFor(r, rail, "output"))
			if err != nil {
				outcomes[rail.ID] = "error_allowed"
				g.s.log.WarnContext(r.Context(), "guardrail_provider_failed", "request_id", requestIDOf(r), "guardrail", rail.ID, "stage", "output", "mode", "monitor", "stream", true, "error", upstreamCause(err))
				continue
			}
			findings[rail.ID] = n
		}
	}
	for _, rail := range monitors {
		outcome := outcomes[rail.ID]
		switch {
		case outcome != "":
		case g.stopped:
			outcome = "incomplete"
		case !ok:
			outcome = "error_allowed"
		}
		g.s.recordMonitor(r, rail, "output", outcome, findings[rail.ID])
	}
}

// streamFilter rewrites a relayed stream: it sees the provider bytes of
// each read and returns what the client receives.
type streamFilter interface {
	feed([]byte) []byte
	flush() []byte
}

// filterChain runs the usage filter first, then the guard.
type filterChain struct {
	first, second streamFilter
	out           []byte
}

func (c *filterChain) feed(p []byte) []byte {
	return c.second.feed(c.first.feed(p))
}

func (c *filterChain) flush() []byte {
	c.out = append(c.out[:0], c.second.feed(c.first.flush())...)
	return append(c.out, c.second.flush()...)
}
