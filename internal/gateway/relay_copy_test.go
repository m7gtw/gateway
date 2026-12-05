package gateway

import (
	"bytes"
	"io"
	"testing"
	"unsafe"
)

// bufferWriter records which buffers the copy handed it.
type bufferWriter struct{ seen map[*byte]bool }

func (w *bufferWriter) Write(p []byte) (int, error) {
	w.seen[unsafe.SliceData(p)] = true
	return len(p), nil
}

// A relayed answer must not get its own 32 KiB copy buffer: on the chat
// path that buffer was most of the garbage, and the collector it triggered
// was the tail latency. The source hides WriterTo, as the usage tee does in
// production, so a plain io.Copy would allocate one per call; a pooled copy
// keeps handing out the same few. (Counting heap bytes instead would read
// every parallel test's allocations too.)
func TestRelayCopyReusesItsBuffer(t *testing.T) {
	answer := bytes.Repeat([]byte("x"), 300)
	w := &bufferWriter{seen: map[*byte]bool{}}
	const copies = 100
	for range copies {
		if c := copyAnswer(w, io.TeeReader(bytes.NewReader(answer), io.Discard)); c.readErr != nil || c.writeErr != nil || c.bytes != int64(len(answer)) {
			t.Fatalf("copy=%+v", c)
		}
	}
	// Under the race detector sync.Pool drops a quarter of what it is given
	// on purpose, so the bound is half the copies, not one buffer.
	if len(w.seen) > copies/2 {
		t.Fatalf("%d copies used %d different buffers; the copy buffer is not reused", copies, len(w.seen))
	}
}
