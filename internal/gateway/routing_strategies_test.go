package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testwait"
)

func strategyUpstream(t *testing.T, name string, hits *atomic.Int64, gate chan struct{}, status *atomic.Int64) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if gate != nil {
			testwait.Hold(t, r, gate, "gate")
		}
		if code := status.Load(); code != 0 {
			w.WriteHeader(int(code))
			return
		}
		w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"` + name + `"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

const strategyChat = `{"model":"public","messages":[{"role":"user","content":"hi"}]}`

func TestCostRoutingPrefersTheCheapestPricedTarget(t *testing.T) {
	var hitsA, hitsB, hitsC, statusB atomic.Int64
	var none atomic.Int64
	a := strategyUpstream(t, "A", &hitsA, nil, &none)
	b := strategyUpstream(t, "B", &hitsB, nil, &statusB)
	unpriced := strategyUpstream(t, "C", &hitsC, nil, &none)
	s := fixture(t, unpriced.URL, a.URL, b.URL)
	c := s.config.Load()
	c.Features["routing_strategies"] = true
	c.Features["manual_price_catalog"] = true
	c.PriceBook = []config.ManualPrice{
		{ProviderID: "b", ModelID: "upstream-model", InputPerMillion: "2", OutputPerMillion: "8", EffectiveFrom: "2026-01-01T00:00:00Z"},
		{ProviderID: "c", ModelID: "upstream-model", InputPerMillion: "0.1", OutputPerMillion: "0.4", EffectiveFrom: "2026-01-01T00:00:00Z"},
	}
	c.Models[0].RoutingStrategy = "cost"
	// Provider c (server B) is cheapest, then b (server A), then the unpriced
	// first declared target.
	if got := call(s, "POST", "/v1/chat/completions", testToken, strategyChat); got.Code != 200 || !strings.Contains(got.Body.String(), `"B"`) || hitsB.Load() != 1 || hitsA.Load() != 0 || hitsC.Load() != 0 {
		t.Fatal("cheapest first", hitsA.Load(), hitsB.Load(), hitsC.Load())
	}
	// A failing cheapest target falls back to the next price, never to the
	// unpriced target first.
	statusB.Store(500)
	call(s, "POST", "/v1/chat/completions", testToken, strategyChat)
	if hitsA.Load() != 1 || hitsC.Load() != 0 {
		t.Fatal("fallback by price", hitsA.Load(), hitsC.Load())
	}
	statusB.Store(0)
	// A new configuration with other prices applies on the next request, not
	// after the five-minute cache.
	next, err := cloneConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	next.PriceBook[0].InputPerMillion, next.PriceBook[0].OutputPerMillion = "0.01", "0.01"
	s.config.Store(next)
	before := hitsA.Load()
	call(s, "POST", "/v1/chat/completions", testToken, strategyChat)
	if hitsA.Load() != before+1 {
		t.Fatal("price change ignored by the cache")
	}
	c = next
	// With the flag off, use declared order among priceable targets.
	// Make c cheapest again so a request to b proves the strategy is off.
	c.Features["routing_strategies"] = false
	c.PriceBook[0].InputPerMillion, c.PriceBook[0].OutputPerMillion = "2", "8"
	before = hitsA.Load()
	if got := call(s, "POST", "/v1/chat/completions", testToken, strategyChat); got.Code != 200 || hitsA.Load() != before+1 || hitsC.Load() != 0 {
		t.Fatalf("flag off: expected first priceable target, got %d %s (unpriced calls %d)", got.Code, got.Body, hitsC.Load())
	}
}

func TestLeastBusyRoutingAvoidsTheTargetWithRequestsInFlight(t *testing.T) {
	var hitsA, hitsB, none atomic.Int64
	gate := make(chan struct{})
	a := strategyUpstream(t, "A", &hitsA, gate, &none)
	b := strategyUpstream(t, "B", &hitsB, nil, &none)
	s := fixture(t, a.URL, b.URL)
	c := s.config.Load()
	c.Features["routing_strategies"] = true
	c.Models[0].RoutingStrategy = "least_busy"
	done := make(chan int)
	go func() { done <- call(s, "POST", "/v1/chat/completions", testToken, strategyChat).Code }()
	for hitsA.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if got := call(s, "POST", "/v1/chat/completions", testToken, strategyChat); got.Code != 200 || hitsB.Load() != 1 {
		t.Fatal("busy target chosen again", got.Code, hitsA.Load(), hitsB.Load())
	}
	close(gate)
	if code := <-done; code != 200 {
		t.Fatal("held request", code)
	}
	// Once idle, the declared order breaks the tie.
	call(s, "POST", "/v1/chat/completions", testToken, strategyChat)
	if hitsA.Load() != 2 {
		t.Fatal("idle tie", hitsA.Load(), hitsB.Load())
	}
	if n := s.busy.get(admissionIdentity(c.Models[0].Targets[0], &c.Providers[0])); n != 0 {
		t.Fatal("in-flight count leaked", n)
	}
}

func TestRoutingStrategyValidation(t *testing.T) {
	weight := 1
	if err := fixture(t, "http://localhost:1/v1", "http://localhost:2/v1").config.Load().Validate(); err != nil {
		t.Fatal("base fixture invalid", err)
	}
	for name, mutate := range map[string]func(*config.Model){
		"unknown":    func(m *config.Model) { m.RoutingStrategy = "random" },
		"one target": func(m *config.Model) { m.RoutingStrategy = "cost"; m.Targets = m.Targets[:1] },
		"weights":    func(m *config.Model) { m.RoutingStrategy = "cost"; m.Targets[0].Weight = &weight },
		"latency": func(m *config.Model) {
			m.RoutingStrategy = "least_busy"
			m.LatencyRouting = &config.LatencyRoutingPolicy{MaxAge: "1m", ProbeEvery: 10}
		},
	} {
		s := fixture(t, "http://localhost:1/v1", "http://localhost:2/v1")
		c := s.config.Load()
		mutate(&c.Models[0])
		if err := c.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
