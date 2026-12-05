package gateway

import (
	"context"
	"github.com/m7gtw/gateway/internal/corekit"
	"sync"
	"time"
)

// StartValuationRefresh owns one bounded worker. Its returned channel closes
// only after all source fetches stop. The caller cancels ctx and waits on done
// during shutdown; inference never starts this worker or performs its fetches.
func (s *Server) StartValuationRefresh(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer corekit.RecoverWorker(s.log, "StartValuationRefresh")
		defer close(done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			if ctx.Err() != nil {
				return
			}
			if !s.Panicked() {
				s.refreshValuationPrices(ctx)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}

func (s *Server) refreshValuationPrices(ctx context.Context) {
	c := s.config.Load()
	if !c.Features["usage_valuation"] || !c.Features["automatic_price_catalog"] || !c.Features["external_model_catalog"] {
		return
	}
	providers := map[string]bool{}
	for _, alias := range c.Models {
		if !alias.Disabled {
			for _, target := range alias.Targets {
				providers[target.Provider] = true
			}
		}
	}
	sources := map[string]bool{}
	for _, provider := range c.Providers {
		if providers[provider.ID] {
			for _, ref := range pricingSources(c, provider) {
				sources[ref.Source] = true
			}
		}
	}
	var wg sync.WaitGroup
	for source := range sources {
		wg.Add(1)
		go func(source string) {
			defer corekit.RecoverWorker(s.log, "refreshValuationPrices")
			defer wg.Done()
			_, _, err := s.cachedCatalog(ctx, source, source, "", catalogURLs[source], catalogAuth{})
			if err != nil && ctx.Err() == nil {
				s.log.WarnContext(ctx, "valuation_catalog_refresh_failed", "source", source, "error", upstreamCause(err))
			}
		}(source)
	}
	wg.Wait()
}
