package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func gitopsFixture(t *testing.T, mode string, prune bool) (*Server, string, string, *store.Store) {
	t.Helper()
	db, databaseURL := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.base.Storage.DatabaseURLEnv = "GITOPS_TEST_DATABASE_URL"
	t.Setenv("GITOPS_TEST_DATABASE_URL", databaseURL)
	s.base.Features["gitops_source_of_truth"] = true
	s.base.Features["admin_model_editor"] = true
	s.base.GitOps = config.GitOpsConfig{SourceOfTruth: mode, Prune: prune}
	s.base.DeclaredFeatures = map[string]bool{"ui": true}
	s.base.ApplyFeatureOverrides(nil)
	if err := s.base.CaptureSessionKeyring(); err != nil {
		t.Fatal(err)
	}
	addTestTextPrices(s.base, "a", "console-model", "other")
	s.SetStore(db, 0)
	ctx := context.Background()
	// Console rows written while the database was the source of truth: an
	// override of the YAML alias "public" and a database-only alias.
	version := int64(0)
	var err error
	shadow := config.Model{ID: "public", Targets: []config.Target{{Provider: "a", Model: "console-model"}}}
	if version, err = db.UpsertModel(ctx, shadow, version, "seed"); err != nil {
		t.Fatal(err)
	}
	extra := config.Model{ID: "console-only", Targets: []config.Target{{Provider: "a", Model: "other"}}}
	if version, err = db.UpsertModel(ctx, extra, version, "seed"); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	return s, cookie, strings.Split(cookie, ".")[1], db
}

func modelTarget(s *Server, id string) string {
	for _, m := range s.config.Load().Models {
		if m.ID == id && len(m.Targets) > 0 {
			return m.Targets[0].Model
		}
	}
	return ""
}

func TestGitOpsFileWinsAndRefusesWritesPostgres(t *testing.T) {
	s, cookie, csrf, _ := gitopsFixture(t, "file", false)
	// The file wins on reload; a database-only row keeps working.
	if got := modelTarget(s, "public"); got != "upstream-model" {
		t.Fatalf("file did not win: %s", got)
	}
	if got := modelTarget(s, "console-only"); got != "other" {
		t.Fatalf("database-only row lost: %q", got)
	}
	got := adminProviderRequest(s, "PUT", "/api/v1/admin/models/public", cookie, csrf, `{"version":0,"model":{"id":"public"}}`)
	if got.Code != 409 || !strings.Contains(got.Body.String(), "source_of_truth_file") {
		t.Fatalf("write to a file-owned model %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/models/public", cookie, csrf, `{"version":0}`); got.Code != 409 {
		t.Fatalf("delete of a file-owned model %d", got.Code)
	}
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/features/ui", cookie, csrf, `{"version":0,"enabled":false}`); got.Code != 409 || !strings.Contains(got.Body.String(), "source_of_truth_file") {
		t.Fatalf("file-owned flag %d %s", got.Code, got.Body.String())
	}
	// A database-only object is not refused by the guard.
	if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/models/console-only", cookie, csrf, `{"version":0}`); got.Code == 409 && strings.Contains(got.Body.String(), "source_of_truth_file") {
		t.Fatalf("database-only row refused as file-owned")
	}
	// The dry run lists the shadowed override and the database-only row.
	read := adminGet(s, "/api/v1/admin/source-of-truth", cookie)
	var plan SourceOfTruthPlan
	if read.Code != 200 || json.Unmarshal(read.Body.Bytes(), &plan) != nil {
		t.Fatalf("plan %d %s", read.Code, read.Body.String())
	}
	if plan.SourceOfTruth != "file" || plan.Prune || len(plan.Shadowed) != 1 || plan.Shadowed[0].ID != "public" || len(plan.DatabaseOnly) != 1 || plan.DatabaseOnly[0].ID != "console-only" {
		t.Fatalf("plan %+v", plan)
	}
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/source-of-truth/apply", cookie, csrf, `{"digest":"`+strings.Repeat("0", 64)+`"}`); got.Code != 409 || !strings.Contains(got.Body.String(), "plan_changed") {
		t.Fatalf("stale digest %d %s", got.Code, got.Body.String())
	}
	applied := adminProviderRequest(s, "POST", "/api/v1/admin/source-of-truth/apply", cookie, csrf, `{"digest":"`+plan.Digest+`"}`)
	if applied.Code != 200 {
		t.Fatalf("apply %d %s", applied.Code, applied.Body.String())
	}
	var after struct {
		Plan SourceOfTruthPlan `json:"plan"`
	}
	_ = json.Unmarshal(applied.Body.Bytes(), &after)
	// Without prune only the shadowed row goes; the database-only one stays.
	if len(after.Plan.Shadowed) != 0 || len(after.Plan.DatabaseOnly) != 1 || modelTarget(s, "console-only") != "other" {
		t.Fatalf("after apply %+v", after.Plan)
	}
}

func TestGitOpsPruneAndDatabaseModePostgres(t *testing.T) {
	s, cookie, csrf, _ := gitopsFixture(t, "file", true)
	plan, err := s.PlanSourceOfTruth(context.Background())
	if err != nil || !plan.Prune {
		t.Fatalf("plan %+v %v", plan, err)
	}
	applied := adminProviderRequest(s, "POST", "/api/v1/admin/source-of-truth/apply", cookie, csrf, `{"digest":"`+plan.Digest+`"}`)
	if applied.Code != 200 || modelTarget(s, "console-only") != "" {
		t.Fatalf("prune %d %s", applied.Code, applied.Body.String())
	}
	// Applying the same digest twice is refused: the plan changed.
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/source-of-truth/apply", cookie, csrf, `{"digest":"`+plan.Digest+`"}`); got.Code != 409 {
		t.Fatalf("replayed digest %d", got.Code)
	}

	db2, _, _, _ := gitopsFixture(t, "db", false)
	if got := modelTarget(db2, "public"); got != "console-model" {
		t.Fatalf("db mode: console override must win, got %s", got)
	}
}

func TestGitOpsConfigurationAndAuthorization(t *testing.T) {
	c := &config.Config{Features: map[string]bool{}}
	c.GitOps.SourceOfTruth = "file"
	if c.ValidateGitOps() == nil {
		t.Fatal("file without the flag")
	}
	c.Features["gitops_source_of_truth"] = true
	c.GitOps.SourceOfTruth = "git"
	if c.ValidateGitOps() == nil {
		t.Fatal("unknown mode")
	}
	c.GitOps = config.GitOpsConfig{SourceOfTruth: "db", Prune: true}
	if c.ValidateGitOps() == nil {
		t.Fatal("prune without file")
	}
	if config.RuntimeMutableFeature("gitops_source_of_truth") {
		t.Fatal("the console could turn off file authority")
	}
	for _, role := range []string{"operator", "viewer", "user", "team_admin"} {
		if consoleRouteAllowed(role, &http.Request{Pattern: "POST /api/admin/source-of-truth/apply"}) {
			t.Fatalf("%s may apply", role)
		}
	}
	s, cookie := adminFixture(t)
	s.config.Load().Features["gitops_source_of_truth"] = false
	if got := adminGet(s, "/api/v1/admin/source-of-truth", cookie); got.Code != 404 {
		t.Fatalf("flag off %d", got.Code)
	}
}

func TestIdentityImportParse(t *testing.T) {
	if _, err := ParseIdentityImport([]byte("teams:\n  - name: x\n")); err == nil {
		t.Fatal("short name accepted")
	}
	if _, err := ParseIdentityImport([]byte("users:\n  - name: Ana Lima\n    role: team_admin\n")); err == nil {
		t.Fatal("team-scoped role without teams")
	}
	if _, err := ParseIdentityImport([]byte("teams:\n  - name: Platform\n    owner: me\n")); err == nil {
		t.Fatal("unknown field accepted")
	}
	doc, err := ParseIdentityImport([]byte("teams:\n  - name: Platform\nusers:\n  - name: Ana Lima\n    role: user\n    teams: [Platform]\n"))
	if err != nil || len(doc.Users) != 1 {
		t.Fatal(err)
	}
}

func TestIdentityImportPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	s, _ := adminFixture(t)
	s.base.Storage.DatabaseURLEnv = "IMPORT_TEST_DATABASE_URL"
	t.Setenv("IMPORT_TEST_DATABASE_URL", databaseURL)
	s.base.Features["user_invitations"] = true
	s.SetStore(db, 0)
	ctx := context.Background()
	file := []byte("teams:\n  - name: Platform Team\nusers:\n  - name: Ana Lima\n    role: user\n    teams: [Platform Team]\n")
	preview, err := s.ImportIdentities(ctx, file, false, "req")
	if err != nil || len(preview) != 2 || preview[0].Action != "create" || preview[1].Action != "invite" || preview[1].Token != "" {
		t.Fatalf("dry run %+v %v", preview, err)
	}
	if teams, _ := db.ListTeams(ctx); len(teams) != 0 {
		t.Fatal("dry run wrote")
	}
	applied, err := s.ImportIdentities(ctx, file, true, "req")
	if err != nil || applied[0].Action != "created" || applied[1].Action != "invited" || !strings.HasPrefix(applied[1].Token, "gw_invite_") {
		t.Fatalf("apply %+v %v", applied, err)
	}
	// A second run is not a sync: nothing is created or invited twice.
	again, err := s.ImportIdentities(ctx, file, true, "req")
	if err != nil || again[0].Action != "existing" || again[1].Action != "already_invited" || again[1].Token != "" {
		t.Fatalf("second run %+v %v", again, err)
	}
}
