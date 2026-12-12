package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

// The answer side of reversible masking (guardrail_reversible.go).
//
// answerRestorer sits directly above the client's connection (and its SSE
// keepalive), under the request's statusWriter and so under everything
// else: the output guardrails, the semantic cache, usage and stream
// observers, translators, content capture, the held body and the body cost
// all read the answer with its placeholders. Only the bytes that leave for
// the client carry the values, and nothing reads those bytes back.
//
// A JSON answer is kept until the request ends and restored whole. A
// stream is restored event by event, never adding, dropping or reordering
// one: a placeholder cut by the end of a text delta is carried into the
// next delta of the same text, the first event leaving without the cut
// piece. Events that carry no answer at all (a comment, a ping, a usage
// chunk) wait behind the held one and leave after it, in their order. When
// the next event is not that text's (another choice, a tool call, the end
// of a block or of the stream, a stream that was cut) the held event leaves
// as the provider sent it, the piece of placeholder included: an incomplete
// placeholder stands for nothing and is never completed by a guess.

const (
	restoreUndecided = iota
	// restorePass sends everything on as it is: not an answer of the
	// dialect, or one that can no longer be rewritten.
	restorePass
	restoreJSON
	restoreStream
)

// restoreEventLimit bounds one stream event the restorer holds to rewrite;
// a larger one goes out as it came.
const restoreEventLimit = 1 << 20

type answerRestorer struct {
	http.ResponseWriter
	vault   *placeholderVault
	dialect string
	mode    int
	status  int
	// body is a JSON answer kept until the request ends.
	body []byte
	// event is the stream event being received; afterCR and lineLen frame
	// it as SSE does (a line ends at CR, LF or CRLF, an event at a blank
	// line). oversize says its beginning already left unread.
	event    []byte
	afterCR  bool
	lineLen  int
	oversize bool
	// held is the event waiting for the next one of its text.
	held *heldDelta
	// opening is, per visible text of the stream, its first two characters
	// that are not spacing: they say whether it is a JSON document (a
	// structured output), whose values are then written escaped.
	opening map[string]string
	failed  bool
}

// restoreWaitLimit bounds the events that wait behind a held one.
const restoreWaitLimit = 16

// heldDelta is a stream event whose text ended in what may be the
// beginning of a placeholder.
type heldDelta struct {
	channel string
	// tail is the piece of placeholder; whole is the event as it leaves
	// when the placeholder never completes, cut the event without the tail.
	tail       string
	whole, cut []byte
	// after are the events without answer text that came since, to leave
	// right after this one.
	after [][]byte
}

// restorer is the writer under this one that puts the values of the
// request's reversible masks back into the answer, when the request has
// one. It is found by its type rather than kept in a field, so a request
// without one carries nothing for it. The content tap, the held body and
// the body cost are above it and read the placeholders.
func (w *statusWriter) restorer() *answerRestorer {
	restore, _ := w.ResponseWriter.(*answerRestorer)
	return restore
}

// restoreWith makes the answer of this request leave with the vault's
// values in place of their placeholders. The first call decides.
func (w *statusWriter) restoreWith(v *placeholderVault, dialect string) {
	if w.restorer() != nil {
		return
	}
	restore := &answerRestorer{ResponseWriter: w.ResponseWriter, vault: v, dialect: dialect}
	if w.wrote && !w.holding {
		// The status already left with its headers: a stream can still be
		// restored, a body announced with its length cannot.
		restore.mode = restorePass
		if w.status == http.StatusOK && eventStream(w.Header()) {
			restore.mode = restoreStream
		}
	}
	w.ResponseWriter = restore
}

// finishRestore sends what the restorer still holds, once the handler
// returned, and returns the restorer (nil for a request without one).
func (w *statusWriter) finishRestore() *answerRestorer {
	restore := w.restorer()
	if restore == nil {
		return nil
	}
	restore.finish()
	if restore.failed {
		w.writeFailed = true
	}
	return restore
}

func (a *answerRestorer) Unwrap() http.ResponseWriter { return a.ResponseWriter }

func (a *answerRestorer) WriteHeader(status int) {
	if a.mode != restoreUndecided {
		return
	}
	if status < 200 {
		// An informational status: the answer's own is still to come.
		// gateway:problem-logged the calling failure boundary owns the cause before this transparent writer
		a.ResponseWriter.WriteHeader(status)
		return
	}
	h := a.Header()
	encoded := h.Get("Content-Encoding") != "" && !strings.EqualFold(h.Get("Content-Encoding"), "identity")
	switch {
	case encoded || status == http.StatusNoContent || status == http.StatusNotModified:
		a.mode = restorePass
	case status == http.StatusOK && eventStream(h):
		a.mode = restoreStream
		h.Del("Content-Length")
	default:
		// Held, whatever type the provider declared for it: these routes
		// answer a stream or one JSON body, and its length changes with the
		// values. A body that is not the route's answer leaves as it came.
		a.mode, a.status = restoreJSON, status
		return
	}
	// gateway:problem-logged the calling failure boundary owns the cause before this transparent writer
	a.ResponseWriter.WriteHeader(status)
}

func (a *answerRestorer) Write(p []byte) (int, error) {
	if a.mode == restoreUndecided {
		a.WriteHeader(http.StatusOK)
	}
	switch a.mode {
	case restoreJSON:
		if len(a.body)+len(p) > guardedAnswerLimit {
			// Too large to rewrite: it leaves with its placeholders.
			a.mode = restorePass
			// gateway:problem-logged the calling failure boundary owns the cause before this transparent writer
			a.ResponseWriter.WriteHeader(a.status)
			if err := a.send(a.body); err != nil {
				return 0, err
			}
			a.body = nil
			return len(p), a.send(p)
		}
		a.body = append(a.body, p...)
		return len(p), nil
	case restoreStream:
		return len(p), a.feed(p)
	}
	return len(p), a.send(p)
}

// send writes to the client and remembers a failure.
func (a *answerRestorer) send(p []byte) error {
	if len(p) == 0 {
		return nil
	}
	n, err := a.ResponseWriter.Write(p) // #nosec G705 -- the provider's answer relayed with the provider's own Content-Type, as every proxied response is; only placeholders this request issued are replaced
	if err == nil && n != len(p) {
		err = errors.New("short write to the client")
	}
	if err != nil {
		a.failed = true
	}
	return err
}

// FlushError is what http.ResponseController calls. A JSON answer is held
// until finish; a stream's complete events already left.
func (a *answerRestorer) FlushError() error {
	if a.mode == restoreJSON || a.mode == restoreUndecided {
		return nil
	}
	err := http.NewResponseController(a.ResponseWriter).Flush()
	if errors.Is(err, http.ErrNotSupported) {
		return nil
	}
	return err
}

// finish ends the answer: the JSON body leaves restored, a stream's held
// event and unfinished bytes leave as they are.
func (a *answerRestorer) finish() {
	switch a.mode {
	case restoreJSON:
		a.mode = restorePass
		out := a.vault.restoreAnswer(a.dialect, a.body)
		a.body = nil
		if h := a.Header(); h.Get("Content-Length") != "" {
			h.Set("Content-Length", strconv.Itoa(len(out)))
		}
		// gateway:problem-logged the calling failure boundary owns the cause before this transparent writer
		a.ResponseWriter.WriteHeader(a.status)
		_ = a.send(out)
	case restoreStream:
		a.mode = restorePass
		_ = a.release()
		_ = a.send(a.event)
		a.event = nil
	default:
		return
	}
	if err := http.NewResponseController(a.ResponseWriter).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		a.failed = true
	}
}

// release sends the held event as the provider sent it, and the events
// that waited behind it.
func (a *answerRestorer) release() error {
	if a.held == nil {
		return nil
	}
	held := a.held
	a.held = nil
	return a.sendAll(held.whole, held.after)
}

// sendAll sends one event and those that waited behind it.
func (a *answerRestorer) sendAll(first []byte, after [][]byte) error {
	if err := a.send(first); err != nil {
		return err
	}
	for _, raw := range after {
		if err := a.send(raw); err != nil {
			return err
		}
	}
	return nil
}

// noteOpening records the first two characters of a visible text that are
// not spacing, from the deltas as the provider wrote them.
func (a *answerRestorer) noteOpening(channel, text string) {
	seen := a.opening[channel]
	for i := 0; i < len(text) && len(seen) < 2; i++ {
		if c := text[i]; c != ' ' && c != '\n' && c != '\r' && c != '\t' {
			seen += text[i : i+1]
		}
	}
	if a.opening == nil {
		a.opening = map[string]string{}
	}
	a.opening[channel] = seen
}

// jsonOpening reports whether a text that opens with these two characters
// is a JSON document: an object opens with a brace and a member name or its
// end, a list with a bracket and a JSON value. A placeholder opens with a
// bracket and a capital letter, which no JSON value does, so an answer that
// begins with one is plain text, as answerText reads a whole answer.
func jsonOpening(opening string) bool {
	if len(opening) < 2 {
		return false
	}
	switch opening[0] {
	case '{':
		return opening[1] == '"' || opening[1] == '}'
	case '[':
		return strings.IndexByte(`"{[]-0123456789tfn`, opening[1]) >= 0
	}
	return false
}

// feed frames the stream's bytes into events and restores each.
func (a *answerRestorer) feed(p []byte) error {
	for _, b := range p {
		a.event = append(a.event, b)
		if b == '\n' && a.afterCR {
			// The LF of a CRLF whose CR already ended the line.
			a.afterCR = false
			continue
		}
		a.afterCR = b == '\r'
		if b != '\r' && b != '\n' {
			a.lineLen++
			if len(a.event) > restoreEventLimit {
				// Too large to rewrite: what came so far leaves now, and the
				// rest of the event follows it unread.
				if err := a.release(); err != nil {
					return err
				}
				if err := a.send(a.event); err != nil {
					return err
				}
				a.event, a.oversize = a.event[:0], true
			}
			continue
		}
		blank := a.lineLen == 0
		a.lineLen = 0
		if !blank {
			continue
		}
		raw := a.event
		a.event = nil
		var err error
		if a.oversize {
			a.oversize = false
			err = a.send(raw)
		} else {
			err = a.dispatch(raw)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// unrelated reports whether an event carries nothing of the answer: no data
// at all (a comment, a blank block), a Messages ping, or a Chat Completions
// chunk without choices (usage alone). Every other event without a text
// delta may end a text and is not held back.
func (a *answerRestorer) unrelated(raw, data []byte) bool {
	if !bytes.Contains(raw, []byte("data:")) {
		return true
	}
	var doc struct {
		Type    string            `json:"type"`
		Choices []json.RawMessage `json:"choices"`
		Error   json.RawMessage   `json:"error"`
	}
	if json.Unmarshal(data, &doc) != nil || len(doc.Error) > 0 {
		return false
	}
	switch a.dialect {
	case "messages":
		return doc.Type == "ping"
	case "chat":
		return len(doc.Choices) == 0 && bytes.Contains(data, []byte(`"choices"`))
	}
	return false
}

// eventData returns the data of an event with exactly one data line that
// holds a JSON object; any other event is not rewritten.
func eventData(raw []byte) ([]byte, bool) {
	var data []byte
	found := 0
	for rest := bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}); len(rest) > 0; {
		line := rest
		if i := bytes.IndexAny(rest, "\r\n"); i >= 0 {
			line, rest = rest[:i], rest[i+1:]
		} else {
			rest = nil
		}
		if value, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			data = bytes.TrimPrefix(value, []byte(" "))
			found++
		}
	}
	trimmed := bytes.TrimSpace(data)
	return data, found == 1 && len(trimmed) > 0 && trimmed[0] == '{'
}

// textDelta is one text an event adds to: visible text or the arguments of
// a tool call, of one channel of the stream.
type textDelta struct {
	channel string
	// fragment says the text is a piece of a JSON document (a function's
	// arguments): a value is written into it escaped.
	fragment bool
	text     string
	// store writes the text back into the event's document.
	store func(string)
}

// streamEvent is one decoded event: the deltas it carries and a function
// that encodes the document after they, or the whole texts it repeats,
// changed.
type streamEvent struct {
	deltas  []*textDelta
	changed bool
	encode  func() []byte
}

// dispatch restores one complete event and sends what can leave.
func (a *answerRestorer) dispatch(raw []byte) error {
	var ev *streamEvent
	data, ok := eventData(raw)
	if ok {
		ev, ok = a.decode(data)
	}
	if !ok {
		// An event with no answer in it does not end the wait for the rest
		// of a placeholder: it leaves after the held event, in its place.
		if a.held != nil && len(a.held.after) < restoreWaitLimit && a.unrelated(raw, data) {
			a.held.after = append(a.held.after, raw)
			return nil
		}
		if err := a.release(); err != nil {
			return err
		}
		return a.send(raw)
	}
	for _, d := range ev.deltas {
		if !d.fragment {
			a.noteOpening(d.channel, d.text)
		}
	}
	// The held event leaves now: without its piece of placeholder when this
	// event continues its text, as it came otherwise.
	if held := a.held; held != nil {
		a.held = nil
		out := held.whole
		for _, d := range ev.deltas {
			if d.channel == held.channel {
				out, d.text = held.cut, held.tail+d.text
				ev.changed = true
				d.store(d.text)
				break
			}
		}
		if err := a.sendAll(out, held.after); err != nil {
			return err
		}
	}
	var hold *textDelta
	tail := ""
	for _, d := range ev.deltas {
		escaped := d.fragment || jsonOpening(a.opening[d.channel])
		// Only an event with one text can wait for the next: the piece of
		// placeholder is found on the text as the provider wrote it.
		piece := ""
		if len(ev.deltas) == 1 {
			piece = a.vault.partial(d.text)
		}
		body := d.text[:len(d.text)-len(piece)]
		restored := a.vault.replace(body, escaped, true)
		if restored != body {
			ev.changed = true
		}
		d.text = restored + piece
		d.store(d.text)
		if piece != "" {
			hold, tail = d, piece
		}
	}
	out := raw
	if ev.changed {
		out = rebuildEvent(raw, ev.encode())
	}
	if hold == nil {
		return a.send(out)
	}
	hold.store(strings.TrimSuffix(hold.text, tail))
	a.held = &heldDelta{channel: hold.channel, tail: tail, whole: out, cut: rebuildEvent(raw, ev.encode())}
	return nil
}

// decode reads the texts of one event of the dialect. ok is false for an
// event that carries none the gateway restores.
func (a *answerRestorer) decode(data []byte) (*streamEvent, bool) {
	var doc map[string]json.RawMessage
	if json.Unmarshal(data, &doc) != nil || doc == nil {
		return nil, false
	}
	ev := &streamEvent{encode: func() []byte { return plainJSON(doc) }}
	switch a.dialect {
	case "messages":
		a.decodeMessages(doc, ev)
	case "responses":
		a.decodeResponses(doc, ev)
	default:
		a.decodeChat(doc, ev)
	}
	return ev, len(ev.deltas) > 0 || ev.changed
}

// stringMember adds the string member of an object as a delta of the
// channel; store re-encodes the object into its parent.
func stringMember(ev *streamEvent, object map[string]json.RawMessage, member, channel string, fragment bool, store func()) {
	var text string
	if raw, ok := object[member]; !ok || json.Unmarshal(raw, &text) != nil || text == "" {
		return
	}
	ev.deltas = append(ev.deltas, &textDelta{channel: channel, fragment: fragment, text: text, store: func(next string) {
		object[member] = quoteJSONText(next)
		store()
	}})
}

// decodeChat reads a Chat Completions chunk: each choice's content delta
// and the argument deltas of its tool calls.
func (a *answerRestorer) decodeChat(doc map[string]json.RawMessage, ev *streamEvent) {
	var choices []map[string]json.RawMessage
	if json.Unmarshal(doc["choices"], &choices) != nil {
		return
	}
	for _, choice := range choices {
		var delta map[string]json.RawMessage
		if json.Unmarshal(choice["delta"], &delta) != nil || delta == nil {
			continue
		}
		index := strings.TrimSpace(string(choice["index"]))
		storeDelta := func() {
			choice["delta"] = plainJSON(delta)
			doc["choices"] = plainJSON(choices)
		}
		stringMember(ev, delta, "content", "c"+index, false, storeDelta)
		var calls []map[string]json.RawMessage
		if json.Unmarshal(delta["tool_calls"], &calls) == nil {
			for position, call := range calls {
				// A call's later deltas name it by its index only.
				name := strconv.Itoa(position)
				if raw, ok := call["index"]; ok {
					name = strings.TrimSpace(string(raw))
				}
				for _, kind := range [][2]string{{"function", "arguments"}, {"custom", "input"}} {
					var inner map[string]json.RawMessage
					if json.Unmarshal(call[kind[0]], &inner) != nil || inner == nil {
						continue
					}
					stringMember(ev, inner, kind[1], "c"+index+":"+name+":"+kind[0], kind[0] == "function", func() {
						call[kind[0]] = plainJSON(inner)
						delta["tool_calls"] = plainJSON(calls)
						storeDelta()
					})
				}
			}
		}
		var legacy map[string]json.RawMessage
		if json.Unmarshal(delta["function_call"], &legacy) == nil && legacy != nil {
			stringMember(ev, legacy, "arguments", "c"+index+":f", true, func() {
				delta["function_call"] = plainJSON(legacy)
				storeDelta()
			})
		}
	}
}

// decodeMessages reads a Messages event: the text and partial JSON deltas
// of a content block, and the block a content_block_start opens.
func (a *answerRestorer) decodeMessages(doc map[string]json.RawMessage, ev *streamEvent) {
	index := strings.TrimSpace(string(doc["index"]))
	switch rawJSONString(doc["type"]) {
	case "content_block_delta":
		var delta map[string]json.RawMessage
		if json.Unmarshal(doc["delta"], &delta) != nil || delta == nil {
			return
		}
		store := func() { doc["delta"] = plainJSON(delta) }
		switch rawJSONString(delta["type"]) {
		case "text_delta":
			stringMember(ev, delta, "text", "m"+index, false, store)
		case "input_json_delta":
			stringMember(ev, delta, "partial_json", "m"+index, true, store)
		}
	case "content_block_start":
		// A block that opens with its text or its input already in it.
		if out, changed := a.vault.restoreBlocks("messages", doc["content_block"]); changed {
			doc["content_block"], ev.changed = out, true
		}
	}
}

// decodeResponses reads a Responses event: the output text and argument
// deltas, and the events that say a text, an item or the response whole.
func (a *answerRestorer) decodeResponses(doc map[string]json.RawMessage, ev *streamEvent) {
	whole := func(object map[string]json.RawMessage, member string, restore func(string) string, store func()) {
		var text string
		if raw, ok := object[member]; !ok || json.Unmarshal(raw, &text) != nil {
			return
		}
		if next := restore(text); next != text {
			object[member], ev.changed = quoteJSONText(next), true
			store()
		}
	}
	plain := func(s string) string { return a.vault.replace(s, false, true) }
	item := strings.TrimSpace(string(doc["output_index"]))
	switch kind := rawJSONString(doc["type"]); kind {
	case "response.output_text.delta":
		stringMember(ev, doc, "delta", responsesChannel(doc), false, func() {})
	case "response.function_call_arguments.delta":
		stringMember(ev, doc, "delta", "r"+item+":a", true, func() {})
	case "response.custom_tool_call_input.delta":
		stringMember(ev, doc, "delta", "r"+item+":i", false, func() {})
	case "response.output_text.done":
		whole(doc, "text", a.vault.answerText, func() {})
	case "response.function_call_arguments.done":
		whole(doc, "arguments", a.vault.answerText, func() {})
	case "response.custom_tool_call_input.done":
		whole(doc, "input", plain, func() {})
	case "response.content_part.added", "response.content_part.done":
		var part map[string]json.RawMessage
		if json.Unmarshal(doc["part"], &part) == nil && rawJSONString(part["type"]) == "output_text" {
			whole(part, "text", a.vault.answerText, func() { doc["part"] = plainJSON(part) })
		}
	case "response.output_item.added", "response.output_item.done":
		if out, changed := a.vault.restoreBlocks("responses", doc["item"]); changed {
			doc["item"], ev.changed = out, true
		}
	case "response.created", "response.in_progress", "response.completed", "response.incomplete", "response.failed":
		if raw, ok := doc["response"]; ok {
			if out := a.vault.restoreAnswer("responses", raw); !bytes.Equal(out, raw) {
				doc["response"], ev.changed = out, true
			}
		}
	}
}

// restoreBlocks restores one content block of a Messages answer or one
// output item of a Responses answer, as restoreAnswer restores a list of
// them.
func (v *placeholderVault) restoreBlocks(dialect string, raw json.RawMessage) (json.RawMessage, bool) {
	if len(raw) == 0 || !bytes.Contains(raw, []byte("[")) {
		return raw, false
	}
	member := "content"
	if dialect == "responses" {
		member = "output"
	}
	answer := append(append([]byte(`{"`+member+`":[`), raw...), "]}"...)
	var out map[string][]json.RawMessage
	restored := v.restoreAnswer(dialect, answer)
	if bytes.Equal(restored, answer) || json.Unmarshal(restored, &out) != nil || len(out[member]) != 1 {
		return raw, false
	}
	return out[member][0], true
}
