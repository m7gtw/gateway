package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// GPT Image answers put their usage after the images, which are
// base64 strings of megabytes: a bounded prefix never reaches it. The
// scanner reads the whole answer as it is relayed and checks that it is one
// complete, well-formed JSON object, in constant memory: it keeps only the
// top-level usage and error members, bounded in size, and refuses an
// answer with too many top-level members, nesting deeper than a bound or
// any other usage block. No image byte is kept.
const (
	imageUsageMemberLimit = 8 << 10
	imageUsageMaxMembers  = 64
	imageUsageMaxDepth    = 64
)

// What the scanner expects next outside a string or a literal.
const (
	imageExpectValue = iota
	imageExpectValueOrEnd
	imageExpectKey
	imageExpectKeyOrEnd
	imageExpectColon
	imageExpectCommaOrEnd
	imageExpectNothing
)

type imageUsageScanner struct {
	bad, closed  bool
	expect       int
	stack        []byte // open containers: '{' or '['
	inString     bool
	stringIsKey  bool
	escaped      bool
	unicode      int // hex digits still expected after \u
	literal      []byte
	key          []byte
	keys         map[string]bool
	capture      bool
	captureDepth int
	value        []byte
	members      map[string][]byte
}

var imageUsageNumber = lazyregexp.New(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

func (s *imageUsageScanner) Write(p []byte) (int, error) {
	for _, c := range p {
		if s.bad {
			break
		}
		s.step(c)
	}
	return len(p), nil
}

// keep appends c to the captured member value, refusing an oversized one.
func (s *imageUsageScanner) keep(c byte) {
	if !s.capture {
		return
	}
	if len(s.value) >= imageUsageMemberLimit {
		s.bad = true
		return
	}
	s.value = append(s.value, c)
}

// valueDone ends a value: the captured top-level member is stored once the
// value that started at the top level is complete.
func (s *imageUsageScanner) valueDone() {
	if len(s.stack) == 0 {
		s.expect, s.closed = imageExpectNothing, true
		return
	}
	s.expect = imageExpectCommaOrEnd
	if s.capture && len(s.stack) == s.captureDepth {
		if s.members == nil {
			s.members = map[string][]byte{}
		}
		s.members[string(s.key)] = s.value
		s.capture, s.value = false, nil
	}
}

func imageUsageSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

func (s *imageUsageScanner) step(c byte) {
	if s.inString {
		s.stringByte(c)
		return
	}
	if len(s.literal) > 0 {
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '+' || c == '-' || c == '.' {
			if len(s.literal) >= 64 {
				s.bad = true
				return
			}
			s.literal = append(s.literal, c)
			s.keep(c)
			return
		}
		word := string(s.literal)
		s.literal = s.literal[:0]
		if word != "true" && word != "false" && word != "null" && !imageUsageNumber.MatchString(word) {
			s.bad = true
			return
		}
		s.valueDone()
	}
	if imageUsageSpace(c) {
		s.keep(c)
		return
	}
	switch s.expect {
	case imageExpectNothing:
		s.bad = true
	case imageExpectKey, imageExpectKeyOrEnd:
		switch {
		case c == '"':
			s.inString, s.stringIsKey = true, true
			if len(s.stack) == 1 {
				s.key = s.key[:0]
			}
			s.keep(c)
		case c == '}' && s.expect == imageExpectKeyOrEnd:
			s.close(c)
		default:
			s.bad = true
		}
	case imageExpectColon:
		if c != ':' {
			s.bad = true
			return
		}
		s.keep(c)
		s.expect = imageExpectValue
		if len(s.stack) == 1 {
			// A top-level member's value starts here.
			key := string(s.key)
			if s.keys[key] || len(s.keys) >= imageUsageMaxMembers {
				s.bad = true
				return
			}
			if s.keys == nil {
				s.keys = map[string]bool{}
			}
			s.keys[key] = true
			switch {
			case key == "usage" || key == "error":
				s.capture, s.captureDepth, s.value = true, 1, nil
			case strings.HasSuffix(key, "usage"):
				// svg_usage and the like bill apart.
				s.bad = true
			}
		}
	case imageExpectCommaOrEnd:
		switch {
		case c == ',':
			if s.capture && len(s.stack) > s.captureDepth {
				s.keep(c)
			}
			if s.stack[len(s.stack)-1] == '{' {
				s.expect = imageExpectKey
			} else {
				s.expect = imageExpectValue
			}
		case c == '}' || c == ']':
			s.close(c)
		default:
			s.bad = true
		}
	case imageExpectValue, imageExpectValueOrEnd:
		if len(s.stack) == 0 && c != '{' {
			// The answer itself must be an object.
			s.bad = true
			return
		}
		switch {
		case c == '{' || c == '[':
			if len(s.stack) >= imageUsageMaxDepth {
				s.bad = true
				return
			}
			s.stack = append(s.stack, c)
			if len(s.stack) > 1 {
				s.keep(c)
			}
			s.expect = imageExpectKeyOrEnd
			if c == '[' {
				s.expect = imageExpectValueOrEnd
			}
		case c == ']' && s.expect == imageExpectValueOrEnd:
			s.close(c)
		case c == '"':
			s.inString, s.stringIsKey = true, false
			s.keep(c)
		case c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z':
			s.literal = append(s.literal[:0], c)
			s.keep(c)
		default:
			s.bad = true
		}
	}
}

// close ends the innermost container with c, which must match it.
func (s *imageUsageScanner) close(c byte) {
	open := s.stack[len(s.stack)-1]
	if open == '{' && c != '}' || open == '[' && c != ']' {
		s.bad = true
		return
	}
	if len(s.stack) > 1 {
		s.keep(c)
	}
	s.stack = s.stack[:len(s.stack)-1]
	s.valueDone()
}

func (s *imageUsageScanner) stringByte(c byte) {
	s.keep(c)
	switch {
	case s.unicode > 0:
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			s.bad = true
		}
		s.unicode--
	case s.escaped:
		s.escaped = false
		if !strings.ContainsRune(`"\/bfnrtu`, rune(c)) {
			s.bad = true
		}
		if c == 'u' {
			s.unicode = 4
		}
	case c == '\\':
		s.escaped = true
		if s.stringIsKey && len(s.stack) == 1 {
			// An escaped key could spell a kept member another way.
			s.bad = true
		}
	case c == '"':
		s.inString = false
		if s.stringIsKey {
			s.expect = imageExpectColon
		} else {
			s.valueDone()
		}
	case c < 0x20:
		s.bad = true
	case s.stringIsKey && len(s.stack) == 1:
		if len(s.key) >= 64 {
			s.bad = true
			return
		}
		s.key = append(s.key, c)
	}
}

// result is the answer's measurement, or why it cannot be valued: an
// answer that is not one complete object, carries an error or another usage
// block, or reports a usage this profile does not prove.
func (s *imageUsageScanner) result() (*store.ImageTokens, string) {
	if s.bad || !s.closed {
		return nil, "image_usage_unresolved"
	}
	if raw, ok := s.members["error"]; ok && string(bytes.TrimSpace(raw)) != "null" {
		return nil, "image_usage_unresolved"
	}
	raw, ok := s.members["usage"]
	if !ok || string(bytes.TrimSpace(raw)) == "null" {
		return nil, "usage_unreported"
	}
	if !jsonWithoutDuplicateKeys(raw) {
		return nil, "image_usage_unresolved"
	}
	return imageTokensFromUsage(raw)
}

// jsonWithoutDuplicateKeys says no object in raw repeats a key: a decoder
// keeping the last of two counts and one keeping the first would disagree.
func jsonWithoutDuplicateKeys(raw []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	var walk func() error
	walk = func() error {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		switch token {
		case json.Delim('{'):
			seen := map[string]bool{}
			for decoder.More() {
				key, err := decoder.Token()
				if err != nil {
					return err
				}
				name, _ := key.(string)
				if seen[name] {
					return errors.New("duplicate key")
				}
				seen[name] = true
				if err = walk(); err != nil {
					return err
				}
			}
			_, err = decoder.Token()
			return err
		case json.Delim('['):
			for decoder.More() {
				if err = walk(); err != nil {
					return err
				}
			}
			_, err = decoder.Token()
			return err
		}
		return nil
	}
	if walk() != nil {
		return false
	}
	_, err := decoder.Token()
	return errors.Is(err, io.EOF)
}

// imageTokensFromUsage reads the Images API usage object
// (https://developers.openai.com/api/reference/resources/images/methods/generate):
// input_tokens split into text_tokens and image_tokens, output_tokens and,
// optionally, output_tokens_details split the same way, and total_tokens.
// Every count must add up, and any other nonzero field (a cached count the
// documented object does not have) leaves the answer unvalued.
func imageTokensFromUsage(raw []byte) (*store.ImageTokens, string) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var usage map[string]any
	if decoder.Decode(&usage) != nil || usage == nil || decoder.More() {
		return nil, "image_usage_unresolved"
	}
	input, okIn := quotaCount(usage["input_tokens"])
	output, okOut := quotaCount(usage["output_tokens"])
	total, okTotal := quotaCount(usage["total_tokens"])
	if !okIn || !okOut || !okTotal || total != input+output {
		return nil, "image_usage_unresolved"
	}
	split := func(value any, want int64, required bool) (text, image int64, present, ok bool) {
		if value == nil {
			return 0, 0, false, !required
		}
		details, isMap := value.(map[string]any)
		if !isMap {
			return 0, 0, false, false
		}
		text, okText := quotaCount(details["text_tokens"])
		image, okImage := quotaCount(details["image_tokens"])
		if !okText || !okImage || text+image != want {
			return 0, 0, true, false
		}
		for key, v := range details {
			if key != "text_tokens" && key != "image_tokens" && nonzeroValuationDetail(v) {
				return 0, 0, true, false
			}
		}
		return text, image, true, true
	}
	for key, v := range usage {
		switch key {
		case "input_tokens", "output_tokens", "total_tokens", "input_tokens_details", "output_tokens_details":
		default:
			if nonzeroValuationDetail(v) {
				return nil, "image_usage_unresolved"
			}
		}
	}
	textIn, imageIn, _, ok := split(usage["input_tokens_details"], input, true)
	if !ok {
		return nil, "image_usage_unresolved"
	}
	textOut, imageOut, splitOut, ok := split(usage["output_tokens_details"], output, false)
	if !ok {
		return nil, "image_usage_unresolved"
	}
	if !splitOut {
		imageOut = output
	}
	return &store.ImageTokens{TextInput: textIn, ImageInput: imageIn, TextOutput: textOut, ImageOutput: imageOut, OutputSplit: splitOut}, ""
}
