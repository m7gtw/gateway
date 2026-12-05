package telemetry

import (
	"io"
	"sync"
)

// SyncWriter serializes Write calls to one stream. The JSON log handler and
// the request event writer share stdout through it, so each record
// and each event reaches the stream as one whole line, whatever the
// underlying writer guarantees about concurrent or large writes.
type SyncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func NewSyncWriter(w io.Writer) *SyncWriter { return &SyncWriter{w: w} }

func (s *SyncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}
