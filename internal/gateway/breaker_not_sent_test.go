package gateway

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// A request the provider format cannot express (a translation 422) never
// reached the provider. Counting it opened the circuit for every caller
// after a few malformed requests from any single key.
func TestBreakerTranslationRefusalsNeverOpenTheCircuit(t *testing.T) {
	for _, tc := range []struct{ name, path, bad, good string }{
		{"chat", "/v1/chat/completions", `{"model":"public","logit_bias":{"1":1},"messages":[{"role":"user","content":"x"}]}`, `{"model":"public","messages":[{"role":"user","content":"x"}]}`},
		{"images", "/v1/images/generations", `{"model":"public","prompt":"x","n":9}`, `{"model":"public","prompt":"x"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fixture(t, "https://upstream.example/v1")
			c := s.config.Load()
			c.Features["circuit_breaker"] = true
			threshold := 1
			c.Resiliency.CircuitBreaker = config.CircuitBreakerConfig{FailureThreshold: &threshold, OpenDuration: "1m"}
			answer := `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
			if tc.name == "chat" {
				c.Providers[0].Protocol = "anthropic"
				c.Models[0].Capabilities = []string{"chat"}
				c.Models[0].Targets[0].Model = "claude-haiku-4-5"
				addTestTextPrices(c, c.Providers[0].ID, "claude-haiku-4-5")
			} else {
				c.Providers[0].Protocol = "replicate"
				c.Models[0].Capabilities = []string{"images"}
				c.Models[0].Targets[0].Model = "owner/model"
				addTestMediaPrices(c, c.Providers[0].ID, "per_image", "owner/model")
				answer = `{"status":"succeeded","output":["https://replicate.delivery/a.png"]}`
			}
			var calls atomic.Int32
			s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls.Add(1)
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(answer))}, nil
			})
			for i := 0; i < 5; i++ {
				if got := jsonCall(s, tc.path, tc.bad); got.Code != 422 {
					t.Fatalf("malformed request %d: %d %s", i, got.Code, got.Body.String())
				}
			}
			if calls.Load() != 0 {
				t.Fatalf("a refused request reached the provider %d times", calls.Load())
			}
			if got := jsonCall(s, tc.path, tc.good); got.Code != 200 || calls.Load() != 1 {
				t.Fatalf("valid request after refusals: %d calls=%d %s", got.Code, calls.Load(), got.Body.String())
			}
		})
	}
}

// errAttemptNotSent is neutral: it neither counts toward the threshold nor
// closes an open circuit, and it gives back a half-open probe so the
// circuit cannot stay stuck behind a probe nobody completes.
func TestBreakerNotSentAttemptIsNeutralAndReleasesTheProbe(t *testing.T) {
	s, c, target, p := breakerFixture(t, 2)
	now := time.Now()
	s.breakers.now = func() time.Time { return now }
	done, _ := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions")
	done(503, nil)
	for i := 0; i < 3; i++ {
		done, ok := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions")
		if !ok {
			t.Fatal("refusals opened the circuit")
		}
		done(0, errAttemptNotSent)
	}
	// The failure seen before the refusals still counts: one more opens.
	done, _ = s.beforeAttempt(context.Background(), c, target, p, "/chat/completions")
	done(503, nil)
	if _, ok := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions"); ok {
		t.Fatal("refusals reset the failure count")
	}
	now = now.Add(time.Second)
	probe, ok := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions")
	if !ok {
		t.Fatal("no half-open probe")
	}
	probe(0, errAttemptNotSent)
	probe(200, nil) // idempotent: a second completion changes nothing
	s.breakers.mu.Lock()
	for _, entry := range s.breakers.entries {
		if entry.probing || entry.openUntil.IsZero() {
			t.Errorf("neutral probe left probing=%v closed=%v", entry.probing, entry.openUntil.IsZero())
		}
	}
	s.breakers.mu.Unlock()
	probe, ok = s.beforeAttempt(context.Background(), c, target, p, "/chat/completions")
	if !ok {
		t.Fatal("released probe was not offered again")
	}
	probe(200, nil)
	if done, ok := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions"); !ok {
		t.Fatal("successful probe did not close")
	} else {
		done(200, nil)
	}
}

// Concurrent refusals on a half-open circuit: one holds the probe at a time
// and none of them leaves it stuck.
func TestBreakerConcurrentNotSentProbesNeverStick(t *testing.T) {
	s, c, target, p := breakerFixture(t, 1)
	now := time.Now()
	s.breakers.now = func() time.Time { return now }
	done, _ := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions")
	done(500, nil)
	now = now.Add(time.Second)
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if done, ok := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions"); ok {
				done(0, errAttemptNotSent)
			}
		}()
	}
	wg.Wait()
	if _, ok := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions"); !ok {
		t.Fatal("probe stuck after concurrent refusals")
	}
}
