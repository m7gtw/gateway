package gateway

import (
	"bufio"
	"io"
	"sync"
)

// lineScannerBuffer is the first buffer of every line scanner that reads an
// upstream stream. A line longer than it makes the scanner allocate a larger
// buffer of its own, up to the scanner's limit; only this first buffer is
// pooled.
const lineScannerBuffer = 64 << 10

// lineScannerBuffers holds the first buffers between streams. The pool keeps
// at most one buffer per stream scanned at the same time, 64 KiB each, and
// the runtime drops idle ones at garbage collection.
var lineScannerBuffers = sync.Pool{New: func() any {
	b := make([]byte, lineScannerBuffer)
	return &b
}}

// newLineScanner is a line scanner over src whose first buffer comes from
// the pool, with lines up to limit bytes. Release the buffer once the
// scanner and every token it returned are no longer used, which for the
// translators is when they return.
func newLineScanner(src io.Reader, limit int) (*bufio.Scanner, pooledLineBuffer) {
	buf := lineScannerBuffers.Get().(*[]byte)
	s := bufio.NewScanner(src)
	s.Buffer(*buf, limit)
	return s, pooledLineBuffer{buf}
}

// pooledLineBuffer is a value, so that deferring its release allocates
// nothing on the request path.
type pooledLineBuffer struct{ buf *[]byte }

// release clears the buffer and returns it to the pool: nothing of an
// earlier stream reaches the next one, not even past the bytes the next
// one overwrites.
func (p pooledLineBuffer) release() {
	clear(*p.buf)
	lineScannerBuffers.Put(p.buf)
}
