package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

// A run that switches twice (up after a repeated failure, back down after a
// fix) is recorded turn by turn, and the Auto-router usage report shows its
// cost against the baseline and the provider's prompt-cache hit rate by
// whether the router kept, switched or went back to a model.
func TestTrajectoryUsageReportPostgres(t *testing.T) {
	up := &trajectoryUpstream{}
	upstream := httptest.NewServer(up)
	t.Cleanup(upstream.Close)
	s, _, admin := ownershipFixture(t, upstream.URL+"/v1")
	csrf := strings.Split(admin, ".")[1]
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	for _, f := range []string{"auto_routing", "tool_aware_routing", "manual_price_catalog", "anthropic_messages", "session_tracking"} {
		c.Features[f] = true
	}
	surfaces := []string{"chat", "messages"}
	c.Models = append(c.Models,
		config.Model{ID: "small", Capabilities: surfaces, Targets: []config.Target{{Provider: "a", Model: "small-upstream"}}},
		config.Model{ID: "big", Capabilities: surfaces, Targets: []config.Target{{Provider: "a", Model: "big-upstream"}}},
		config.Model{ID: "agent", Capabilities: surfaces, AutoRoute: &config.AutoRoute{Strategy: "trajectory", Default: "small", Tiers: map[string]string{"simple": "small", "complex": "big"}}})
	// small costs 1/2 per million tokens, big 10/30.
	c.PriceBook = []config.ManualPrice{
		{ProviderID: "a", ModelID: "small-upstream", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"},
		{ProviderID: "a", ModelID: "big-upstream", InputPerMillion: "10", OutputPerMillion: "30", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"},
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	var team struct{ ID string }
	json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Agents"}`).Body.Bytes(), &team)
	k := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"agent","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["small","big","agent"],"scopes":["route:chat","route:messages"]}`)
	var key struct {
		Secret string
		Key    struct{ ID string }
		ID     string
	}
	json.Unmarshal(k.Body.Bytes(), &key)
	keyID := key.ID
	if keyID == "" {
		keyID = key.Key.ID
	}
	if k.Code != 201 || key.Secret == "" {
		t.Fatal(k.Code, k.Body.String())
	}
	// The provider reads its cache when the model is the one of the turn
	// before, as a per-model prompt cache does.
	previous := ""
	for i, turn := range []struct {
		steps []toolStep
		route string
	}{
		{[]toolStep{stepRead}, "default"},
		{[]toolStep{stepFail, stepFail}, "complex"},
		{edits(3), "complex"},
		{edits(4), "complex"},
		{edits(5), "simple"},
	} {
		want := map[string]string{"default": "small", "simple": "small", "complex": "big"}[turn.route]
		up.cached.Store(0)
		if previous == want {
			up.cached.Store(80)
		}
		previous = want
		got := agentSend(s, key.Secret, "messages", "run-77", false, turn.steps)
		if got.Code != 200 || got.Header().Get("X-Gateway-Auto-Route") != turn.route {
			t.Fatalf("turn %d: %d %v %s", i+1, got.Code, got.Header(), got.Body.String())
		}
	}
	now := time.Now().UTC()
	window := "?from=" + now.Add(-time.Hour).Format(time.RFC3339) + "&to=" + now.Add(time.Minute).Format(time.RFC3339)
	var usage struct {
		Routers []routerUsage `json:"routers"`
	}
	var got *httptest.ResponseRecorder
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		got = adminGet(s, "/api/v1/admin/keys/"+keyID+"/auto-route-usage"+window, admin)
		usage.Routers = nil
		json.Unmarshal(got.Body.Bytes(), &usage)
		if len(usage.Routers) == 1 && usage.Routers[0].Turns == 5 {
			break
		}
	}
	if got.Code != 200 || len(usage.Routers) != 1 {
		t.Fatal(got.Code, got.Body.String())
	}
	u := usage.Routers[0]
	// Five turns of 100 in and 5 out: two on small, three on big; the
	// baseline is big for all five.
	actual := 2*(100*1+5*2)/1e6 + 3*(100*10+5*30)/1e6
	baseline := 5 * (100*10 + 5*30) / 1e6
	if u.AutoRoute != "agent" || u.Turns != 5 || u.Sessions != 1 || u.PricedTurns != 5 || !near(u.ActualUSD, actual) || !near(u.BaselineUSD, baseline) || !near(u.SavedUSD, baseline-actual) {
		t.Fatalf("cost against baseline %+v", u)
	}
	// Kept twice (both read the cache), a first visit to each model (no
	// read) and one return to small (no read: its cache was left behind).
	if u.SameModel.Turns != 2 || u.SameModel.Hits != 2 || u.FirstVisit.Turns != 2 || u.FirstVisit.Hits != 0 || u.ReturnVisit.Turns != 1 || u.ReturnVisit.Hits != 0 || u.CacheTurns != 5 {
		t.Fatalf("cache by kept, switched and back %+v", u)
	}
	// The ledger rows carry the decision beside auto_route.
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	rows, err := conn.Query(context.Background(), `SELECT model,auto_route,auto_route_baseline,auto_route_choice,auto_route_reason,auto_route_transition,session_id,request_id FROM gateway_usage_events WHERE key_id=$1 ORDER BY occurred_at,id`, keyID)
	if err != nil {
		t.Fatal(err)
	}
	var recorded []string
	var lastRequest string
	for rows.Next() {
		var model, route, base, choice, reason, transition, session string
		if err := rows.Scan(&model, &route, &base, &choice, &reason, &transition, &session, &lastRequest); err != nil {
			t.Fatal(err)
		}
		if route != "agent" || base != "big" || session != "run-77" {
			t.Fatal(route, base, session)
		}
		recorded = append(recorded, strings.Join([]string{model, choice, reason, transition}, " "))
	}
	rows.Close()
	want := []string{"small default default first", "big complex override switched", "big complex hold kept", "big complex hold kept", "small simple signals back"}
	if strings.Join(recorded, "|") != strings.Join(want, "|") {
		t.Fatalf("ledger rows %q", recorded)
	}
	// The request journey shows them.
	if lastRequest != "" {
		journey := adminGet(s, "/api/v1/admin/requests/"+lastRequest+"/journey", admin)
		if journey.Code == 200 && (!strings.Contains(journey.Body.String(), "auto_route_choice") || !strings.Contains(journey.Body.String(), "auto_route_transition")) {
			t.Fatal("journey lacks the decision", journey.Body.String())
		}
	}
	metrics := call(s, "GET", "/metrics", "", "").Body.String()
	for _, line := range []string{
		`gateway_auto_route_cache_turns_total{alias="agent",transition="kept",cache="hit"} 2`,
		`gateway_auto_route_cache_turns_total{alias="agent",transition="back",cache="miss"} 1`,
		`gateway_auto_route_cost_usd_total{alias="agent",transition="back",kind="baseline"} 0.00115`,
		`gateway_auto_route_cost_usd_total{alias="agent",transition="back",kind="actual"} 0.00011`,
		`gateway_auto_route_switches_total{alias="agent",direction="down"} 1`,
	} {
		if !strings.Contains(metrics, line) {
			t.Errorf("metrics lack %s", line)
		}
	}
}

// The hold travels through the real routing state tables: written by one
// replica, it holds on a second one and on a process started afterwards.
func TestTrajectoryHoldSharedPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	replica := func() (*Server, *trajectoryUpstream) {
		s, up := trajectoryFixture(t, nil)
		next, err := cloneConfig(s.config.Load())
		if err != nil {
			t.Fatal(err)
		}
		next.Features["shared_routing_state"] = true
		next.RoutingState = config.RoutingStateConfig{Timeout: "2s", ReplicaTTL: "30s"}
		s.config.Store(next)
		s.SetStore(db, 0)
		s.routingSecretState.once.Do(func() {
			s.routingSecretState.key, s.routingSecretState.source = []byte("trajectory-shared-deployment-pin-key-0"), "provider_encryption_key"
		})
		return s, up
	}
	one, _ := replica()
	two, upTwo := replica()
	if got := agentSend(one, testToken, "chat", "pg-run", false, []toolStep{stepFail, stepFail}); got.Header().Get("X-Gateway-Auto-Route") != "complex" {
		t.Fatal(got.Code, got.Header(), got.Body.String())
	}
	syncBoth(t, one, two)
	if got := agentSend(two, testToken, "chat", "pg-run", false, edits(3)); got.Header().Get("X-Gateway-Auto-Route-Reason") != "hold" || upTwo.last() != "big-upstream" {
		t.Fatal("the second replica did not hold", got.Header())
	}
	two.syncRoutingState(context.Background())
	three, upThree := replica()
	three.syncRoutingState(context.Background())
	if got := agentSend(three, testToken, "chat", "pg-run", false, edits(4)); got.Header().Get("X-Gateway-Auto-Route-Reason") != "hold" || upThree.last() != "big-upstream" {
		t.Fatal("a process started later did not hold", got.Header())
	}
	// Nothing in the row names the session, the key or a model.
	conn, err := pgx.Connect(context.Background(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var dump string
	if err := conn.QueryRow(context.Background(), `SELECT coalesce(string_agg(id||' '||alias||' '||target, E'\n'),'') FROM gateway_routing_affinity`).Scan(&dump); err != nil {
		t.Fatal(err)
	}
	if dump == "" || strings.Contains(dump, "pg-run") || strings.Contains(dump, "big") || !strings.Contains(dump, " agent ") {
		t.Fatal(dump)
	}
}
