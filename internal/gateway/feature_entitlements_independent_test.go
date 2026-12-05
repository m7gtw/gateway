package gateway

import (
	"context"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestFeaturePlanIndependentRealtimeRevocationWhileBusyPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	provider := newRTProvider(t)
	s, addr := rtTestServer(t, provider, func(s *Server) {
		c := s.config.Load()
		c.Features["plan_entitlements"] = true
		c.Features["feature_plan_entitlements"] = true
		c.Features["budget_limits"] = false
		c.Features["tpm_limits"] = false
		c.Features["rate_limits"] = false
		c.Keys[0].Team = "platform"
		c.PlanEntitlements = config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "realtime", Name: "Realtime", Rights: []string{"realtime"}}}, TeamBindings: []config.TeamPlanBinding{{TeamID: "platform", PlanID: "realtime"}}}
		s.SetStore(db, 0)
		if e := db.EnsureDeclaredTeams(context.Background(), c.Keys); e != nil {
			t.Fatal(e)
		}
	})
	client, upstream, status := rtConnect(t, addr, provider)
	if client == nil {
		t.Fatal("initial grant denied", status)
	}
	client.send(map[string]any{"type": "response.create", "event_id": "admitted"})
	upstream.expect("response.create")
	base := s.config.Load().EntitlementPolicy()
	plan := config.EntitlementPlan{ID: "realtime", Name: "Revoked", Rights: []string{}}
	if _, e := db.SetEntitlementPlan(context.Background(), base, plan, 0, false, "", "independent-realtime-revoke"); e != nil {
		t.Fatal(e)
	}
	client.send(map[string]any{"type": "response.create", "event_id": "busy-denied"})
	event := client.expect("error")
	detail, _ := event["error"].(map[string]any)
	if detail["code"] != "entitlement_forbidden" {
		t.Fatal("busy request missed current plan", event)
	}
	// A following ordinary frame is an ordering barrier: the refused paid
	// intent must not appear ahead of it at the actual upstream socket.
	client.send(map[string]any{"type": "session.update", "session": map[string]any{}})
	upstream.expect("session.update")
	upstream.send(rtCreated("already-admitted"))
	upstream.send(rtDone("already-admitted", "completed", rtUsageBlock(1, 0, 1, 0, 0)))
	client.expect("response.created")
	client.expect("response.done")
	client.send(map[string]any{"type": "response.create", "event_id": "idle-denied"})
	event = client.expect("error")
	detail, _ = event["error"].(map[string]any)
	if detail["code"] != "entitlement_forbidden" {
		t.Fatal("new response reused handshake grant", event)
	}
	client.send(map[string]any{"type": "session.update", "session": map[string]any{}})
	upstream.expect("session.update")
	plan.Rights = []string{"realtime"}
	if _, e := db.SetEntitlementPlan(context.Background(), base, plan, 1, false, "", "independent-realtime-restore"); e != nil {
		t.Fatal(e)
	}
	client.send(map[string]any{"type": "response.create", "event_id": "restored"})
	upstream.expect("response.create")
	upstream.send(rtCreated("restored"))
	upstream.send(rtDone("restored", "completed", rtUsageBlock(1, 0, 1, 0, 0)))
	client.expect("response.created")
	client.expect("response.done")
}

func TestFeaturePlanIndependentMixedMembershipFiltersAndSubfeaturesPostgres(t *testing.T) {
	f := featurePlanFixture(t)
	ctx := context.Background()
	c := f.server.base
	c.Features["request_log_status_code"] = true
	c.Features["request_log_export"] = true
	f.server.config.Store(c)
	if e := f.server.RefreshControl(ctx); e != nil {
		t.Fatal(e)
	}
	foreign, e := f.db.CreateTeam(ctx, "Unentitled membership", "independent-foreign")
	if e != nil {
		t.Fatal(e)
	}
	base := c.EntitlementPolicy()
	if _, e = f.db.SetTeamEntitlement(ctx, base, config.TeamPlanBinding{TeamID: foreign.ID, PlanID: "denied"}, 0, false, "", "independent-bind-denied"); e != nil {
		t.Fatal(e)
	}
	version := featurePlanGrant(t, f, 0, "usage_analytics", "request_logs")
	for _, row := range []struct{ team, id string }{{"platform", "independent-visible-record"}, {foreign.ID, "independent-unentitled-record"}} {
		if e = f.db.Record(ctx, store.UsageEvent{At: time.Now().Add(-time.Minute), RequestID: row.id, Principal: row.team, KeyID: "synthetic", Team: row.team, Operation: "chat", Model: "public", Provider: "synthetic", Status: 200, DurationMS: 1}); e != nil {
			t.Fatal(e)
		}
	}
	reader := entitlementConsoleUser(t, f, "team_viewer", []string{foreign.ID, "platform"})
	got := adminProviderRequest(f.server, "GET", "/api/v1/admin/logs", reader.Cookie, "", "")
	if got.Code != 200 || !strings.Contains(got.Body.String(), "independent-visible-record") || strings.Contains(got.Body.String(), "independent-unentitled-record") {
		t.Fatal("mixed membership leaked unentitled rows", got.Code, got.Body.String())
	}
	for _, path := range []string{"/api/v1/admin/logs?team=" + foreign.ID, "/api/v1/admin/logs?team=platform&status_code=200", "/api/v1/admin/logs/export?team=platform"} {
		got = adminProviderRequest(f.server, "GET", path, reader.Cookie, "", "")
		if got.Code != 403 {
			t.Fatal("missing subfeature right granted", path, got.Code)
		}
	}
	featurePlanGrant(t, f, version, "usage_analytics", "request_logs", "request_log_status_code", "request_log_export")
	for _, path := range []string{"/api/v1/admin/logs?team=platform&status_code=200", "/api/v1/admin/logs/export?team=platform"} {
		got = adminProviderRequest(f.server, "GET", path, reader.Cookie, "", "")
		if got.Code != 200 || strings.Contains(got.Body.String(), "independent-unentitled-record") {
			t.Fatal("granted scoped subfeature incorrect", path, got.Code)
		}
	}
}

func TestFeaturePlanIndependentTranslatedCanonicalCacheCannotBypassPostgres(t *testing.T) {
	f := featurePlanFixture(t)
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"synthetic","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"controlled"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`))
	}))
	defer provider.Close()
	c := f.server.base
	c.Features["anthropic_messages"] = true
	c.Features["semantic_cache"] = true
	c.Models[0].Capabilities = []string{"chat", "messages"}
	c.Models[0].SemanticCache = &config.SemanticCachePolicy{Enabled: true, TTL: "30s"}
	c.Providers[0].BaseURL = provider.URL
	if e := c.Validate(); e != nil {
		t.Fatal("configuration must be real supported profile", e)
	}
	f.server.config.Store(c)
	if e := f.server.RefreshControl(context.Background()); e != nil {
		t.Fatal(e)
	}
	featurePlanGrant(t, f, 0, "anthropic_messages")
	got := featureInferenceRequest(f.server, "POST", "/v1/messages", testToken, `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"cache policy"}]}`)
	if got.Code != 403 || calls.Load() != 0 {
		t.Fatal("translated canonical cache bypassed feature entitlement", got.Code, calls.Load())
	}
}
