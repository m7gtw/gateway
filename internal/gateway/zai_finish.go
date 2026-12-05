package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// Z.ai finish reasons. The Z.ai (GLM) API is OpenAI-compatible but
// ends a choice with two values outside the OpenAI vocabulary:
// model_context_window_exceeded (the answer was cut because the context
// window filled up) and sensitive (the provider's content filter stopped
// it). Passed through unchanged, a client that knows only the OpenAI values
// treats them as a normal stop, and the Responses and Messages ingresses,
// which read the canonical finish_reason, reported a cut answer as
// completed. The zai preset maps them to length and content_filter, in a
// buffered answer and in every chunk of a stream. Any other value passes
// through untouched, and so does every other provider.

// zaiFinishReasons maps the Z.ai values to the canonical ones.
var zaiFinishReasons = map[string]string{
	"model_context_window_exceeded": "length",
	"sensitive":                     "content_filter",
}

// zaiFinishBodyLimit bounds the buffered answer the mapping rewrites; a
// larger answer is forwarded as it came.
const zaiFinishBodyLimit = 16 << 20

// zaiFinishResponse rewrites the finish reasons of a successful Z.ai Chat
// Completions answer, buffered or streamed.
func zaiFinishResponse(resp *http.Response, stream bool) *http.Response {
	if resp == nil || resp.StatusCode >= 300 {
		return resp
	}
	if stream {
		resp.Body = &zaiFinishStream{src: bufio.NewReaderSize(resp.Body, 64<<10), closer: resp.Body}
		return resp
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, zaiFinishBodyLimit+1))
	if err != nil || len(raw) > zaiFinishBodyLimit {
		// Forward what was read followed by the rest, unchanged.
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(raw), resp.Body), resp.Body}
		return resp
	}
	resp.Body.Close()
	if out, changed := rewriteZAIFinish(raw); changed {
		raw = out
		resp.Header.Del("Content-Length")
		resp.ContentLength = int64(len(raw))
	}
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	return resp
}

// rewriteZAIFinish maps the finish_reason of every choice of one Chat
// Completions object (an answer or a stream chunk). It changes nothing,
// and returns the input, when no choice carries a Z.ai value.
func rewriteZAIFinish(raw []byte) ([]byte, bool) {
	if !bytes.Contains(raw, []byte("model_context_window_exceeded")) && !bytes.Contains(raw, []byte(`"sensitive"`)) {
		return raw, false
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil {
		return raw, false
	}
	var choices []map[string]json.RawMessage
	if json.Unmarshal(object["choices"], &choices) != nil {
		return raw, false
	}
	changed := false
	for _, choice := range choices {
		var reason string
		if json.Unmarshal(choice["finish_reason"], &reason) != nil {
			continue
		}
		if mapped, ok := zaiFinishReasons[reason]; ok {
			choice["finish_reason"], _ = json.Marshal(mapped)
			changed = true
		}
	}
	if !changed {
		return raw, false
	}
	object["choices"], _ = json.Marshal(choices)
	out, err := json.Marshal(object)
	if err != nil {
		return raw, false
	}
	return out, true
}

// zaiFinishStream rewrites the data lines of a Chat Completions SSE stream
// one line at a time, so it adds no read-ahead beyond the line being read.
type zaiFinishStream struct {
	src     *bufio.Reader
	closer  io.Closer
	pending []byte
	err     error
}

func (z *zaiFinishStream) Read(p []byte) (int, error) {
	for len(z.pending) == 0 {
		if z.err != nil {
			return 0, z.err
		}
		line, err := z.src.ReadBytes('\n')
		z.err = err
		if len(line) > 0 {
			z.pending = zaiFinishLine(line)
		}
	}
	n := copy(p, z.pending)
	z.pending = z.pending[n:]
	return n, nil
}

func (z *zaiFinishStream) Close() error { return z.closer.Close() }

// zaiFinishLine rewrites one "data: {...}" line, keeping its line ending.
func zaiFinishLine(line []byte) []byte {
	if !bytes.HasPrefix(line, []byte("data:")) {
		return line
	}
	body := bytes.TrimRight(line[len("data:"):], "\r\n")
	ending := line[len("data:")+len(body):]
	trimmed := bytes.TrimLeft(body, " ")
	out, changed := rewriteZAIFinish(trimmed)
	if !changed {
		return line
	}
	var b strings.Builder
	b.WriteString("data: ")
	b.Write(out)
	b.Write(ending)
	return []byte(b.String())
}
