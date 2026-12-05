package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func gatewaySkillFixture() config.SkillDefinition {
	return config.SkillDefinition{ID: "safe-skill", Team: "platform", Name: "Safe skill", Description: "A synthetic bundle", AllowedTeams: []string{"platform"}, Files: []config.SkillFile{{Path: "SKILL.md", Content: "PRIVATE SKILL BODY\nUntrusted instructions."}}, Provenance: &config.SkillProvenance{SourceURL: "https://example.invalid/repository", ImmutableRef: strings.Repeat("a", 40)}}
}
func TestSkillPrivateConfigCloneAndControlReloadPostgres(t *testing.T) {
	db, dsn := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	p := gatewaySkillFixture()
	s.base.Skills = []config.SkillDefinition{p}
	for _, flag := range []string{"skill_registry", "skill_management", "feature_management", "admin_model_editor"} {
		s.base.Features[flag] = true
	}
	t.Setenv("TEST_SKILL_DATABASE_URL", dsn)
	s.base.Storage.DatabaseURLEnv = "TEST_SKILL_DATABASE_URL"
	s.SetStore(db, 0)
	if e := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); e != nil {
		t.Fatal(e)
	}
	cloned, e := cloneConfig(s.base)
	if e != nil || !reflect.DeepEqual(cloned.Skills, s.base.Skills) {
		t.Fatal("skill clone missing", e)
	}
	cloned.Skills[0].Files[0].Content = "mutated"
	cloned.Skills[0].AllowedTeams[0] = "other"
	cloned.Skills[0].Provenance.ImmutableRef = strings.Repeat("b", 40)
	if s.base.Skills[0].Files[0].Content != p.Files[0].Content || s.base.Skills[0].AllowedTeams[0] != "platform" || s.base.Skills[0].Provenance.ImmutableRef != strings.Repeat("a", 40) {
		t.Fatal("private skill aliases boot snapshot")
	}
	if e = s.RefreshControl(context.Background()); e != nil {
		t.Fatal(e)
	}
	csrf := strings.Split(cookie, ".")[1]
	payload, _ := json.Marshal(map[string]any{"version": s.version.Load(), "model": s.base.Models[0]})
	got := adminProviderRequest(s, "PUT", "/api/v1/admin/models/public", cookie, csrf, string(payload))
	if got.Code != 200 {
		t.Fatal("model reload", got.Code, got.Body.String())
	}
	got = adminProviderRequest(s, "PUT", "/api/v1/admin/features/metrics_endpoint", cookie, csrf, fmt.Sprintf(`{"version":%d,"enabled":false}`, s.version.Load()))
	if got.Code != 200 {
		t.Fatal("flag reload", got.Code, got.Body.String())
	}
	if !reflect.DeepEqual(s.config.Load().Skills, s.base.Skills) {
		t.Fatal("reload erased private skills")
	}
	got = adminGet(s, "/api/v1/admin/config", cookie)
	if got.Code != 200 || strings.Contains(got.Body.String(), "PRIVATE SKILL BODY") || strings.Contains(got.Body.String(), "example.invalid/repository") {
		t.Fatal("global config leaks bundle", got.Code)
	}
}
func TestSkillHTTPContractFlagsCSRFBundleAndParitiesPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.SetStore(db, 0)
	if e := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); e != nil {
		t.Fatal(e)
	}
	if got := adminGet(s, "/api/v1/admin/skills", cookie); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["skill_registry"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["skill_management"] = true })
	csrf := strings.Split(cookie, ".")[1]
	p := gatewaySkillFixture()
	payload, _ := json.Marshal(map[string]any{"version": 0, "base_fingerprint": "", "skill": p})
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/skills/"+p.ID, cookie, "wrong", string(payload)); got.Code != 403 {
		t.Fatal("CSRF", got.Code)
	}
	got := adminProviderRequest(s, "PUT", "/api/v1/admin/skills/"+p.ID, cookie, csrf, string(payload))
	var state store.SkillState
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &state) != nil || state.Version != 1 || state.PublishedRevision != nil {
		t.Fatal("save", got.Code, got.Body.String())
	}
	for _, path := range []string{"/api/v1/admin/skills", "/api/admin/skills", "/api/v1/admin/skills/" + p.ID + "/versions"} {
		r := adminGet(s, path, cookie)
		if r.Code != 200 || r.Header().Get("Cache-Control") != "private, no-store" || strings.Contains(r.Body.String(), "PRIVATE SKILL BODY") {
			t.Fatal("metadata list", path, r.Code, r.Body.String())
		}
	}
	for _, q := range []string{"typo=1", "limit=0", "limit=101", "offset=10001", "search=one&search=two", "limit=+1", "search=%00", "search=%ff"} {
		if r := adminGet(s, "/api/v1/admin/skills?"+q, cookie); r.Code != 400 {
			t.Fatal("query", q, r.Code)
		}
	}
	r := adminGet(s, "/api/v1/admin/skills/"+p.ID+"/bundle", cookie)
	if r.Code != 200 || r.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(r.Header().Get("Content-Disposition"), "attachment") || !strings.Contains(r.Body.String(), "PRIVATE SKILL BODY") {
		t.Fatal("safe JSON bundle", r.Code, r.Header())
	}
	published := adminProviderRequest(s, "POST", "/api/v1/admin/skills/"+p.ID+"/publish", cookie, csrf, `{"version":1,"base_fingerprint":"","revision":1}`)
	if published.Code != 200 {
		t.Fatal("publish", published.Code, published.Body.String())
	}
	for _, kind := range []string{"admin", "viewer", "operator", "user", "team_admin", "team_viewer", "unknown"} {
		for _, method := range []string{"GET", "PUT", "DELETE"} {
			permission := "skills:read"
			if method != "GET" {
				permission = "skills:manage"
			}
			want := kind == "admin" || method == "GET" && (kind == "viewer" || corekit.ScopedConsoleRole(kind))
			request := &http.Request{Pattern: method + " /api/admin/skills/{id}"}
			if consoleRouteAllowed(kind, request) != want || consolePermissions(kind)[permission] != want {
				t.Fatal("role", kind, method)
			}
		}
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["skill_management"] = false })
	if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/skills/"+p.ID, cookie, csrf, `{"version":2,"base_fingerprint":"","mode":"disable"}`); got.Code != 404 {
		t.Fatal("management flag", got.Code)
	}
	if r := adminGet(s, "/api/v1/admin/skills/"+p.ID, cookie); r.Code != 200 {
		t.Fatal("read should remain available", r.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["skill_registry"] = false })
	if r := adminGet(s, "/api/v1/admin/skills/"+p.ID, cookie); r.Code != 404 {
		t.Fatal("registry flag", r.Code)
	}
}
