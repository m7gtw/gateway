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

// Every surface that shows a request's cost to its caller (the cost
// header, the stream trailer and in-band cost, the request event) shows the
// amount the usage ledger records for it, or nothing when the ledger holds
// no known dollar amount. Two ways they parted before: a retried or
// fallen-back request under attempt_charge_lines was shown at its last
// send's cost while the ledger summed its lines (or held it partial), and a
// stream paid by the person's own plan carried a dollar cost in band while
// the ledger recorded it covered.

// TestCostHeaderIsTheLedgerAmountWithChargeLines retries a request whose
// first send failed; the header must equal what the ledger recorded.
func TestCostHeaderIsTheLedgerAmountWithChargeLines(t *testing.T) {
	for name, tc := range map[string]struct {
		fail       func(w http.ResponseWriter)
		wantState  string
		wantHeader string
	}{
		// A dropped connection may have been billed. The ledger estimates its cost.
		"dropped connection then an answer": {func(w http.ResponseWriter) {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
		}, "estimated", ""},
		// A refusal before any work is a known zero line: the request is
		// the sum of its lines.
		"refusal then an answer": {func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(503)
		}, "known", "1"},
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if calls.Add(1) == 1 {
					tc.fail(w)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, chargeLineAnswer)
			}))
			t.Cleanup(upstream.Close)
			s, capture := chargeLineServer(t, true, upstream.URL)
			editLiveConfig(s, func(c *config.Config) {
				c.Models[0].Retry = &config.RetryPolicy{MaxAttempts: 2, InitialBackoff: "1ms", MaxBackoff: "2ms"}
				c.Server.ResponseHeaders = config.ResponseHeaders{Cost: true}
			})
			w := retryCall(s, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"x"}]}`)
			if w.Code != 200 {
				t.Fatalf("status %d: %s", w.Code, w.Body.String())
			}
			_, v := capture.last(t)
			if v.State != tc.wantState || len(v.Lines) != 2 {
				t.Fatalf("ledger %+v", v)
			}
			if v.AmountUSD == nil {
				t.Fatalf("ledger lacks an amount: %+v", v)
			}
			want := tc.wantHeader
			if tc.wantState == "estimated" {
				want = strings.TrimRight(*v.AmountUSD, "0")
				if w.Header().Get(costStateHeader) != "estimated" {
					t.Fatalf("missing estimate header: %v", w.Header())
				}
			}
			if got := w.Header().Get(costHeader); got != want {
				t.Fatalf("cost header %q, ledger %s %v", got, v.State, v.AmountUSD)
			}
		})
	}
}

// TestRequestEventCostIsTheLedgerAmountWithChargeLines: the exported request
// event of a request whose first send got no answer includes that send's
// estimated cost, as the ledger does.
func TestRequestEventCostIsTheLedgerAmountWithChargeLines(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if calls.Add(1) == 1 {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, chargeLineAnswer)
	}))
	t.Cleanup(upstream.Close)
	s, capture := chargeLineServer(t, true, upstream.URL)
	editLiveConfig(s, func(c *config.Config) {
		c.Models[0].Retry = &config.RetryPolicy{MaxAttempts: 2, InitialBackoff: "1ms", MaxBackoff: "2ms"}
	})
	drain := attachEvents(t, s)
	if w := retryCall(s, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"x"}]}`); w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	_, v := capture.last(t)
	cost, _ := oneEvent(t, drain())["cost"].(map[string]any)
	if v.State != "estimated" || v.AmountUSD == nil || cost["state"] != v.State || cost["amount"] != *v.AmountUSD {
		t.Fatalf("event cost %v, ledger %+v", cost, v)
	}
}

func TestRequestEventCostUsesTheLedgerEstimateWhenUsageIsMissing(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"upstream-model","choices":[{"message":{"role":"assistant","content":"hello"}}]}`)
	}))
	t.Cleanup(upstream.Close)
	s, capture := chargeLineServer(t, true, upstream.URL)
	drain := attachEvents(t, s)
	if w := retryCall(s, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"x"}]}`); w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	_, v := capture.last(t)
	cost := oneEvent(t, drain())["cost"].(map[string]any)
	if v.State != "estimated" || v.AmountUSD == nil || cost["state"] != v.State || cost["amount"] != *v.AmountUSD || cost["reason"] != v.Reason {
		t.Fatalf("event cost %v, ledger %+v", cost, v)
	}
}

// TestCoveredStreamCarriesNoDollarCost streams an answer paid by the
// person's own plan, with the in-band cost on and a published price for the
// plan's model: the ledger records it covered, with no dollar amount, and
// the stream must carry none either.
func TestCoveredStreamCarriesNoDollarCost(t *testing.T) {
	s, upstream, _ := planFixture(t)
	editLiveConfig(s, func(c *config.Config) {
		for _, flag := range []string{"usage_analytics", "usage_valuation", "manual_price_catalog", "stream_usage"} {
			c.Features[flag] = true
		}
		c.PriceBook = []config.ManualPrice{{ProviderID: "plan", ModelID: "claude-plan", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z"}}
		c.Server.ResponseHeaders = config.ResponseHeaders{Cost: true, StreamCost: true}
	})
	capture := &valuationCapture{}
	s.SetUsageRepository(capture)
	upstream.answer(200, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude-plan\",\"usage\":{\"input_tokens\":2,\"output_tokens\":1}}}\n\n"+
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n"+
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n", map[string]string{"Content-Type": "text/event-stream"})
	body := strings.Replace(planBody, `"max_tokens":5,`, `"max_tokens":5,"stream":true,`, 1)
	w := serve(s, planRequest("/v1/messages?beta=true&plain-usage=1", body, testToken, planTokenAlex))
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	_, v := capture.last(t)
	if v.State != "covered" || v.AmountUSD != nil || v.ListPriceUSD == nil {
		t.Fatalf("ledger %+v", v)
	}
	if got := w.Result().Trailer.Get(costHeader); got != "" {
		t.Fatalf("a covered stream's cost trailer says %q", got)
	}
	if strings.Contains(w.Body.String(), streamCostMember) {
		t.Fatalf("a covered stream carries a dollar cost in band: %s", w.Body.String())
	}
}
