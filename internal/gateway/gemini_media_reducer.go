package gateway

import "io"

// A Gemini answer that generates an image or audio carries it inline, as
// base64 in candidates[].content.parts[].inlineData.data: often megabytes,
// far above the bounds the usage observers keep (64 KiB of a JSON answer
// without a budget, 256 KiB per stream event), so the answer used to be
// cut before its usageMetadata and stay unknown. The reducer
// drops the contents of every inlineData.data string while the bytes are
// observed, keeping the quotes, so the observers see the same answer with
// an empty blob and read its usage; the client still receives every byte,
// since the reducer sits only on the observing side. The answer's usage
// prices the media by modality; the blob itself prices nothing.
//
// It reads JSON byte by byte with a bounded state: a stack of containers
// (each remembering the key it is the value of) and the current key. Only
// a key spelled exactly "data", directly inside an object that is the
// value of a key spelled exactly "inlineData", is emptied; an escaped or
// otherwise spelled key is kept whole, as before. Malformed JSON is
// reduced as far as it goes and then fails to decode like the original:
// inside an emptied blob, a control character or an invalid escape is
// observed as a control character (geminiReducerPoison), which no JSON
// string may contain, so a blob the decoder would refuse is never made
// valid by emptying it.

const geminiReducerMaxDepth = 64

// geminiReducerPoison stands for a malformed byte of an emptied blob.
const geminiReducerPoison = 0x01

type geminiReducerFrame struct {
	object    bool
	parentKey string // the key this container is the value of
	key       string // the current key, inside an object
	expectKey bool
}

type geminiMediaReducer struct {
	stack       []geminiReducerFrame
	inString    bool
	escape      bool
	stringIsKey bool
	skipping    bool
	key         []byte
	keyPlain    bool
	overflow    bool
	// hex counts the hex digits a \u escape of an emptied blob still needs.
	hex int
}

// keep reports whether one byte of the JSON text stays in the observed
// copy, and as which byte, advancing the state.
func (r *geminiMediaReducer) keep(b byte) (byte, bool) {
	if r.overflow {
		return b, true
	}
	if r.inString && r.skipping {
		return r.skip(b)
	}
	return b, r.keepPlain(b)
}

// skip reads one byte of an emptied blob: dropped, unless it would make
// the original undecodable, which the observed copy must stay too.
func (r *geminiMediaReducer) skip(b byte) (byte, bool) {
	switch {
	case r.hex > 0:
		if !('0' <= b && b <= '9' || 'a' <= b && b <= 'f' || 'A' <= b && b <= 'F') {
			r.hex = 0
			return geminiReducerPoison, true
		}
		r.hex--
		return 0, false
	case r.escape:
		r.escape = false
		switch b {
		case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			return 0, false
		case 'u':
			r.hex = 4
			return 0, false
		}
		return geminiReducerPoison, true
	case b < 0x20:
		return b, true
	case b == '\\':
		r.escape = true
		return 0, false
	case b == '"':
		r.inString, r.skipping = false, false
		return b, true
	}
	return 0, false
}

func (r *geminiMediaReducer) keepPlain(b byte) bool {
	if r.inString {
		switch {
		case r.escape:
			r.escape = false
			if r.stringIsKey {
				r.keyPlain = false
			}
			return true
		case b == '\\':
			r.escape = true
			if r.stringIsKey {
				r.keyPlain = false
			}
			return true
		case b == '"':
			r.inString = false
			if r.stringIsKey && len(r.stack) > 0 {
				top := &r.stack[len(r.stack)-1]
				top.key = ""
				if r.keyPlain {
					top.key = string(r.key)
				}
			}
			return true
		}
		if r.stringIsKey && len(r.key) < 32 {
			r.key = append(r.key, b)
		} else if r.stringIsKey {
			r.keyPlain = false
		}
		return true
	}
	var top *geminiReducerFrame
	if len(r.stack) > 0 {
		top = &r.stack[len(r.stack)-1]
	}
	switch b {
	case '{', '[':
		if len(r.stack) >= geminiReducerMaxDepth {
			// Too deep to follow: observe the rest unreduced.
			r.overflow = true
			return true
		}
		parent := ""
		if top != nil && top.object {
			parent = top.key
		}
		r.stack = append(r.stack, geminiReducerFrame{object: b == '{', parentKey: parent, expectKey: b == '{'})
	case '}', ']':
		if len(r.stack) > 0 {
			r.stack = r.stack[:len(r.stack)-1]
		}
	case ':':
		if top != nil && top.object {
			top.expectKey = false
		}
	case ',':
		if top != nil && top.object {
			top.expectKey, top.key = true, ""
		}
	case '"':
		r.inString, r.escape, r.hex = true, false, 0
		r.stringIsKey = top != nil && top.object && top.expectKey
		if r.stringIsKey {
			r.key, r.keyPlain = r.key[:0], true
		} else {
			r.skipping = top != nil && top.object && top.key == "data" && top.parentKey == "inlineData"
		}
	}
	return true
}

// reset starts a new JSON text (a new stream event).
func (r *geminiMediaReducer) reset() {
	*r = geminiMediaReducer{stack: r.stack[:0], key: r.key[:0]}
}

// geminiReducingWriter writes to w the reduced copy of a JSON answer.
type geminiReducingWriter struct {
	w      io.Writer
	r      geminiMediaReducer
	buffer []byte
}

func newGeminiReducingWriter(w io.Writer) *geminiReducingWriter {
	return &geminiReducingWriter{w: w}
}

func (g *geminiReducingWriter) Write(p []byte) (int, error) {
	g.buffer = g.buffer[:0]
	for _, b := range p {
		if out, ok := g.r.keep(b); ok {
			g.buffer = append(g.buffer, out)
		}
	}
	if len(g.buffer) > 0 {
		if _, err := g.w.Write(g.buffer); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// geminiSSEReducer applies the reducer to the data lines of an SSE stream,
// one JSON text per event: a line that starts with "data:" is reduced
// after its field name (and the one space after it), any other line is
// observed whole, and an empty line ends the event.
type geminiSSEReducer struct {
	json geminiMediaReducer
	// prefix counts the bytes of "data:" matched at the line start; -1 is
	// a line that is not data, done a data line past its field name.
	prefix int
	done   bool
	space  bool
	// bom counts the bytes of a byte order mark before the field name,
	// which the observer trims from the first line.
	bom int
}

const sseDataField = "data:"

var utf8BOM = [3]byte{0xef, 0xbb, 0xbf}

// keep is called with every byte of a line, before the line is kept; it
// returns the byte the observer keeps, if any.
func (s *geminiSSEReducer) keep(b byte) (byte, bool) {
	switch {
	case s.done:
		if s.space {
			s.space = false
			if b == ' ' {
				return b, true
			}
		}
		return s.json.keep(b)
	case s.prefix < 0:
		return b, true
	case s.prefix == 0 && s.bom < len(utf8BOM) && b == utf8BOM[s.bom]:
		s.bom++
		return b, true
	case b == sseDataField[s.prefix]:
		s.bom = len(utf8BOM)
		s.prefix++
		if s.prefix == len(sseDataField) {
			s.done, s.space = true, true
		}
		return b, true
	}
	s.prefix = -1
	return b, true
}

// endLine is called when a line ends; an empty line ends the event.
func (s *geminiSSEReducer) endLine(empty bool) {
	if empty {
		s.json.reset()
	}
	s.prefix, s.done, s.space, s.bom = 0, false, false, 0
}
