package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Adaptive_routing_native: the native Messages, Responses and
// generateContent routes follow passive health like Chat. A failing first
// target is tried once, then ranked behind the healthy one; with the flag
// off each request still starts at the failing target and falls back.
func TestAdaptiveRoutingNativeRoutes(t *testing.T) {
	for _, tc := range []struct {
		capability, protocol, flag, path, body, answer string
	}{
		{"messages", "anthropic", "anthropic_messages", "/v1/messages", `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`, `{"type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`},
		{"responses", "openai", "openai_responses", "/v1/responses", `{"model":"public","input":"hi","store":false}`, `{"id":"resp_1","object":"response","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`},
		{"generate_content", "gemini", "gemini_generate_content", "/v1beta/models/public:generateContent", `{"contents":[{"parts":[{"text":"hi"}]}]}`, `{"candidates":[{"content":{"parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1}}`},
	} {
		t.Run(tc.capability, func(t *testing.T) {
			var failing, healthy atomic.Int64
			bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				failing.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(503)
				_, _ = io.WriteString(w, `{"error":{"message":"overloaded"}}`)
			}))
			defer bad.Close()
			good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				healthy.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.answer)
			}))
			defer good.Close()
			s := fixture(t, bad.URL+"/v1", good.URL+"/v1")
			c := s.config.Load()
			c.Features[tc.flag] = true
			c.Features["adaptive_routing"] = true
			for i := range c.Providers {
				c.Providers[i].Protocol = tc.protocol
				if tc.protocol == "anthropic" {
					c.Providers[i].APIVersion = "2023-06-01"
				}
			}
			c.Models[0].Capabilities = []string{tc.capability}
			c.Models[0].AdaptiveRouting = &config.AdaptiveRoutingPolicy{History: 10, FailureThreshold: 2, Cooldown: "30s"}
			if err := c.ValidateAdaptiveRouting(); err != nil {
				t.Fatal(err)
			}
			send := func(n int) {
				t.Helper()
				for i := 0; i < n; i++ {
					got := retryCall(s, tc.path, tc.body)
					if got.Code != 200 {
						t.Fatalf("request %d: %d %s", i, got.Code, got.Body.String())
					}
				}
			}
			// Flag off: the declared order every time.
			send(3)
			if failing.Load() != 3 || healthy.Load() != 3 {
				t.Fatalf("flag off: failing=%d healthy=%d", failing.Load(), healthy.Load())
			}
			failing.Store(0)
			healthy.Store(0)
			c.Features["adaptive_routing_native"] = true
			send(5)
			// Nothing was learned with the flag off. The first request tries
			// the failing target once and falls back; its failure share then
			// ranks it last.
			if failing.Load() != 1 || healthy.Load() != 5 {
				t.Fatalf("flag on: failing=%d healthy=%d", failing.Load(), healthy.Load())
			}
			status := s.adaptiveStatuses(s.config.Load())
			if len(status) != 1 || status[0].Targets[0].Failures == 0 || status[0].Recent[0].Target != 1 {
				t.Fatalf("status %+v", status)
			}
		})
	}
}

// A continued Responses call keeps its provider: adaptive order never
// applies to it (allowed false), even with the flag on.
func TestAdaptiveRoutingNativeKeepsStatefulOrder(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:1/v1", "http://127.0.0.1:2/v1")
	c := s.config.Load()
	c.Features["adaptive_routing"], c.Features["adaptive_routing_native"] = true, true
	c.Models[0].Capabilities = []string{"responses"}
	c.Models[0].AdaptiveRouting = &config.AdaptiveRoutingPolicy{History: 10, FailureThreshold: 1, Cooldown: "30s"}
	done := s.startAdaptiveAttempt(t.Context(), c, &c.Models[0], "responses", 0)
	done(statusResponse(503), nil)
	if got := s.adaptiveTargetOrder(c, &c.Models[0], "responses", false, []int{0, 1}); got[0] != 0 {
		t.Fatalf("stateful order changed: %v", got)
	}
	if got := s.adaptiveTargetOrder(c, &c.Models[0], "responses", true, []int{0, 1}); got[0] != 1 {
		t.Fatalf("stateless order kept the cooling target: %v", got)
	}
	if !strings.Contains(strings.Join(c.Models[0].Capabilities, ","), "responses") {
		t.Fatal("setup")
	}
}
