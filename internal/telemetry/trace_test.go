package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTraceparentValidation(t *testing.T) {
	valid := "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01"
	trace, parent, flags, ok := ParseTraceparent(valid)
	if !ok || trace != "0123456789abcdef0123456789abcdef" || parent != "0123456789abcdef" || flags != "01" {
		t.Fatal("valid traceparent rejected")
	}
	for _, invalid := range []string{"", "00-00000000000000000000000000000000-0123456789abcdef-01", "00-0123456789abcdef0123456789abcdef-0000000000000000-01", "00-0123456789abcdef0123456789abcdef-0123456789abcdef-xx", strings.ToUpper(valid)} {
		if _, _, _, ok := ParseTraceparent(invalid); ok {
			t.Fatalf("accepted %q", invalid)
		}
	}
	// Level 2's random flag (03, as the OpenTelemetry SDKs send it) and
	// unknown bits are accepted and kept.
	for _, f := range []string{"00", "02", "03", "ff"} {
		if _, _, flags, ok := ParseTraceparent(valid[:len(valid)-2] + f); !ok || flags != f {
			t.Fatalf("flags %s refused", f)
		}
	}
	if r := NewRoot(valid[:len(valid)-2] + "03"); r.ParentID != parent || !strings.HasSuffix(r.Traceparent(), "-03") {
		t.Fatal("a caller's random flag did not continue its trace", r)
	}
	root := NewRoot(valid)
	child := root.Child()
	if root.TraceID != child.TraceID || child.ParentID != root.SpanID || root.ParentID != parent {
		t.Fatalf("broken span tree: root=%+v child=%+v", root, child)
	}
}

func TestTraceExportPreservesParent(t *testing.T) {
	got := make(chan map[string]any, 1)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		got <- payload
	}))
	defer collector.Close()
	tracer, err := NewTracer(collector.URL+"/v1/traces", ProtocolJSON)
	if err != nil {
		t.Fatal(err)
	}
	root := NewRoot("00-0123456789abcdef0123456789abcdef-0123456789abcdef-01")
	tracer.Record(Span{Context: root, Name: "test", Kind: 2, Started: time.Now(), Ended: time.Now(), StatusCode: 200, RequestID: "req-1", WireAPI: "responses", Links: []SpanLink{{TraceID: "4bf92f3577b34da6a3ce929d0e0e4736", SpanID: "00f067aa0ba902b7"}}})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := tracer.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case payload := <-got:
		if _, ok := payload["resourceSpans"]; !ok {
			t.Fatalf("missing resourceSpans: %v", payload)
		}
		span := payload["resourceSpans"].([]any)[0].(map[string]any)["scopeSpans"].([]any)[0].(map[string]any)["spans"].([]any)[0].(map[string]any)
		if span["traceId"] != root.TraceID || span["parentSpanId"] != root.ParentID {
			t.Fatalf("OTLP IDs must be hex: %v", span)
		}
		if fmt.Sprint(span["links"]) != "[map[spanId:00f067aa0ba902b7 traceId:4bf92f3577b34da6a3ce929d0e0e4736]]" {
			t.Fatalf("links: %v", span["links"])
		}
		// The OpenAI API of an attempt uses the OpenAI semantic
		// convention key.
		if !strings.Contains(fmt.Sprint(span["attributes"]), "openai.api.type") || !strings.Contains(fmt.Sprint(span["attributes"]), "responses") {
			t.Fatalf("openai.api.type missing: %v", span["attributes"])
		}
	default:
		t.Fatal("no spans exported")
	}
}

// A span whose answer was cut after it started is an error with its
// cause, though its HTTP status is the 200 already sent.
func TestSpanOfCutAnswerIsAnError(t *testing.T) {
	cut := Span{Kind: 2, StatusCode: 200, StreamCut: "provider"}
	if !spanFailed(cut) || spanFailed(Span{Kind: 2, StatusCode: 200}) {
		t.Fatal("span status of a cut answer")
	}
	// A 5xx is an error unless it is the expected answer (the 504 of a
	// cache-only miss), which a cut still overrides.
	if !spanFailed(Span{Kind: 2, StatusCode: 504}) || spanFailed(Span{Kind: 2, StatusCode: 504, ExpectedStatus: true}) || !spanFailed(Span{Kind: 2, StatusCode: 504, ExpectedStatus: true, StreamCut: "client"}) {
		t.Fatal("span status of an expected 5xx")
	}
	found := false
	for _, a := range spanAttributes(cut) {
		found = found || a.Key == "gateway.stream_cut" && a.Value.StringValue == "provider"
	}
	if !found {
		t.Fatalf("gateway.stream_cut missing: %+v", spanAttributes(cut))
	}
	for _, a := range spanAttributes(Span{Kind: 2, StatusCode: 200}) {
		if a.Key == "gateway.stream_cut" {
			t.Fatal("gateway.stream_cut on a complete answer")
		}
	}
}
