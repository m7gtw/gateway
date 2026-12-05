package evals

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// One policy query serves concurrent callers; a failure is cached
// briefly; a caller never waits past its own context; a refresh begun
// before a policy write is discarded.
func TestCapturePolicyCache(t *testing.T) {
	logs := &syncBuffer{}
	s := moduleOn(t, &config.Config{Version: 1, Features: map[string]bool{}}, slog.New(slog.NewJSONHandler(logs, nil)))
	var loads atomic.Int32
	gate := make(chan struct{})
	result := atomic.Pointer[[]store.CapturePolicy]{}
	failing := atomic.Bool{}
	result.Store(&[]store.CapturePolicy{{TeamID: "on", Enabled: true}, {TeamID: "off", Enabled: false}})
	setCaptureLoad(s, func(ctx context.Context) ([]store.CapturePolicy, error) {
		loads.Add(1)
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if failing.Load() {
			return nil, errors.New("database down")
		}
		return *result.Load(), nil
	})

	// A caller whose request ends does not wait for the refresh.
	short, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	if _, ok := s.capturePolicy(short, "on"); ok {
		t.Fatal("cancelled caller got a policy")
	}
	cancel()
	if n := loads.Load(); n != 1 {
		t.Fatal("loads", n)
	}

	// Concurrent callers share one query.
	var wg sync.WaitGroup
	var captured atomic.Int32
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, ok := s.capturePolicy(context.Background(), "on"); ok {
				captured.Add(1)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(gate)
	wg.Wait()
	if loads.Load() != 2 || captured.Load() != 50 {
		t.Fatal("singleflight", loads.Load(), captured.Load())
	}
	// Positive and negative answers come from the cache.
	if _, ok := s.capturePolicy(context.Background(), "off"); ok {
		t.Fatal("disabled policy captured")
	}
	if _, ok := s.capturePolicy(context.Background(), "none"); ok {
		t.Fatal("team without policy captured")
	}
	if loads.Load() != 2 {
		t.Fatal("cached answers queried the database", loads.Load())
	}

	// An outage: one query per failure period, stale entries kept.
	failing.Store(true)
	ageCaptureCache(s, time.Now().Add(-time.Hour))
	for i := 0; i < 20; i++ {
		if _, ok := s.capturePolicy(context.Background(), "on"); !ok {
			t.Fatal("stale policy dropped during an outage")
		}
	}
	if loads.Load() != 3 || !strings.Contains(logs.String(), "capture_policy_unavailable") {
		t.Fatal("outage queries", loads.Load())
	}

	// A refresh that began before a policy write does not overwrite it.
	failing.Store(false)
	invalidateCaptureCache(s)
	slow := make(chan struct{})
	setCaptureLoad(s, func(context.Context) ([]store.CapturePolicy, error) {
		<-slow
		return []store.CapturePolicy{{TeamID: "on", Enabled: true}}, nil
	})
	answered := make(chan bool)
	go func() { _, ok := s.capturePolicy(context.Background(), "on"); answered <- ok }()
	waitFor(t, "refresh in flight", func() bool { return captureCacheLoading(s) })
	invalidateCaptureCache(s)
	close(slow)
	<-answered
	stale := captureCacheFilled(s)
	if stale {
		t.Fatal("a refresh older than the write was kept")
	}
}

// setCaptureLoad replaces how m reads the capture policies.
func setCaptureLoad(m *module, load func(context.Context) ([]store.CapturePolicy, error)) {
	m.st().captureCache.load = load
}

// ageCaptureCache dates m's cached capture policies.
func ageCaptureCache(m *module, at time.Time) {
	c := &m.st().captureCache
	c.mu.Lock()
	c.at = at
	c.mu.Unlock()
}

// invalidateCaptureCache drops m's cached capture policies.
func invalidateCaptureCache(m *module) { m.st().captureCache.invalidate() }

// captureCacheLoading reports a refresh of m's capture policies in flight.
func captureCacheLoading(m *module) bool {
	c := &m.st().captureCache
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loading != nil
}

// captureCacheFilled reports whether m holds cached capture policies.
func captureCacheFilled(m *module) bool {
	c := &m.st().captureCache
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.entries != nil
}
