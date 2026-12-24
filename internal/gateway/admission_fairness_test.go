package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// tenantContext is a request context whose server-owned usage state names
// the team (and organization) a fairness policy reads.
func tenantContext(team, organization string) context.Context {
	return context.WithValue(context.Background(), usageContextKey{}, &usageState{team: team, organization: organization})
}

type fairnessLab struct {
	t      *testing.T
	s      *Server
	c      *config.Config
	target config.Target
	p      *config.Provider
	mu     sync.Mutex
	order  []string
	errs   map[string]error
	wg     sync.WaitGroup
	free   map[string]chan struct{}
}

func newFairnessLab(t *testing.T, fair bool, queue int, policy *config.AdmissionFairness) *fairnessLab {
	s, c, target, p := admissionFixture(t, 1, queue, "5s")
	c.Features["admission_fairness"] = fair
	c.Models[0].Targets[0].Admission.Fairness = policy
	target = c.Models[0].Targets[0]
	return &fairnessLab{t: t, s: s, c: c, target: target, p: p, errs: map[string]error{}, free: map[string]chan struct{}{}}
}

// wait starts a request named name of team and waits until the queue holds
// want waiters; once admitted it records its turn and holds the slot until
// release(name).
func (l *fairnessLab) wait(name, team string, want int) {
	l.t.Helper()
	l.mu.Lock()
	l.free[name] = make(chan struct{})
	l.mu.Unlock()
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		release, _, err := l.s.acquireDestinationLimit(tenantContext(team, ""), l.c, l.target, l.p)
		l.mu.Lock()
		if err != nil {
			l.errs[name] = err
			l.mu.Unlock()
			return
		}
		l.order = append(l.order, name)
		ch := l.free[name]
		l.mu.Unlock()
		<-ch
		release()
	}()
	switch {
	case want == 0:
		// The first request takes the slot without queueing.
		l.admitted(1)
	case want > 0:
		waitAdmissionQueue(l.t, l.s, want)
	}
}

func (l *fairnessLab) release(name string) {
	l.mu.Lock()
	ch := l.free[name]
	l.mu.Unlock()
	close(ch)
}

// admitted waits until n requests were admitted in total.
func (l *fairnessLab) admitted(n int) []string {
	l.t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		l.mu.Lock()
		if len(l.order) >= n {
			out := append([]string(nil), l.order...)
			l.mu.Unlock()
			return out
		}
		l.mu.Unlock()
		time.Sleep(time.Millisecond)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.t.Fatalf("only %v admitted, errors %v", l.order, l.errs)
	return nil
}

// drain releases every admitted request in admission order until want
// requests went through.
func (l *fairnessLab) drain(want int) []string {
	l.t.Helper()
	for i := 0; i < want; i++ {
		order := l.admitted(i + 1)
		l.release(order[i])
	}
	l.wg.Wait()
	return l.order
}

// A noisy team fills the queue of a saturated destination. Without
// fairness the quiet team is refused at once and, when it gets in, waits
// behind every noisy request; with fairness it takes the place of the
// newest noisy waiter and is admitted on the next turn.
func TestAdmissionFairnessNoisyTenantNoLongerStarvesQuietOne(t *testing.T) {
	run := func(fair bool) ([]string, map[string]error, *fairnessLab) {
		l := newFairnessLab(t, fair, 4, &config.AdmissionFairness{By: config.FairnessByTeam})
		l.wait("noisy-0", "noisy", 0) // holds the only slot
		for i := 1; i <= 4; i++ {
			l.wait(fmt.Sprintf("noisy-%d", i), "noisy", i)
		}
		l.wait("quiet-1", "quiet", -1)
		time.Sleep(20 * time.Millisecond)
		waitAdmissionQueue(t, l.s, 4)
		// Five go through either way: without fairness quiet-1 overflowed,
		// with it noisy-4 was displaced.
		order := l.drain(5)
		return order, l.errs, l
	}
	order, errs, _ := run(false)
	if !errors.Is(errs["quiet-1"], ErrDestinationOverflow) || len(order) != 5 {
		t.Fatalf("flag off: the quiet team should overflow, order %v errors %v", order, errs)
	}
	order, errs, l := run(true)
	if !errors.Is(errs["noisy-4"], ErrDestinationOverflow) || errs["quiet-1"] != nil {
		t.Fatalf("fairness: the newest noisy waiter should make room, errors %v", errs)
	}
	// noisy-0 held the slot; the quiet team goes on the next turn after
	// one noisy turn, not after every queued noisy request.
	if strings.Join(order, ",") != "noisy-0,noisy-1,quiet-1,noisy-2,noisy-3" {
		t.Fatalf("fair order %v", order)
	}
	items, totals := l.s.routingDestinations()
	if len(items) != 1 || items[0].FairnessBy != "team" || len(items[0].Tenants) != 2 || totals["displaced"] != uint64(1) {
		t.Fatalf("status %+v totals %v", items, totals)
	}
	for _, row := range items[0].Tenants {
		if row.Tenant == "noisy" && (row.Admitted != 4 || row.Displaced != 1) || row.Tenant == "quiet" && (row.Admitted != 1 || row.Displaced != 0) {
			t.Fatalf("tenant row %+v", row)
		}
	}
}

// Weights give a tenant more consecutive turns per round; within a tenant
// the order stays first in, first out.
func TestAdmissionFairnessWeightedRoundRobin(t *testing.T) {
	l := newFairnessLab(t, true, 8, &config.AdmissionFairness{By: config.FairnessByTeam, Weights: map[string]int{"gold": 2}})
	l.wait("hold", "other", 0)
	queued := 0
	for _, w := range []struct{ name, team string }{{"g1", "gold"}, {"g2", "gold"}, {"g3", "gold"}, {"g4", "gold"}, {"b1", "bronze"}, {"b2", "bronze"}, {"b3", "bronze"}} {
		queued++
		l.wait(w.name, w.team, queued)
	}
	order := l.drain(8)
	if got := strings.Join(order, ","); got != "hold,g1,g2,b1,g3,g4,b2,b3" {
		t.Fatalf("weighted order %s", got)
	}
}

// A tenant at or over its share does not displace anyone: the arrival is
// refused as before, and nothing is displaced when every tenant is within
// its share.
func TestAdmissionFairnessOverShareArrivalOverflows(t *testing.T) {
	l := newFairnessLab(t, true, 2, &config.AdmissionFairness{By: config.FairnessByOrganization})
	ctx := func(org string) context.Context { return tenantContext("t-"+org, org) }
	hold, _, err := l.s.acquireDestinationLimit(ctx("a"), l.c, l.target, l.p)
	if err != nil {
		t.Fatal(err)
	}
	defer hold()
	results := make(chan error, 3)
	for _, org := range []string{"a", "b"} {
		go func() {
			release, _, err := l.s.acquireDestinationLimit(ctx(org), l.c, l.target, l.p)
			if err == nil {
				release()
			}
			results <- err
		}()
		time.Sleep(10 * time.Millisecond)
	}
	waitAdmissionQueue(t, l.s, 2)
	// Organization a already holds its one-of-two share: refused.
	if _, _, err := l.s.acquireDestinationLimit(ctx("a"), l.c, l.target, l.p); !errors.Is(err, ErrDestinationOverflow) {
		t.Fatalf("over-share arrival: %v", err)
	}
	items, _ := l.s.routingDestinations()
	if items[0].Counters["displaced"] != uint64(0) || items[0].FairnessBy != "organization" {
		t.Fatalf("status %+v", items[0])
	}
}

func TestAdmissionFairnessValidation(t *testing.T) {
	base := func(f *config.AdmissionFairness) *config.Config {
		return &config.Config{Models: []config.Model{{ID: "m", Targets: []config.Target{{Provider: "p", Model: "x", Admission: &config.TargetAdmission{MaxConcurrency: 1, QueueCapacity: 4, Fairness: f}}}}}}
	}
	if err := base(&config.AdmissionFairness{By: "team", Weights: map[string]int{"gold": 100}}).ValidateRouting(); err != nil {
		t.Fatal(err)
	}
	many := map[string]int{}
	for i := 0; i <= config.MaxFairnessWeights; i++ {
		many[fmt.Sprint("t", i)] = 1
	}
	for name, f := range map[string]*config.AdmissionFairness{
		"by":     {By: "key"},
		"weight": {By: "team", Weights: map[string]int{"gold": 101}},
		"zero":   {By: "team", Weights: map[string]int{"gold": 0}},
		"empty":  {By: "team", Weights: map[string]int{"": 2}},
		"many":   {By: "team", Weights: many},
	} {
		if base(f).ValidateRouting() == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}
