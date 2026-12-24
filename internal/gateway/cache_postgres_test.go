package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func cacheRouteCall(s *Server, token, id string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"public","input":"synthetic-private-input"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-Gateway-Cache", "allow")
	r.Header.Set("X-Request-Id", id)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}
func TestExactCacheManagedKeysTeamsRevocationFailureAndPaidUsagePostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	s := cacheFixture(t)
	s.SetStore(db, 0)
	c := s.config.Load()
	c.Features["usage_analytics"], c.Features["usage_valuation"], c.Features["team_policy_enforcement"] = true, true, true
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	teamOne, err := db.CreateTeam(ctx, "Synthetic cache one", "create-cache-team-one")
	if err != nil {
		t.Fatal(err)
	}
	teamTwo, err := db.CreateTeam(ctx, "Synthetic cache two", "create-cache-team-two")
	if err != nil {
		t.Fatal(err)
	}
	c.TeamPolicies = []config.TeamPolicy{{Team: teamOne.ID, AllowedModels: []string{"public"}, Scopes: []string{"route:embeddings"}}, {Team: teamTwo.ID, AllowedModels: []string{"public"}, Scopes: []string{"route:embeddings"}}}
	secrets := []string{"synthetic_cache_key_one_with_entropy", "synthetic_cache_key_two_with_entropy", "synthetic_cache_key_three_with_entropy"}
	for i, team := range []string{teamOne.ID, teamOne.ID, teamTwo.ID} {
		digest := sha256.Sum256([]byte(secrets[i]))
		expiry := time.Now().Add(time.Hour)
		err = db.CreateManagedKey(ctx, store.ManagedKey{ID: fmt.Sprintf("cache-key-%d", i), Alias: "Synthetic cache", Kind: "service_account", Principal: "synthetic-app", Team: team, AllowedModels: []string{"public"}, Scopes: []string{"route:embeddings"}, ExpiresAt: &expiry}, digest[:], "issue-cache-key", 0)
		if err != nil {
			t.Fatal(err)
		}
	}
	var calls atomic.Int64
	s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[{"embedding":[0.1]}],"usage":{"prompt_tokens":10,"completion_tokens":0}}`)), ContentLength: -1}, nil
	})
	for i, secret := range secrets {
		first := cacheRouteCall(s, secret, fmt.Sprintf("cache-miss-%d", i))
		hit := cacheRouteCall(s, secret, fmt.Sprintf("cache-hit-%d", i))
		if first.Code != 200 || first.Header().Get("X-Gateway-Cache") != "miss" || hit.Header().Get("X-Gateway-Cache") != "hit" {
			t.Fatalf("key/team isolation %d status=%d/%d", i, first.Code, hit.Code)
		}
	}
	if calls.Load() != 3 {
		t.Fatalf("keys shared provider response: calls=%d", calls.Load())
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var input *int64
	var reason, state string
	var zeroCost bool
	if err = conn.QueryRow(ctx, `SELECT e.input_tokens,v.reason,v.state,coalesce(v.amount_usd=0,false) FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE request_id='cache-hit-0'`).Scan(&input, &reason, &state, &zeroCost); err != nil {
		t.Fatal(err)
	}
	if input != nil || reason != "cache_hit" || state != "known" || !zeroCost {
		t.Fatalf("hit repeated provider consumption input=%v reason=%s state=%s zero_cost=%t", input, reason, state, zeroCost)
	}
	// A permission change must deny before cache lookup even if a response exists.
	c.TeamPolicies[0].AllowedModels = []string{"other"}
	if got := cacheRouteCall(s, secrets[0], "denied-cached-team"); got.Code != 403 {
		t.Fatalf("policy bypass=%d", got.Code)
	}
	c.TeamPolicies[0].AllowedModels = []string{"public"}
	if err = db.RevokeManagedKey(ctx, "cache-key-0", "revoke-cached-key"); err != nil {
		t.Fatal(err)
	}
	if got := cacheRouteCall(s, secrets[0], "revoked-cached-key"); got.Code != 401 {
		t.Fatalf("revoked key used cache=%d", got.Code)
	}
	// Remaining key still authenticates through PostgreSQL, then fails closed if it disappears.
	if got := cacheRouteCall(s, secrets[1], "remaining-live-key"); got.Code != 200 {
		t.Fatal(got.Code)
	}
	db.Close()
	if got := cacheRouteCall(s, secrets[1], "db-down-cached-key"); got.Code != 503 {
		t.Fatalf("DB failure used cache=%d", got.Code)
	}
}

func TestExactCacheHitsStillConsumeRPMPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s := cacheFixture(t)
	s.SetStore(db, 0)
	c := s.config.Load()
	c.Features["rate_limits"] = true
	c.RatePolicies = []config.RatePolicy{{ID: "cache-rpm", Subject: "key", SubjectID: "test", RPM: 2}}
	var calls atomic.Int64
	s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[]}`)), ContentLength: -1}, nil
	})
	first := cacheRouteCall(s, testToken, "rpm-cache-miss")
	second := cacheRouteCall(s, testToken, "rpm-cache-hit")
	third := cacheRouteCall(s, testToken, "rpm-cache-denied")
	if first.Code != 200 || second.Header().Get("X-Gateway-Cache") != "hit" || third.Code != 429 || calls.Load() != 1 {
		t.Fatalf("RPM bypass first=%d second=%d third=%d calls=%d", first.Code, second.Code, third.Code, calls.Load())
	}
}

func TestExactCacheModelPolicyRoundTripPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	c := s.config.Load()
	c.Features["exact_cache"] = true
	c.Features["admin_model_editor"] = true
	c.Models[0].Capabilities = []string{"embeddings"}
	t.Setenv("TEST_CACHE_DATABASE_URL", url)
	c.Storage.DatabaseURLEnv = "TEST_CACHE_DATABASE_URL"
	s.SetStore(db, 0)
	model := c.Models[0]
	model.Cache = &config.ExactCachePolicy{Enabled: true, TTL: "45s"}
	body, _ := json.Marshal(map[string]any{"version": 0, "model": model})
	got := adminProviderRequest(s, "PUT", "/api/v1/admin/models/public", cookie, strings.Split(cookie, ".")[1], string(body))
	if got.Code != 200 {
		t.Fatalf("policy API=%d %s", got.Code, got.Body.String())
	}
	replica := New(c, s.log)
	replica.SetStore(db, 0)
	if err := replica.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	if policy := replica.config.Load().Models[0].Cache; policy == nil || !policy.Enabled || policy.TTL != "45s" {
		t.Fatalf("replica lost policy %+v", policy)
	}
	read := adminProviderRequest(s, "GET", "/api/v1/admin/config", cookie, "", "")
	if !strings.Contains(read.Body.String(), `"ttl":"45s"`) {
		t.Fatal("API omitted cache policy")
	}
}
