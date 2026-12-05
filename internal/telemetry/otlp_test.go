package telemetry

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestOTLPLogsExport(t *testing.T) {
	got := make(chan map[string]any, 1)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/logs" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("request = %s %s", r.URL.Path, r.Header.Get("Content-Type"))
		}
		var data map[string]any
		if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
			t.Error(err)
		}
		got <- data
		w.WriteHeader(200)
	}))
	defer collector.Close()
	h, exporter, err := NewHandler(slog.NewJSONHandler(io.Discard, nil), collector.URL+"/v1/logs", ProtocolJSON)
	if err != nil {
		t.Fatal(err)
	}
	slog.New(h).Info("request", "request_id", "abc", "trace_id", "0123456789abcdef0123456789abcdef", "span_id", "0123456789abcdef")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := exporter.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case payload := <-got:
		if _, ok := payload["resourceLogs"]; !ok {
			t.Fatalf("missing resourceLogs: %v", payload)
		}
		record := payload["resourceLogs"].([]any)[0].(map[string]any)["scopeLogs"].([]any)[0].(map[string]any)["logRecords"].([]any)[0].(map[string]any)
		if record["traceId"] != "0123456789abcdef0123456789abcdef" || record["spanId"] != "0123456789abcdef" {
			t.Fatalf("OTLP IDs must be hex: %v", record)
		}
	default:
		t.Fatal("no OTLP request")
	}
}

func TestOTLPLoggingRuntimeLevelVarDelegatesThroughDerivedHandlers(t *testing.T) {
	// The exporter has no request to send in this Enabled-only regression.
	level := new(slog.LevelVar)
	h, exporter, err := NewHandler(slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{Level: level}), "http://127.0.0.1:1/v1/logs", ProtocolJSON)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := exporter.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
	}()
	derived := NewContextHandler(h.WithAttrs([]slog.Attr{slog.String("safe", "value")}).WithGroup("scope"))
	for _, minimum := range []slog.Level{slog.LevelInfo, slog.LevelWarn, slog.LevelError, slog.LevelInfo} {
		level.Set(minimum)
		for _, candidate := range []slog.Level{slog.LevelInfo, slog.LevelWarn, slog.LevelError} {
			if derived.Enabled(context.Background(), candidate) != (candidate >= minimum) {
				t.Fatal("derived OTLP/context handler froze its logging minimum")
			}
		}
	}
}
