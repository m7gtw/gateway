package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

type routingVersionsLab struct {
	t      *testing.T
	s      *Server
	cookie string
	csrf   string
	url    string
	canary *canaryUpstream
}

func newRoutingVersionsLab(t *testing.T) *routingVersionsLab {
	t.Helper()
	db, databaseURL := isolatedPostgresStore(t)
	stable, canary := newCanaryUpstream(t, "stable"), newCanaryUpstream(t, "canary")
	s, cookie := adminFixture(t)
	t.Setenv("TEST_ROUTING_VERSIONS_DATABASE_URL", databaseURL)
	s.base.Storage.DatabaseURLEnv = "TEST_ROUTING_VERSIONS_DATABASE_URL"
	for _, flag := range []string{"admin_model_editor", "routing_versions", "canary_routing", "canary_auto_rollback"} {
		s.base.Features[flag] = true
	}
	s.base.Providers[0].BaseURL = stable.server.URL + "/v1"
	s.base.Providers = append(s.base.Providers, config.Provider{ID: "canary", Protocol: "openai", BaseURL: canary.server.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"})
	s.base.Models[0].Capabilities = []string{"chat"}
	s.base.Models[0].Targets = []config.Target{{Provider: "a", Model: "upstream-model"}, {Provider: "canary", Model: "upstream-model"}}
	addTestTextPrices(s.base, "canary", "upstream-model")
	s.SetStore(db, 0)
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	return &routingVersionsLab{t: t, s: s, cookie: cookie, csrf: strings.Split(cookie, ".")[1], url: databaseURL, canary: canary}
}

func (l *routingVersionsLab) save(percent int) {
	l.t.Helper()
	model := l.s.config.Load().Models[0]
	model.Canary = &config.CanaryPolicy{Target: 1, Percent: percent, Sticky: "request", AutoRollback: &config.CanaryAutoRollback{MinRequests: 5, MaxErrorRate: 0.5}}
	body, _ := json.Marshal(map[string]any{"version": l.s.version.Load(), "model": model})
	if got := adminProviderRequest(l.s, "PUT", "/api/v1/admin/models/public", l.cookie, l.csrf, string(body)); got.Code != 200 {
		l.t.Fatalf("save %d %s", got.Code, got.Body.String())
	}
}

func (l *routingVersionsLab) versions() []store.RoutingVersion {
	l.t.Helper()
	got := adminGet(l.s, "/api/v1/admin/models/public/routing-versions", l.cookie)
	var out struct {
		Items []store.RoutingVersion `json:"items"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
		l.t.Fatalf("versions %d %s", got.Code, got.Body.String())
	}
	return out.Items
}

func percentOf(t *testing.T, v store.RoutingVersion) int {
	var m config.Model
	if err := json.Unmarshal(v.Body, &m); err != nil {
		t.Fatal(err)
	}
	if m.Canary == nil {
		return -1
	}
	return m.Canary.Percent
}

// Every save is a version, the replaced YAML alias the baseline; a
// rollback is a new audited save of an earlier body, refused on a stale
// configuration version and with the flag off.
func TestRoutingVersionsSaveListAndRollbackPostgres(t *testing.T) {
	l := newRoutingVersionsLab(t)
	l.save(50)
	l.save(100)
	items := l.versions()
	if len(items) != 3 || items[0].Source != "save" || items[2].Source != "baseline" || percentOf(t, items[0]) != 100 || percentOf(t, items[1]) != 50 || percentOf(t, items[2]) != -1 {
		t.Fatalf("versions %+v", items)
	}
	stale := l.s.version.Load() - 1
	if got := adminProviderRequest(l.s, "POST", "/api/v1/admin/models/public/routing-versions/2/rollback", l.cookie, l.csrf, fmt.Sprintf(`{"version":%d}`, stale)); got.Code != 409 {
		t.Fatalf("stale rollback %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(l.s, "POST", "/api/v1/admin/models/public/routing-versions/9/rollback", l.cookie, l.csrf, fmt.Sprintf(`{"version":%d}`, l.s.version.Load())); got.Code != 404 {
		t.Fatalf("missing version %d", got.Code)
	}
	if got := adminProviderRequest(l.s, "POST", "/api/v1/admin/models/public/routing-versions/2/rollback", l.cookie, "wrong-csrf", fmt.Sprintf(`{"version":%d}`, l.s.version.Load())); got.Code != 403 {
		t.Fatalf("rollback without CSRF %d", got.Code)
	}
	got := adminProviderRequest(l.s, "POST", "/api/v1/admin/models/public/routing-versions/2/rollback", l.cookie, l.csrf, fmt.Sprintf(`{"version":%d}`, l.s.version.Load()))
	if got.Code != 200 {
		t.Fatalf("rollback %d %s", got.Code, got.Body.String())
	}
	if p := l.s.config.Load().Models[0].Canary; p == nil || p.Percent != 50 {
		t.Fatalf("live model after rollback %+v", p)
	}
	items = l.versions()
	if len(items) != 4 || items[0].Source != "rollback" || items[0].RolledBackFrom == nil || *items[0].RolledBackFrom != 2 || percentOf(t, items[0]) != 50 {
		t.Fatalf("after rollback %+v", items[0])
	}
	conn, err := pgx.Connect(context.Background(), l.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var audited int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_control_audit WHERE action='model.rollback' AND target_id='public'`).Scan(&audited); err != nil || audited != 1 {
		t.Fatalf("audit %d %v", audited, err)
	}
	if controlRoutePermissions["POST /api/admin/models/{id}/routing-versions/{version}/rollback"] != "models:manage" || controlRoutePermissions["GET /api/admin/models/{id}/routing-versions"] != "models:read" {
		t.Fatal("route permissions")
	}
	if _, owned := fileOwnedRoutes["POST /api/admin/models/{id}/routing-versions/{version}/rollback"]; !owned {
		t.Fatal("GitOps ownership")
	}
	editLiveConfig(l.s, func(cfg *liveConfig) { cfg.Features["routing_versions"] = false })
	if got := adminGet(l.s, "/api/v1/admin/models/public/routing-versions", l.cookie); got.Code != 404 {
		t.Fatalf("flag off %d", got.Code)
	}
}

// The automatic rollback writes percent 0 as an audited routing version,
// so every replica and the console follow it.
func TestCanaryAutoRollbackIsStoredAsAVersionPostgres(t *testing.T) {
	l := newRoutingVersionsLab(t)
	l.save(100)
	l.canary.status.Store(500)
	// Each request tries the canary first and falls back to stable.
	for i := 0; i < 6; i++ {
		if got := retryCall(l.s, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 {
			t.Fatalf("chat %d %s", got.Code, got.Body.String())
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if p := l.s.config.Load().Models[0].Canary; p != nil && p.Percent == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("rollback not stored: %+v canary hits %d", l.s.canaryStatuses(l.s.config.Load()), l.canary.hits.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
	items := l.versions()
	if items[0].Source != "auto_rollback" || items[0].Actor != "system:canary_auto_rollback" || percentOf(t, items[0]) != 0 {
		t.Fatalf("stored rollback %+v", items[0])
	}
	if l.canary.hits.Load() != 5 {
		t.Fatalf("canary kept receiving traffic: %d", l.canary.hits.Load())
	}
}
