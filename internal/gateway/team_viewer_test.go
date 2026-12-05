package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestTeamViewerIsolatedReadsWithPostgres(t *testing.T) {
	for _, role := range []string{"team_viewer", "user"} {
		t.Run(role, func(t *testing.T) { testScopedReadIsolation(t, role) })
	}
}

func testScopedReadIsolation(t *testing.T, role string) {
	db, _ := isolatedPostgresStore(t)
	s, bootstrap := adminFixture(t)
	s.SetStore(db, 0)
	for _, feature := range []string{"console_users", "team_scoped_console", "team_management", "identity_management", "request_log_export", "request_log_status_code", "granular_rbac"} {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[feature] = true })
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["manual_price_catalog"] = true })
	s.config.Load().PriceBook = []config.ManualPrice{{ProviderID: "example", ModelID: "private-model", InputPerMillion: "1.25", OutputPerMillion: "2.50", EffectiveFrom: "2026-10-23T00:00:00Z", SourceURL: "https://example.org/pricing"}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.EnsureDeclaredTeams(ctx, s.config.Load().Keys); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(bootstrap, ".")[1]
	createTeam := func(name string) string {
		t.Helper()
		w := adminProviderRequest(s, "POST", "/api/admin/teams", bootstrap, csrf, `{"name":"`+name+`"}`)
		if w.Code != 201 {
			t.Fatalf("team create: %d %s", w.Code, w.Body.String())
		}
		var result struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result.ID
	}
	one, two := createTeam("Isolated One"), createTeam("Isolated Two")
	for _, id := range []string{one, two} {
		digest := sha256.Sum256([]byte(id))
		if err := db.CreateManagedKey(ctx, store.ManagedKey{ID: "key_" + id, Alias: "key_" + id, Kind: "virtual", Principal: id, Team: id, AllowedModels: []string{"public"}, Scopes: []string{"route:models"}}, digest[:], "test-key", 0); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	for i, id := range []string{one, two} {
		status := 200
		if i == 0 {
			status = 429
		}
		if err := db.Record(ctx, store.UsageEvent{At: now.Add(time.Duration(i) * time.Millisecond), RequestID: "same-request", TraceID: strings.Repeat("a", 32), Principal: id, KeyID: "key_" + id, Team: id, Operation: "chat", Model: "public", Provider: "example", Status: status, DurationMS: 3}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Record(ctx, store.UsageEvent{At: now, RequestID: "foreign-request", TraceID: strings.Repeat("b", 32), Principal: two, KeyID: "key_" + two, Team: two, Operation: "chat", Model: "public", Provider: "example", Status: 200, DurationMS: 4}); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"name":"Missing scope","role":"` + role + `"}`,
		`{"name":"Duplicate scope","role":"` + role + `","team_ids":["` + one + `","` + one + `"]}`,
		`{"name":"Unknown scope","role":"` + role + `","team_ids":["missing-team"]}`,
		`{"name":"Global with scope","role":"viewer","team_ids":["` + one + `"]}`,
	} {
		if got := adminProviderRequest(s, "POST", "/api/admin/users", bootstrap, csrf, body); got.Code != 400 {
			t.Fatalf("invalid membership accepted: %d %s", got.Code, got.Body.String())
		}
	}
	create := adminProviderRequest(s, "POST", "/api/admin/users", bootstrap, csrf, `{"name":"Team Reader","role":"`+role+`","team_ids":["`+one+`"]}`)
	if create.Code != 201 {
		t.Fatalf("viewer create: %d %s", create.Code, create.Body.String())
	}
	var created struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(create.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	login := adminProviderRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+created.Secret+`"}`)
	if login.Code != 200 {
		t.Fatalf("viewer login: %d %s", login.Code, login.Body.String())
	}
	cookie := login.Result().Cookies()[0].String()
	if got := adminGet(s, "/api/v1/admin/config", cookie); got.Code != 200 || strings.Contains(got.Body.String(), "example.org") || strings.Contains(got.Body.String(), "private-model") || !strings.Contains(got.Body.String(), one) || strings.Contains(got.Body.String(), two) {
		t.Fatalf("config scope: %d %s", got.Code, got.Body.String())
	}
	for _, path := range []string{"/api/admin/teams", "/api/admin/keys"} {
		got := adminGet(s, path, cookie)
		if got.Code != 200 || !strings.Contains(got.Body.String(), one) || strings.Contains(got.Body.String(), two) {
			t.Fatalf("%s scope: %d %s", path, got.Code, got.Body.String())
		}
	}
	for _, path := range []string{"/api/admin/analytics", "/api/admin/logs", "/api/admin/logs/export"} {
		got := adminGet(s, path, cookie)
		if got.Code != 200 || !strings.Contains(got.Body.String(), one) || strings.Contains(got.Body.String(), two) {
			t.Fatalf("%s scope: %d %s", path, got.Code, got.Body.String())
		}
		if got := adminGet(s, path+"?team="+two, cookie); got.Code != 403 {
			t.Fatalf("%s foreign team: %d", path, got.Code)
		}
	}
	for _, path := range []string{"/api/admin/logs?status_code=429", "/api/admin/logs/export?status_code=429"} {
		got := adminGet(s, path, cookie)
		if got.Code != 200 || !strings.Contains(got.Body.String(), one) || strings.Contains(got.Body.String(), two) {
			t.Fatalf("exact status scope %s: %d %s", path, got.Code, got.Body.String())
		}
	}
	if got := adminGet(s, "/api/admin/requests/same-request", cookie); got.Code != 200 || !strings.Contains(got.Body.String(), one) || strings.Contains(got.Body.String(), two) {
		t.Fatalf("duplicate request ID: %d %s", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/admin/requests/foreign-request", cookie); got.Code != 404 {
		t.Fatalf("foreign request ID: %d", got.Code)
	}
	multi := adminProviderRequest(s, "POST", "/api/admin/users", bootstrap, csrf, `{"name":"Two Team Reader","role":"`+role+`","team_ids":["`+one+`","`+two+`"]}`)
	if multi.Code != 201 {
		t.Fatalf("multi viewer create: %d %s", multi.Code, multi.Body.String())
	}
	var multiCreated struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(multi.Body.Bytes(), &multiCreated); err != nil {
		t.Fatal(err)
	}
	multiLogin := adminProviderRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+multiCreated.Secret+`"}`)
	if multiLogin.Code != 200 {
		t.Fatalf("multi viewer login: %d %s", multiLogin.Code, multiLogin.Body.String())
	}
	multiCookie := multiLogin.Result().Cookies()[0].String()
	if got := adminGet(s, "/api/admin/analytics?team="+two, multiCookie); got.Code != 200 || !strings.Contains(got.Body.String(), `"by_key":[{"name":"key_`+two+`"`) || strings.Contains(got.Body.String(), "key_"+one) {
		t.Fatalf("second membership analytics: %d %s", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/admin/requests/foreign-request", multiCookie); got.Code != 200 {
		t.Fatalf("second membership request: %d", got.Code)
	}
	if got := adminGet(s, "/api/admin/keys", multiCookie); got.Code != 200 || !strings.Contains(got.Body.String(), one) || !strings.Contains(got.Body.String(), two) {
		t.Fatalf("multi team keys: %d %s", got.Code, got.Body.String())
	}
	for _, path := range []string{"/api/admin/users", "/api/admin/catalog/models", "/api/admin/audit", "/api/admin/audit/export", "/api/admin/rate-policies/status"} {
		if got := adminGet(s, path, cookie); got.Code != 403 {
			t.Fatalf("%s forbidden: %d", path, got.Code)
		}
	}
	viewerCSRF := strings.Split(cookie, ".")[2]
	if got := adminProviderRequest(s, "POST", "/api/admin/teams", cookie, viewerCSRF, `{"name":"Denied"}`); got.Code != 403 {
		t.Fatalf("write forbidden: %d", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["team_scoped_console"] = false })
	if got := adminGet(s, "/api/admin/session", cookie); got.Code != 401 {
		t.Fatalf("flag disabled session: %d", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["team_scoped_console"] = true })
	if err := db.DeleteTeam(ctx, one, "team-delete"); err != nil {
		t.Fatal(err)
	}
	if got := adminGet(s, "/api/admin/session", cookie); got.Code != 401 {
		t.Fatalf("deleted last membership: %d", got.Code)
	}
	if got := adminGet(s, "/api/admin/session", multiCookie); got.Code != 200 || strings.Contains(got.Body.String(), one) || !strings.Contains(got.Body.String(), two) {
		t.Fatalf("remaining membership: %d %s", got.Code, got.Body.String())
	}
}
