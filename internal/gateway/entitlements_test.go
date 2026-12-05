package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func entitlementFixture(t *testing.T) rotationFixture {
	f := newRotationFixture(t)
	f.server.base.Features["plan_entitlements"] = true
	f.server.base.Features["entitlement_management"] = true
	f.server.base.PlanEntitlements = config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "base", Name: "Base", Rights: []string{"mcp_execution"}}, {ID: "premium", Name: "Premium", Rights: []string{"mcp_execution", "exact_cache"}}}, TeamBindings: []config.TeamPlanBinding{{TeamID: "platform", PlanID: "base"}}}
	f.server.config.Store(f.server.base) // Fixture boot changes require a fresh immutable snapshot.
	if err := f.server.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	return f
}
func entitlementBody(t *testing.T, f rotationFixture, fields map[string]any) string {
	t.Helper()
	fields["base_fingerprint"] = f.server.config.Load().PlanEntitlements.Fingerprint()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
func entitlementCheck(f rotationFixture, team, right string) int {
	r := httptest.NewRequest("POST", "/synthetic", nil)
	w := httptest.NewRecorder()
	f.server.requireEntitlement(w, r, &config.Key{Team: team}, right)
	return w.Code
}
func TestEntitlementPlansPrecedenceIsolationAndRollbackWithPostgres(t *testing.T) {
	f := entitlementFixture(t)
	ctx := context.Background()
	base := f.server.base.PlanEntitlements
	if entitlementCheck(f, "platform", "mcp_execution") != 200 || entitlementCheck(f, "platform", "exact_cache") != 403 || entitlementCheck(f, "missing-team", "mcp_execution") != 403 {
		t.Fatal("YAML rights or default deny failed")
	}
	for _, right := range config.EntitlementRights() {
		if entitlementCheck(f, "", ""+right) != 403 {
			t.Fatal("unbound identity received rights")
		}
	}
	version, err := f.db.SetTeamEntitlement(ctx, base, config.TeamPlanBinding{TeamID: "platform", PlanID: "premium"}, 0, false, "", "assign-premium")
	if err != nil || version != 1 {
		t.Fatalf("assign: %d %v", version, err)
	}
	if entitlementCheck(f, "platform", "exact_cache") != 200 {
		t.Fatal("live assignment not effective")
	}
	if _, err = f.db.SetTeamEntitlement(ctx, base, config.TeamPlanBinding{TeamID: "platform"}, 1, true, "", "revert-premium"); err != nil {
		t.Fatal(err)
	}
	if entitlementCheck(f, "platform", "exact_cache") != 403 {
		t.Fatal("revert failed to restore YAML ceiling")
	}
	plan := config.EntitlementPlan{ID: "base", Name: "Base override", Rights: []string{"mcp_execution"}, Disabled: true}
	if _, err = f.db.SetEntitlementPlan(ctx, base, plan, 0, false, "", "disable-plan"); err != nil {
		t.Fatal(err)
	}
	if entitlementCheck(f, "platform", "mcp_execution") != 403 {
		t.Fatal("disabled plan reused a cached authorization")
	}
	if _, err = f.db.SetEntitlementPlan(ctx, base, config.EntitlementPlan{ID: "base"}, 1, true, "", "revert-plan"); err != nil {
		t.Fatal(err)
	}
	if entitlementCheck(f, "platform", "mcp_execution") != 200 {
		t.Fatal("plan revert did not restore YAML")
	}
	foreign, err := f.db.CreateTeam(ctx, "Another team", "other-team")
	if err != nil {
		t.Fatal(err)
	}
	if entitlementCheck(f, foreign.ID, "mcp_execution") != 403 {
		t.Fatal("another team inherited a plan")
	}
	catalog, err := f.db.Entitlements(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Plans) != 2 || catalog.BaseFingerprint != base.Fingerprint() {
		t.Fatal("effective catalog lost provenance")
	}
	if _, err = f.db.SetTeamEntitlement(ctx, base, config.TeamPlanBinding{TeamID: foreign.ID, PlanID: "base"}, 0, false, "", "assign-other"); err != nil {
		t.Fatal(err)
	}
	if err = f.db.DeleteTeam(ctx, foreign.ID, "delete-other"); err != nil {
		t.Fatal(err)
	}
	if entitlementCheck(f, foreign.ID, "mcp_execution") != 403 {
		t.Fatal("deleted team retained rights")
	}
	// Disabling the operational switch is an explicit rollback to the legacy profile.
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["plan_entitlements"] = false })
	if entitlementCheck(f, "missing-team", "exact_cache") != 200 {
		t.Fatal("flag-off compatibility changed")
	}
}
func TestEntitlementAtomicVersionReferencesAuditAndDowngradeWithPostgres(t *testing.T) {
	f := entitlementFixture(t)
	ctx := context.Background()
	base := f.server.base.PlanEntitlements
	p := config.EntitlementPlan{ID: "console", Name: "Console plan", Rights: []string{"exact_cache"}}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.db.SetEntitlementPlan(ctx, base, p, 0, false, "", "concurrent-plan")
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	success, conflict := 0, 0
	for err := range results {
		if err == nil {
			success++
		} else if errors.Is(err, store.ErrConflict) {
			conflict++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatal("both writes committed from one entity version")
	}
	if _, err := f.db.SetTeamEntitlement(ctx, base, config.TeamPlanBinding{TeamID: "platform", PlanID: p.ID}, 0, false, "", "bind-console"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.SetEntitlementPlan(ctx, base, p, 1, true, "", "delete-referenced"); !errors.Is(err, store.ErrEntitlementReferenced) {
		t.Fatalf("referenced plan removed: %v", err)
	}
	if entitlementCheck(f, "platform", "exact_cache") != 200 {
		t.Fatal("failed removal changed effective rights")
	}
	if _, err := f.db.SetTeamEntitlement(ctx, base, config.TeamPlanBinding{TeamID: "platform"}, 1, true, "", "unbind-console"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.SetEntitlementPlan(ctx, base, p, 1, true, "", "remove-console"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.SetEntitlementPlan(ctx, base, p, 1, false, "", "stale-restore"); !errors.Is(err, store.ErrConflict) {
		t.Fatal("tombstone reset entity version")
	}
	user := entitlementConsoleUser(t, f, "admin", nil)
	if _, err := f.db.UpdateConsoleUser(ctx, user.User.ID, "Downgraded", "viewer", nil, 0, "test", "downgrade"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.SetEntitlementPlan(ctx, base, p, 2, false, user.User.ID, "downgraded-set"); !errors.Is(err, store.ErrTeamForbidden) {
		t.Fatalf("downgrade did not deny write: %v", err)
	}
	audit, err := f.db.ListAudit(ctx, store.AuditFilter{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), RequestID: "delete-referenced", Limit: 10})
	if err != nil || len(audit.Items) != 0 {
		t.Fatal("failed mutation left audit record")
	}
	audit, err = f.db.ListAudit(ctx, store.AuditFilter{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), RequestID: "concurrent-plan", Limit: 10})
	if err != nil || len(audit.Items) != 1 || audit.Items[0].Action != "entitlement_plan.set" {
		t.Fatal("committed mutation missing request-correlated audit")
	}
}
func TestEntitlementAdminAPIAndFailureModesWithPostgres(t *testing.T) {
	f := entitlementFixture(t)
	get := adminProviderRequest(f.server, "GET", "/api/v1/admin/entitlements", f.cookie, "", "")
	if get.Code != 200 || get.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("GET %d %s", get.Code, get.Body.String())
	}
	body := entitlementBody(t, f, map[string]any{"version": 0, "plan": config.EntitlementPlan{ID: "api-plan", Name: "API plan", Rights: []string{"exact_cache"}}})
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/entitlements/plans", f.cookie, "", body); got.Code != 403 {
		t.Fatal("missing CSRF accepted")
	}
	for _, role := range []string{"viewer", "operator", "user", "team_viewer", "team_admin"} {
		var teams []string
		if strings.HasPrefix(role, "team_") || role == "user" {
			teams = []string{"platform"}
		}
		u := entitlementConsoleUser(t, f, role, teams)
		if got := adminProviderRequest(f.server, "GET", "/api/v1/admin/entitlements", u.Cookie, "", ""); got.Code != 403 {
			t.Fatalf("%s read global catalog: %d", role, got.Code)
		}
		if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/entitlements/plans", u.Cookie, u.CSRF, body); got.Code != 403 {
			t.Fatalf("%s mutated: %d", role, got.Code)
		}
	}
	wrong := strings.Replace(body, f.server.base.PlanEntitlements.Fingerprint(), strings.Repeat("0", 64), 1)
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/entitlements/plans", f.cookie, f.csrf, wrong); got.Code != 409 {
		t.Fatal("stale YAML draft accepted")
	}
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/entitlements/plans", f.cookie, f.csrf, body); got.Code != 204 {
		t.Fatalf("create %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/entitlements/plans", f.cookie, f.csrf, body); got.Code != 409 {
		t.Fatal("stale entity version accepted")
	}
	bad := entitlementBody(t, f, map[string]any{"version": 0, "plan": config.EntitlementPlan{ID: "unsafe", Name: "Unsafe", Rights: []string{"route:*"}}})
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/entitlements/plans", f.cookie, f.csrf, bad); got.Code != 400 {
		t.Fatal("arbitrary right accepted")
	}
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["entitlement_management"] = false })
	if got := adminProviderRequest(f.server, "GET", "/api/v1/admin/entitlements", f.cookie, "", ""); got.Code != 404 {
		t.Fatal("management flag ignored")
	}
	f.db.Close()
	if entitlementCheck(f, "platform", "mcp_execution") != 503 {
		t.Fatal("database outage widened rights")
	}
}
func TestEntitlementBindingRechecksAdminAndActiveTeamWithPostgres(t *testing.T) {
	f := entitlementFixture(t)
	ctx := context.Background()
	base := f.server.base.PlanEntitlements
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	team, err := f.db.CreateTeam(ctx, "Will be removed", "create-race")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `UPDATE gateway_teams SET deleted_at=now() WHERE id=$1`, team.ID); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, e := f.db.SetTeamEntitlement(ctx, base, config.TeamPlanBinding{TeamID: team.ID, PlanID: "premium"}, 0, false, "", "bind-deleting")
		result <- e
	}()
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-result; !errors.Is(err, store.ErrIdentityNotFound) {
		t.Fatalf("team removed during assignment accepted: %v", err)
	}
	if entitlementCheck(f, team.ID, "exact_cache") != 403 {
		t.Fatal("deleted team grant was published")
	}
}

func entitlementConsoleUser(t *testing.T, f rotationFixture, role string, teams []string) struct {
	User         store.ConsoleUser
	Cookie, CSRF string
} {
	t.Helper()
	var out struct {
		User         store.ConsoleUser
		Cookie, CSRF string
	}
	raw, _ := json.Marshal(map[string]any{"name": "Entitlement " + role, "role": role, "team_ids": teams})
	created := adminProviderRequest(f.server, "POST", "/api/v1/admin/users", f.cookie, f.csrf, string(raw))
	if created.Code != 201 {
		t.Fatalf("create %s=%d %s", role, created.Code, created.Body.String())
	}
	var result struct {
		User   store.ConsoleUser `json:"user"`
		Secret string            `json:"secret"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	login := adminProviderRequest(f.server, "POST", "/api/v1/admin/login", "", "", fmt.Sprintf(`{"token":%q}`, result.Secret))
	if login.Code != 200 {
		t.Fatalf("named login %d", login.Code)
	}
	cookie := login.Result().Cookies()[0]
	out.User = result.User
	out.Cookie = cookie.String()
	out.CSRF = strings.Split(cookie.Value, ".")[2]
	return out
}

func TestEntitlementCatalogCapacityIsAtomicAndAuditFailureRollsBackWithPostgres(t *testing.T) {
	f := entitlementFixture(t)
	ctx := context.Background()
	base := config.PlanEntitlementsConfig{}
	for i := 0; i < config.MaxEntitlementPlans-1; i++ {
		base.Plans = append(base.Plans, config.EntitlementPlan{ID: fmt.Sprintf("base-%d", i), Name: "Base", Rights: []string{}})
	}
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, id := range []string{"last-one", "last-two"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			_, err := f.db.SetEntitlementPlan(ctx, base, config.EntitlementPlan{ID: id, Name: "Last slot", Rights: []string{}}, 0, false, "", "capacity")
			results <- err
		}(id)
	}
	wg.Wait()
	close(results)
	success, denied := 0, 0
	for err := range results {
		if err == nil {
			success++
		} else if errors.Is(err, store.ErrEntitlementLimit) {
			denied++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || denied != 1 {
		t.Fatal("concurrent creations exceeded bounded plan capacity")
	}
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err = conn.Exec(ctx, `CREATE FUNCTION fail_entitlement_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.request_id='fail-entitlement-audit' THEN RAISE EXCEPTION 'synthetic audit failure'; END IF; RETURN NEW; END $$; CREATE TRIGGER fail_entitlement_audit BEFORE INSERT ON gateway_control_audit FOR EACH ROW EXECUTE FUNCTION fail_entitlement_audit()`); err != nil {
		t.Fatal(err)
	}
	if _, err = f.db.SetTeamEntitlement(ctx, f.server.base.PlanEntitlements, config.TeamPlanBinding{TeamID: "platform", PlanID: "premium"}, 0, false, "", "fail-entitlement-audit"); err == nil {
		t.Fatal("mutation without committed audit was accepted")
	}
	if entitlementCheck(f, "platform", "exact_cache") != 403 {
		t.Fatal("failed transaction leaked its plan assignment")
	}
	catalog, err := f.db.Entitlements(ctx, f.server.base.PlanEntitlements)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range catalog.TeamBindings {
		if b.TeamID == "platform" && (b.Source != "yaml" || b.Version != 0) {
			t.Fatal("audit rollback advanced binding version")
		}
	}
}
