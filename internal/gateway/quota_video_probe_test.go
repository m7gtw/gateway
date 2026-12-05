package gateway

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// A video create that holds the half-open probe and then fails the
// revalidation before sending must give the probe back. It used to return
// without completing the attempt, so the circuit stayed open for good: every
// later create saw "probe in progress".
func TestQuotaVideoReauthorizeFailureReleasesHalfOpenProbePostgres(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"id":"` + videoAuthorProviderID + `"}`))
	}))
	defer upstream.Close()
	s, db, _ := videoAuthorFixture(t, upstream.URL)
	digest := sha256.Sum256([]byte(testToken))
	if err := db.CreateManagedKey(context.Background(), store.ManagedKey{ID: "probe_video_key", Alias: "Probe synthetic", Kind: "service_account", Principal: "synthetic", Team: "platform", AllowedModels: []string{"public"}, Scopes: []string{"route:video"}}, digest[:], "probe-key-create", 0); err != nil {
		t.Fatal(err)
	}
	threshold := 1
	s.base.Keys[0].SHA256 = strings.Repeat("0", 64)
	s.base.Features["destination_limits"] = true
	s.base.Features["circuit_breaker"] = true
	s.base.Resiliency.CircuitBreaker = config.CircuitBreakerConfig{FailureThreshold: &threshold, OpenDuration: "1s"}
	s.base.Models[0].Targets[0].Admission = &config.TargetAdmission{MaxConcurrency: 1, QueueCapacity: 1, QueueTimeout: "5s"}
	s.config.Store(s.base)
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	c := s.config.Load()
	target, provider := c.Models[0].Targets[0], &c.Providers[0]
	// Open the circuit, then move past the open period: the next attempt
	// is the single half-open probe.
	now := time.Now()
	s.breakers.mu.Lock()
	s.breakers.now = func() time.Time { return now }
	s.breakers.mu.Unlock()
	done, ok := s.beforeAttempt(context.Background(), c, target, provider, "/text_to_video")
	if !ok {
		t.Fatal("closed circuit denied")
	}
	done(503, nil)
	s.breakers.mu.Lock()
	s.breakers.now = func() time.Time { return now.Add(2 * time.Second) }
	s.breakers.mu.Unlock()
	// Queue the create behind a held destination slot and revoke its key
	// meanwhile, so the revalidation after the probe was taken fails.
	release, err := s.acquireDestination(context.Background(), c, target, provider)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		result <- videoAuthorCall(s, "POST", "/v1/videos/generations", videoAuthorBody, "independent_probe_video_1")
	}()
	deadline := time.Now().Add(3 * time.Second)
	for queued := false; !queued; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("request did not enter destination queue")
		}
		select {
		case got := <-result:
			t.Fatalf("create ended before queueing: %d %s", got.Code, got.Body.String())
		default:
		}
		s.admission.mu.Lock()
		for _, entry := range s.admission.entries {
			queued = queued || len(entry.queue) > 0
		}
		s.admission.mu.Unlock()
	}
	if err = db.RevokeManagedKey(context.Background(), "probe_video_key", "probe-revoke"); err != nil {
		t.Fatal(err)
	}
	release()
	if got := <-result; got.Code != 401 || calls.Load() != 0 {
		t.Fatalf("revoked create: %d calls=%d %s", got.Code, calls.Load(), got.Body.String())
	}
	s.breakers.mu.Lock()
	for _, entry := range s.breakers.entries {
		if entry.probing {
			t.Error("half-open probe leaked by the failed revalidation")
		}
	}
	s.breakers.mu.Unlock()
	probe, ok := s.beforeAttempt(context.Background(), c, target, provider, "/text_to_video")
	if !ok {
		t.Fatal("circuit stuck: the probe was never given back")
	}
	probe(200, nil)
}
