package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
)

// end to end: the three savings drivers are recorded on the usage
// event and read back through the key reports, at manual prices.
func TestKeySavingsReportsPostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		// 1000 prompt tokens, 800 of them read from the provider's cache.
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "c1", "object": "chat.completion", "created": 1, "model": body["model"], "choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}}, "usage": map[string]any{"prompt_tokens": 1000, "completion_tokens": 100, "prompt_tokens_details": map[string]int{"cached_tokens": 800}}})
	}))
	t.Cleanup(upstream.Close)
	s, _, admin := ownershipFixture(t, upstream.URL+"/v1")
	csrf := strings.Split(admin, ".")[1]
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	for _, f := range []string{"auto_routing", "semantic_cache", "manual_price_catalog"} {
		c.Features[f] = true
	}
	c.Models = append(c.Models,
		config.Model{ID: "premium", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "premium-model"}}},
		config.Model{ID: "auto", Capabilities: []string{"chat"}, AutoRoute: &config.AutoRoute{Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public", "medium": "public", "complex": "premium", "reasoning": "premium"}}})
	c.Models[0].SemanticCache = &config.SemanticCachePolicy{Enabled: true, TTL: "1h"}
	// public costs 1/2 per million, premium 10/30; public's cache reads 0.1.
	c.PriceBook = []config.ManualPrice{
		{ProviderID: "a", ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"},
		{ProviderID: "a", ModelID: "premium-model", InputPerMillion: "10", OutputPerMillion: "30", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"},
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	var team struct{ ID string }
	json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Savers"}`).Body.Bytes(), &team)
	k := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"saver","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["public","premium","auto"],"scopes":["route:chat"]}`)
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
	if k.Code != 201 || key.Secret == "" || keyID == "" {
		t.Fatal(k.Code, k.Body.String())
	}
	chat := func(model, text string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"`+model+`","messages":[{"role":"user","content":"`+text+`"}]}`))
		r.Header.Set("Authorization", "Bearer "+key.Secret)
		r.Header.Set(corekit.SessionHeader, "conv-9")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		return w
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["session_tracking"] = true })
	chat("public", "hello there")
	// The answer is stored off the request path; wait for it.
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	for rows, deadline := 0, time.Now().Add(3*time.Second); rows == 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		_ = conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_semantic_cache`).Scan(&rows)
	}
	if w := chat("public", "hello there"); w.Header().Get("X-Gateway-Cache-Kind") != "exact" {
		t.Fatal("no cache hit", w.Header())
	}
	if w := chat("auto", "hi"); w.Header().Get("X-Gateway-Auto-Route") == "" {
		t.Fatal("not auto-routed", w.Header())
	}
	chat("auto", "hi again")

	now := time.Now().UTC()
	window := "?from=" + now.Add(-time.Hour).Format(time.RFC3339) + "&to=" + now.Add(time.Minute).Format(time.RFC3339)
	var savings keySavings
	var got *httptest.ResponseRecorder
	// Usage is recorded after the response; wait for the four events.
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		got = adminGet(s, "/api/v1/admin/keys/"+keyID+"/savings"+window, admin)
		savings = keySavings{}
		json.Unmarshal(got.Body.Bytes(), &savings)
		if savings.AutoRouter.Requests == 2 && savings.GatewayCache.Requests == 1 {
			break
		}
	}
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	// The hit avoided 1000 in and 100 out at 1/2: 0.0012.
	if savings.GatewayCache.Requests != 1 || savings.GatewayCache.Tokens != 1100 || !near(savings.GatewayCache.SavedUSD, 0.0012) {
		t.Fatalf("gateway cache %+v", savings.GatewayCache)
	}
	// Three upstream calls each read 800 cached tokens. public has no
	// published cache-read price, so they count tokens and stay unpriced.
	if savings.PromptCaching.Requests != 3 || savings.PromptCaching.Tokens != 2400 || savings.PromptCaching.UnpricedRows != 3 || savings.PromptCaching.SavedUSD != 0 {
		t.Fatalf("prompt caching %+v", savings.PromptCaching)
	}
	// Two routed turns to public instead of premium: 2 x (1000 x 9 + 100 x 28) / 1M.
	if savings.AutoRouter.Requests != 2 || !near(savings.AutoRouter.SavedUSD, 0.0236) {
		t.Fatalf("auto router %+v", savings.AutoRouter)
	}
	if len(savings.Days) != 1 || !near(savings.TotalUSD, 0.0248) {
		t.Fatalf("total %+v", savings)
	}

	var usage struct {
		Routers []routerUsage `json:"routers"`
	}
	got = adminGet(s, "/api/v1/admin/keys/"+keyID+"/auto-route-usage"+window, admin)
	json.Unmarshal(got.Body.Bytes(), &usage)
	if got.Code != 200 || len(usage.Routers) != 1 {
		t.Fatal(got.Code, got.Body.String())
	}
	u := usage.Routers[0]
	if u.AutoRoute != "auto" || u.Turns != 2 || u.Sessions != 1 || u.SameModel.Turns != 1 || u.SameModel.Hits != 1 || u.FirstVisit.Turns != 1 || u.Targets[0].Model != "public" {
		t.Fatalf("router usage %+v", u)
	}

	// The gateway-wide panel sums every key and ranks them.
	if adminGet(s, "/api/v1/admin/savings"+window, admin).Code != 404 {
		t.Fatal("cost optimization panel served with the flag off")
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["cost_optimization"] = true })
	var panel struct {
		Total keySavings   `json:"total"`
		Keys  []keySavings `json:"keys"`
	}
	got = adminGet(s, "/api/v1/admin/savings"+window, admin)
	json.Unmarshal(got.Body.Bytes(), &panel)
	if got.Code != 200 || !near(panel.Total.TotalUSD, 0.0248) || panel.Total.AutoRouter.Requests != 2 || len(panel.Keys) != 1 || panel.Keys[0].KeyID != keyID || !near(panel.Keys[0].TotalUSD, 0.0248) || panel.Keys[0].Days != nil {
		t.Fatalf("gateway savings %d %s", got.Code, got.Body.String())
	}
	got = adminGet(s, "/api/v1/admin/savings"+window+"&team=someone-else", admin)
	panel.Keys = nil
	json.Unmarshal(got.Body.Bytes(), &panel)
	if got.Code != 200 || panel.Total.TotalUSD != 0 || len(panel.Keys) != 0 {
		t.Fatalf("team filter %s", got.Body.String())
	}
	if adminGet(s, "/api/v1/admin/savings?from=2026-01-01T00:00:00Z", admin).Code != 400 {
		t.Fatal("half a range accepted")
	}

	// Another team's admin does not see the key; a viewer without
	// analytics:read is refused.
	other := adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Elsewhere"}`)
	var otherTeam struct{ ID string }
	json.Unmarshal(other.Body.Bytes(), &otherTeam)
	_, outsider := namedConsoleUser(t, s, admin, csrf, "team_admin", otherTeam.ID)
	if g := adminGet(s, "/api/v1/admin/keys/"+keyID+"/savings"+window, outsider); g.Code != 404 {
		t.Fatal("foreign key report", g.Code)
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["usage_analytics"] = false })
	if g := adminGet(s, "/api/v1/admin/keys/"+keyID+"/savings"+window, admin); g.Code != 404 {
		t.Fatal("report without usage analytics", g.Code)
	}
}

func near(a, b float64) bool { return a-b < 1e-9 && b-a < 1e-9 }
