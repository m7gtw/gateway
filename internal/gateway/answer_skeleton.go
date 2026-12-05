package gateway

// A buffered JSON answer is observed for its usage, its valuation profile
// and its budget measurement from a copy the usage capture keeps. That copy
// used to be a raw prefix (64 KiB without a budget), so an answer longer
// than the prefix was cut before it could be decoded: its tokens and cost
// stayed unknown although the provider had reported them. The
// observers never read what makes an answer long: they check its shape
// (keys, types, short tags such as "type", "role" or "finish_reason") and
// read its counters. The skeleton keeps exactly that and drops the bulk
// while the bytes pass:
//
//   - a string value keeps its first answerSkeletonString bytes; the rest
//     of its contents is dropped, the closing quote kept. A kept string is
//     still a string and still non-empty.
//   - an array keeps its first answerSkeletonNumbers elements whole; after
//     them, an element that is a number is dropped with its comma (an
//     embedding vector), any other element is kept.
//
// Keys, structure, literals and short values are kept byte for byte, so the
// observers decode the same answer. The client still receives every byte:
// the skeleton sits only on the observing side.
//
// Malformed JSON never becomes valid by being reduced: in a dropped string
// tail a control character is kept and an invalid escape is observed as a
// control character (answerSkeletonPoison), which no JSON string may hold;
// a dropped element is dropped only when it is a well-formed number;
// everything else is kept as it came. An answer that ends early stays
// unclosed. Past answerSkeletonDepth containers the rest is kept unreduced.

const (
	answerSkeletonString  = 1 << 10
	answerSkeletonNumbers = 16
	answerSkeletonDepth   = 64
	// answerSkeletonHeld bounds an array element held while it may still
	// be a number; a longer one is kept.
	answerSkeletonHeld   = 96
	answerSkeletonPoison = 0x01
)

type answerSkeletonFrame struct {
	object    bool
	expectKey bool
	// commas counts the commas of an array: its elements so far, less one.
	commas int
}

type answerSkeleton struct {
	stack    []answerSkeletonFrame
	inString bool
	isKey    bool
	escape   bool
	dropping bool
	overflow bool
	// hex counts the hex digits a \u escape still needs.
	hex int
	// kept counts the bytes kept of the string value being read.
	kept int
	// held is the comma of an array element that may be dropped, with the
	// white space and the literal that follow it; number is where the
	// literal starts in held, or -1 before it.
	held   []byte
	number int
}

// reduce appends the reduced copy of p to dst.
func (s *answerSkeleton) reduce(dst, p []byte) []byte {
	for i := 0; i < len(p); i++ {
		if s.inString && s.dropping && !s.escape && s.hex == 0 {
			// The bulk of a long answer: skipped without a step per byte.
			for i < len(p) && p[i] != '"' && p[i] != '\\' && p[i] >= 0x20 {
				i++
			}
			if i == len(p) {
				break
			}
		}
		b := p[i]
		switch {
		case s.overflow:
			dst = append(dst, b)
		case s.inString:
			dst = s.stringByte(dst, b)
		case len(s.held) > 0:
			dst = s.heldByte(dst, b)
		default:
			dst = s.plainByte(dst, b)
		}
	}
	return dst
}

// stringByte reads one byte inside a string.
func (s *answerSkeleton) stringByte(dst []byte, b byte) []byte {
	if !s.dropping && !s.isKey && !s.escape && s.hex == 0 && s.kept >= answerSkeletonString && b != '"' {
		s.dropping = true
	}
	if s.dropping {
		return s.droppedByte(dst, b)
	}
	s.kept++
	switch {
	case s.escape:
		s.escape = false
		if b == 'u' {
			s.hex = 4
		}
	case s.hex > 0 && ('0' <= b && b <= '9' || 'a' <= b && b <= 'f' || 'A' <= b && b <= 'F'):
		s.hex--
	case b == '\\':
		s.hex, s.escape = 0, true
	case b == '"':
		s.inString, s.hex = false, 0
	default:
		// An invalid escape is kept as it came and fails to decode.
		s.hex = 0
	}
	return append(dst, b)
}

// droppedByte reads one byte of a string tail that is not kept: dropped,
// unless dropping it would make an undecodable answer decodable.
func (s *answerSkeleton) droppedByte(dst []byte, b byte) []byte {
	switch {
	case s.hex > 0:
		if !('0' <= b && b <= '9' || 'a' <= b && b <= 'f' || 'A' <= b && b <= 'F') {
			s.hex = 0
			return append(dst, answerSkeletonPoison)
		}
		s.hex--
	case s.escape:
		s.escape = false
		switch b {
		case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
		case 'u':
			s.hex = 4
		default:
			return append(dst, answerSkeletonPoison)
		}
	case b < 0x20:
		return append(dst, b)
	case b == '\\':
		s.escape = true
	case b == '"':
		s.inString, s.dropping = false, false
		return append(dst, b)
	}
	return dst
}

// heldByte reads one byte after the held comma of an array element.
func (s *answerSkeleton) heldByte(dst []byte, b byte) []byte {
	space := b == ' ' || b == '\t' || b == '\n' || b == '\r'
	if s.number < 0 {
		switch {
		case space:
			s.held = append(s.held, b)
			return dst
		case b == '-' || '0' <= b && b <= '9':
			s.number = len(s.held)
			s.held = append(s.held, b)
			return dst
		}
		// Not a number: the element is kept.
		return s.plainByte(s.flush(dst), b)
	}
	if !space && b != ',' && b != ']' {
		s.held = append(s.held, b)
		if len(s.held) > answerSkeletonHeld {
			dst = s.flush(dst)
		}
		return dst
	}
	if wellFormedNumber(s.held[s.number:]) {
		s.held = s.held[:0]
	} else {
		dst = s.flush(dst)
	}
	return s.plainByte(dst, b)
}

// flush keeps what was held.
func (s *answerSkeleton) flush(dst []byte) []byte {
	dst = append(dst, s.held...)
	s.held = s.held[:0]
	return dst
}

// plainByte reads one byte outside a string.
func (s *answerSkeleton) plainByte(dst []byte, b byte) []byte {
	var top *answerSkeletonFrame
	if len(s.stack) > 0 {
		top = &s.stack[len(s.stack)-1]
	}
	switch b {
	case '{', '[':
		if len(s.stack) >= answerSkeletonDepth {
			// Too deep to follow: observe the rest unreduced.
			s.overflow = true
			return append(dst, b)
		}
		s.stack = append(s.stack, answerSkeletonFrame{object: b == '{', expectKey: b == '{'})
	case '}', ']':
		if top != nil {
			s.stack = s.stack[:len(s.stack)-1]
		}
	case ':':
		if top != nil && top.object {
			top.expectKey = false
		}
	case ',':
		if top != nil && top.object {
			top.expectKey = true
		} else if top != nil {
			top.commas++
			if top.commas >= answerSkeletonNumbers {
				s.held, s.number = append(s.held[:0], b), -1
				return dst
			}
		}
	case '"':
		s.inString, s.escape, s.dropping, s.hex, s.kept = true, false, false, 0, 0
		s.isKey = top != nil && top.object && top.expectKey
	}
	return append(dst, b)
}

// wellFormedNumber says whether b is one well-formed JSON number.
func wellFormedNumber(b []byte) bool {
	i := 0
	digits := func() bool {
		start := i
		for i < len(b) && '0' <= b[i] && b[i] <= '9' {
			i++
		}
		return i > start
	}
	if i < len(b) && b[i] == '-' {
		i++
	}
	if i < len(b) && b[i] == '0' {
		i++
	} else if !digits() {
		return false
	}
	if i < len(b) && b[i] == '.' {
		i++
		if !digits() {
			return false
		}
	}
	if i < len(b) && (b[i] == 'e' || b[i] == 'E') {
		i++
		if i < len(b) && (b[i] == '+' || b[i] == '-') {
			i++
		}
		if !digits() {
			return false
		}
	}
	return i == len(b)
}

// reset starts a new JSON text (a new stream event).
func (s *answerSkeleton) reset() {
	*s = answerSkeleton{stack: s.stack[:0], held: s.held[:0]}
}

// answerSSESkeleton applies the skeleton to the data lines of an SSE
// stream, one JSON text per event, so an event is measured whatever its
// length: the terminal event of a native Responses stream repeats the whole
// output and used to pass the event bound, leaving a long streamed answer
// unknown. A line that starts with "data:" is reduced after its
// field name (and the one space after it), any other line is observed
// whole, and an empty line ends the event.
type answerSSESkeleton struct {
	json answerSkeleton
	// prefix counts the bytes of "data:" matched at the line start; -1 is
	// a line that is not data, done a data line past its field name.
	prefix int
	done   bool
	space  bool
	// bom counts the bytes of a byte order mark before the field name,
	// which the observer trims from the first line.
	bom int
	one [1]byte
}

// reduce is called with every byte of a line; it appends what the observer
// keeps of it to dst.
func (s *answerSSESkeleton) reduce(dst []byte, b byte) []byte {
	switch {
	case s.done:
		if s.space {
			s.space = false
			if b == ' ' {
				return append(dst, b)
			}
		}
		s.one[0] = b
		return s.json.reduce(dst, s.one[:])
	case s.prefix < 0:
		return append(dst, b)
	case s.prefix == 0 && s.bom < len(utf8BOM) && b == utf8BOM[s.bom]:
		s.bom++
		return append(dst, b)
	case b == sseDataField[s.prefix]:
		s.bom = len(utf8BOM)
		s.prefix++
		if s.prefix == len(sseDataField) {
			s.done, s.space = true, true
		}
		return append(dst, b)
	}
	s.prefix = -1
	return append(dst, b)
}

// endLine is called when a line ends; an empty line ends the event.
func (s *answerSSESkeleton) endLine(empty bool) {
	if empty {
		s.json.reset()
	}
	s.prefix, s.done, s.space, s.bom = 0, false, false, 0
}
