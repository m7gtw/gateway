package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func breakerFixture(t *testing.T, threshold int) (*Server, *config.Config, config.Target, *config.Provider) {
	t.Helper()
	s := fixture(t, "https://upstream.example/v1")
	c := s.config.Load()
	c.Features["circuit_breaker"] = true
	c.Resiliency.CircuitBreaker = config.CircuitBreakerConfig{FailureThreshold: &threshold, OpenDuration: "1s"}
	return s, c, c.Models[0].Targets[0], &c.Providers[0]
}

func TestBreakerOpensAndIgnoresOldConcurrentSuccess(t *testing.T) {
	s, c, target, p := breakerFixture(t, 2)
	old, ok := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions")
	if !ok {
		t.Fatal("closed denied")
	}
	for i := 0; i < 2; i++ {
		done, ok := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions")
		if !ok {
			t.Fatal("denied before threshold")
		}
		done(503, nil)
		done(503, nil)
	}
	old(200, nil)
	if _, ok := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions"); ok {
		t.Fatal("late success closed an open circuit")
	}
	if done, ok := s.beforeAttempt(context.Background(), c, target, p, "/responses"); !ok {
		t.Fatal("other destination path shares state")
	} else {
		done(200, nil)
	}
}

func TestBreakerSingleHalfOpenProbeAndRecovery(t *testing.T) {
	s, c, target, p := breakerFixture(t, 1)
	now := time.Now()
	s.breakers.now = func() time.Time { return now }
	done, _ := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions")
	done(429, nil)
	now = now.Add(time.Second)
	var admitted atomic.Int32
	callbacks := make(chan func(int, error), 32)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			done, ok := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions")
			if ok {
				admitted.Add(1)
				callbacks <- done
			}
		}()
	}
	wg.Wait()
	if admitted.Load() != 1 {
		t.Fatalf("half-open admitted %d", admitted.Load())
	}
	(<-callbacks)(200, nil)
	if done, ok := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions"); !ok {
		t.Fatal("successful probe did not close")
	} else {
		done(200, nil)
	}
}

func TestBreakerCancelledAttemptsAndAuthenticationErrorsDoNotOpen(t *testing.T) {
	s, c, target, p := breakerFixture(t, 1)
	for _, status := range []int{400, 401, 403, 404, 422} {
		done, ok := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions")
		if !ok {
			t.Fatalf("auth %d opened circuit", status)
		}
		done(status, nil)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done, _ := s.beforeAttempt(ctx, c, target, p, "/chat/completions")
	cancel()
	done(502, errors.New("request canceled"))
	now := time.Now()
	s.breakers.now = func() time.Time { return now }
	done, ok := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions")
	if !ok {
		t.Fatal("canceled attempt opened circuit")
	}
	done(0, errors.New("transport failure"))
	now = now.Add(time.Second)
	ctx, cancel = context.WithCancel(context.Background())
	done, ok = s.beforeAttempt(ctx, c, target, p, "/chat/completions")
	if !ok {
		t.Fatal("probe unavailable")
	}
	cancel()
	done(0, context.Canceled)
	done, ok = s.beforeAttempt(context.Background(), c, target, p, "/chat/completions")
	if !ok {
		t.Fatal("canceled probe was not released")
	}
	done(401, nil)
	if _, ok = s.beforeAttempt(context.Background(), c, target, p, "/chat/completions"); !ok {
		t.Fatal("auth response opened probe")
	}
}

func TestBreakerSnapshotRemovalNeverResurrectsAndCapacityFailsClosed(t *testing.T) {
	s, c, target, p := breakerFixture(t, 1)
	old, _ := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions")
	next := *c
	next.Models = nil
	s.config.Store(&next)
	s.version.Add(1)
	if _, ok := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions"); ok {
		t.Fatal("removed target admitted from old snapshot")
	}
	old(500, nil)
	if len(s.breakers.entries) != 0 {
		t.Fatal("old completion resurrected removed target")
	}
	s.config.Store(c)
	s.version.Add(1)
	for i := 0; i < config.MaxBreakerDestinations; i++ {
		done, ok := s.beforeAttempt(context.Background(), c, target, p, fmt.Sprintf("/path-%d", i))
		if !ok {
			t.Fatal("capacity too small")
		}
		done(200, nil)
	}
	if _, ok := s.beforeAttempt(context.Background(), c, target, p, "/new-path"); ok {
		t.Fatal("capacity overflow failed open")
	}
	if len(s.breakers.entries) != config.MaxBreakerDestinations {
		t.Fatal("state unbounded")
	}
	c.Features["circuit_breaker"] = false
	if done, ok := s.beforeAttempt(context.Background(), c, target, p, "/new-path"); !ok {
		t.Fatal("flag off did not bypass")
	} else {
		done(500, nil)
	}
}

func TestBreakerRouteAndStatusFlagNoSecrets(t *testing.T) {
	s, cookie := adminFixture(t)
	if got := adminGet(s, "/api/admin/resilience", cookie); got.Code != 404 {
		t.Fatalf("disabled status=%d", got.Code)
	}
	c := s.config.Load()
	threshold := 1
	c.Features["circuit_breaker"] = true
	c.Features["chat_completions"] = true
	c.Resiliency.CircuitBreaker.FailureThreshold = &threshold
	target := c.Models[0].Targets[0]
	provider := &c.Providers[0]
	provider.APIKey = "never-expose-breaker-secret"
	done, ok := s.beforeAttempt(context.Background(), c, target, provider, "/secret-route")
	if !ok {
		t.Fatal("initial denied")
	}
	done(503, nil)
	got := adminGet(s, "/api/admin/resilience", cookie)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"state":"open"`) || strings.Contains(got.Body.String(), "never-expose") || strings.Contains(got.Body.String(), "/secret-route") || strings.Contains(got.Body.String(), provider.BaseURL) {
		t.Fatalf("status=%d %s", got.Code, got.Body.String())
	}
}

func TestChatBreakerSkipsNetworkAfterThresholdAndFlagOffRestores(t *testing.T) {
	s, c, target, p := breakerFixture(t, 1)
	_ = target
	_ = p
	calls := 0
	s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 503, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":"offline"}`))}, nil
	})
	body := `{"model":"public","messages":[{"role":"user","content":"test"}]}`
	for _, expected := range []int{503, 503} {
		got := call(s, "POST", "/v1/chat/completions", testToken, body)
		if got.Code != expected {
			t.Fatalf("chat=%d %s", got.Code, got.Body.String())
		}
	}
	if calls != 1 {
		t.Fatalf("network calls while open=%d", calls)
	}
	c.Features["circuit_breaker"] = false
	call(s, "POST", "/v1/chat/completions", testToken, body)
	if calls != 2 {
		t.Fatal("flag off still blocked network")
	}
}

func TestGeminiBreakerSkipsNetworkAfterThreshold(t *testing.T) {
	s, c, _, _ := breakerFixture(t, 1)
	c.Features["gemini_generate_content"] = true
	c.Providers[0].Protocol = "gemini"
	c.Models[0].Capabilities = []string{"generate_content"}
	calls := 0
	s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 503, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":"offline"}`))}, nil
	})
	for i := 0; i < 2; i++ {
		r := httptest.NewRequest("POST", "/v1beta/models/public:generateContent", strings.NewReader(`{"contents":[{"parts":[{"text":"test"}]}]}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+testToken)
		got := httptest.NewRecorder()
		s.Handler().ServeHTTP(got, r)
		if got.Code != 503 {
			t.Fatalf("gemini=%d %s", got.Code, got.Body.String())
		}
	}
	if calls != 1 {
		t.Fatalf("network calls while open=%d", calls)
	}
}

type breakerFailedBody struct{}

func (breakerFailedBody) Read([]byte) (int, error) { return 0, errors.New("stream interrupted") }

func TestChatBreakerNeverRetriesAfterStreamResponse(t *testing.T) {
	s := fixture(t, "https://one.example/v1", "https://two.example/v1")
	c := s.config.Load()
	c.Features["circuit_breaker"] = true
	calls := 0
	s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(io.MultiReader(strings.NewReader("data: first-byte\n\n"), breakerFailedBody{}))}, nil
	})
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","stream":true,"messages":[{"role":"user","content":"test"}]}`)
	if got.Code != 200 || calls != 1 || !strings.Contains(got.Body.String(), "first-byte") {
		t.Fatalf("stream replay: %d calls%d %s", got.Code, calls, got.Body.String())
	}
}
