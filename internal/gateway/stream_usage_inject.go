package gateway

import (
	"bytes"
	"encoding/json"
	"maps"

	"github.com/m7gtw/gateway/internal/config"
)

// Stream usage injection. A Chat Completions stream reports its
// usage only when the request sets stream_options.include_usage. With
// models[].stream_usage: inject and the stream_usage flag on, the gateway
// sets it when the client did not, meters the usage chunk like any other
// (request log, budgets, TPM, valuation, request events), and removes the
// usage from what the client receives: the extra final chunk with
// "choices": [] (a client indexing choices[0] fails on it) and the usage
// member every other chunk then carries. [DONE] and every other event are
// forwarded unchanged.

// streamUsageInjection says whether this chat request asks for the usage
// on the client's behalf: a stream on an inject alias whose client did not
// ask for it. A client that asked keeps its stream exactly as before. Only
// the chat ingress is concerned: the Messages, Responses and GenerateContent
// ingresses translated through the chat pipeline always ask for the usage
// themselves, since their own terminal events carry it.
func streamUsageInjection(c *config.Config, m *config.Model, ingress string, stream bool, body map[string]json.RawMessage) bool {
	if !stream || ingress != "chat" || c == nil || m == nil || !c.Features["stream_usage"] || !m.InjectsStreamUsage() {
		return false
	}
	_, ok := injectedStreamOptions(body)
	return ok
}

// injectedStreamOptions is the stream_options the provider receives when
// the gateway asks for the usage: the client's own members with
// include_usage set to true. It applies only when the client left the usage
// out: no stream_options, null, or an object whose include_usage is absent,
// null or false. Anything else (include_usage true, a value that is not an
// object, an include_usage that is not a boolean) is the client's request,
// forwarded as it is.
func injectedStreamOptions(body map[string]json.RawMessage) (json.RawMessage, bool) {
	raw, exists := body["stream_options"]
	if !exists || string(bytes.TrimSpace(raw)) == "null" {
		return json.RawMessage(`{"include_usage":true}`), true
	}
	var options map[string]json.RawMessage
	if json.Unmarshal(raw, &options) != nil || options == nil {
		return nil, false
	}
	if value, ok := options["include_usage"]; ok {
		switch string(bytes.TrimSpace(value)) {
		case "false", "null":
		default:
			return nil, false
		}
	}
	options = maps.Clone(options)
	options["include_usage"] = json.RawMessage("true")
	out, err := json.Marshal(options)
	return out, err == nil
}

// withInjectedStreamUsage returns a copy of an attempt body that asks for
// the usage. The client's body, which the cache key, guardrails and the
// next attempt read, is never changed.
func withInjectedStreamUsage(body map[string]json.RawMessage) map[string]json.RawMessage {
	options, ok := injectedStreamOptions(body)
	if !ok {
		return body
	}
	out := maps.Clone(body)
	out["stream_options"] = options
	return out
}

// usageChunkFilter removes the injected usage from a Chat Completions SSE
// stream. It holds back only the event being received, up to the
// observation bound, and forwards each event as soon as its blank line
// arrives, so it adds no read-ahead and no goroutine. An event over the
// bound is forwarded as it arrives, untouched: the usage chunk is a few
// hundred bytes, so only a running usage inside a very large chunk could
// pass that way.
type usageChunkFilter struct {
	event   []byte // raw bytes of the unfinished event
	out     []byte // reused output of one feed
	lineLen int    // bytes of the current line, terminators excluded
	afterCR bool   // a CR ended a line of the event; a LF may complete it
	// afterBlankCR: a CR ended the event's blank line, so the event was
	// decided at once, as SSE dispatches it; the LF of a CRLF that may
	// follow goes with it: dropped with a dropped event, forwarded
	// otherwise. No complete event is ever held back.
	afterBlankCR, blankDropped bool
	// passthrough forwards an oversized event until its end.
	passthrough bool
	// started: the first event was decided. Only the stream's first line
	// may start with a byte order mark, which SSE ignores.
	started bool
	// dropped and stripped count the usage chunks removed and the chunks
	// whose usage member was removed.
	dropped, stripped int
}

func newUsageChunkFilter() *usageChunkFilter {
	return &usageChunkFilter{}
}

// feed takes the bytes of one provider read and returns the bytes the
// client receives now. The result is valid until the next call.
func (f *usageChunkFilter) feed(p []byte) []byte {
	f.out = f.out[:0]
	for _, b := range p {
		if f.afterBlankCR {
			f.afterBlankCR = false
			if b == '\n' {
				if !f.blankDropped {
					f.out = append(f.out, b)
				}
				continue
			}
		}
		if f.afterCR {
			f.afterCR = false
			if b == '\n' {
				// The LF of a CRLF whose CR already ended the line.
				f.add(b)
				continue
			}
		}
		f.add(b)
		if b != '\r' && b != '\n' {
			f.lineLen++
			if !f.passthrough && len(f.event) > streamUsageMaxEventBytes {
				f.out = append(f.out, f.event...)
				f.event = f.event[:0]
				f.passthrough = true
			}
			continue
		}
		blank := f.lineLen == 0
		f.lineLen = 0
		if blank {
			dropped := f.endEvent()
			if b == '\r' {
				f.afterBlankCR, f.blankDropped = true, dropped
			}
			continue
		}
		if b == '\r' {
			f.afterCR = true
		}
	}
	return f.out
}

func (f *usageChunkFilter) add(b byte) {
	if f.passthrough {
		f.out = append(f.out, b)
		return
	}
	f.event = append(f.event, b)
}

// flush returns what is still held when the provider stream ends: only an
// event the provider never finished, forwarded as received, as it would
// have been.
func (f *usageChunkFilter) flush() []byte {
	f.out = append(f.out[:0], f.event...)
	f.event = f.event[:0]
	return f.out
}

// endEvent decides one complete event: drop the usage-only chunk, remove
// the usage member from any other chunk, forward everything else. It
// reports whether the event was dropped.
func (f *usageChunkFilter) endEvent() bool {
	first := !f.started
	f.started = true
	if f.passthrough {
		f.passthrough = false
		return false
	}
	event := f.event
	f.event = f.event[:0]
	kept := f.filterEvent(event, first)
	f.out = append(f.out, kept...)
	return kept == nil
}

// sseDataLine is the value span of one data line inside a raw event.
type sseDataLine struct{ start, end int }

func (f *usageChunkFilter) filterEvent(event []byte, first bool) []byte {
	skip := 0
	if first && bytes.HasPrefix(event, []byte{0xef, 0xbb, 0xbf}) {
		skip = 3
	}
	lines := sseDataLines(event, skip)
	if len(lines) == 0 {
		return event
	}
	var data []byte
	if len(lines) == 1 {
		data = event[lines[0].start:lines[0].end]
	} else {
		for i, l := range lines {
			if i > 0 {
				data = append(data, '\n')
			}
			data = append(data, event[l.start:l.end]...)
		}
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return event
	}
	members := jsonObjectMembers(trimmed)
	// A repeated member counts by its last value, as the observer reads it.
	usage, usageReported, noChoices := false, false, true
	for _, m := range members {
		value := trimmed[m.valueStart:m.valueEnd]
		switch m.name {
		case "usage":
			usage = true
			usageReported = string(value) != "null"
		case "choices":
			noChoices = string(value) == "null" || emptyJSONArray(value)
		}
	}
	if !usage {
		return event
	}
	// The usage-only chunk exists because the usage was asked for. Its
	// choices are an empty list by contract; a compatible backend may
	// leave them out or null, which a client indexing choices[0] fails on
	// just the same.
	if noChoices && usageReported {
		f.dropped++
		return nil
	}
	// Any other chunk keeps everything but its usage member. A JSON split
	// over several data lines is left as it is: rewriting it would change
	// its framing, and its usage is a null or a running count.
	if len(lines) != 1 {
		return event
	}
	value := event[lines[0].start:lines[0].end]
	offset := bytes.Index(value, trimmed)
	edited, ok := withoutJSONMember(trimmed, "usage")
	if offset < 0 || !ok {
		return event
	}
	f.stripped++
	out := make([]byte, 0, len(event))
	out = append(out, event[:lines[0].start+offset]...)
	out = append(out, edited...)
	return append(out, event[lines[0].start+offset+len(trimmed):]...)
}

// sseDataLines finds the value of every data line of one raw event, with
// the SSE line rules the observer uses: CR, LF or CRLF ends a line, a line
// starting with a colon is a comment, and one space after the colon is
// not part of the value.
func sseDataLines(event []byte, skip int) []sseDataLine {
	var lines []sseDataLine
	start := skip
	for i := skip; i <= len(event); i++ {
		if i < len(event) && event[i] != '\r' && event[i] != '\n' {
			continue
		}
		line := event[start:i]
		if field, value, found := bytes.Cut(line, []byte(":")); len(line) > 0 && line[0] != ':' && string(field) == "data" {
			valueStart := start + len(field)
			if found {
				valueStart++
				if len(value) > 0 && value[0] == ' ' {
					valueStart++
				}
			}
			lines = append(lines, sseDataLine{valueStart, i})
		}
		if i < len(event) && event[i] == '\r' && i+1 < len(event) && event[i+1] == '\n' {
			i++
		}
		start = i + 1
	}
	return lines
}

// jsonMember is one top-level member of a JSON object: the span from its
// key to the end of its value, and its value's span.
type jsonMember struct {
	name                 string
	start, end           int
	valueStart, valueEnd int
}

// jsonObjectMembers lists the top-level members of one JSON object that
// json.Valid accepted, keeping their exact byte spans.
func jsonObjectMembers(data []byte) []jsonMember {
	var members []jsonMember
	i := skipJSONSpace(data, 0)
	if i >= len(data) || data[i] != '{' {
		return nil
	}
	i++
	for {
		i = skipJSONSpace(data, i)
		if i >= len(data) || data[i] == '}' {
			return members
		}
		if data[i] == ',' {
			i++
			continue
		}
		keyStart := i
		keyEnd := skipJSONValue(data, i)
		var name string
		if json.Unmarshal(data[keyStart:keyEnd], &name) != nil {
			return nil
		}
		i = skipJSONSpace(data, keyEnd)
		if i >= len(data) || data[i] != ':' {
			return nil
		}
		valueStart := skipJSONSpace(data, i+1)
		valueEnd := skipJSONValue(data, valueStart)
		members = append(members, jsonMember{name: name, start: keyStart, end: valueEnd, valueStart: valueStart, valueEnd: valueEnd})
		i = valueEnd
	}
}

// withoutJSONMember removes every top-level member called name, with the
// comma that separated it, and leaves every other byte as it was.
func withoutJSONMember(data []byte, name string) ([]byte, bool) {
	out := data
	for {
		members := jsonObjectMembers(out)
		at := -1
		for i, m := range members {
			if m.name == name {
				at = i
				break
			}
		}
		if at < 0 {
			return out, json.Valid(out)
		}
		var from, to int
		switch {
		case at+1 < len(members):
			from, to = members[at].start, members[at+1].start
		case at > 0:
			from, to = members[at-1].end, members[at].end
		default:
			from, to = members[at].start, members[at].end
		}
		next := make([]byte, 0, len(out)-(to-from))
		next = append(next, out[:from]...)
		out = append(next, out[to:]...)
	}
}

func emptyJSONArray(value []byte) bool {
	value = bytes.TrimSpace(value)
	return len(value) >= 2 && value[0] == '[' && value[len(value)-1] == ']' && len(bytes.TrimSpace(value[1:len(value)-1])) == 0
}

func skipJSONSpace(data []byte, i int) int {
	for i < len(data) && (data[i] == ' ' || data[i] == '\t' || data[i] == '\n' || data[i] == '\r') {
		i++
	}
	return i
}

// skipJSONValue returns the end of the valid JSON value starting at i.
func skipJSONValue(data []byte, i int) int {
	if i >= len(data) {
		return i
	}
	switch data[i] {
	case '"':
		for i++; i < len(data); i++ {
			switch data[i] {
			case '\\':
				i++
			case '"':
				return i + 1
			}
		}
		return i
	case '{', '[':
		depth := 0
		for ; i < len(data); i++ {
			switch data[i] {
			case '"':
				i = skipJSONValue(data, i) - 1
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return i + 1
				}
			}
		}
		return i
	default:
		for i < len(data) && data[i] != ',' && data[i] != '}' && data[i] != ']' && data[i] != ' ' && data[i] != '\t' && data[i] != '\n' && data[i] != '\r' {
			i++
		}
		return i
	}
}
