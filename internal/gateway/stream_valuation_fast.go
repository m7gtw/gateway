package gateway

import (
	"bytes"
	"encoding/json"

	"github.com/m7gtw/gateway/internal/config"
)

// The valuation of a stream (valueEvent) decodes an event into a generic
// tree and walks every field, which most events of an answer cannot pass
// or fail: a text delta carries no usage, no tier and no billed category.
// valueInertEvent proves that from the bytes, without building the tree,
// for the events whose every key is one the walker passes through, and
// declines everything else, which the full valuation then decides.
//
// It never decides against the full valuation: it accepts an event only
// when the full valuation would leave the attempt and the observer as they
// were (or, for a Gemini running count, would record that same count), and
// returns false otherwise. The rules it relies on:
//   - The whole event must be one valid JSON value (json.Valid), so the
//     decoder would build exactly the tree scanned here.
//   - A key must match a known name byte for byte: an escaped, non-ASCII or
//     differently cased key is declined, so no spelling decodes to a key
//     the walker treats specially.
//   - Every occurrence of a repeated key is checked, while the decoded tree
//     keeps only the last one; accepting all of them accepts the last.
//   - String values that a rule compares (type, role, model, tier) must be
//     plain ASCII without escapes, so the bytes are the decoded string.
//   - A Messages thinking text ("thinking" with a string value) passes only
//     in an object every "type" of which is thinking or thinking_delta: the
//     full valuation takes exactly that text out before the walk
//     (valuationMessagesThinking) and refuses the key anywhere else.
//   - Every member value and array element counts as a node, so the scan
//     never counts fewer nodes than the walk, and an accepted event stays
//     below the walker's depth and node limits.

// valuationInertKeys are passed through by valuationProfileValue whatever
// the dialect: none is one it checks by name, and none contains the
// category words it checks inside a name (cache, audio, image, reasoning,
// thought).
var valuationInertKeys = map[string]struct{}{
	"id": {}, "object": {}, "created": {}, "model": {}, "modelVersion": {}, "system_fingerprint": {},
	"choices": {}, "index": {}, "delta": {}, "content": {}, "finish_reason": {}, "logprobs": {},
	"refusal": {}, "obfuscation": {}, "text": {}, "token": {}, "logprob": {}, "bytes": {}, "top_logprobs": {},
	"candidates": {}, "parts": {}, "finishReason": {}, "responseId": {}, "createTime": {}, "avgLogprobs": {},
	"sequence_number": {}, "item_id": {}, "output_index": {}, "content_index": {}, "annotations": {},
	"item": {}, "part": {}, "status": {}, "call_id": {}, "name": {}, "arguments": {},
	"content_block": {}, "partial_json": {}, "stop_reason": {}, "stop_sequence": {}, "summary_index": {},
	// A thinking block's signature and the running estimate beside a
	// thinking delta.
	"signature": {}, "estimated_tokens": {},
}

// valuationScanLimits keep an accepted event inside the walker's depth (32)
// and node (50000) limits, which then cannot refuse it.
const (
	valuationScanMaxDepth = 31
	valuationScanMaxNodes = 40000
)

type valuationScan struct {
	data  []byte
	pos   int
	nodes int
	// frame is what the object being scanned has shown of a thinking
	// block: its types, and whether it holds a thinking text.
	frame   valuationScanFrame
	profile string
	// model is the rate's model, which a response model must equal; any
	// model passes without a rate.
	model string
	rated bool
	// usageMetadata is the last top-level usageMetadata of a Gemini event,
	// which the full valuation takes out before the walk.
	usageMetadata []byte
}

// valueInertEvent applies the full valuation's outcome to an event it can
// prove from the bytes and reports whether it did; false leaves everything
// as it was, for valueEvent to decide.
func (o *streamUsageObserver) valueInertEvent(data []byte) bool {
	if data[0] != '{' || !json.Valid(data) {
		return false
	}
	v := o.valuation
	s := valuationScan{data: data, profile: o.profile, rated: v.rate != nil}
	if v.rate != nil {
		s.model = v.rate.ModelID
	}
	if !s.object(0) {
		return false
	}
	if s.usageMetadata == nil {
		return true
	}
	// A Gemini chunk reports its running usage in every event: the full
	// valuation records it and walks the rest, which the scan accepted.
	var usage any
	decoder := json.NewDecoder(bytes.NewReader(s.usageMetadata))
	decoder.UseNumber()
	if decoder.Decode(&usage) != nil {
		return false
	}
	tokens, ok := geminiUsageTokens(usage, v.images)
	if !ok {
		// The full valuation refuses it, then walks the whole event.
		return false
	}
	if v.rate != nil {
		read, write := valuationCacheCounters(map[string]any{"usageMetadata": usage})
		o.cacheRead, o.cacheWrite = o.cacheRead || read, o.cacheWrite || write
	}
	o.noteGeminiTier(usage, true)
	o.valued = &tokens
	return true
}

func (s *valuationScan) space() {
	for s.pos < len(s.data) {
		switch s.data[s.pos] {
		case ' ', '\t', '\n', '\r':
			s.pos++
		default:
			return
		}
	}
}

// str reads a string at pos (the data is valid JSON) and returns its raw
// bytes and whether they are the decoded string itself: plain ASCII
// without escapes.
func (s *valuationScan) str() ([]byte, bool) {
	s.pos++ // opening quote
	start, plain := s.pos, true
	for {
		c := s.data[s.pos]
		switch {
		case c == '"':
			raw := s.data[start:s.pos]
			s.pos++
			return raw, plain
		case c == '\\':
			plain = false
			s.pos += 2
		default:
			if c >= 0x80 {
				plain = false
			}
			s.pos++
		}
	}
}

// value scans one array element the walker passes through, at its depth.
func (s *valuationScan) value(depth int) bool {
	s.nodes++
	if s.nodes > valuationScanMaxNodes {
		return false
	}
	return s.counted(depth)
}

// counted scans a value already counted as a node.
func (s *valuationScan) counted(depth int) bool {
	if depth > valuationScanMaxDepth {
		return false
	}
	s.space()
	switch s.data[s.pos] {
	case '{':
		return s.object(depth)
	case '[':
		s.pos++
		s.space()
		if s.data[s.pos] == ']' {
			s.pos++
			return true
		}
		for {
			if !s.value(depth + 1) {
				return false
			}
			s.space()
			if s.data[s.pos] == ']' {
				s.pos++
				return true
			}
			s.pos++ // comma
		}
	case '"':
		s.str()
		return true
	default:
		s.scalar()
		return true
	}
}

// scalar skips a number or literal and returns its bytes.
func (s *valuationScan) scalar() []byte {
	start := s.pos
	for s.pos < len(s.data) {
		switch s.data[s.pos] {
		case ',', '}', ']', ' ', '\t', '\n', '\r':
			return s.data[start:s.pos]
		}
		s.pos++
	}
	return s.data[start:s.pos]
}

// skip passes over a value without checking it.
func (s *valuationScan) skip() {
	s.space()
	switch s.data[s.pos] {
	case '{', '[':
		depth := 0
		for {
			switch s.data[s.pos] {
			case '"':
				s.str()
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					s.pos++
					return
				}
			}
			s.pos++
		}
	case '"':
		s.str()
	default:
		s.scalar()
	}
}

// plainString reads a value that must be a plain string, for a rule that
// compares it; ok is false for anything else.
func (s *valuationScan) plainString() ([]byte, bool) {
	s.space()
	if s.data[s.pos] != '"' {
		return nil, false
	}
	return s.str()
}

// null reads a value and reports whether it is the null literal.
func (s *valuationScan) null() bool {
	s.space()
	return s.data[s.pos] == 'n' && string(s.scalar()) == "null"
}

// valuationScanFrame is one object's thinking state.
type valuationScanFrame struct {
	types, thinkingTypes int
	thinkingText         bool
}

func (s *valuationScan) object(depth int) bool {
	if depth == 0 {
		s.nodes++
	}
	// The frame is restored where the object ends; a refusal abandons
	// the scan.
	outer := s.frame
	s.frame = valuationScanFrame{}
	s.pos++ // opening brace
	s.space()
	if s.data[s.pos] == '}' {
		s.pos++
		s.frame = outer
		return true
	}
	for {
		s.space()
		raw, plain := s.str()
		if !plain {
			return false
		}
		s.space()
		s.pos++ // colon
		if !s.member(raw, depth) {
			return false
		}
		s.space()
		if s.data[s.pos] == '}' {
			s.pos++
			// A thinking text belongs to a thinking block or delta, by
			// every type the object names (the decoder keeps the last).
			ok := !s.frame.thinkingText || s.frame.types > 0 && s.frame.types == s.frame.thinkingTypes
			s.frame = outer
			return ok
		}
		s.pos++ // comma
	}
}

// member checks one key and its value the way the full valuation would.
func (s *valuationScan) member(key []byte, depth int) bool {
	// Every member's value is a node of the walk, whichever rule checks it.
	s.nodes++
	if s.nodes > valuationScanMaxNodes {
		return false
	}
	top := depth == 0
	switch string(key) {
	case "type":
		raw, ok := s.plainString()
		if !ok {
			return false
		}
		kind := string(raw)
		if top && (kind == "message_start" || kind == "message_delta") {
			// A Messages event that carries usage into the measurement.
			return false
		}
		s.frame.types++
		if kind == "thinking" || kind == "thinking_delta" {
			s.frame.thinkingTypes++
		}
		return !valuationMediaItem(kind) && !valuationHostedItem(kind)
	case "thinking":
		// The text of a Messages thinking block or delta, output the
		// answer's counters include; anything else is the walk's to refuse.
		s.space()
		if s.profile != "messages" || s.data[s.pos] != '"' {
			return false
		}
		s.str()
		s.frame.thinkingText = true
		return true
	case "role":
		role, ok := s.plainString()
		return ok && string(role) != "function"
	case "reasoning", "reasoning_content":
		// Reasoning text the output counter includes.
		s.space()
		if s.data[s.pos] != '"' {
			return false
		}
		s.str()
		return true
	case "usage":
		// Absent usage, as on every chunk before the last.
		return s.null()
	case "service_tier":
		s.space()
		if s.data[s.pos] == 'n' {
			return s.null()
		}
		tier, ok := s.plainString()
		if !ok {
			return false
		}
		if top && s.profile == "chat" {
			// A chunk's tier is taken out before the walk when it is a
			// bounded name (takeServiceTier).
			return len(tier) > 0 && config.ValidServiceTier(string(tier))
		}
		return string(tier) == "default"
	case "usageMetadata":
		if !top || s.profile != "generate_content" {
			return false
		}
		s.space()
		start := s.pos
		s.skip()
		s.usageMetadata = s.data[start:s.pos]
		return true
	case "model", "modelVersion":
		if top && s.rated {
			s.space()
			if s.data[s.pos] == '"' {
				model, plain := s.plainString()
				// Another model, or a snapshot to resolve, is the full
				// valuation's to decide.
				return plain && (len(model) == 0 || string(model) == s.model)
			}
		}
	case "object":
		if top {
			// An object named "response" has its echoed settings removed
			// first (valuationAnswer).
			object, ok := s.plainString()
			return ok && string(object) != "response"
		}
	}
	if _, inert := valuationInertKeys[string(key)]; !inert {
		return false
	}
	return s.counted(depth + 1)
}
