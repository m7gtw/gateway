package gatewaytest

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/telemetry"
)

// CapturedRecord is one log record as a test sees it, attributes flattened.
type CapturedRecord struct {
	Level   slog.Level
	Message string
	Attrs   map[string]string
}

// CaptureHandler keeps every record, at every level, for assertions.
type CaptureHandler struct {
	mu      *sync.Mutex
	records *[]CapturedRecord
	attrs   []slog.Attr
}

func NewCaptureHandler() *CaptureHandler {
	return &CaptureHandler{mu: &sync.Mutex{}, records: &[]CapturedRecord{}}
}

// CaptureLogger is a logger as main builds it (context handler on top) and
// the handler that sees what it writes.
func CaptureLogger() (*slog.Logger, *CaptureHandler) {
	h := NewCaptureHandler()
	return slog.New(telemetry.NewContextHandler(h)), h
}

func (h *CaptureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *CaptureHandler) Handle(_ context.Context, r slog.Record) error {
	rec := CapturedRecord{Level: r.Level, Message: r.Message, Attrs: map[string]string{}}
	for _, a := range h.attrs {
		rec.Attrs[a.Key] = a.Value.Resolve().String()
	}
	r.Attrs(func(a slog.Attr) bool {
		rec.Attrs[a.Key] = a.Value.Resolve().String()
		return true
	})
	h.mu.Lock()
	*h.records = append(*h.records, rec)
	h.mu.Unlock()
	return nil
}

func (h *CaptureHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &CaptureHandler{mu: h.mu, records: h.records, attrs: append(append([]slog.Attr(nil), h.attrs...), attrs...)}
}

func (h *CaptureHandler) WithGroup(string) slog.Handler { return h }

func (h *CaptureHandler) All() []CapturedRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]CapturedRecord(nil), *h.records...)
}

// find returns the records with this message.
func (h *CaptureHandler) Find(message string) []CapturedRecord {
	var out []CapturedRecord
	for _, r := range h.All() {
		if r.Message == message {
			out = append(out, r)
		}
	}
	return out
}

// one asserts exactly one record with this message and returns it.
func (h *CaptureHandler) One(t *testing.T, message string) CapturedRecord {
	t.Helper()
	got := h.Find(message)
	if len(got) != 1 {
		t.Fatalf("want one %q record, got %d: %s", message, len(got), h.Dump())
	}
	return got[0]
}

// atLeast returns the records at or above level.
func (h *CaptureHandler) AtLeast(level slog.Level) []CapturedRecord {
	var out []CapturedRecord
	for _, r := range h.All() {
		if r.Level >= level {
			out = append(out, r)
		}
	}
	return out
}

func (h *CaptureHandler) Dump() string {
	var b strings.Builder
	for _, r := range h.All() {
		b.WriteString(r.Level.String() + " " + r.Message)
		for k, v := range r.Attrs {
			b.WriteString(" " + k + "=" + v)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// LockedWriter is a log destination a test reads while the gateway writes.
type LockedWriter struct {
	Mu *sync.Mutex
	W  *bytes.Buffer
}

func (l LockedWriter) Write(p []byte) (int, error) {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	return l.W.Write(p)
}

// TraceparentL8 is the trace context of LoggingCoverageRequest.
const TraceparentL8 = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

// LoggingCoverageRequest is a request that carries a request ID and a
// span, as one that reached a handler does.
func LoggingCoverageRequest() *http.Request {
	r := httptest.NewRequest("POST", "/fixture", nil)
	span := telemetry.NewRoot(TraceparentL8)
	span.RequestID = "logging-coverage-request"
	r = r.WithContext(telemetry.ContextWithSpan(r.Context(), span))
	r.Pattern = "POST /fixture"
	return r
}
