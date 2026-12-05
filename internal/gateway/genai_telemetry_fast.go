package gateway

import (
	"bytes"
	"encoding/json"
	"strconv"
	"unicode/utf8"
)

// maxIntDigits is the longest decimal literal that always fits an int: 18
// digits on 64 bits, 9 on 32.
const maxIntDigits = 9 + 9*(strconv.IntSize/64)

// The GenAI telemetry of a stream reads the identity and the finish
// reasons of every Chat Completions chunk and every Gemini chunk. Decoding
// each chunk's choices into a typed slice costs a reflection pass over the
// whole delta, text included, although almost every chunk of an answer
// only repeats the identity and carries no finish reason.
// observeStreamEventFast reads the same members from the bytes and
// declines whatever it cannot prove to decode the same way, which the full
// decode then reads.
//
// It never decides against the full decode. The rules it relies on:
//   - The envelope was decoded already, so every member is valid JSON.
//   - A key must be plain ASCII without escapes, and must equal a name the
//     decode reads byte for byte or be no case or delimiter variant of one:
//     the decode matches names without regard to case, so FINISH_REASON
//     reaches the same field, and a non-ASCII key could fold to it.
//   - A value the decode reads must have the type its field has (a string
//     reason, an integer index, or null, which leaves the field as it was);
//     any other value makes the decode fail, which notes nothing, so the
//     fast path declines it rather than reproduce the failure.
//   - A repeated key is read in order, as the decode does: the last string
//     wins, and a null keeps the earlier value.
//   - A string the fast path reads must be plain ASCII without escapes, or
//     valid UTF-8 without escapes, so its bytes are the decoded string.

// observeStreamEvent reads one decoded stream event of the given profile.
func (g *genAIResponse) observeStreamEvent(profile, kind string, envelope map[string]json.RawMessage) {
	if !g.observeStreamEventFast(profile, envelope) {
		g.observeStreamEventFull(profile, kind, envelope)
	}
}

// observeStreamEventFast applies the full decode's outcome to a Chat or
// Gemini chunk it can read from the bytes and reports whether it did;
// false leaves g as it was.
func (g *genAIResponse) observeStreamEventFast(profile string, envelope map[string]json.RawMessage) bool {
	var idKey, modelKey, listKey, reasonKey string
	switch profile {
	case "chat":
		idKey, modelKey, listKey, reasonKey = "id", "model", "choices", "finish_reason"
	case "generate_content":
		idKey, modelKey, listKey, reasonKey = "responseId", "modelVersion", "candidates", "finishReason"
	default:
		return false
	}
	id, ok := telemetryPlainString(envelope[idKey])
	if !ok {
		return false
	}
	model, ok := telemetryPlainString(envelope[modelKey])
	if !ok {
		return false
	}
	var reasons [4][]byte
	found, ok := telemetryReasons(envelope[listKey], reasonKey, profile == "chat", reasons[:0])
	if !ok {
		return false
	}
	// The identity is noted before the reasons, as the full decode does;
	// the same identity again changes nothing and allocates nothing.
	if (len(id) == 0 || string(id) == g.id) && (len(model) == 0 || string(model) == g.model) {
		// Nothing to note.
	} else {
		g.noteIdentity(string(id), string(model))
	}
	for _, reason := range found {
		g.noteReason(string(reason))
	}
	return true
}

// telemetryPlainString reads a member the full decode reads as a string:
// absent, null and a non-string value all read as "" there (the decode
// fails or leaves the string empty), an escaped string is declined.
func telemetryPlainString(raw json.RawMessage) ([]byte, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	if raw[0] != '"' {
		// null, a number, an object...: the full decode reads "".
		return nil, raw[0] != ' ' && raw[0] != '\t' && raw[0] != '\n' && raw[0] != '\r'
	}
	if len(raw) < 2 || raw[len(raw)-1] != '"' {
		return nil, false
	}
	s := raw[1 : len(raw)-1]
	if bytes.IndexByte(s, '\\') >= 0 || !utf8.Valid(s) {
		return nil, false
	}
	return s, true
}

// telemetryReasons reads the finish reason of every element of a choices
// or candidates array; withIndex says the decode also reads an integer
// index from each element (Chat), which must then be one.
func telemetryReasons(raw json.RawMessage, reasonKey string, withIndex bool, found [][]byte) ([][]byte, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		// The decode fails on nothing and leaves nil for null: no reason.
		return found, true
	}
	s := telemetryScan{data: raw}
	if s.data[0] != '[' {
		return nil, false
	}
	s.pos = 1
	s.space()
	if s.peek() == ']' {
		return found, true
	}
	for {
		s.space()
		switch s.peek() {
		case 'n':
			// A null element decodes to the zero element: no reason.
			s.pos += 4
		case '{':
			reason, ok := s.element(reasonKey, withIndex)
			if !ok {
				return nil, false
			}
			if len(reason) > 0 {
				found = append(found, reason)
			}
		default:
			return nil, false
		}
		s.space()
		switch s.peek() {
		case ',':
			s.pos++
		case ']':
			return found, true
		default:
			return nil, false
		}
	}
}

type telemetryScan struct {
	data []byte
	pos  int
}

func (s *telemetryScan) peek() byte {
	if s.pos < len(s.data) {
		return s.data[s.pos]
	}
	return 0
}

func (s *telemetryScan) space() {
	for s.pos < len(s.data) {
		switch s.data[s.pos] {
		case ' ', '\t', '\n', '\r':
			s.pos++
		default:
			return
		}
	}
}

// str reads a string at pos and returns its raw bytes and whether they are
// the decoded string itself: valid UTF-8 without escapes.
func (s *telemetryScan) str() ([]byte, bool) {
	s.pos++ // opening quote
	start, plain := s.pos, true
	for s.pos < len(s.data) {
		switch c := s.data[s.pos]; {
		case c == '"':
			raw := s.data[start:s.pos]
			s.pos++
			return raw, plain && utf8.Valid(raw)
		case c == '\\':
			plain = false
			s.pos += 2
		default:
			s.pos++
		}
	}
	return nil, false
}

// skip passes over one valid JSON value.
func (s *telemetryScan) skip() bool {
	depth := 0
	for s.pos < len(s.data) {
		switch c := s.data[s.pos]; c {
		case '"':
			if !s.skipString() {
				return false
			}
			if depth == 0 {
				return true
			}
		case '{', '[':
			depth++
			s.pos++
		case '}', ']':
			if depth == 0 {
				return false
			}
			depth--
			s.pos++
			if depth == 0 {
				return true
			}
		default:
			if depth > 0 {
				s.pos++
				continue
			}
			// A number or a literal runs to the next delimiter.
			start := s.pos
			for s.pos < len(s.data) {
				switch s.data[s.pos] {
				case ',', '}', ']', ' ', '\t', '\n', '\r':
					return s.pos > start
				}
				s.pos++
			}
			return s.pos > start
		}
	}
	return false
}

// skipString passes over the string at pos.
func (s *telemetryScan) skipString() bool {
	s.pos++
	for s.pos < len(s.data) {
		switch s.data[s.pos] {
		case '"':
			s.pos++
			return true
		case '\\':
			s.pos += 2
		default:
			s.pos++
		}
	}
	return false
}

// telemetryFolded is a key as the decode's case-insensitive match sees it,
// conservatively: lower case, without underscores and dashes.
func telemetryFolded(key []byte) string {
	var b [32]byte
	n := 0
	for _, c := range key {
		if c == '_' || c == '-' {
			continue
		}
		if n == len(b) {
			return ""
		}
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		b[n] = c
		n++
	}
	return string(b[:n])
}

// element reads one object element of the array: its last string reason,
// and, with an index, that the index is an integer or null.
func (s *telemetryScan) element(reasonKey string, withIndex bool) ([]byte, bool) {
	s.pos++ // {
	var reason []byte
	s.space()
	if s.peek() == '}' {
		s.pos++
		return nil, true
	}
	for {
		s.space()
		if s.peek() != '"' {
			return nil, false
		}
		key, plain := s.str()
		if !plain {
			return nil, false
		}
		for _, c := range key {
			if c >= 0x80 {
				return nil, false
			}
		}
		s.space()
		if s.peek() != ':' {
			return nil, false
		}
		s.pos++
		s.space()
		switch {
		case string(key) == reasonKey:
			switch s.peek() {
			case '"':
				value, plain := s.str()
				if !plain {
					return nil, false
				}
				reason = value
			case 'n':
				// null leaves the reason as it was.
				s.pos += 4
			default:
				return nil, false
			}
		case withIndex && string(key) == "index":
			if !s.integer() {
				return nil, false
			}
		default:
			folded := telemetryFolded(key)
			if folded == "" && len(key) > 0 || folded == telemetryFolded([]byte(reasonKey)) || withIndex && folded == "index" {
				return nil, false
			}
			if !s.skip() {
				return nil, false
			}
		}
		s.space()
		switch s.peek() {
		case ',':
			s.pos++
		case '}':
			s.pos++
			return reason, true
		default:
			return nil, false
		}
	}
}

// integer passes over a value an int field decodes without error: null, or
// an integer literal short enough to fit this platform's int.
func (s *telemetryScan) integer() bool {
	if bytes.HasPrefix(s.data[s.pos:], []byte("null")) {
		s.pos += 4
		return true
	}
	start := s.pos
	if s.peek() == '-' {
		s.pos++
	}
	digits := s.pos
	for s.pos < len(s.data) && s.data[s.pos] >= '0' && s.data[s.pos] <= '9' {
		s.pos++
	}
	n := s.pos - digits
	if n == 0 || n > maxIntDigits || n > 1 && s.data[digits] == '0' {
		s.pos = start
		return false
	}
	switch s.peek() {
	case '.', 'e', 'E':
		return false
	}
	return true
}
