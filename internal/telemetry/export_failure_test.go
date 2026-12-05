package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type failedExportTransport func(*http.Request) (*http.Response, error)

func (f failedExportTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOTLPLogFailuresUseStructuredBaseHandlerWithoutRecursion(t *testing.T) {
	var logs bytes.Buffer
	var posts atomic.Int32
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(503)
		_, _ = io.WriteString(w, "PRIVATE_COLLECTOR_RESPONSE")
	}))
	defer collector.Close()
	h, e, err := NewHandler(slog.NewJSONHandler(&logs, nil), collector.URL+"/v1/logs?secret=PRIVATE_QUERY", ProtocolJSON)
	if err != nil {
		t.Fatal(err)
	}
	slog.New(h).Info("synthetic_request")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := e.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if posts.Load() != 1 || e.Dropped() != 1 {
		t.Fatal("recursive export or missing drop", posts.Load(), e.Dropped())
	}
	lines := bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte{'\n'})
	if len(lines) != 2 {
		t.Fatal("expected original log and one local export diagnostic", len(lines))
	}
	var event map[string]any
	if json.Unmarshal(lines[1], &event) != nil || event["msg"] != "otlp_logs_export_failed" || event["reason"] != "http_status" || event["status"] != float64(503) || event["error"] == nil {
		t.Fatal("missing structured failure")
	}
	if strings.Contains(logs.String(), "PRIVATE_") || strings.Contains(logs.String(), collector.URL) {
		t.Fatal("collector details leaked")
	}
}

func TestOTLPLogFailureBranchesAreAccountedWithoutPrivateErrors(t *testing.T) {
	for _, kind := range []string{"encode", "request", "transport"} {
		t.Run(kind, func(t *testing.T) {
			var logs bytes.Buffer
			e := &Exporter{endpoint: "http://collector.invalid/path?secret=PRIVATE_QUERY", diagnostic: slog.New(slog.NewJSONHandler(&logs, nil)), client: &http.Client{Transport: failedExportTransport(func(*http.Request) (*http.Response, error) { return nil, errors.New("PRIVATE_TRANSPORT_DETAIL") })}}
			record := logRecord{Body: anyValue{StringValue: "synthetic"}}
			if kind == "request" {
				e.endpoint = "http://[PRIVATE_BAD_URI"
			}
			if kind == "encode" {
				value := math.NaN()
				record.Attributes = []attribute{{Key: "synthetic", Value: anyValue{DoubleValue: &value}}}
			}
			e.send([]logRecord{record})
			var event map[string]any
			if e.Dropped() != 1 || json.Unmarshal(logs.Bytes(), &event) != nil || event["reason"] != kind {
				t.Fatal("failure branch silent", kind, e.Dropped())
			}
			if strings.Contains(logs.String(), "PRIVATE_") {
				t.Fatal("private export input leaked")
			}
		})
	}
}

func TestOTLPTraceFailureUsesInjectedDiagnostic(t *testing.T) {
	var logs bytes.Buffer
	tracer := &Tracer{endpoint: "http://collector.invalid?secret=PRIVATE_QUERY", diagnostic: slog.New(slog.NewJSONHandler(&logs, nil)), client: &http.Client{Transport: failedExportTransport(func(*http.Request) (*http.Response, error) { return nil, errors.New("PRIVATE_TRANSPORT_DETAIL") })}}
	tracer.send([]Span{{Name: "synthetic", Started: time.Unix(1, 0), Ended: time.Unix(2, 0)}})
	var event map[string]any
	if tracer.Dropped() != 1 || json.Unmarshal(logs.Bytes(), &event) != nil || event["msg"] != "otlp_traces_export_failed" || event["reason"] != "transport" {
		t.Fatal("trace failure was silent")
	}
	if strings.Contains(logs.String(), "PRIVATE_") {
		t.Fatal("private export details leaked")
	}
}

func TestOTLPTrace503CannotReenterLogExporter(t *testing.T) {
	var logs bytes.Buffer
	var tracePosts, logPosts atomic.Int32
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/traces" {
			tracePosts.Add(1)
		} else {
			logPosts.Add(1)
		}
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(503)
		io.WriteString(w, "PRIVATE_COLLECTOR_BODY")
	}))
	defer collector.Close()
	base := slog.NewJSONHandler(&logs, nil)
	h, e, err := NewHandler(base, collector.URL+"/v1/logs?secret=PRIVATE_QUERY", ProtocolJSON)
	if err != nil {
		t.Fatal(err)
	}
	old := slog.Default()
	slog.SetDefault(slog.New(h))
	defer slog.SetDefault(old)
	tracer, err := NewTracer(collector.URL+"/v1/traces?secret=PRIVATE_QUERY", ProtocolJSON, slog.New(base))
	if err != nil {
		t.Fatal(err)
	}
	tracer.Record(Span{Name: "PRIVATE_SPAN_NAME", Started: time.Unix(1, 0), Ended: time.Unix(2, 0)})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := tracer.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if tracePosts.Load() != 1 || logPosts.Load() != 0 || tracer.Dropped() != 1 || e.Dropped() != 0 {
		t.Fatal("recursive or unaccounted export", tracePosts.Load(), logPosts.Load(), tracer.Dropped(), e.Dropped())
	}
	var event map[string]any
	if err := json.Unmarshal(logs.Bytes(), &event); err != nil {
		t.Fatal(err)
	}
	if event["msg"] != "otlp_traces_export_failed" || event["reason"] != "http_status" || event["status"] != float64(503) || event["dropped_spans"] != float64(1) {
		t.Fatal(event)
	}
	if strings.Contains(logs.String(), "PRIVATE_") || strings.Contains(logs.String(), collector.URL) {
		t.Fatal("private span/collector input leaked")
	}
}
