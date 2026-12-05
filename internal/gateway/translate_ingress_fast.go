package gateway

import (
	"encoding/json"
	"strconv"
)

// The ingress encoders (Messages, Responses, GenerateContent) read the
// canonical stream the chat pipeline writes, chunk by chunk, and each
// chunk used to be decoded with json.Unmarshal into canonicalChunk, a
// reflection pass, and each dialect event encoded from a map with
// json.Marshal. decodeCanonicalChunkFast fills the same struct from
// the bytes for the chunks of an answer's text, and the per-delta events
// are appended directly (preEncodedJSON).
//
// decodeCanonicalChunkFast never decides against json.Unmarshal: it
// returns true only when Unmarshal would succeed and fill exactly the same
// struct, and false otherwise, after which the caller decodes as before.
//   - The chunk must be valid JSON, one object.
//   - A key must be plain ASCII without escapes, and must equal a field
//     name byte for byte or be no case or delimiter variant of one (the
//     decode matches names without regard to case). A field may appear
//     once; a repeat declines, since the decode merges repeats.
//   - A field's value must have the field's type, or be null (which leaves
//     a string or int as it was and sets a pointer or slice to nil);
//     anything else makes Unmarshal fail and declines.
//   - Tool call deltas, usage, error and anything nested in an unknown
//     shape decline; those chunks are a few per answer.
//   - A string is taken from its bytes only when they are valid UTF-8
//     without escapes; otherwise that one string is decoded by Unmarshal.

// preEncodedJSON is an SSE event's data already encoded as json.Marshal
// would encode it; the emitter writes it as is.
type preEncodedJSON []byte

func decodeCanonicalChunkFast(payload []byte, c *canonicalChunk) bool {
	if len(payload) == 0 || payload[0] != '{' || !json.Valid(payload) {
		return false
	}
	s := telemetryScan{data: payload}
	var seenID, seenChoices, seenUsage bool
	ok := s.members(func(key []byte) bool {
		switch string(key) {
		case "id":
			if seenID {
				return false
			}
			seenID = true
			return s.stringField(&c.ID)
		case "choices":
			if seenChoices {
				return false
			}
			seenChoices = true
			return s.choices(c)
		case "usage":
			// Only a null usage: the usage-only chunk takes the full decode.
			if seenUsage || !s.null() {
				return false
			}
			seenUsage = true
			return true
		}
		switch telemetryFolded(key) {
		case "id", "choices", "usage", "error":
			return false
		case "":
			if len(key) > 0 {
				return false
			}
		}
		return s.skip()
	})
	return ok && s.pos == len(payload)
}

// members walks the members of the object at pos, handing each plain key
// to member with pos at its value; member consumes the value.
func (s *telemetryScan) members(member func(key []byte) bool) bool {
	s.pos++ // {
	s.space()
	if s.peek() == '}' {
		s.pos++
		return true
	}
	for {
		s.space()
		if s.peek() != '"' {
			return false
		}
		key, plain := s.str()
		if !plain {
			return false
		}
		for _, b := range key {
			if b >= 0x80 {
				return false
			}
		}
		s.space()
		if s.peek() != ':' {
			return false
		}
		s.pos++
		s.space()
		if !member(key) {
			return false
		}
		s.space()
		switch s.peek() {
		case ',':
			s.pos++
		case '}':
			s.pos++
			return true
		default:
			return false
		}
	}
}

func (s *telemetryScan) null() bool {
	if s.pos+4 <= len(s.data) && string(s.data[s.pos:s.pos+4]) == "null" {
		s.pos += 4
		return true
	}
	return false
}

// text reads the string at pos as Unmarshal decodes it.
func (s *telemetryScan) text() (string, bool) {
	start := s.pos
	raw, plain := s.str()
	if raw == nil {
		return "", false
	}
	if plain {
		return string(raw), true
	}
	var v string
	if json.Unmarshal(s.data[start:s.pos], &v) != nil {
		return "", false
	}
	return v, true
}

// stringField reads a string field: a string, or null, which leaves it.
func (s *telemetryScan) stringField(dst *string) bool {
	if s.null() {
		return true
	}
	if s.peek() != '"' {
		return false
	}
	v, ok := s.text()
	*dst = v
	return ok
}

// stringPointer reads a *string field: a string, or null, which sets nil.
func (s *telemetryScan) stringPointer(dst **string) bool {
	if s.null() {
		*dst = nil
		return true
	}
	if s.peek() != '"' {
		return false
	}
	v, ok := s.text()
	*dst = &v
	return ok
}

func (s *telemetryScan) choices(c *canonicalChunk) bool {
	if s.null() {
		c.Choices = nil
		return true
	}
	if s.peek() != '[' {
		return false
	}
	s.pos++
	s.space()
	c.Choices = []canonicalChoice{}
	if s.peek() == ']' {
		s.pos++
		return true
	}
	for {
		s.space()
		var choice canonicalChoice
		switch {
		case s.null():
		case s.peek() == '{':
			if !s.choice(&choice) {
				return false
			}
		default:
			return false
		}
		c.Choices = append(c.Choices, choice)
		s.space()
		switch s.peek() {
		case ',':
			s.pos++
		case ']':
			s.pos++
			return true
		default:
			return false
		}
	}
}

func (s *telemetryScan) choice(choice *canonicalChoice) bool {
	var seenIndex, seenDelta, seenFinish bool
	return s.members(func(key []byte) bool {
		switch string(key) {
		case "index":
			if seenIndex {
				return false
			}
			seenIndex = true
			if s.null() {
				return true
			}
			start := s.pos
			if !s.integer() {
				return false
			}
			n, err := strconv.Atoi(string(s.data[start:s.pos]))
			choice.Index = n
			return err == nil
		case "delta":
			if seenDelta {
				return false
			}
			seenDelta = true
			if s.null() {
				return true
			}
			if s.peek() != '{' {
				return false
			}
			return s.delta(choice)
		case "finish_reason":
			if seenFinish {
				return false
			}
			seenFinish = true
			return s.stringPointer(&choice.FinishReason)
		}
		switch telemetryFolded(key) {
		case "index", "delta", "finishreason":
			return false
		case "":
			if len(key) > 0 {
				return false
			}
		}
		return s.skip()
	})
}

func (s *telemetryScan) delta(choice *canonicalChoice) bool {
	d := &choice.Delta
	var seenContent, seenReasoningContent, seenReasoning, seenRefusal bool
	return s.members(func(key []byte) bool {
		switch string(key) {
		case "content":
			if seenContent {
				return false
			}
			seenContent = true
			return s.stringPointer(&d.Content)
		case "reasoning_content":
			if seenReasoningContent {
				return false
			}
			seenReasoningContent = true
			return s.stringField(&d.ReasoningContent)
		case "reasoning":
			if seenReasoning {
				return false
			}
			seenReasoning = true
			return s.stringField(&d.Reasoning)
		case "refusal":
			if seenRefusal {
				return false
			}
			seenRefusal = true
			return s.stringPointer(&d.Refusal)
		}
		switch telemetryFolded(key) {
		case "content", "reasoningcontent", "reasoning", "refusal", "toolcalls":
			return false
		case "":
			if len(key) > 0 {
				return false
			}
		}
		return s.skip()
	})
}
