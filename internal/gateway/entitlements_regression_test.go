package gateway

import (
	"context"
	"github.com/m7gtw/gateway/internal/config"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// A cache entry stores data, never a reusable plan grant. Each ceiling remains
// live and cumulative, even when a previous request populated an eligible entry.
func TestEntitlementReviewCachedResponseDoesNotOutlivePlanOrAuthorizationPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s := cacheFixture(t)
	s.SetStore(db, 0)
	c := s.config.Load()
	c.Features["plan_entitlements"] = true
	c.Features["team_policy_enforcement"] = true
	c.Keys[0].Team = "platform"
	c.TeamPolicies = []config.TeamPolicy{{Team: "platform", AllowedModels: []string{"public"}, Scopes: []string{"route:embeddings"}}}
	c.PlanEntitlements = config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "cache-plan", Name: "Synthetic cache plan", Rights: []string{"exact_cache"}}}, TeamBindings: []config.TeamPlanBinding{{TeamID: "platform", PlanID: "cache-plan"}}}
	if err := db.EnsureDeclaredTeams(context.Background(), c.Keys); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[]}`)), ContentLength: -1}, nil
	})
	first := cacheRouteCall(s, testToken, "review-plan-miss")
	second := cacheRouteCall(s, testToken, "review-plan-hit")
	if first.Code != 200 || second.Header().Get("X-Gateway-Cache") != "hit" || calls.Load() != 1 {
		t.Fatal("positive cache baseline failed")
	}
	if _, err := db.SetEntitlementPlan(context.Background(), c.PlanEntitlements, config.EntitlementPlan{ID: "cache-plan", Name: "Revoked right", Rights: []string{}}, 0, false, "", "review-revoke-cache-plan"); err != nil {
		t.Fatal(err)
	}
	if got := cacheRouteCall(s, testToken, "review-plan-denied"); got.Code != 403 || calls.Load() != 1 {
		t.Fatalf("revoked plan reused cache: status=%d calls=%d", got.Code, calls.Load())
	}
	if _, err := db.SetEntitlementPlan(context.Background(), c.PlanEntitlements, config.EntitlementPlan{ID: "cache-plan"}, 1, true, "", "review-revert-cache-plan"); err != nil {
		t.Fatal(err)
	}
	if got := cacheRouteCall(s, testToken, "review-plan-restored"); got.Code != 200 || calls.Load() != 1 {
		t.Fatal("restored plan did not regain original eligible entry")
	}
	c.TeamPolicies[0].Scopes = []string{}
	if got := cacheRouteCall(s, testToken, "review-policy-denied"); got.Code != 403 || calls.Load() != 1 {
		t.Fatal("plan granted a missing team-policy scope")
	}
	c.TeamPolicies[0].Scopes = []string{"route:embeddings"}
	c.Keys[0].Scopes = []string{"route:chat"}
	if got := cacheRouteCall(s, testToken, "review-key-scope-denied"); got.Code != 403 || calls.Load() != 1 {
		t.Fatal("plan granted a missing key scope")
	}
	c.Keys[0].Scopes = []string{"route:embeddings"}
	c.Features["embeddings"] = false
	if got := cacheRouteCall(s, testToken, "review-feature-disabled"); got.Code != 404 || calls.Load() != 1 {
		t.Fatal("plan enabled a disabled inference family")
	}
	c.Features["embeddings"] = true
	// Isolate entitlement failure: this YAML key has no other DB-backed policy.
	c.Features["team_policy_enforcement"] = false
	db.Close()
	if got := cacheRouteCall(s, testToken, "review-plan-db-down"); got.Code != 503 || calls.Load() != 1 {
		t.Fatal("cached response bypassed unavailable plan storage")
	}
}
