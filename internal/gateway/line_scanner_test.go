package gateway

import (
	"bytes"
	"strings"
	"testing"
)

// A released buffer is cleared before another stream gets it, a line
// longer than the pooled buffer still scans up to the limit, and the pool
// only ever holds 64 KiB buffers.
func TestLineScannerPoolsAClearedFirstBuffer(t *testing.T) {
	long := strings.Repeat("x", lineScannerBuffer+100)
	s, buffer := newLineScanner(strings.NewReader("data: secret answer\n"+long+"\n"), 1<<20)
	var lines []string
	for s.Scan() {
		lines = append(lines, s.Text())
	}
	if s.Err() != nil || len(lines) != 2 || lines[0] != "data: secret answer" || lines[1] != long {
		t.Fatalf("lines %d, err %v", len(lines), s.Err())
	}
	buffer.release()
	for range 4 {
		buf := lineScannerBuffers.Get().(*[]byte)
		if len(*buf) != lineScannerBuffer || cap(*buf) != lineScannerBuffer {
			t.Fatalf("pooled buffer of %d/%d bytes", len(*buf), cap(*buf))
		}
		if bytes.Contains(*buf, []byte("secret")) || bytes.IndexFunc(*buf, func(r rune) bool { return r != 0 }) >= 0 {
			t.Fatal("a released buffer kept an earlier stream's bytes")
		}
		lineScannerBuffers.Put(buf)
	}
	// A line past the limit is still refused.
	s, buffer = newLineScanner(strings.NewReader(strings.Repeat("y", 2<<20)+"\n"), 1<<20)
	defer buffer.release()
	for s.Scan() {
	}
	if s.Err() == nil {
		t.Fatal("a line past the limit scanned")
	}
}
