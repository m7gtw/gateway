package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Under a budget the answer is held until the request is recorded, so the
// known cost goes out as an ordinary header with the Content-Length, and no
// trailer is announced.
func TestResponseCostIsAHeaderOnAHeldAnswerWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Ratelimit-Remaining-Requests", "41")
		io.WriteString(w, `{"id":"c","object":"chat.completion","model":"model-1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13}}`)
	}))
	defer upstream.Close()
	u := &dialectUpstream{srv: upstream}
	s := quotaServer(t, u, "chat", "openai", db, url, quotaMatrixBase(t, u, true))
	c := s.config.Load()
	c.Features["usage_valuation"], c.Features["manual_price_catalog"] = true, true
	c.PriceBook = []config.ManualPrice{{ProviderID: "up-openai", ModelID: "model-1", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
	c.Server.ResponseHeaders = config.ResponseHeaders{ProviderRateLimits: true, Attempts: true, ServedTarget: true, Cost: true}
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	method, path, body := quotaIngressRequest("chat", false, false)
	req, _ := http.NewRequest(method, gateway.URL+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	h := resp.Header
	if resp.StatusCode != 200 || h.Get("X-Gateway-Quota-Reservation") == "" || !strings.Contains(string(raw), `"content":"ok"`) {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
	// 9 input tokens at 1 USD and 4 output tokens at 2 USD per million.
	if h.Get(costHeader) != "0.000017" || resp.ContentLength != int64(len(raw)) || len(resp.Trailer) != 0 {
		t.Fatalf("cost %q length %d trailer %v", h.Get(costHeader), resp.ContentLength, resp.Trailer)
	}
	if h.Get(attemptsHeader) != "1" || h.Get(servedModelHeader) != "model-1" || h.Get("X-Ratelimit-Remaining-Requests") != "41" {
		t.Fatalf("details: %v", h)
	}
}

// Under a budget the answer is already held: with body_cost the same cost is
// in the body, the length is the rewritten body's, and the reservation
// settles on the provider's usage as before.
func TestBodyCostOnAHeldAnswerWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	const answer = `{"id":"c","object":"chat.completion","model":"model-1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13}}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, answer)
	}))
	defer upstream.Close()
	u := &dialectUpstream{srv: upstream}
	s := quotaServer(t, u, "chat", "openai", db, url, quotaMatrixBase(t, u, true))
	c := s.config.Load()
	c.Features["usage_valuation"], c.Features["manual_price_catalog"] = true, true
	c.PriceBook = []config.ManualPrice{{ProviderID: "up-openai", ModelID: "model-1", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
	c.Server.ResponseHeaders = config.ResponseHeaders{Cost: true, BodyCost: true}
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	post := func() (*http.Response, string) {
		t.Helper()
		method, path, body := quotaIngressRequest("chat", false, false)
		req, _ := http.NewRequest(method, gateway.URL+path, strings.NewReader(body))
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
	resp, body := post()
	h := resp.Header
	want := answer[:len(answer)-1] + `,"gateway_cost_usd":"0.000017"}`
	if resp.StatusCode != 200 || h.Get("X-Gateway-Quota-Reservation") == "" || body != want {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if h.Get(costHeader) != "0.000017" || h.Get(bodyCostHeader) != streamCostMember || resp.ContentLength != int64(len(body)) || len(resp.Trailer) != 0 {
		t.Fatalf("cost %q member header %q length %d of %d trailer %v", h.Get(costHeader), h.Get(bodyCostHeader), resp.ContentLength, len(body), resp.Trailer)
	}
	// Off: the held answer is the provider's, byte for byte.
	c.Server.ResponseHeaders.BodyCost = false
	if resp, body = post(); body != answer || resp.Header.Get(bodyCostHeader) != "" || resp.Header.Get(costHeader) != "0.000017" || resp.ContentLength != int64(len(answer)) {
		t.Fatalf("off: %s %v", body, resp.Header)
	}
}
