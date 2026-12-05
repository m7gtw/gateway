package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// subsetOf is what tag routing hands the router: a copy of the alias with
// only some of its targets, in the order given.
func subsetOf(alias *config.Model, indices ...int) *config.Model {
	out := *alias
	out.Targets = nil
	for _, i := range indices {
		out.Targets = append(out.Targets, alias.Targets[i])
	}
	return &out
}

func weightedSubsetFixture(t *testing.T, weights ...int) (*Server, *config.Config) {
	t.Helper()
	urls := make([]string, len(weights))
	for i := range urls {
		urls[i] = "https://" + string(rune('a'+i)) + ".example/v1"
	}
	s := fixture(t, urls...)
	c := s.config.Load()
	c.Features["weighted_routing"] = true
	for i := range weights {
		w := weights[i]
		c.Models[0].Targets[i].Weight = &w
	}
	return s, c
}

// Interleaving a narrowed candidate set with the full alias used to reset
// the weighted state on every switch, so each set always started over and
// picked its first target: the second general target never served.
func TestWeightedRoutingSubsetsKeepTheirOwnRotation(t *testing.T) {
	s, c := weightedSubsetFixture(t, 1, 1, 1)
	alias := &c.Models[0]
	narrowed := subsetOf(alias, 1, 2)
	fullPicks := map[int]int{}
	narrowPicks := map[int]int{}
	for i := 0; i < 60; i++ {
		// Each pick is dispatched: routing status counts first sends.
		full, narrow := s.targetOrder(c, alias, true)[0], s.targetOrder(c, narrowed, true)[0]
		fullPicks[full]++
		narrowPicks[narrow]++
		s.countFirstChoice(c, alias, full)
		s.countFirstChoice(c, narrowed, narrow)
	}
	if fullPicks[0] != 20 || fullPicks[1] != 20 || fullPicks[2] != 20 {
		t.Fatalf("full alias picks %v", fullPicks)
	}
	if narrowPicks[0] != 30 || narrowPicks[1] != 30 {
		t.Fatalf("narrowed set picks %v (subset indices)", narrowPicks)
	}
	// Picks are counted by the alias's own targets: 20 + 0, 20 + 30, 20 + 30.
	rows := s.routingAliases(c)
	if got := []uint64{rows[0].Targets[0].Selected, rows[0].Targets[1].Selected, rows[0].Targets[2].Selected}; got[0] != 20 || got[1] != 50 || got[2] != 50 {
		t.Fatalf("status selections %v", got)
	}
}

// Weights apply among the candidates, whatever position they have in the
// narrowed copy.
func TestWeightedRoutingSubsetHonorsWeightsAndReorder(t *testing.T) {
	s, c := weightedSubsetFixture(t, 1, 3, 1)
	alias := &c.Models[0]
	narrowed := subsetOf(alias, 2, 1) // tag routing puts matching targets first
	picks := map[string]int{}
	for i := 0; i < 40; i++ {
		order := s.targetOrder(c, narrowed, true)
		picks[narrowed.Targets[order[0]].Provider]++
		if len(order) != 2 {
			t.Fatalf("order %v", order)
		}
		s.targetOrder(c, alias, true)
	}
	if picks["b"] != 30 || picks["c"] != 10 {
		t.Fatalf("weighted picks among candidates %v", picks)
	}
}

// A copy that is not a subset of the configured alias (the configuration
// changed under the request) keeps the declared order and touches no state.
func TestWeightedRoutingForeignTargetsKeepDeclaredOrder(t *testing.T) {
	s, c := weightedSubsetFixture(t, 1, 5)
	foreign := subsetOf(&c.Models[0], 0, 1)
	foreign.Targets[1].Model = "renamed-upstream"
	for i := 0; i < 5; i++ {
		if order := s.targetOrder(c, foreign, true); order[0] != 0 || order[1] != 1 {
			t.Fatalf("foreign set reordered: %v", order)
		}
	}
	if len(s.routing.entries) != 0 {
		t.Fatal("foreign set created routing state")
	}
}

// Many candidate sets stay bounded per alias and keep routing.
func TestWeightedRoutingPoolsAreBounded(t *testing.T) {
	weights := make([]int, 9)
	for i := range weights {
		weights[i] = 1
	}
	s, c := weightedSubsetFixture(t, weights...)
	alias := &c.Models[0]
	for mask := 0; mask < 1<<9; mask++ {
		var indices []int
		for i := 0; i < 9; i++ {
			if mask&(1<<i) != 0 {
				indices = append(indices, i)
			}
		}
		if len(indices) < 2 {
			continue
		}
		s.targetOrder(c, subsetOf(alias, indices...), true)
	}
	if pools := len(s.routing.entries[alias.ID].pools); pools > maxRoutingPools || pools == 0 {
		t.Fatalf("pools %d, bound %d", pools, maxRoutingPools)
	}
}

// Concurrent requests over different candidate sets under -race: the
// totals still add up per alias target.
func TestWeightedRoutingConcurrentSubsets(t *testing.T) {
	s, c := weightedSubsetFixture(t, 1, 1, 1)
	alias := &c.Models[0]
	sets := []*config.Model{alias, subsetOf(alias, 1, 2), subsetOf(alias, 2, 0)}
	var wg sync.WaitGroup
	for g := 0; g < 12; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				set := sets[(g+i)%len(sets)]
				s.countFirstChoice(c, set, s.targetOrder(c, set, true)[0])
			}
		}()
	}
	wg.Wait()
	var total uint64
	for _, row := range s.routingAliases(c)[0].Targets {
		total += row.Selected
	}
	if total != 600 {
		t.Fatalf("selections %d, want 600", total)
	}
}

func latencySubsetFixture(t *testing.T) (*Server, *config.Config, map[string]json.RawMessage) {
	t.Helper()
	s := fixture(t, "https://one.example/v1", "https://two.example/v1", "https://three.example/v1")
	c := s.config.Load()
	c.Features["latency_routing"] = true
	c.Models[0].Capabilities = []string{"chat"}
	c.Models[0].LatencyRouting = &config.LatencyRoutingPolicy{MaxAge: "1m", ProbeEvery: 100}
	var body map[string]json.RawMessage
	_ = json.Unmarshal([]byte(`{"model":"public","messages":[{"role":"user","content":"test"}]}`), &body)
	return s, c, body
}

// Latency observations belong to the alias's targets. A narrowed copy used
// to reset them (its signature differs) and to store its samples by its own
// positions, which are other targets of the alias.
func TestLatencyRoutingSubsetsShareAliasObservations(t *testing.T) {
	s, c, body := latencySubsetFixture(t)
	alias := &c.Models[0]
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	s.latency.now = func() time.Time { return now }
	sample := func(model *config.Model, target int, duration time.Duration) {
		finish := s.startLatencyAttempt(context.Background(), c, model, "chat", body, target)
		now = now.Add(duration)
		finish(&http.Response{StatusCode: 200}, nil)
	}
	sample(alias, 0, 100*time.Millisecond)
	sample(alias, 1, 10*time.Millisecond)
	sample(alias, 2, 50*time.Millisecond)
	narrowed := subsetOf(alias, 2, 0)
	if order := s.latencyTargetOrder(c, narrowed, "chat", body, []int{0, 1}); order[0] != 0 {
		t.Fatalf("narrowed set did not pick its fastest candidate: %v", order)
	}
	if order := s.latencyTargetOrder(c, alias, "chat", body, []int{0, 1, 2}); order[0] != 1 {
		t.Fatalf("narrowed request reset the alias scores: %v", order)
	}
	// A sample taken through the narrowed copy lands on the alias target.
	sample(narrowed, 1, 5*time.Millisecond)
	rows := s.latencyStatuses(c)
	if got := *rows[0].Targets[0].HeaderLatencyMS; got != 81 {
		t.Fatalf("narrowed sample landed elsewhere: target 0 = %v ms", got)
	}
	if got := *rows[0].Targets[2].HeaderLatencyMS; got != 50 {
		t.Fatalf("target 2 = %v ms", got)
	}
}

// A pinned order (a continuation keeps one provider) only competes among
// its own indices; the fastest target outside it is not chosen.
func TestLatencyRoutingOnlyRanksTheCandidatesGiven(t *testing.T) {
	s, c, body := latencySubsetFixture(t)
	alias := &c.Models[0]
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	s.latency.now = func() time.Time { return now }
	for target, d := range []time.Duration{100 * time.Millisecond, 10 * time.Millisecond, 50 * time.Millisecond} {
		finish := s.startLatencyAttempt(context.Background(), c, alias, "chat", body, target)
		now = now.Add(d)
		finish(&http.Response{StatusCode: 200}, nil)
	}
	if order := s.latencyTargetOrder(c, alias, "chat", body, []int{0, 2}); order[0] != 2 || order[1] != 0 {
		t.Fatalf("pinned order %v", order)
	}
	// Probing rotates over the candidates only.
	s.latency.mu.Lock()
	s.latency.entries = map[string]*latencyOwner{}
	s.latency.mu.Unlock()
	seen := map[int]bool{}
	for i := 0; i < 4; i++ {
		seen[s.latencyTargetOrder(c, alias, "chat", body, []int{0, 2})[0]] = true
	}
	if seen[1] || !seen[0] || !seen[2] {
		t.Fatalf("probe rotation left the candidates: %v", seen)
	}
}
