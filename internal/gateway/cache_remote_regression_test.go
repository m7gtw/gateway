package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Shared cache must not revive data after purge, key rotation or a rollback to
// the former key. Namespace isolation is independent of the shared AES key.
func TestReviewRemoteCacheLateWriterKeyRotationRollbackAndNamespace(t *testing.T) {
	for _, kind := range []string{"redis", "memcached"} {
		t.Run(kind, func(t *testing.T) {
			endpointEnv := "GATEWAY_TEST_REDIS_URL"
			if kind == "memcached" {
				endpointEnv = "GATEWAY_TEST_MEMCACHED_ADDRESS"
			}
			endpoint := os.Getenv(endpointEnv)
			if endpoint == "" {
				t.Skip("set " + endpointEnv + " for real cache review")
			}
			keyA := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("a", 32)))
			keyB := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("b", 32)))
			t.Setenv("REVIEW_SHARED_CACHE_KEY", keyA)
			namespace := fmt.Sprintf("review_%s_%d", kind, time.Now().UnixNano())
			backend := config.CacheBackendConfig{Backend: kind, Namespace: namespace, KeyEnv: "REVIEW_SHARED_CACHE_KEY", Timeout: "1s", AllowInsecure: true}
			if kind == "redis" {
				backend.URLEnv = endpointEnv
			} else {
				backend.Addresses = []string{endpoint}
			}
			newReplica := func(settings config.CacheBackendConfig) *Server {
				t.Helper()
				s := cacheFixture(t)
				c := s.config.Load()
				c.CacheBackend = settings
				c.Features["distributed_exact_cache"] = true
				s.exactCache.Store(newConfiguredExactResponseCache(c))
				t.Cleanup(s.CloseIdleConnections)
				if err := s.ValidateCacheBackend(context.Background()); err != nil {
					t.Fatal(err)
				}
				return s
			}
			first, second := newReplica(backend), newReplica(backend)
			payload := `{"model":"public","input":"bounded-private-synthetic-input"}`
			prepare := func(s *Server) (*exactCacheSession, bool) {
				return prepareCache(t, s, cacheRequest(s, payload, "stable-key", "stable-team"), payload)
			}
			initial, hit := prepare(first)
			if initial == nil || hit {
				t.Fatal("expected initial miss")
			}
			populateCache(t, initial, `{"data":[{"embedding":[0.125]}]}`, nil)
			if _, hit = prepare(second); !hit {
				t.Fatal("shared cache never became a hit")
			}
			// A miss admitted before another replica purges must not publish after it.
			otherPayload := `{"model":"public","input":"late-private-synthetic-input"}`
			late, hit := prepareCache(t, first, cacheRequest(first, otherPayload, "stable-key", "stable-team"), otherPayload)
			if late == nil || hit {
				t.Fatal("expected delayed candidate")
			}
			if _, err := second.cacheStatusContext(context.Background(), second.config.Load(), true); err != nil {
				t.Fatal(err)
			}
			storesBefore := first.exactCache.Load().counters.Stores
			populateCache(t, late, `{"data":[{"embedding":[0.25]}]}`, nil)
			if first.exactCache.Load().counters.Stores != storesBefore {
				t.Fatal("obsolete generation counted a publication")
			}
			if _, hit = prepareCache(t, second, cacheRequest(second, otherPayload, "stable-key", "stable-team"), otherPayload); hit {
				t.Fatal("late writer resurrected purged content")
			}
			fresh, _ := prepare(first)
			populateCache(t, fresh, `{"data":[{"embedding":[0.5]}]}`, nil)
			// Deployment key rotation must separate cryptographic and generation state.
			t.Setenv("REVIEW_SHARED_CACHE_KEY", keyB)
			rotated := newReplica(backend)
			rotatedCandidate, hit := prepare(rotated)
			if rotatedCandidate == nil || hit {
				t.Fatal("rotated key reused old encrypted entry")
			}
			populateCache(t, rotatedCandidate, `{"data":[{"embedding":[0.75]}]}`, nil)
			t.Setenv("REVIEW_SHARED_CACHE_KEY", keyA)
			rollback := newReplica(backend)
			if _, hit = prepare(rollback); hit {
				t.Fatal("restoring the former key resurrected former cache data")
			}
			isolated := backend
			isolated.Namespace += "_other"
			if _, hit = prepare(newReplica(isolated)); hit {
				t.Fatal("namespace changed but another namespace's answer was reused")
			}
		})
	}
}

func TestReviewRemoteCachePostgresAuthorityAndRPMPrecedeSharedHit(t *testing.T) {
	for _, kind := range []string{"redis", "memcached"} {
		t.Run(kind, func(t *testing.T) {
			endpointEnv := "GATEWAY_TEST_REDIS_URL"
			if kind == "memcached" {
				endpointEnv = "GATEWAY_TEST_MEMCACHED_ADDRESS"
			}
			endpoint := os.Getenv(endpointEnv)
			if endpoint == "" {
				t.Skip("set " + endpointEnv + " for real cache/PostgreSQL review")
			}
			db, _ := isolatedPostgresStore(t)
			t.Setenv("REVIEW_PG_CACHE_KEY", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("c", 32))))
			s := cacheFixture(t)
			s.SetStore(db, 0)
			c := s.config.Load()
			c.Features["distributed_exact_cache"], c.Features["team_policy_enforcement"], c.Features["rate_limits"] = true, true, true
			c.CacheBackend = config.CacheBackendConfig{Backend: kind, Namespace: fmt.Sprintf("pg_review_%s_%d", kind, time.Now().UnixNano()),
				KeyEnv: "REVIEW_PG_CACHE_KEY", Timeout: "1s", AllowInsecure: true}
			if kind == "redis" {
				c.CacheBackend.URLEnv = endpointEnv
			} else {
				c.CacheBackend.Addresses = []string{endpoint}
			}
			s.exactCache.Store(newConfiguredExactResponseCache(c))
			defer s.CloseIdleConnections()
			if err := s.ValidateCacheBackend(context.Background()); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			team, err := db.CreateTeam(ctx, "Synthetic shared cache review", "review-cache-team")
			if err != nil {
				t.Fatal(err)
			}
			c.TeamPolicies = []config.TeamPolicy{{Team: team.ID, AllowedModels: []string{"public"}, Scopes: []string{"route:embeddings"}}}
			secret := "synthetic_shared_cache_review_key_with_entropy"
			digest := sha256.Sum256([]byte(secret))
			expiry := time.Now().Add(time.Hour)
			err = db.CreateManagedKey(ctx, store.ManagedKey{ID: "review-shared-key", Alias: "Shared cache review", Kind: "service_account", Principal: "synthetic-review", Team: team.ID,
				AllowedModels: []string{"public"}, Scopes: []string{"route:embeddings"}, ExpiresAt: &expiry}, digest[:], "review-issue-key", 0)
			if err != nil {
				t.Fatal(err)
			}
			c.RatePolicies = []config.RatePolicy{{ID: "review-shared-rpm", Subject: "key", SubjectID: "review-shared-key", RPM: 2}}
			var upstream atomic.Int64
			s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				upstream.Add(1)
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}},
					Body: io.NopCloser(strings.NewReader(`{"data":[{"embedding":[0.125]}]}`)), ContentLength: -1}, nil
			})
			first := cacheRouteCall(s, secret, "review-shared-miss")
			second := cacheRouteCall(s, secret, "review-shared-hit")
			third := cacheRouteCall(s, secret, "review-shared-rpm-denied")
			if first.Code != 200 || second.Code != 200 || second.Header().Get("X-Gateway-Cache") != "hit" || third.Code != 429 || upstream.Load() != 1 {
				t.Fatalf("cache bypassed PostgreSQL RPM: first=%d second=%d third=%d upstream=%d", first.Code, second.Code, third.Code, upstream.Load())
			}
			if err = db.RevokeManagedKey(ctx, "review-shared-key", "review-revoke-key"); err != nil {
				t.Fatal(err)
			}
			if denied := cacheRouteCall(s, secret, "review-revoked-shared-key"); denied.Code != 401 || upstream.Load() != 1 {
				t.Fatal("revocation did not precede cached answer", denied.Code)
			}
			// The revoked digest is now remembered as unknown for a few
			// seconds; forget it so the outage step exercises the lookup.
			s.forgetUnknownKeys()
			db.Close()
			if denied := cacheRouteCall(s, secret, "review-db-down-shared-key"); denied.Code != 503 || upstream.Load() != 1 {
				t.Fatal("database outage returned cached answer", denied.Code)
			}
		})
	}
}
