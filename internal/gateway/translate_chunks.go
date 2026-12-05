package gateway

import (
	"encoding/json"
	"io"
	"strconv"
	"unicode/utf8"
)

// chatChunkWriter writes the canonical Chat Completions chunks of a
// translated stream (the Anthropic, Gemini and Responses adapters). The
// adapters used to build each chunk as nested maps and encode it with
// json.Marshal, a reflection pass and a key sort per event of the answer.
// It appends the same bytes directly: json.Marshal of a map writes
// its keys in sorted order, so a chunk is
//
//	{"choices":[{"delta":D,"finish_reason":F,"index":0}],"created":C,"id":I,"model":M,"object":"chat.completion.chunk"}
//
// and the usage chunk ends in ,"usage":U} after "choices":[]. Strings are
// escaped as json.Marshal escapes them (appendJSONString). Each chunk is one
// Write of "data: <chunk>\n\n", as before.
type chatChunkWriter struct {
	dst     io.Writer
	model   string
	created int64
	// tail is everything after the choices, built for tailID.
	tail, buf []byte
	tailID    string
}

func newChatChunkWriter(dst io.Writer, model string, created int64) *chatChunkWriter {
	return &chatChunkWriter{dst: dst, model: model, created: created}
}

// chunkTail is `,"created":C,"id":I,"model":M,"object":"chat.completion.chunk"`
// for the chunk's id; the id can change once (a provider's message id).
func (w *chatChunkWriter) chunkTail(id string) []byte {
	if w.tail == nil || w.tailID != id {
		t := append(w.tail[:0], `,"created":`...)
		t = strconv.AppendInt(t, w.created, 10)
		t = append(t, `,"id":`...)
		t = appendJSONString(t, id)
		t = append(t, `,"model":`...)
		t = appendJSONString(t, w.model)
		t = append(t, `,"object":"chat.completion.chunk"`...)
		w.tail, w.tailID = t, id
	}
	return w.tail
}

// delta writes a chunk whose delta the caller appends; without finished,
// finish_reason is null.
func (w *chatChunkWriter) delta(id string, finished bool, finish string, delta func([]byte) []byte) error {
	b := append(w.buf[:0], `data: {"choices":[{"delta":`...)
	b = delta(b)
	b = append(b, `,"finish_reason":`...)
	if !finished {
		b = append(b, "null"...)
	} else {
		b = appendJSONString(b, finish)
	}
	b = append(b, `,"index":0}]`...)
	b = append(b, w.chunkTail(id)...)
	b = append(b, "}\n\n"...)
	w.buf = b
	_, err := w.dst.Write(b)
	return err
}

// text writes a delta of one string member: content, reasoning_content or
// refusal.
func (w *chatChunkWriter) text(id, member, value string) error {
	return w.delta(id, false, "", func(b []byte) []byte {
		b = append(b, `{"`...)
		b = append(b, member...)
		b = append(b, `":`...)
		b = appendJSONString(b, value)
		return append(b, '}')
	})
}

// role writes the first chunk: {"content":"","role":"assistant"}.
func (w *chatChunkWriter) role(id string) error {
	return w.delta(id, false, "", func(b []byte) []byte { return append(b, `{"content":"","role":"assistant"}`...) })
}

// finish writes the finishing chunk, with an empty delta.
func (w *chatChunkWriter) finish(id, reason string) error {
	return w.delta(id, true, reason, func(b []byte) []byte { return append(b, "{}"...) })
}

// toolStart writes the chunk that opens a tool call:
// {"tool_calls":[{"function":{"arguments":A,"name":N},"id":I,"index":n,"type":"function"}]}.
func (w *chatChunkWriter) toolStart(id string, index int, callID, name, arguments string) error {
	return w.delta(id, false, "", func(b []byte) []byte {
		b = append(b, `{"tool_calls":[{"function":{"arguments":`...)
		b = appendJSONString(b, arguments)
		b = append(b, `,"name":`...)
		b = appendJSONString(b, name)
		b = append(b, `},"id":`...)
		b = appendJSONString(b, callID)
		b = append(b, `,"index":`...)
		b = strconv.AppendInt(b, int64(index), 10)
		return append(b, `,"type":"function"}]}`...)
	})
}

// toolArguments writes a fragment of a tool call's arguments:
// {"tool_calls":[{"function":{"arguments":A},"index":n}]}.
func (w *chatChunkWriter) toolArguments(id string, index int, arguments string) error {
	return w.delta(id, false, "", func(b []byte) []byte {
		b = append(b, `{"tool_calls":[{"function":{"arguments":`...)
		b = appendJSONString(b, arguments)
		b = append(b, `},"index":`...)
		b = strconv.AppendInt(b, int64(index), 10)
		return append(b, "}]}"...)
	})
}

// usage writes the usage-only chunk; once per answer, so the usage value
// itself is still encoded by json.Marshal.
func (w *chatChunkWriter) usage(id string, usage any) error {
	u, err := json.Marshal(usage)
	if err != nil {
		// The whole chunk failed to encode before, leaving an empty event;
		// the usage maps hold only counts, so this does not happen.
		_, err = io.WriteString(w.dst, "data: \n\n")
		return err
	}
	b := append(w.buf[:0], `data: {"choices":[]`...)
	b = append(b, w.chunkTail(id)...)
	b = append(b, `,"usage":`...)
	b = append(b, u...)
	b = append(b, "}\n\n"...)
	w.buf = b
	_, err = w.dst.Write(b)
	return err
}

const jsonHex = "0123456789abcdef"

// appendJSONString appends s as json.Marshal encodes a string: quotes,
// backslashes and control characters escaped (\b, \f, \n, \r and \t by
// name), <, > and & escaped for HTML, invalid UTF-8 replaced with �,
// and U+2028 and U+2029 escaped. That is the encoding of the pinned
// toolchain (Go 1.27, encoding/json on json/v2); the legacy encoder built
// with GOEXPERIMENT=nojsonv2 writes invalid UTF-8 as the � escape
// instead, which TestAppendJSONStringMatchesMarshal would report.
func appendJSONString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); {
		if b := s[i]; b < utf8.RuneSelf {
			if b >= 0x20 && b != '"' && b != '\\' && b != '<' && b != '>' && b != '&' {
				i++
				continue
			}
			dst = append(dst, s[start:i]...)
			switch b {
			case '"', '\\':
				dst = append(dst, '\\', b)
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\f':
				dst = append(dst, '\\', 'f')
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			default:
				dst = append(dst, '\\', 'u', '0', '0', jsonHex[b>>4], jsonHex[b&0xF])
			}
			i++
			start = i
			continue
		}
		c, size := utf8.DecodeRuneInString(s[i:])
		if c == utf8.RuneError && size == 1 {
			dst = append(dst, s[start:i]...)
			dst = append(dst, `�`...)
			i += size
			start = i
			continue
		}
		if c == ' ' || c == ' ' {
			dst = append(dst, s[start:i]...)
			dst = append(dst, '\\', 'u', '2', '0', '2', jsonHex[c&0xF])
			i += size
			start = i
			continue
		}
		i += size
	}
	dst = append(dst, s[start:]...)
	return append(dst, '"')
}
