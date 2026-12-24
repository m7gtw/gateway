package gateway

import (
	"context"
	"math/big"
	"sort"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// Routing strategies: an alias may order its targets by price
// (cheapest first) or by in-flight requests
// (least busy). Only the order changes; fallbacks, admission and breakers
// stay as they are, and stateful calls keep the declared order.

type routePriceCache struct {
	mu         sync.Mutex
	config     *config.Config
	at         time.Time
	prices     map[string]float64
	items      map[string]resolvedPrice
	refreshing bool
}

func itemsFrom(list []resolvedPrice) map[string]resolvedPrice {
	out := map[string]resolvedPrice{}
	for _, item := range list {
		out[priceKey(item.ProviderID, item.ModelID)] = item
	}
	return out
}

type busyCounter struct {
	mu       sync.Mutex
	inflight map[string]int64
}

func (b *busyCounter) add(key string, delta int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.inflight == nil {
		b.inflight = map[string]int64{}
	}
	b.inflight[key] += delta
	if b.inflight[key] <= 0 {
		delete(b.inflight, key)
	}
}

func (b *busyCounter) get(key string) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.inflight[key]
}

func priceKey(provider, model string) string { return provider + "\x00" + model }

func perMillion(value string) (float64, bool) {
	r, ok := new(big.Rat).SetString(value)
	if !ok || r.Sign() < 0 {
		return 0, false
	}
	f, _ := r.Float64()
	return f, true
}

func pricesFrom(items []resolvedPrice) map[string]float64 {
	out := map[string]float64{}
	for _, item := range items {
		in, okIn := perMillion(item.InputPerMillion)
		outRate, okOut := perMillion(item.OutputPerMillion)
		if item.Status == "available" && okIn && okOut {
			// Input plus output per million.
			out[priceKey(item.ProviderID, item.ModelID)] = in + outRate
		}
	}
	return out
}

// routePrices returns resolved prices without ever fetching on the request
// path: published catalogs refresh in the background every five minutes and
// manual prices resolve on the spot.
func (s *Server) routePrices(c *config.Config) map[string]float64 {
	cache := &s.routePriceCache
	cache.mu.Lock()
	defer cache.mu.Unlock()
	fresh := cache.config == c.Snapshot() && time.Since(cache.at) < 5*time.Minute
	if fresh {
		return cache.prices
	}
	if !c.Features["automatic_price_catalog"] {
		resolved := resolvePrices(c, map[string]pricingFeed{}, time.Now())
		cache.config, cache.at, cache.prices, cache.items = c.Snapshot(), time.Now(), pricesFrom(resolved), itemsFrom(resolved)
		return cache.prices
	}
	if !cache.refreshing && !s.Panicked() {
		cache.refreshing = true
		go s.refreshRoutePrices(c)
	}
	if cache.prices == nil || cache.config != c.Snapshot() {
		// Until the catalogs arrive, manual prices still order targets.
		return pricesFrom(resolvePrices(c, map[string]pricingFeed{}, time.Now()))
	}
	return cache.prices
}

func (s *Server) refreshRoutePrices(c *config.Config) {
	defer corekit.RecoverWorker(s.log, "refreshRoutePrices")
	// timeout-policy:outbound the provider pricing catalogs read for cost routing (each fetch bounded at 5 s by cachedCatalog)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	feeds := map[string]pricingFeed{}
	for _, p := range c.Providers {
		for _, ref := range pricingSources(c, p) {
			if _, done := feeds[ref.Source]; !done {
				snapshot, stale, err := s.cachedCatalog(ctx, ref.Source, ref.Source, "", catalogURLs[ref.Source], catalogAuth{})
				feeds[ref.Source] = pricingFeed{snapshot, stale, err}
			}
		}
	}
	resolved := resolvePrices(c, feeds, time.Now())
	cache := &s.routePriceCache
	cache.mu.Lock()
	cache.config, cache.at, cache.prices, cache.items, cache.refreshing = c.Snapshot(), time.Now(), pricesFrom(resolved), itemsFrom(resolved), false
	cache.mu.Unlock()
}

func (s *Server) providerByID(c *config.Config, id string) *config.Provider {
	for i := range c.Providers {
		if c.Providers[i].ID == id {
			return &c.Providers[i]
		}
	}
	return nil
}

// strategyOrder sorts targets by the alias strategy. The sort is stable:
// equal or unknown values keep the declared order, unknown prices last.
func (s *Server) strategyOrder(c *config.Config, model *config.Model, order []int) []int {
	type ranked struct {
		index int
		known bool
		value float64
	}
	rows := make([]ranked, len(order))
	var prices map[string]float64
	if model.RoutingStrategy == "cost" {
		prices = s.routePrices(c)
	}
	for i, index := range order {
		t := model.Targets[index]
		rows[i] = ranked{index: index}
		switch model.RoutingStrategy {
		case "cost":
			rows[i].value, rows[i].known = prices[priceKey(t.Provider, t.Model)]
		case "least_busy":
			if p := s.providerByID(c, t.Provider); p != nil {
				key := s.destinationKey(t, p)
				rows[i].value, rows[i].known = float64(s.busy.get(key)+s.remoteInflight(c, key)), true
				// A replica that is not ready goes last instead of
				// first: with nothing in flight it would otherwise
				// rank as the least busy target.
				if replica, ready := s.localReplica(c, p); replica && !ready {
					rows[i].known = false
				}
			}
		}
	}
	sort.SliceStable(rows, func(a, b int) bool {
		if rows[a].known != rows[b].known {
			return rows[a].known
		}
		return rows[a].value < rows[b].value
	})
	out := make([]int, len(rows))
	for i, r := range rows {
		out[i] = r.index
	}
	return out
}

// acquireDestination counts in-flight requests per destination for the
// least-busy strategy around the admission limits.
func (s *Server) acquireDestination(ctx context.Context, c *config.Config, target config.Target, p *config.Provider) (func(), error) {
	release, key, err := s.acquireDestinationLimit(ctx, c, target, p)
	if err == nil && p != nil && p.Source == config.LocalInferenceSource {
		// A replica counts its requests in flight so that a stop can
		// wait for them.
		limit, replica := release, s.localReplicaAcquire(p)
		release = func() { replica(); limit() }
	}
	if err != nil || !c.Features["routing_strategies"] && !c.Features["adaptive_routing"] {
		return release, err
	}
	if !c.Features["destination_limits"] {
		key = s.destinationKey(target, p)
	}
	s.busy.add(key, 1)
	var once sync.Once
	return func() {
		once.Do(func() { s.busy.add(key, -1) })
		release()
	}, nil
}

// destinationKey also serves routing and busy tracking when limits are off.
func (s *Server) destinationKey(target config.Target, p *config.Provider) string {
	exact := admissionIdentity(target, p)
	m := s.admission
	if !target.ResolvedFromWildcard() || m == nil {
		return exact
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reconcileLocked(s.config.Load())
	key, _ := m.admissionKey(exact, &target, p)
	return key
}
