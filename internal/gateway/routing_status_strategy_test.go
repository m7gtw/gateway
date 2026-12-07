package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testwait"
)

// Routing status named every alias without weights "ordered", so a
// least_busy alias spreading its requests read as ordered. The strategy is
// the one the router applies: the alias setting and its feature flag.
func TestRoutingStatusNamesTheAppliedStrategy(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:1", "http://127.0.0.1:2")
	c := s.config.Load()
	alias := &c.Models[0]
	strategy := func() string { return s.routingAliases(c)[0].Strategy }

	if got := strategy(); got != "ordered" {
		t.Fatalf("no strategy: %q", got)
	}
	// Configured, but the feature is off: the router keeps the order.
	alias.RoutingStrategy = "least_busy"
	if got := strategy(); got != "ordered" {
		t.Fatalf("least_busy with routing_strategies off: %q", got)
	}
	c.Features["routing_strategies"] = true
	if got := strategy(); got != "least_busy" {
		t.Fatalf("least_busy: %q", got)
	}
	alias.RoutingStrategy = "cost"
	if got := strategy(); got != "cost" {
		t.Fatalf("cost: %q", got)
	}
	alias.RoutingStrategy = ""
	one := 1
	alias.Targets[0].Weight = &one
	if got := strategy(); got != "ordered" {
		t.Fatalf("weights with weighted_routing off: %q", got)
	}
	c.Features["weighted_routing"] = true
	if got := strategy(); got != "smooth_weighted" {
		t.Fatalf("weights: %q", got)
	}
	alias.Targets[0].Weight = nil
	alias.LatencyRouting = &config.LatencyRoutingPolicy{}
	if got := strategy(); got != "ordered" {
		t.Fatalf("latency policy with latency_routing off: %q", got)
	}
	c.Features["latency_routing"] = true
	if got := strategy(); got != "latency" {
		t.Fatalf("latency: %q", got)
	}
	alias.LatencyRouting = nil
	alias.AdaptiveRouting = &config.AdaptiveRoutingPolicy{}
	c.Features["adaptive_routing"] = true
	if got := strategy(); got != "adaptive" {
		t.Fatalf("adaptive: %q", got)
	}
	// One target has nothing to order.
	alias.AdaptiveRouting, alias.RoutingStrategy = nil, "least_busy"
	alias.Targets = alias.Targets[:1]
	if got := strategy(); got != "ordered" {
		t.Fatalf("single target: %q", got)
	}
}

// A least_busy alias shows what it ranks by, and the endpoint answers with
// routing_strategies as its only routing flag.
func TestRoutingStatusLeastBusyShowsInFlight(t *testing.T) {
	s, cookie := adminFixture(t)
	c := s.config.Load()
	if len(c.Providers) < 1 {
		t.Skip("fixture without providers")
	}
	second := c.Models[0].Targets[0]
	second.Model = second.Model + "-b"
	c.Models[0].Targets = append(c.Models[0].Targets[:1:1], second)
	c.Models[0].RoutingStrategy = "least_busy"
	c.Features["routing_strategies"] = true
	release, err := s.acquireDestination(context.Background(), c, c.Models[0].Targets[1], &c.Providers[0])
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	got := adminGet(s, "/api/admin/routing-status", cookie)
	if got.Code != 200 {
		t.Fatalf("status=%d %s", got.Code, got.Body.String())
	}
	var body struct {
		RoutingStrategies bool `json:"routing_strategies"`
		Aliases           []struct {
			Alias    string `json:"alias"`
			Strategy string `json:"strategy"`
			Targets  []struct {
				InFlight *int64 `json:"in_flight"`
			} `json:"targets"`
		} `json:"aliases"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.RoutingStrategies || len(body.Aliases) == 0 {
		t.Fatalf("%s", got.Body.String())
	}
	row := body.Aliases[0]
	if row.Strategy != "least_busy" || len(row.Targets) != 2 || row.Targets[0].InFlight == nil || *row.Targets[0].InFlight != 0 || row.Targets[1].InFlight == nil || *row.Targets[1].InFlight != 1 {
		t.Fatalf("%s", got.Body.String())
	}
}

// Selected stayed 0 for every target of an alias without weights,
// while traffic was spread across them. It now counts the requests whose
// first provider send went to each target, with real traffic through the
// handler, for every strategy.
func TestRoutingStatusSelectedFollowsTraffic(t *testing.T) {
	var hits [2]atomic.Int64
	release := make(chan struct{})
	var hold atomic.Bool
	servers := make([]*httptest.Server, 2)
	for i := range servers {
		servers[i] = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits[i].Add(1)
			if hold.Load() {
				testwait.Hold(t, r, release, "release")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
		}))
		defer servers[i].Close()
	}
	const chat = `{"model":"public","messages":[{"role":"user","content":"x"}]}`
	selected := func(s *Server) [2]uint64 {
		rows := s.routingAliases(s.config.Load())[0].Targets
		return [2]uint64{rows[0].Selected, rows[1].Selected}
	}

	// ordered: every request goes to the first target.
	s := fixture(t, servers[0].URL, servers[1].URL)
	for i := 0; i < 5; i++ {
		if got := chatJSON(s, chat); got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
	}
	if got := selected(s); got != [2]uint64{5, 0} || hits[0].Load() != 5 {
		t.Fatalf("ordered: selected %v, upstream hits %d/%d", got, hits[0].Load(), hits[1].Load())
	}

	// least_busy: concurrent requests spread, and selected says how.
	s = fixture(t, servers[0].URL, servers[1].URL)
	c := s.config.Load()
	c.Features["routing_strategies"] = true
	c.Models[0].RoutingStrategy = "least_busy"
	hits[0].Store(0)
	hits[1].Store(0)
	hold.Store(true)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			chatJSON(s, chat)
		}()
		// One at a time into the handler, so each sees the others in flight.
		for hits[0].Load()+hits[1].Load() != int64(i+1) {
			time.Sleep(time.Millisecond)
		}
	}
	hold.Store(false)
	close(release)
	wg.Wait()
	if got := selected(s); got != [2]uint64{3, 3} || hits[0].Load() != 3 || hits[1].Load() != 3 {
		t.Fatalf("least_busy: selected %v, upstream hits %d/%d", got, hits[0].Load(), hits[1].Load())
	}

	// smooth weighted 3:1.
	s = fixture(t, servers[0].URL, servers[1].URL)
	c = s.config.Load()
	c.Features["weighted_routing"] = true
	three, one := 3, 1
	c.Models[0].Targets[0].Weight, c.Models[0].Targets[1].Weight = &three, &one
	for i := 0; i < 8; i++ {
		chatJSON(s, chat)
	}
	if got := selected(s); got != [2]uint64{6, 2} {
		t.Fatalf("weighted: selected %v", got)
	}
}

// A fallback is not a first choice: the target that failed first keeps the
// count, and the counts start over with a new configuration.
func TestRoutingStatusSelectedCountsFirstSendOnly(t *testing.T) {
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }))
	defer failing.Close()
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer healthy.Close()
	s := fixture(t, failing.URL, healthy.URL)
	for i := 0; i < 3; i++ {
		if got := chatJSON(s, `{"model":"public","messages":[{"role":"user","content":"x"}]}`); got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
	}
	rows := s.routingAliases(s.config.Load())[0].Targets
	if rows[0].Selected != 3 || rows[1].Selected != 0 {
		t.Fatalf("fallback counted as a first choice: %d/%d", rows[0].Selected, rows[1].Selected)
	}
	next, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	s.config.Store(next)
	if rows := s.routingAliases(next)[0].Targets; rows[0].Selected != 0 {
		t.Fatalf("counts kept across a configuration change: %d", rows[0].Selected)
	}
}
