package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestTeamPolicyEnforcementAndManagementWithPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	s, adminCookie := adminFixture(t)
	// a key write refreshes control, which validates a
	// configuration that names its PostgreSQL URL.
	t.Setenv("TEAM_POLICY_DATABASE_URL", databaseURL)
	s.base.Storage.DatabaseURLEnv = "TEAM_POLICY_DATABASE_URL"
	s.SetStore(db, 0)
	for _, flag := range []string{"team_management", "identity_management", "console_users", "team_scoped_console", "team_admin_console", "team_policy_enforcement", "team_policy_management"} {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[flag] = true })
	}
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.TeamPolicies = []config.TeamPolicy{{Team: "platform", AllowedModels: []string{"public"}, Scopes: []string{"route:models"}}}
	})
	// A second alias the team policy never names. It has a target: since
	// Key writes refresh control, which validates every declared model.
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.Models = append(s.config.Load().Models, config.Model{ID: "dynamic", Targets: []config.Target{{Provider: "a", Model: "dynamic-upstream"}}})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.EnsureDeclaredTeams(ctx, s.config.Load().Keys); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(adminCookie, ".")[1]
	teamResponse := adminProviderRequest(s, "POST", "/api/admin/teams", adminCookie, csrf, `{"name":"Policy test team"}`)
	if teamResponse.Code != 201 {
		t.Fatalf("create team: %d %s", teamResponse.Code, teamResponse.Body.String())
	}
	var team struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(teamResponse.Body.Bytes(), &team); err != nil {
		t.Fatal(err)
	}
	path := "/api/admin/teams/" + team.ID + "/policy"
	if got := adminGet(s, "/api/admin/teams", adminCookie); got.Code != 200 || !strings.Contains(got.Body.String(), `"source":"default"`) {
		t.Fatalf("default deny policy missing: %d %s", got.Code, got.Body.String())
	}
	keyBody := `{"alias":"policy key","kind":"virtual","principal":"test app","team":"` + team.ID + `","allowed_models":["public"],"scopes":["route:models","route:chat"]}`
	// Every role is refused a key the team ceiling would
	// leave unusable; without a policy the team allows nothing yet.
	if got := adminProviderRequest(s, "POST", "/api/admin/keys", adminCookie, csrf, keyBody); got.Code != 403 || !strings.Contains(got.Body.String(), "team_policy_required") {
		t.Fatalf("admin key without a team policy: %d %s", got.Code, got.Body.String())
	}
	widePolicy := `{"version":0,"allowed_models":["public"],"scopes":["route:models","route:chat"]}`
	if got := adminProviderRequest(s, "PUT", path, adminCookie, csrf, widePolicy); got.Code != 200 {
		t.Fatalf("wide policy: %d %s", got.Code, got.Body.String())
	}
	outside := `{"alias":"outside key","kind":"virtual","principal":"test app","team":"` + team.ID + `","allowed_models":["public","dynamic"],"scopes":["route:models","route:embeddings"]}`
	if got := adminProviderRequest(s, "POST", "/api/admin/keys", adminCookie, csrf, outside); got.Code != 403 || !strings.Contains(got.Body.String(), "outside_team_policy") || !strings.Contains(got.Body.String(), "dynamic, route:embeddings") {
		t.Fatalf("admin key outside the team ceiling: %d %s", got.Code, got.Body.String())
	}
	wildcard := `{"alias":"wildcard key","kind":"virtual","principal":"test app","team":"` + team.ID + `","allowed_models":["*"],"scopes":["route:*"]}`
	if got := adminProviderRequest(s, "POST", "/api/admin/keys", adminCookie, csrf, wildcard); got.Code != 201 {
		t.Fatalf("admin wildcard key means whatever the team allows: %d %s", got.Code, got.Body.String())
	}
	keyResponse := adminProviderRequest(s, "POST", "/api/admin/keys", adminCookie, csrf, keyBody)
	if keyResponse.Code != 201 {
		t.Fatalf("create key: %d %s", keyResponse.Code, keyResponse.Body.String())
	}
	var key struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(keyResponse.Body.Bytes(), &key); err != nil {
		t.Fatal(err)
	}
	if got := call(s, "GET", "/v1/models", testToken, ""); got.Code != 200 {
		t.Fatalf("YAML base policy must allow bootstrap key: %d %s", got.Code, got.Body.String())
	}
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 403 {
		t.Fatalf("YAML key wildcard must not exceed team route ceiling: %d %s", got.Code, got.Body.String())
	}
	for _, body := range []string{
		`{"version":0,"allowed_models":["missing"],"scopes":["route:models"]}`,
		`{"version":0,"allowed_models":["public","public"],"scopes":["route:models"]}`,
		`{"version":0,"allowed_models":["public"],"scopes":["route:*"]}`,
	} {
		if got := adminProviderRequest(s, "PUT", path, adminCookie, csrf, body); got.Code != 400 {
			t.Fatalf("invalid policy accepted: %d %s", got.Code, got.Body.String())
		}
	}
	policyBody := `{"version":1,"allowed_models":["public"],"scopes":["route:models"]}`
	if got := adminProviderRequest(s, "PUT", path, adminCookie, "bad", policyBody); got.Code != 403 {
		t.Fatalf("policy CSRF: %d", got.Code)
	}
	if got := adminProviderRequest(s, "PUT", path, adminCookie, csrf, policyBody); got.Code != 200 || !strings.Contains(got.Body.String(), `"version":2`) {
		t.Fatalf("set policy: %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "PUT", path, adminCookie, csrf, policyBody); got.Code != 409 {
		t.Fatalf("stale policy version: %d", got.Code)
	}
	if got := call(s, "GET", "/v1/models", key.Secret, ""); got.Code != 200 {
		t.Fatalf("key allowed after policy: %d %s", got.Code, got.Body.String())
	}
	if got := call(s, "POST", "/v1/chat/completions", key.Secret, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 403 || !strings.Contains(got.Body.String(), "scope_forbidden") {
		t.Fatalf("route ceiling: %d %s", got.Code, got.Body.String())
	}
	userResponse := adminProviderRequest(s, "POST", "/api/admin/users", adminCookie, csrf, `{"name":"Policy operator","role":"team_admin","team_ids":["`+team.ID+`"]}`)
	if userResponse.Code != 201 {
		t.Fatalf("team admin: %d %s", userResponse.Code, userResponse.Body.String())
	}
	var user struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(userResponse.Body.Bytes(), &user); err != nil {
		t.Fatal(err)
	}
	login := adminProviderRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+user.Secret+`"}`)
	if login.Code != 200 {
		t.Fatalf("team admin login: %d %s", login.Code, login.Body.String())
	}
	teamCookie := login.Result().Cookies()[0].String()
	teamCSRF := strings.Split(teamCookie, ".")[2]
	if got := adminProviderRequest(s, "PUT", path, teamCookie, teamCSRF, `{"version":2,"allowed_models":[],"scopes":[]}`); got.Code != 403 {
		t.Fatalf("team admin policy mutation: %d", got.Code)
	}
	if got := adminProviderRequest(s, "POST", "/api/admin/keys", teamCookie, teamCSRF, keyBody); got.Code != 403 || !strings.Contains(got.Body.String(), "outside_team_policy") {
		t.Fatalf("team admin over route ceiling: %d %s", got.Code, got.Body.String())
	}
	allowedBody := strings.ReplaceAll(keyBody, `["route:models","route:chat"]`, `["route:models"]`)
	if got := adminProviderRequest(s, "POST", "/api/admin/keys", teamCookie, teamCSRF, allowedBody); got.Code != 201 {
		t.Fatalf("team admin within policy: %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "DELETE", path, adminCookie, csrf, `{"version":2}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"source":"default"`) {
		t.Fatalf("revert policy: %d %s", got.Code, got.Body.String())
	}
	if got := call(s, "GET", "/v1/models", key.Secret, ""); got.Code != 403 {
		t.Fatalf("reverted policy must revoke effective access: %d", got.Code)
	}
	if got := adminProviderRequest(s, "POST", "/api/admin/keys", teamCookie, teamCSRF, allowedBody); got.Code != 403 || !strings.Contains(got.Body.String(), "team_policy_required") {
		t.Fatalf("team admin without policy: %d %s", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/admin/config", teamCookie); got.Code != 200 || !strings.Contains(got.Body.String(), `"team_policy_enforcement":true`) || !strings.Contains(got.Body.String(), `"models":[]`) {
		t.Fatalf("team admin config must hide models outside effective policy: %d %s", got.Code, got.Body.String())
	}
	// Scoped sessions get the same documentation root as administrators.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.DocsSite.URL = "https://docs.example.com/" })
	if got := adminGet(s, "/api/admin/config", teamCookie); got.Code != 200 || !strings.Contains(got.Body.String(), `"docs_site_url":"https://docs.example.com/"`) {
		t.Fatalf("scoped config lacks the documentation root: %d", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.DocsSite.URL = "" })
	s.store = nil
	if got := call(s, "GET", "/v1/models", testToken, ""); got.Code != 503 || !strings.Contains(got.Body.String(), "team_policy_unavailable") {
		t.Fatalf("YAML key must fail closed when policy storage is unavailable: %d %s", got.Code, got.Body.String())
	}
}

// A model a key names but its team ceiling later removes is refused with the
// team policy as the reason, not the key.
func TestModelOutsideTeamCeilingNamesThePolicy(t *testing.T) {
	k := &config.Key{AllowedModels: []string{"public", "dynamic", "*"}}
	kept := restrictKeyToTeamPolicy(k, &config.TeamPolicy{AllowedModels: []string{"public"}})
	k2 := *kept
	k2.TeamExcluded = excludedByCeiling(k.AllowedModels, kept.AllowedModels)
	if len(k2.TeamExcluded) != 1 || k2.TeamExcluded[0] != "dynamic" {
		t.Fatal(k2.TeamExcluded)
	}
	for model, want := range map[string]string{"dynamic": "outside the team policy", "never-named": "not allowed for this key"} {
		w := httptest.NewRecorder()
		modelForbidden(w, nil, &k2, model)
		if w.Code != 403 || !strings.Contains(w.Body.String(), want) || !strings.Contains(w.Body.String(), "model_forbidden") {
			t.Fatalf("%s: %d %s", model, w.Code, w.Body.String())
		}
	}
}
