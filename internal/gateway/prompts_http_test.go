package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

func TestPromptHTTPAdminOnlyProjectionCSRFAndRenderProfilePostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.SetStore(db, 0)
	c := s.config.Load()
	for _, flag := range []string{"prompt_registry", "prompt_management", "prompt_render", "console_users", "granular_rbac", "team_scoped_console", "team_admin_console"} {
		c.Features[flag] = true
	}
	if err := db.EnsureDeclaredTeams(context.Background(), c.Keys); err != nil {
		t.Fatal(err)
	}
	p := managedPrompt()
	c.Prompts = []config.PromptDefinition{p}
	csrf := strings.Split(cookie, ".")[1]
	list := adminGet(s, "/api/v1/admin/prompts", cookie)
	if list.Code != 200 || strings.Contains(list.Body.String(), "PRIVATE_TEMPLATE_MARKER") || strings.Contains(list.Body.String(), "\"variables\"") {
		t.Fatalf("inventory leaked content=%d %s", list.Code, list.Body.String())
	}
	var inventory struct {
		Items []promptEntry `json:"items"`
	}
	if err := json.Unmarshal(list.Body.Bytes(), &inventory); err != nil || len(inventory.Items) != 1 {
		t.Fatal(err)
	}
	base := inventory.Items[0].BaseFingerprint
	if got := adminGet(s, "/api/v1/admin/config", cookie); strings.Contains(got.Body.String(), "PRIVATE_TEMPLATE_MARKER") || strings.Contains(got.Body.String(), "flat_strings_v1") {
		t.Fatal("global config serialized private prompt content")
	}
	publish := fmt.Sprintf(`{"version":0,"expected_base_fingerprint":%q,"revision":0}`, base)
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/prompts/support/publish", cookie, "", publish); got.Code != 403 {
		t.Fatalf("CSRF=%d", got.Code)
	}
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/prompts/support/publish", cookie, csrf, publish); got.Code != 200 {
		t.Fatalf("YAML publish=%d %s", got.Code, got.Body.String())
	}
	render := func(vars string) string {
		return fmt.Sprintf(`{"version":1,"expected_base_fingerprint":%q,"variables":%s}`, base, vars)
	}
	got := adminProviderRequest(s, "POST", "/api/v1/admin/prompts/support/render", cookie, csrf, render(`{"name":"RUNTIME_PRIVATE_VALUE"}`))
	if got.Code != 200 || !strings.Contains(got.Body.String(), "RUNTIME_PRIVATE_VALUE") || got.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("render=%d %s", got.Code, got.Body.String())
	}
	for _, tc := range []struct {
		vars   string
		status int
	}{{`{"name":null}`, 400}, {`null`, 400}, {`{"name":1}`, 400}, {`{}`, 422}, {`{"name":"x","extra":"hidden"}`, 422}} {
		if got := adminProviderRequest(s, "POST", "/api/v1/admin/prompts/support/render", cookie, csrf, render(tc.vars)); got.Code != tc.status || strings.Contains(got.Body.String(), "RUNTIME_PRIVATE_VALUE") {
			t.Fatalf("variables %s=%d %s", tc.vars, got.Code, got.Body.String())
		}
	}
	for _, body := range []string{fmt.Sprintf(`{"version":1,"version":1,"expected_base_fingerprint":%q,"variables":{"name":"x"}}`, base), fmt.Sprintf(`{"version":1,"expected_base_fingerprint":%q,"variables":{"name":"x","name":"y"}}`, base)} {
		if got := adminProviderRequest(s, "POST", "/api/v1/admin/prompts/support/render", cookie, csrf, body); got.Code != 400 {
			t.Fatalf("ambiguous input accepted=%d", got.Code)
		}
	}
	for _, role := range []string{"viewer", "operator", "user", "team_viewer", "team_admin"} {
		digest := sha256.Sum256([]byte("prompt-non-admin-" + role))
		teams := []string{}
		if corekit.ScopedConsoleRole(role) {
			teams = []string{"platform"}
		}
		user, err := db.CreateConsoleUser(context.Background(), "Prompt "+role, role, teams, digest[:], "test", "prompt-denied")
		if err != nil {
			t.Fatal(err)
		}
		session := adminCookie + "=" + s.signSession(fmt.Sprintf("%d.%s.csrf-denied", time.Now().Add(time.Hour).Unix(), user.ID), c)
		for _, path := range []string{"/api/v1/admin/prompts", "/api/v1/admin/prompts/support", "/api/v1/admin/prompts/support/versions", "/api/v1/admin/prompts/support/versions/1"} {
			got := adminGet(s, path, session)
			expected := 403
			if corekit.ScopedConsoleRole(role) {
				expected = 404
			}
			if got.Code != expected || strings.Contains(got.Body.String(), "PRIVATE_TEMPLATE_MARKER") {
				t.Fatalf("%s read %s=%d %s", role, path, got.Code, got.Body.String())
			}
		}
		if got := adminProviderRequest(s, "POST", "/api/v1/admin/prompts/support/render", session, "csrf-denied", render(`{"name":"x"}`)); got.Code != 403 {
			t.Fatalf("%s render=%d", role, got.Code)
		}
	}
	c.Features["prompt_render"] = false
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/prompts/support/render", cookie, csrf, render(`{"name":"x"}`)); got.Code != 404 {
		t.Fatalf("render flag=%d", got.Code)
	}
	c.Features["prompt_registry"] = false
	if got := adminGet(s, "/api/v1/admin/prompts/support", cookie); got.Code != 404 {
		t.Fatalf("registry flag=%d", got.Code)
	}
}
