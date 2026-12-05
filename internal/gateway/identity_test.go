package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

type fakeKeyReader struct {
	key *config.Key
	err error
}

func (f fakeKeyReader) LookupManagedKey(_ context.Context, _ []byte) (*config.Key, error) {
	return f.key, f.err
}

func TestManagedKeyRouteScopeIsEnforced(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	s.keyReader = fakeKeyReader{key: &config.Key{ID: "managed", Principal: "app", Team: "team", AllowedModels: []string{"public"}, Scopes: []string{"route:models"}}}
	if got := call(s, "GET", "/v1/models", "gw_managed_example_key_123456789", ""); got.Code != 200 {
		t.Fatalf("models = %d", got.Code)
	}
	if got := call(s, "POST", "/v1/chat/completions", "gw_managed_example_key_123456789", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 403 || !strings.Contains(got.Body.String(), "scope_forbidden") {
		t.Fatalf("chat = %d %s", got.Code, got.Body.String())
	}
	if got := call(s, "GET", "/v1/mcp/servers", "gw_managed_example_key_123456789", ""); got.Code != 403 {
		t.Fatalf("mcp = %d", got.Code)
	}
	s.keyReader = fakeKeyReader{key: &config.Key{ID: "managed", Principal: "app", AllowedModels: []string{"public"}, Scopes: []string{"route:*"}}}
	if got := call(s, "GET", "/v1/mcp/servers", "gw_managed_example_key_123456789", ""); got.Code != 403 {
		t.Fatalf("route wildcard must not grant MCP: %d", got.Code)
	}
}

func TestRouteScopeCatalogCoversCapabilities(t *testing.T) {
	if !routeScopes["route:chat"] || !routeScopes["route:models"] {
		t.Fatal("core route scopes missing")
	}
	for _, op := range operations {
		if !routeScopes["route:"+op.capability] {
			t.Fatalf("missing scope for %s", op.capability)
		}
	}
}

func TestManagedKeyLookupFailureFailsClosed(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	s.keyReader = fakeKeyReader{err: errors.New("database down")}
	if got := call(s, "GET", "/v1/models", "gw_managed_example_key_123456789", ""); got.Code != 503 {
		t.Fatalf("managed key during DB outage = %d", got.Code)
	}
	if got := call(s, "GET", "/v1/models", testToken, ""); got.Code != 200 {
		t.Fatalf("declared key during DB outage = %d", got.Code)
	}
}

func adminWrite(s *Server, path, cookie, csrf, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Cookie", cookie)
	r.Header.Set("X-CSRF-Token", csrf)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func adminDelete(s *Server, path, cookie, csrf string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("DELETE", path, nil)
	r.Header.Set("Cookie", cookie)
	r.Header.Set("X-CSRF-Token", csrf)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestManagedIdentityLifecycleWithPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, url := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["identity_management"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["team_management"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["key_deletion"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["team_deletion"] = true })
	t.Setenv("TEST_IDENTITY_DATABASE_URL", url)
	s.base.Storage.DatabaseURLEnv = "TEST_IDENTITY_DATABASE_URL"
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.config.Load().Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	team := ""
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		conn, err := pgx.Connect(cleanupCtx, url)
		if err != nil {
			t.Errorf("cleanup connection: %v", err)
			return
		}
		defer conn.Close(cleanupCtx)
		for _, query := range []string{
			`DELETE FROM gateway_identity_audit WHERE target_id=$1 OR target_id IN (SELECT id FROM gateway_managed_keys WHERE team_id=$1)`,
			`DELETE FROM gateway_key_credentials WHERE key_id IN (SELECT id FROM gateway_managed_keys WHERE team_id=$1)`,
			`DELETE FROM gateway_managed_keys WHERE team_id=$1`,
			`DELETE FROM gateway_teams WHERE id=$1`,
		} {
			if _, err := conn.Exec(cleanupCtx, query, team); err != nil {
				t.Errorf("cleanup identity: %v", err)
				return
			}
		}
	})
	if got := adminWrite(s, "/api/admin/teams", cookie, "bad", `{"name":"Test team"}`); got.Code != 403 {
		t.Fatalf("csrf = %d", got.Code)
	}
	createdTeam := adminWrite(s, "/api/admin/teams", cookie, csrf, `{"name":"Test team"}`)
	if createdTeam.Code != 201 {
		t.Fatalf("team = %d %s", createdTeam.Code, createdTeam.Body.String())
	}
	var teamRecord store.Team
	if err := json.Unmarshal(createdTeam.Body.Bytes(), &teamRecord); err != nil || !strings.HasPrefix(teamRecord.ID, "team_") || teamRecord.ID == teamRecord.Name {
		t.Fatalf("generated team ID = %+v %v", teamRecord, err)
	}
	team = teamRecord.ID
	teamPath := "/api/admin/teams/" + team
	if got := adminProviderRequest(s, "PUT", "/api/admin/teams/platform", cookie, csrf, `{"name":"Cannot edit YAML","version":0}`); got.Code != 409 {
		t.Fatalf("YAML team rename = %d", got.Code)
	}
	if got := adminProviderRequest(s, "PUT", "/api/admin/teams/missing-team", cookie, csrf, `{"name":"Missing team","version":0}`); got.Code != 404 {
		t.Fatalf("missing team rename = %d", got.Code)
	}
	if teamRecord.Version != 0 {
		t.Fatalf("initial team version = %d", teamRecord.Version)
	}
	if got := adminProviderRequest(s, "PUT", teamPath, cookie, "bad", `{"name":"Platform engineering","version":0}`); got.Code != 403 {
		t.Fatalf("team rename CSRF = %d", got.Code)
	}
	for _, body := range []string{`{"name":"No version"}`, `{"name":"Invalid version","version":-1}`, `{"name":"x","version":0}`} {
		if got := adminProviderRequest(s, "PUT", teamPath, cookie, csrf, body); got.Code != 400 {
			t.Fatalf("invalid team rename %s = %d", body, got.Code)
		}
	}
	rename := adminProviderRequest(s, "PUT", teamPath, cookie, csrf, `{"name":"Platform engineering","version":0}`)
	if rename.Code != 200 {
		t.Fatalf("team rename = %d %s", rename.Code, rename.Body.String())
	}
	var renamed store.Team
	if err := json.Unmarshal(rename.Body.Bytes(), &renamed); err != nil || renamed.ID != team || renamed.Name != "Platform engineering" || renamed.Version != 1 {
		t.Fatalf("renamed team = %+v %v", renamed, err)
	}
	if got := adminProviderRequest(s, "PUT", teamPath, cookie, csrf, `{"name":"Stale edit","version":0}`); got.Code != 409 {
		t.Fatalf("stale team rename = %d", got.Code)
	}
	if got := adminGet(s, "/api/admin/teams", cookie); got.Code != 200 || !strings.Contains(got.Body.String(), `"name":"Platform engineering"`) || !strings.Contains(got.Body.String(), team) {
		t.Fatalf("renamed team list = %d %s", got.Code, got.Body.String())
	}
	var wg sync.WaitGroup
	results := make(chan int, 2)
	for _, name := range []string{"Platform A", "Platform B"} {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			body := `{"name":"` + name + `","version":1}`
			results <- adminProviderRequest(s, "PUT", teamPath, cookie, csrf, body).Code
		}(name)
	}
	wg.Wait()
	close(results)
	var successes, conflicts int
	for code := range results {
		if code == 200 {
			successes++
		} else if code == 409 {
			conflicts++
		} else {
			t.Fatalf("concurrent team rename = %d", code)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("concurrent team rename successes=%d conflicts=%d", successes, conflicts)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	var storedVersion int64
	var auditCount int
	if err := conn.QueryRow(ctx, `SELECT version FROM gateway_teams WHERE id=$1`, team).Scan(&storedVersion); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit WHERE target_id=$1 AND action='team.update'`, team).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	conn.Close(ctx)
	if storedVersion != 2 || auditCount != 2 {
		t.Fatalf("team version=%d update audits=%d", storedVersion, auditCount)
	}
	if got := adminWrite(s, "/api/admin/teams", cookie, csrf, `{"id":"caller-chosen","name":"Test team"}`); got.Code != 400 {
		t.Fatalf("manual ID should be rejected = %d", got.Code)
	}
	bad := `{"alias":"sample","kind":"virtual","principal":"app","team":"` + team + `","allowed_models":["public"],"scopes":["route:unknown"]}`
	if got := adminWrite(s, "/api/admin/keys", cookie, csrf, bad); got.Code != 400 {
		t.Fatalf("unknown scope = %d", got.Code)
	}
	if got := adminWrite(s, "/api/admin/keys", cookie, csrf, `{"alias":"sample","kind":"virtual","principal":"app","team":"missing-team","allowed_models":["public"],"scopes":["route:models"]}`); got.Code != 400 {
		t.Fatalf("missing team = %d", got.Code)
	}
	if got := adminWrite(s, "/api/admin/keys", cookie, csrf, bad+` {}`); got.Code != 400 {
		t.Fatalf("trailing JSON = %d", got.Code)
	}
	request := `{"alias":"sample","kind":"virtual","principal":"app","team":"` + team + `","allowed_models":["public"],"scopes":["route:models"]}`
	for _, kind := range []string{"", "unknown"} {
		invalid := strings.Replace(request, `"kind":"virtual"`, `"kind":"`+kind+`"`, 1)
		if response := adminWrite(s, "/api/admin/keys", cookie, csrf, invalid); response.Code != 400 {
			t.Fatal("required keykind API", kind, response.Code)
		}
	}
	got := adminWrite(s, "/api/admin/keys", cookie, csrf, request)
	if got.Code != 201 || got.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("create = %d %s", got.Code, got.Body.String())
	}
	var created struct {
		Key    store.ManagedKey `json:"key"`
		Secret string           `json:"secret"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Secret == "" || created.Key.Team != team {
		t.Fatalf("created metadata = %+v", created.Key)
	}
	if got := adminGet(s, "/api/admin/keys", cookie); got.Code != 200 || strings.Contains(got.Body.String(), created.Secret) {
		t.Fatalf("list leaked secret = %d", got.Code)
	}
	if got := call(s, "GET", "/v1/models", created.Secret, ""); got.Code != 200 {
		t.Fatalf("managed auth after team rename = %d %s", got.Code, got.Body.String())
	}
	if got := call(s, "POST", "/v1/chat/completions", created.Secret, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 403 {
		t.Fatalf("scope = %d", got.Code)
	}
	if got := adminWrite(s, "/api/admin/keys/"+created.Key.ID+"/revoke", cookie, csrf, ""); got.Code != 204 {
		t.Fatalf("revoke = %d %s", got.Code, got.Body.String())
	}
	if got := call(s, "GET", "/v1/models", created.Secret, ""); got.Code != 401 {
		t.Fatalf("revoked auth = %d", got.Code)
	}
	if got := adminDelete(s, "/api/admin/keys/"+created.Key.ID, cookie, "bad"); got.Code != 403 {
		t.Fatalf("delete CSRF = %d", got.Code)
	}
	if got := adminDelete(s, "/api/admin/keys/"+created.Key.ID, cookie, csrf); got.Code != 204 {
		t.Fatalf("delete revoked key = %d", got.Code)
	}
	if got := adminGet(s, "/api/admin/keys", cookie); strings.Contains(got.Body.String(), created.Key.ID) {
		t.Fatal("deleted key remained in inventory")
	}
	service := strings.Replace(request, `"kind":"virtual"`, `"kind":"service_account"`, 1)
	got = adminWrite(s, "/api/admin/keys", cookie, csrf, service)
	if got.Code != 201 {
		t.Fatalf("service account = %d %s", got.Code, got.Body.String())
	}
	if err := json.Unmarshal(got.Body.Bytes(), &created); err != nil || created.Key.Kind != "service_account" {
		t.Fatalf("service account metadata = %+v %v", created.Key, err)
	}
	if got := adminDelete(s, "/api/admin/teams/"+team, cookie, csrf); got.Code != 204 {
		t.Fatalf("team delete = %d %s", got.Code, got.Body.String())
	}
	if got := call(s, "GET", "/v1/models", created.Secret, ""); got.Code != 401 {
		t.Fatalf("team deletion did not revoke key = %d", got.Code)
	}
	if got := adminGet(s, "/api/admin/teams", cookie); strings.Contains(got.Body.String(), team) {
		t.Fatal("deleted team remained in inventory")
	}
	if got := adminWrite(s, "/api/admin/keys", cookie, csrf, request); got.Code != 400 {
		t.Fatalf("created key in deleted team = %d", got.Code)
	}
	if got := adminDelete(s, "/api/admin/teams/"+team, cookie, csrf); got.Code != 404 {
		t.Fatalf("delete team twice = %d", got.Code)
	}
}
