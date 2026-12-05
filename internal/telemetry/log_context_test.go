package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func decodeLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("not JSON: %q", line)
		}
		out = append(out, record)
	}
	return out
}

// A record logged with a request context carries the request, trace and
// span IDs without the call site repeating them.
func TestContextHandlerAddsCorrelationFields(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(NewContextHandler(slog.NewJSONHandler(&buf, nil)))
	span := NewRoot("")
	span.RequestID = "req-123"
	ctx := ContextWithSpan(context.Background(), span)

	log.ErrorContext(ctx, "storage_failed", "error", "boom")
	log.InfoContext(context.Background(), "startup")
	log.WarnContext(ctx, "explicit", "request_id", "req-123", "span_id", "attempt-span")
	log.With("trace_id", span.TraceID).InfoContext(ctx, "bound")
	log.Info("no_context")

	lines := decodeLines(t, &buf)
	if len(lines) != 5 {
		t.Fatalf("records = %d", len(lines))
	}
	first := lines[0]
	if first["request_id"] != "req-123" || first["trace_id"] != span.TraceID || first["span_id"] != span.SpanID || first["error"] != "boom" || first["level"] != "ERROR" {
		t.Fatalf("correlation missing: %v", first)
	}
	if _, ok := lines[1]["request_id"]; ok {
		t.Fatalf("a context without a span gained IDs: %v", lines[1])
	}
	// A field the call site already set is kept, never duplicated: an
	// upstream attempt logs its own span.
	raw := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if strings.Count(raw[2], `"request_id"`) != 1 || strings.Count(raw[2], `"span_id"`) != 1 || lines[2]["span_id"] != "attempt-span" || lines[2]["trace_id"] != span.TraceID {
		t.Fatalf("explicit fields: %s", raw[2])
	}
	if strings.Count(raw[3], `"trace_id"`) != 1 || lines[3]["request_id"] != "req-123" {
		t.Fatalf("bound field duplicated or IDs missing: %s", raw[3])
	}
	if _, ok := lines[4]["request_id"]; ok {
		t.Fatalf("plain Info gained IDs: %v", lines[4])
	}
}

func TestContextHandlerWrapsOnceAndKeepsLevel(t *testing.T) {
	var buf bytes.Buffer
	inner := slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})
	h := NewContextHandler(inner)
	if NewContextHandler(h) != h {
		t.Fatal("double wrapping")
	}
	log := WithContextLogger(slog.New(h))
	if log.Handler() != h {
		t.Fatal("WithContextLogger rewrapped a context logger")
	}
	if WithContextLogger(nil) == nil {
		t.Fatal("nil logger")
	}
	span := NewRoot("")
	span.RequestID = "r"
	log.InfoContext(ContextWithSpan(context.Background(), span), "below_level")
	if buf.Len() != 0 {
		t.Fatalf("level ignored: %s", buf.String())
	}
	// A nil context (slog's Log with nil) must not panic.
	//nolint:staticcheck // deliberately nil
	log.Log(nil, slog.LevelError, "nil_context")
	if !strings.Contains(buf.String(), "nil_context") {
		t.Fatal("nil context record lost")
	}
}

// The OTLP exporter reads trace_id/span_id from the record: wrapping it
// with the context handler gives exported records their trace.
func TestContextHandlerFeedsOTLPTraceFields(t *testing.T) {
	bodies := make(chan string, 4)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies <- string(raw)
	}))
	defer collector.Close()
	var buf bytes.Buffer
	otlp, exporter, err := NewHandler(slog.NewJSONHandler(&buf, nil), collector.URL, ProtocolJSON)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(NewContextHandler(otlp))
	span := NewRoot("")
	span.RequestID = "req-otlp"
	log.ErrorContext(ContextWithSpan(context.Background(), span), "failed")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := exporter.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case body := <-bodies:
		if !strings.Contains(body, `"traceId":"`+span.TraceID+`"`) || !strings.Contains(body, `"spanId":"`+span.SpanID+`"`) || !strings.Contains(body, "req-otlp") {
			t.Fatalf("exported without correlation: %s", body)
		}
	default:
		t.Fatal("nothing exported")
	}
}
