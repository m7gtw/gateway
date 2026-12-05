package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	ur "github.com/m7gtw/gateway/internal/usagerepo"
)

// valuationCapture keeps the valuation each recorded request carried.
type valuationCapture struct {
	usageWriterFixture
	mu     sync.Mutex
	values []ur.UsageValuation
	events []ur.UsageEvent
}

func (c *valuationCapture) RecordValuedUsage(_ context.Context, _ string, e ur.UsageEvent, v ur.UsageValuation) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.values, c.events = append(c.values, v), append(c.events, e)
	return nil
}

func (c *valuationCapture) last(t *testing.T) (ur.UsageEvent, ur.UsageValuation) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.values) != 1 {
		t.Fatalf("%d requests recorded, want 1", len(c.values))
	}
	return c.events[0], c.values[0]
}

const chargeLineAnswer = `{"id":"c","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000000,"completion_tokens":0,"total_tokens":1000000}}`

// chargeLineServer is a gateway on the given upstreams (targets a, b, ...),
// each priced at $1 per million input tokens, recording into a capture.
func chargeLineServer(t *testing.T, lines bool, urls ...string) (*Server, *valuationCapture) {
	t.Helper()
	s := fixture(t, urls...)
	c := s.config.Load()
	for _, flag := range []string{"usage_analytics", "usage_valuation", "manual_price_catalog", "inference_retries"} {
		c.Features[flag] = true
	}
	c.Features["attempt_charge_lines"] = lines
	for i := range urls {
		c.PriceBook = append(c.PriceBook, config.ManualPrice{ProviderID: string(rune('a' + i)), ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z"})
	}
	capture := &valuationCapture{}
	s.SetUsageRepository(capture)
	return s, capture
}

func chargeLineCall(t *testing.T, s *Server) {
	t.Helper()
	if got := retryCall(s, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"x"}]}`); got.Code != 200 {
		t.Fatalf("status %d: %s", got.Code, got.Body.String())
	}
}

// Each send of a retried or fallen-back request is its own
// charge line, and the request is the sum of its lines; with the flag off
// the request stays unknown as a whole, as before.
func TestChargeLinesPerProviderAttempt(t *testing.T) {
	var calls atomic.Int32
	failFirst := func(fail func(w http.ResponseWriter)) *httptest.Server {
		calls.Store(0)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			if calls.Add(1) == 1 {
				fail(w)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, chargeLineAnswer)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	retry := func(lines bool, fail func(w http.ResponseWriter)) (ur.UsageEvent, ur.UsageValuation) {
		s, capture := chargeLineServer(t, lines, failFirst(fail).URL)
		editLiveConfig(s, func(cfg *config.Config) {
			cfg.Models[0].Retry = &config.RetryPolicy{MaxAttempts: 2, InitialBackoff: "1ms", MaxBackoff: "2ms"}
		})
		chargeLineCall(t, s)
		return capture.last(t)
	}
	unavailable := func(w http.ResponseWriter) {
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(503)
	}

	t.Run("retry after a provider error", func(t *testing.T) {
		_, v := retry(true, unavailable)
		if v.State != "known" || v.AmountUSD == nil || *v.AmountUSD != "1.000000000000000000000000" || len(v.Lines) != 2 {
			t.Fatalf("request %+v", v)
		}
		first, second := v.Lines[0], v.Lines[1]
		if first.Attempt != 1 || first.Outcome != ur.LineProviderError || first.Status == nil || *first.Status != 503 || first.State != "known" || *first.AmountUSD != "0" || first.Final {
			t.Fatalf("first line %+v", first)
		}
		if second.Attempt != 2 || second.Outcome != ur.LineAnswered || !second.Final || second.State != "known" || *second.AmountUSD != *v.AmountUSD || second.Provider != "a" || second.Model != "upstream-model" {
			t.Fatalf("final line %+v", second)
		}
	})

	t.Run("retry after a dropped connection", func(t *testing.T) {
		_, v := retry(true, func(w http.ResponseWriter) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		})
		// The first send got no answer: the provider may have billed it,
		// so it is unknown on its own, and the request only partly known.
		if v.State != "partial" || v.Reason != "attempt_unknown" || v.AmountUSD != nil || len(v.Lines) != 2 {
			t.Fatalf("request %+v", v)
		}
		if l := v.Lines[0]; l.Outcome != ur.LineTransportFailure || l.State != "unknown" || l.Reason != "attempt_outcome_unknown" || l.AmountUSD != nil || l.Status != nil {
			t.Fatalf("timed-out line %+v", l)
		}
		if l := v.Lines[1]; l.State != "known" || *l.AmountUSD != "1.000000000000000000000000" {
			t.Fatalf("final line %+v", l)
		}
	})

	t.Run("fallback to another provider", func(t *testing.T) {
		first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(500)
		}))
		t.Cleanup(first.Close)
		second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, chargeLineAnswer)
		}))
		t.Cleanup(second.Close)
		s, capture := chargeLineServer(t, true, first.URL, second.URL)
		chargeLineCall(t, s)
		e, v := capture.last(t)
		// A 500 may come after the model generated: the first send is
		// unknown on its own, the answer known, the request partial.
		if e.Provider != "b" || v.State != "partial" || len(v.Lines) != 2 || v.Lines[0].Provider != "a" || v.Lines[0].Outcome != ur.LineProviderError || v.Lines[0].State != "unknown" || v.Lines[0].Reason != "provider_error_unproven" || v.Lines[1].Provider != "b" || !v.Lines[1].Final || v.Lines[1].State != "known" {
			t.Fatalf("event %s, valuation %+v", e.Provider, v)
		}
		// The request counts once: one event, whatever its lines.
		if len(capture.events) != 1 {
			t.Fatalf("%d events", len(capture.events))
		}
	})

	t.Run("flag off keeps the request unknown", func(t *testing.T) {
		_, v := retry(false, unavailable)
		if v.State != "unknown" || v.Reason != "multiple_upstream_attempts" || v.Lines != nil {
			t.Fatalf("request %+v", v)
		}
	})

	t.Run("one send writes no lines", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, chargeLineAnswer)
		}))
		t.Cleanup(srv.Close)
		s, capture := chargeLineServer(t, true, srv.URL)
		chargeLineCall(t, s)
		if _, v := capture.last(t); v.State != "known" || v.Lines != nil {
			t.Fatalf("request %+v", v)
		}
	})
}
