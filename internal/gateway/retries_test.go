package gateway

import (
	"context"
	"github.com/m7gtw/gateway/internal/config"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestInferenceRetryProfileAndInverseControls(t *testing.T) {
	for _, tc := range []struct {
		name       string
		enabled    bool
		capability string
		first      int
		retryAfter string
		wantCalls  int
		wantStatus int
	}{
		{"bounded success", true, "embeddings", 503, "0", 2, 200},
		{"flag off", false, "embeddings", 503, "", 1, 503},
		{"chat retried", true, "chat", 503, "0", 2, 200},
		{"chat non retry status", true, "chat", 500, "", 1, 500},
		{"non retry status", true, "embeddings", 500, "", 1, 500},
		{"retry after beyond ceiling", true, "embeddings", 429, "60", 1, 429},
		{"malformed retry after", true, "embeddings", 503, "tomorrow", 1, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if r.Header.Get("Authorization") != "Bearer upstream-secret" {
					t.Error("provider auth missing")
				}
				w.Header().Set("Content-Type", "application/json")
				if calls.Add(1) == 1 {
					if tc.retryAfter != "" {
						w.Header().Set("Retry-After", tc.retryAfter)
					}
					w.WriteHeader(tc.first)
					_, _ = w.Write([]byte(`{"error":"synthetic"}`))
					return
				}
				_, _ = w.Write([]byte(`{"data":[],"usage":{"prompt_tokens":1,"total_tokens":1}}`))
			}))
			defer upstream.Close()
			s := fixture(t, upstream.URL)
			c := s.config.Load()
			c.Features["inference_retries"] = tc.enabled
			c.Models[0].Capabilities = []string{tc.capability}
			c.Models[0].Retry = &config.RetryPolicy{MaxAttempts: 3, InitialBackoff: "10ms", MaxBackoff: "20ms"}
			path, body := "/v1/embeddings", `{"model":"public","input":"synthetic"}`
			if tc.capability == "chat" {
				path, body = "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"synthetic"}]}`
			}
			got := retryCall(s, path, body)
			if got.Code != tc.wantStatus || int(calls.Load()) != tc.wantCalls {
				t.Fatalf("status=%d calls=%d: %s", got.Code, calls.Load(), got.Body.String())
			}
			if tc.retryAfter != "" && tc.wantCalls == 1 && got.Header().Get("Retry-After") != tc.retryAfter {
				t.Fatal("Retry-After lost")
			}
		})
	}
}
func TestRetryLimitAndCancellation(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		calls.Add(1)
		w.WriteHeader(503)
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Features["inference_retries"] = true
	c.Models[0].Capabilities = []string{"embeddings"}
	c.Models[0].Retry = &config.RetryPolicy{MaxAttempts: 3, InitialBackoff: "10ms", MaxBackoff: "20ms"}
	if got := retryCall(s, "/v1/embeddings", `{"model":"public","input":"synthetic"}`); got.Code != 503 || calls.Load() != 3 {
		t.Fatalf("retry bound: %d calls=%d", got.Code, calls.Load())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if waitRetry(ctx, time.Hour) == nil {
		t.Fatal("cancelled wait succeeded")
	}
	// A client cancellation cannot create an additional paid provider attempt.
	calls.Store(0)
	r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"public","input":"synthetic"}`)).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+testToken)
	s.Handler().ServeHTTP(httptest.NewRecorder(), r)
	if calls.Load() != 0 {
		t.Fatal("cancelled ingress sent upstream")
	}
}
func TestRetryAfterFloorAndDates(t *testing.T) {
	p := config.RetryPolicy{MaxAttempts: 3, InitialBackoff: "10ms", MaxBackoff: "2s"}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, value := range []string{"1", now.Add(time.Second).Format(http.TimeFormat)} {
		d, ok := retryDelay(value, 0, p, now)
		if !ok || d < time.Second || d > 2*time.Second {
			t.Fatalf("floor %q: %s %v", value, d, ok)
		}
	}
	for _, value := range []string{"-1", "99999999999999999999999999", now.Add(time.Hour).Format(http.TimeFormat)} {
		if _, ok := retryDelay(value, 0, p, now); ok {
			t.Fatalf("unsafe floor %q", value)
		}
	}
}

func retryCall(s *Server, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+testToken)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}
