package gateway

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// The real-call check of the cost surfaces: a request whose first send a local
// target refuses before any work (429) falls back to OpenAI's
// gpt-4o-mini-2024-07-18 with attempt_charge_lines on. The ledger values it
// as the sum of its lines (a known zero and the real answer); the cost
// header of the buffered answer, and the in-band cost and trailer of the
// streamed one, must carry that same amount. Skipped unless
// GATEWAY_COST_SURFACES_REAL_OPENAI=1; OPENAI_API_KEY comes from the environment or,
// with GATEWAY_REAL_KEYS_FILE, is read as data from that file (never
// printed). Two calls of a few tokens each, well under US$0.001.
func TestCostSurfacesRealOpenAI(t *testing.T) {
	if os.Getenv("GATEWAY_COST_SURFACES_REAL_OPENAI") != "1" {
		t.Skip("set GATEWAY_COST_SURFACES_REAL_OPENAI=1 for the paid real calls")
	}
	key := realKey(t, "OPENAI_API_KEY")
	if key == "" {
		t.Fatal("OPENAI_API_KEY is not available")
	}
	t.Setenv("COST_SURFACES_OPENAI_KEY", key)
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer refusing.Close()
	s := fixture(t, refusing.URL, "https://api.openai.com/v1")
	capture := &valuationCapture{}
	s.SetUsageRepository(capture)
	editLiveConfig(s, func(c *config.Config) {
		c.Providers[1].APIKeyEnv = "COST_SURFACES_OPENAI_KEY"
		for i := range c.Models[0].Targets {
			c.Models[0].Targets[i].Model = "gpt-4o-mini-2024-07-18"
		}
		for _, flag := range []string{"usage_analytics", "usage_valuation", "manual_price_catalog", "attempt_charge_lines", "stream_usage"} {
			c.Features[flag] = true
		}
		c.PriceBook = nil
		for _, p := range c.Providers {
			c.PriceBook = append(c.PriceBook, config.ManualPrice{ProviderID: p.ID, ModelID: "gpt-4o-mini-2024-07-18", InputPerMillion: "0.15", OutputPerMillion: "0.6", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://platform.openai.com/docs/pricing"})
		}
		c.Server.ResponseHeaders = config.ResponseHeaders{Cost: true, StreamCost: true}
	})
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	post := func(body string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest("POST", gateway.URL+"/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(redact(err.Error(), key))
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(raw)
	}
	ledger := func(n int) string {
		t.Helper()
		// The usage event is written after the answer is sent.
		deadline := time.Now().Add(10 * time.Second)
		for {
			capture.mu.Lock()
			if len(capture.values) >= n || time.Now().After(deadline) {
				break
			}
			capture.mu.Unlock()
			time.Sleep(20 * time.Millisecond)
		}
		defer capture.mu.Unlock()
		if len(capture.values) != n {
			t.Fatalf("%d requests recorded, want %d", len(capture.values), n)
		}
		v := capture.values[n-1]
		if v.State != "known" || v.AmountUSD == nil || len(v.Lines) != 2 || v.Lines[0].Reason != "provider_error_not_billed" || v.Lines[1].Provider != "b" {
			t.Fatalf("ledger %s %s lines %d", v.State, v.Reason, len(v.Lines))
		}
		amount, _ := costAmount(v)
		return amount
	}
	resp, body := post(`{"model":"public","max_completion_tokens":1,"messages":[{"role":"user","content":"Say ok"}]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, redact(body, key))
	}
	if header, want := resp.Header.Get(costHeader), ledger(1); header == "" || header != want {
		t.Fatalf("buffered: header %q, ledger %q", header, want)
	}
	resp, body = post(`{"model":"public","stream":true,"stream_options":{"include_usage":true},"max_completion_tokens":1,"messages":[{"role":"user","content":"Say ok"}]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, redact(body, key))
	}
	want := ledger(2)
	if trailer := resp.Trailer.Get(costHeader); trailer != want {
		t.Fatalf("stream: trailer %q, ledger %q", trailer, want)
	}
	inBand := ""
	scanner := bufio.NewScanner(strings.NewReader(body))
	for scanner.Scan() {
		if _, after, ok := strings.Cut(scanner.Text(), `"`+streamCostMember+`":"`); ok {
			inBand, _, _ = strings.Cut(after, `"`)
		}
	}
	if inBand != want {
		t.Fatalf("stream: in-band cost %q, ledger %q", inBand, want)
	}
}
