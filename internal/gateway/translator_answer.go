package gateway

import (
	"io"
	"net/http"
)

// translatorAnswerLimit is the most a buffered provider answer may hold
// before a translator rewrites it; the rest is not read.
const translatorAnswerLimit = 16 << 20

// readTranslatorAnswer reads a buffered provider answer, at most
// translatorAnswerLimit bytes, and closes it. When the provider states the
// answer's length the buffer is allocated once at that size (one byte more,
// to see the end without growing); io.ReadAll would grow it by doubling and
// allocate about twice the answer. Without a stated length it reads as
// io.ReadAll does.
func readTranslatorAnswer(resp *http.Response) ([]byte, error) {
	defer resp.Body.Close()
	body := io.LimitReader(resp.Body, translatorAnswerLimit)
	n := resp.ContentLength
	if n <= 0 || n > translatorAnswerLimit {
		return io.ReadAll(body)
	}
	buf := make([]byte, 0, n+1)
	for {
		if len(buf) == cap(buf) {
			// More than the stated length: keep reading as io.ReadAll would.
			rest, err := io.ReadAll(body)
			return append(buf, rest...), err
		}
		m, err := body.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+m]
		if err == io.EOF {
			return buf, nil
		}
		if err != nil {
			return buf, err
		}
	}
}
