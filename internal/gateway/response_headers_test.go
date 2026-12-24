package gateway

import (
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"github.com/m7gtw/gateway/internal/store"
)

// rateLimitedUpstream answers chat with the provider's budget headers and
// two headers that must never be relayed; with fail set, the first call of
// each request pair is a 429 so the alias falls back.
func rateLimitedUpstream(t *testing.T, fail *atomic.Bool) *httptest.Server {
	t.Helper()
	u := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		h := w.Header()
		h.Set("X-Ratelimit-Limit-Requests", "500")
		h.Set("X-Ratelimit-Remaining-Requests", "499")
		h.Set("X-Ratelimit-Reset-Tokens", "6m0s")
		h.Add("X-Ratelimit-Limit-Tokens", "1000")
		h.Add("X-Ratelimit-Limit-Tokens", "2000")         // repeated: dropped
		h.Set("X-Ratelimit-Remaining-Tokens", "<b>x</b>") // not a budget value: dropped
		h.Set("X-Ratelimit-Custom", "1")                  // not on the allowlist
		h.Set("Openai-Organization", "org-secret")        // never relayed
		if fail != nil && fail.CompareAndSwap(true, false) {
			w.WriteHeader(429)
			return
		}
		if strings.Contains(string(raw), `"stream":true`) {
			h.Set("Content-Type", "text/event-stream")
			io.WriteString(w, openAIChatStream(true, "\n"))
			return
		}
		h.Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"c","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13}}`)
	}))
	t.Cleanup(u.Close)
	return u
}

func pricedFixture(t *testing.T, urls ...string) *Server {
	t.Helper()
	s := fixture(t, urls...)
	c := s.config.Load()
	// stream_usage meters streams, so their cost can be known.
	c.Features["usage_valuation"], c.Features["manual_price_catalog"], c.Features["stream_usage"] = true, true, true
	c.PriceBook = nil
	for _, id := range []string{"a", "b"} {
		c.PriceBook = append(c.PriceBook, config.ManualPrice{ProviderID: id, ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"})
	}
	return s
}

// Off by default: nothing new reaches the client, and no trailer is declared.
func TestResponseHeadersAreOffByDefault(t *testing.T) {
	s := pricedFixture(t, rateLimitedUpstream(t, nil).URL)
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	for _, name := range append([]string{"Trailer", attemptsHeader, servedModelHeader, costHeader, "Openai-Organization"}, config.ProviderRateLimitHeaders...) {
		if got.Header().Get(name) != "" {
			t.Fatalf("%s sent while off: %q", name, got.Header().Get(name))
		}
	}
}

// Each part is relayed only when on, from the fixed allowlist and with safe
// values; the attempts count a fallback; the cost is the valued cost, sent
// as a trailer after a passed-through answer and a stream.
func TestResponseHeadersRelayAllowlistAttemptsTargetAndCost(t *testing.T) {
	var fail atomic.Bool
	first, second := rateLimitedUpstream(t, &fail), rateLimitedUpstream(t, nil)
	s := pricedFixture(t, first.URL, second.URL)
	c := s.config.Load()
	c.Server.ResponseHeaders = config.ResponseHeaders{ProviderRateLimits: true, Attempts: true, ServedTarget: true, Cost: true}
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	post := func(body string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest("POST", gateway.URL+"/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(raw)
	}
	check := func(label string, resp *http.Response, attempts, cost string) {
		t.Helper()
		h := resp.Header
		if resp.StatusCode != 200 || h.Get("X-Ratelimit-Limit-Requests") != "500" || h.Get("X-Ratelimit-Remaining-Requests") != "499" || h.Get("X-Ratelimit-Reset-Tokens") != "6m0s" {
			t.Fatalf("%s: allowlisted budget headers: %d %v", label, resp.StatusCode, h)
		}
		for _, name := range []string{"X-Ratelimit-Limit-Tokens", "X-Ratelimit-Remaining-Tokens", "X-Ratelimit-Custom", "Openai-Organization"} {
			if h.Get(name) != "" {
				t.Fatalf("%s: %s relayed: %q", label, name, h.Get(name))
			}
		}
		if h.Get(servedModelHeader) != "upstream-model" || h.Get(attemptsHeader) != attempts {
			t.Fatalf("%s: served %q attempts %q", label, h.Get(servedModelHeader), h.Get(attemptsHeader))
		}
		if _, declared := resp.Trailer[http.CanonicalHeaderKey(costHeader)]; !declared || resp.Trailer.Get(costHeader) != cost {
			t.Fatalf("%s: trailer %v cost %q", label, resp.Trailer, resp.Trailer.Get(costHeader))
		}
	}
	// 9 input tokens at 1 USD and 4 output tokens at 2 USD per million.
	resp, body := post(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	check("buffered", resp, "1", "0.000017")
	if !strings.Contains(body, `"content":"ok"`) {
		t.Fatal("body", body)
	}
	fail.Store(true)
	resp, _ = post(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	// The first provider refused before work. Its charge is zero even
	// when detailed attempt charge lines are off.
	check("after a fallback", resp, "2", "0.000017")
	resp, body = post(`{"model":"public","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`)
	check("stream", resp, "1", "0.000017")
	if body != openAIChatStream(true, "\n") {
		t.Fatalf("stream changed: %q", body)
	}
	// An unpriced model is refused before dispatch.
	c.PriceBook = nil
	resp, body = post(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != 422 || !strings.Contains(body, "model_price_required") || resp.Trailer.Get(costHeader) != "" || resp.Header.Get(costHeader) != "" {
		t.Fatalf("unpriced model: %d %s %v", resp.StatusCode, body, resp.Trailer)
	}
	// A path or an ARN is not a model name a client may see.
	c.Models[0].Targets[0].Model = "arn:aws:bedrock:us-east-1:123456789012:inference-profile/x"
	c.Models[0].Targets = c.Models[0].Targets[:1]
	addTestTextPrices(c, "a", c.Models[0].Targets[0].Model)
	resp, _ = post(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != 200 || resp.Header.Get(servedModelHeader) != "" {
		t.Fatal("unsafe target model sent", resp.Header.Get(servedModelHeader))
	}
	// Each part on its own.
	c.Server.ResponseHeaders = config.ResponseHeaders{Attempts: true}
	resp, _ = post(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if _, declared := resp.Trailer[http.CanonicalHeaderKey(costHeader)]; declared || resp.Header.Get(attemptsHeader) != "1" || resp.Header.Get("X-Ratelimit-Limit-Requests") != "" || resp.Header.Get(servedModelHeader) != "" {
		t.Fatalf("attempts only: %v", resp.Header)
	}
}

// The remaining headers report only the caller's own counters, the least
// of them per dimension, never below zero; another subject's counter, a
// soft budget's internal ceiling and a reservation with no counters add
// nothing.
func TestQuotaRemainingReportsOnlyTheCallersOwnCounters(t *testing.T) {
	h := http.Header{}
	setQuotaRemaining(h, &store.QuotaReservation{})
	if len(h) != 0 {
		t.Fatal("headers without counters", h)
	}
	setQuotaRemaining(h, &store.QuotaReservation{Remaining: []quotarepo.QuotaRemaining{
		{Subject: "key", Dimension: "tokens", Limit: 1000, Used: 100},
		{Subject: "team", Dimension: "tokens", Limit: 500, Used: 100},
		{Subject: config.QuotaChildSubject, Dimension: "tokens_day", Limit: 50, Used: 70},
		{Subject: "user", Dimension: "week", Limit: 2_000_000_000_000, Used: 500_000_000_000},
		{Subject: "end_user", Dimension: "lifetime", Limit: math.MaxInt64, Used: 1},
		{Subject: "global", Dimension: "tokens", Limit: 10, Used: 9},
		{Subject: config.TenantSubject, Dimension: "month", Limit: 5, Used: 1},
		{Subject: "provider", Dimension: "day", Limit: 5, Used: 1},
		{Subject: config.QuotaClientSubject, Dimension: "year", Limit: 5, Used: 1},
		{Subject: config.QuotaCustomerOrgSubject, Dimension: "quarter", Limit: 5, Used: 1},
	}})
	want := map[string]string{
		"X-Gateway-Quota-Remaining-Tokens-Minute": "400",
		"X-Gateway-Quota-Remaining-Tokens-Day":    "0",
		"X-Gateway-Quota-Remaining-USD-Week":      "1.5",
	}
	if len(h) != len(want) {
		t.Fatal(h)
	}
	for name, value := range want {
		if h.Get(name) != value {
			t.Fatalf("%s = %q, want %q", name, h.Get(name), value)
		}
	}
}
