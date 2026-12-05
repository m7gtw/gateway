package prompts

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The observability helpers over a loopback server.
func TestObservabilityHelpers(t *testing.T) {
	const token = "PRIVATE_SYNTHETIC_GATEWAY_KEY"
	var calls []string
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		calls = append(calls, r.Method+" "+r.URL.String()+" "+r.Header.Get("Content-Type"))
		bodies = append(bodies, string(raw))
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/v1/evaluators/denied") {
			w.WriteHeader(403)
			_, _ = w.Write([]byte(`{"error":{"code":"scope_forbidden","message":"` + token + `"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"trace_id":"4bf92f3577b34da6a3ce929d0e0e4736","data":[]}`))
	}))
	defer srv.Close()
	c, err := New(srv.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := c.IngestSpans(ctx, []byte{0x0a, 0x00}, true, nil); err != nil {
		t.Fatal(err)
	}
	var trace map[string]any
	if err := c.GetTrace(ctx, "4bf92f3577b34da6a3ce929d0e0e4736", []string{"core", "evaluations"}, &trace); err != nil || trace["trace_id"] == nil {
		t.Fatal(err, trace)
	}
	if err := c.ListTraces(ctx, "spans", "span.kind:app", "", "", "", 10, &trace); err != nil {
		t.Fatal(err)
	}
	if err := c.SubmitScore(ctx, map[string]any{"name": "helpfulness", "value": 1, "data_type": "boolean"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.PutEvaluator(ctx, "has order", map[string]any{"rule": map[string]string{"type": "contains", "value": "x"}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.PublishEvaluator(ctx, "has order", 2, nil); err != nil {
		t.Fatal(err)
	}
	err = c.GetEvaluator(ctx, "denied", nil)
	var gwErr *Error
	if !errors.As(err, &gwErr) || gwErr.Status != 403 || gwErr.Code != "scope_forbidden" || strings.Contains(err.Error(), token) {
		t.Fatal("error", err)
	}
	want := []string{"POST /v1/traces application/x-protobuf", "GET /v1/traces/4bf92f3577b34da6a3ce929d0e0e4736?fields=core%2Cevaluations ", "GET /v1/traces?limit=10&q=span.kind%3Aapp&scope=spans ", "POST /v1/scores application/json", "PUT /v1/evaluators/has%20order application/json", "POST /v1/evaluators/has%20order/publish application/json"}
	for i, w := range want {
		if calls[i] != w {
			t.Fatalf("call %d: %q, want %q", i, calls[i], w)
		}
	}
	var pub map[string]int
	if json.Unmarshal([]byte(bodies[5]), &pub) != nil || pub["version"] != 2 {
		t.Fatal("publish body", bodies[5])
	}
	if err := c.GetTrace(ctx, "bad", nil, nil); err == nil {
		t.Fatal("bad trace id accepted")
	}
}
