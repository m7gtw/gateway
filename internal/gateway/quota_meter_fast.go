package gateway

import (
	"bytes"
	"encoding/json"
	"unicode/utf8"
)

// The provider meters of the translated streams (Anthropic, Gemini and
// Responses adapters) prove the native usage from every event of the
// answer, and each event used to be read whole into a generic tree by
// quotaJSONObject, a token-by-token decode, although most events are text
// deltas the meter only needs to find well-formed. The fast paths
// below prove from the bytes what that decode would conclude and decline
// everything else, which the full meter then reads as before.
//
// They never decide against the full meter. The rules they rely on:
//   - quotaJSONObject accepts the event exactly when it is valid UTF-8,
//     one valid JSON object, without a repeated key in any object, within
//     64 levels and 2^18 values. scanQuotaObject proves all of it, with
//     margins, for an event whose keys have no escapes: a raw key is then
//     the decoded name, so comparing raw keys finds every repeat.
//   - A member the meter reads by value is read from its raw bytes only
//     when they are a plain string without escapes, the decoded string
//     itself; anything else declines.
//   - A member the meter reads as a tree (Gemini usageMetadata) is decoded
//     alone with the same decoder settings (UseNumber), which builds the
//     same tree once repeats are excluded, and handed to the same code.

const (
	quotaScanMaxDepth = 60
	quotaScanMaxNodes = 200000
	quotaScanMaxKeys  = 64
)

// quotaMember is one top-level member of a scanned event.
type quotaMember struct {
	key, value []byte
}

type quotaScan struct {
	data    []byte
	pos     int
	nodes   int
	members []quotaMember
}

// scanQuotaObject reports whether quotaJSONObject would accept data, and
// returns its top-level members (raw key and raw value) when it does;
// false means only that the scan cannot prove it.
func scanQuotaObject(data []byte, members []quotaMember) ([]quotaMember, bool) {
	if !utf8.Valid(data) || !json.Valid(data) {
		return nil, false
	}
	s := quotaScan{data: data, members: members[:0]}
	s.space()
	if s.peek() != '{' {
		return nil, false
	}
	if !s.value(0) {
		return nil, false
	}
	return s.members, true
}

func (s *quotaScan) peek() byte {
	if s.pos < len(s.data) {
		return s.data[s.pos]
	}
	return 0
}

func (s *quotaScan) space() {
	for s.pos < len(s.data) {
		switch s.data[s.pos] {
		case ' ', '\t', '\n', '\r':
			s.pos++
		default:
			return
		}
	}
}

// str passes over a string and reports whether it has no escapes.
func (s *quotaScan) str() ([]byte, bool) {
	s.pos++
	start, plain := s.pos, true
	for s.pos < len(s.data) {
		switch s.data[s.pos] {
		case '"':
			raw := s.data[start:s.pos]
			s.pos++
			return raw, plain
		case '\\':
			plain = false
			s.pos += 2
		default:
			s.pos++
		}
	}
	return nil, false
}

// value passes over one value at the given nesting level (the data is
// valid JSON), counting it as the decoder counts values.
func (s *quotaScan) value(level int) bool {
	s.nodes++
	if s.nodes > quotaScanMaxNodes || level > quotaScanMaxDepth {
		return false
	}
	s.space()
	switch s.peek() {
	case '{':
		return s.object(level)
	case '[':
		s.pos++
		s.space()
		if s.peek() == ']' {
			s.pos++
			return true
		}
		for {
			if !s.value(level + 1) {
				return false
			}
			s.space()
			if s.peek() == ',' {
				s.pos++
				continue
			}
			s.pos++ // ]
			return true
		}
	case '"':
		// A string value may have escapes (a text delta with a newline);
		// only keys must not.
		raw, _ := s.str()
		return raw != nil
	default:
		for s.pos < len(s.data) {
			switch s.data[s.pos] {
			case ',', '}', ']', ' ', '\t', '\n', '\r':
				return true
			}
			s.pos++
		}
		return true
	}
}

func (s *quotaScan) object(level int) bool {
	s.pos++ // {
	var keys [quotaScanMaxKeys][]byte
	n := 0
	s.space()
	if s.peek() == '}' {
		s.pos++
		return true
	}
	for {
		s.space()
		key, plain := s.str()
		if !plain || n == len(keys) {
			return false
		}
		for _, k := range keys[:n] {
			if bytes.Equal(k, key) {
				return false
			}
		}
		keys[n] = key
		n++
		s.space()
		s.pos++ // :
		s.space()
		start := s.pos
		if !s.value(level + 1) {
			return false
		}
		if level == 0 {
			s.members = append(s.members, quotaMember{key: key, value: s.data[start:s.pos]})
		}
		s.space()
		if s.peek() == ',' {
			s.pos++
			continue
		}
		s.pos++ // }
		return true
	}
}

// tree builds the value at pos as a json.Decoder with UseNumber builds it
// (maps, slices, json.Number, strings, booleans and nil), for a value the
// scan already proved valid and free of repeated keys.
func (s *quotaScan) tree() (any, bool) {
	s.space()
	switch s.peek() {
	case '{':
		s.pos++
		object := map[string]any{}
		s.space()
		if s.peek() == '}' {
			s.pos++
			return object, true
		}
		for {
			s.space()
			key, plain := s.str()
			if !plain {
				return nil, false
			}
			s.space()
			s.pos++ // :
			value, ok := s.tree()
			if !ok {
				return nil, false
			}
			object[string(key)] = value
			s.space()
			if s.peek() == ',' {
				s.pos++
				continue
			}
			s.pos++ // }
			return object, true
		}
	case '[':
		s.pos++
		array := []any{}
		s.space()
		if s.peek() == ']' {
			s.pos++
			return array, true
		}
		for {
			value, ok := s.tree()
			if !ok {
				return nil, false
			}
			array = append(array, value)
			s.space()
			if s.peek() == ',' {
				s.pos++
				continue
			}
			s.pos++ // ]
			return array, true
		}
	case '"':
		start := s.pos
		raw, plain := s.str()
		if plain {
			return string(raw), true
		}
		var value string
		if json.Unmarshal(s.data[start:s.pos], &value) != nil {
			return nil, false
		}
		return value, true
	case 't':
		s.pos += 4
		return true, true
	case 'f':
		s.pos += 5
		return false, true
	case 'n':
		s.pos += 4
		return nil, true
	default:
		start := s.pos
		for s.pos < len(s.data) {
			switch s.data[s.pos] {
			case ',', '}', ']', ' ', '\t', '\n', '\r':
				return json.Number(s.data[start:s.pos]), true
			}
			s.pos++
		}
		return json.Number(s.data[start:s.pos]), true
	}
}

func quotaMemberValue(members []quotaMember, key string) ([]byte, bool) {
	for _, m := range members {
		if string(m.key) == key {
			return m.value, true
		}
	}
	return nil, false
}

// quotaPlainType reads the type member as the meter's type switch sees
// it: absent or not a string matches no case (""), a plain string is
// itself; an escaped string declines.
func quotaPlainType(members []quotaMember) (string, bool) {
	raw, ok := quotaMemberValue(members, "type")
	if !ok || raw[0] != '"' {
		return "", true
	}
	if bytes.IndexByte(raw, '\\') >= 0 {
		return "", false
	}
	return string(raw[1 : len(raw)-1]), true
}

func (a *anthropicStreamMeter) event(data []byte) {
	if a.invalid || a.eventFast(data) {
		return
	}
	a.eventFull(data)
}

// eventFast accepts the events the full meter leaves as they were: a
// well-formed event of a type it does not check.
func (a *anthropicStreamMeter) eventFast(data []byte) bool {
	var buf [8]quotaMember
	members, ok := scanQuotaObject(data, buf[:0])
	if !ok {
		return false
	}
	kind, ok := quotaPlainType(members)
	if !ok {
		return false
	}
	switch kind {
	case "message_start", "content_block_start", "message_delta", "message_stop", "error":
		return false
	}
	return true
}

func (r *responsesStreamMeter) event(data []byte) {
	if r.failed || r.eventFast(data) {
		return
	}
	r.eventFull(data)
}

// eventFast applies the full meter's default case (an event after the
// terminal one fails the stream) to a well-formed event of a type it does
// not check.
func (r *responsesStreamMeter) eventFast(data []byte) bool {
	var buf [12]quotaMember
	members, ok := scanQuotaObject(data, buf[:0])
	if !ok {
		return false
	}
	kind, ok := quotaPlainType(members)
	if !ok {
		return false
	}
	switch kind {
	case "response.created", "response.in_progress", "response.completed", "response.incomplete", "response.failed", "error":
		return false
	}
	r.failed = r.terminal
	return true
}

func (g *geminiMeter) chunk(raw []byte) {
	if g.invalid || g.chunkFast(raw) {
		return
	}
	g.chunkFull(raw)
}

// chunkFast reads a Gemini chunk that is not the finishing one: the same
// model, one candidate without a finish reason or billed grounding, and a
// running usageMetadata, which goes to the same code as in the full meter.
func (g *geminiMeter) chunkFast(raw []byte) bool {
	var buf [8]quotaMember
	members, ok := scanQuotaObject(raw, buf[:0])
	if !ok || g.finished {
		return false
	}
	var model, candidates, usage []byte
	for _, m := range members {
		switch string(m.key) {
		case "modelVersion":
			model = m.value
		case "candidates":
			candidates = m.value
		case "usageMetadata":
			usage = m.value
		case "error", "promptFeedback":
			return false
		}
	}
	if len(model) < 3 || model[0] != '"' || bytes.IndexByte(model, '\\') >= 0 {
		return false
	}
	name := model[1 : len(model)-1]
	if g.model != "" && g.model != string(name) {
		return false
	}
	if candidates != nil && !geminiRunningCandidate(candidates) {
		return false
	}
	var decoded any
	if usage != nil {
		t := quotaScan{data: usage}
		if decoded, ok = t.tree(); !ok {
			return false
		}
	}
	if g.model == "" {
		g.model = string(name)
	}
	if usage != nil {
		g.usage(decoded)
	}
	return true
}

// geminiRunningCandidate reports a candidates array of exactly one object
// without finishReason, groundingMetadata or urlContextMetadata, which
// the full meter accepts and leaves as it was (it already proved the
// array well-formed and free of repeats).
func geminiRunningCandidate(raw []byte) bool {
	var buf [8]quotaMember
	s := quotaScan{data: raw}
	s.space()
	if s.peek() != '[' {
		return false
	}
	s.pos++
	s.space()
	if s.peek() != '{' {
		return false
	}
	s.members = buf[:0]
	if !s.object(0) {
		return false
	}
	s.space()
	if s.peek() != ']' {
		// A second candidate, or none.
		return false
	}
	for _, m := range s.members {
		switch string(m.key) {
		case "finishReason", "groundingMetadata", "urlContextMetadata":
			return false
		}
	}
	return true
}
