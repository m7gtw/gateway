package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

// sourcesOf returns team -> membership source for one user, as the console
// lists them.
func sourcesOf(t *testing.T, s *Server, admin, userID string) map[string]string {
	t.Helper()
	w := adminGet(s, "/api/admin/users", admin)
	var list struct {
		Data []struct {
			ID          string `json:"id"`
			Memberships []struct {
				TeamID string `json:"team_id"`
				Source string `json:"source"`
			} `json:"memberships"`
		} `json:"data"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &list) != nil {
		t.Fatal("users", w.Code, w.Body.String())
	}
	for _, u := range list.Data {
		if u.ID == userID {
			out := map[string]string{}
			for _, m := range u.Memberships {
				out[m.TeamID] = m.Source
			}
			return out
		}
	}
	t.Fatal("user not listed", userID)
	return nil
}

func sameSources(got map[string]string, want map[string]string) bool {
	if len(got) != len(want) {
		return false
	}
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	return true
}

// Over OIDC with PostgreSQL: mapped groups add member memberships
// tagged idp:<group>, a group missing at the next sign-in removes its
// membership, manual memberships are never touched, an unknown group or a
// missing team creates nothing, and a console edit keeps synced rows.
func TestIdPTeamSyncAtOIDCLoginPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	t.Setenv("TEST_OWNERSHIP_DATABASE_URL", databaseURL)
	f := gatewaytest.NewFakeOIDC(t)
	s := oidcGateway(t, f)
	s.SetStore(db, 0)
	gatewaytest.InitFederatedMFAAuthority(t, s)
	c := s.config.Load()
	for _, flag := range []string{"granular_rbac", "team_scoped_console", "team_admin_console", "team_management", "identity_management", "usage_analytics", "request_logs"} {
		c.Features[flag] = true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	manual, _ := db.CreateTeam(ctx, "Manual team", "sync-manual")
	alpha, _ := db.CreateTeam(ctx, "Alpha team", "sync-alpha")
	beta, _ := db.CreateTeam(ctx, "Beta team", "sync-beta")
	digest := sha256.Sum256([]byte("gw_console_" + strings.Repeat("9", 64)))
	ana, err := db.CreateConsoleUser(ctx, "Ana Sync", "user", []string{manual.ID}, digest[:], "admin", "sync-ana")
	if err != nil {
		t.Fatal(err)
	}
	c.Admin.OIDC.SubjectUsers = map[string]string{"ana": ana.ID}
	s.base.Admin.IdPTeamSync = &config.IdPTeamSync{Mappings: []config.IdPTeamMapping{
		{Group: "g-alpha", Team: alpha.ID}, {Group: "g-alpha-2", Team: alpha.ID}, {Group: "g-beta", Team: beta.ID},
		{Group: "g-manual", Team: manual.ID}, {Group: "g-missing", Team: "team_does_not_exist"},
	}}
	login := func(code string, groups ...string) {
		t.Helper()
		f.Extra = map[string]any{"sub": "ana", "groups": groups}
		if w := oidcLogin(t, s, f, code); w.Code != 303 {
			t.Fatal("sign-in", code, w.Code, w.Body.String())
		}
	}
	adminToken := "gw_admin_test_token_with_enough_entropy"
	hash := sha256.Sum256([]byte(adminToken))
	t.Setenv("TEST_ADMIN_HASH", hex.EncodeToString(hash[:]))
	c.Admin.TokenSHA256Env = "TEST_ADMIN_HASH"
	adminLogin := adminProviderRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+adminToken+`"}`)
	if adminLogin.Code != 200 {
		t.Fatal(adminLogin.Code, adminLogin.Body.String())
	}
	admin := adminLogin.Result().Cookies()[0].String()
	teamCount := func() int {
		list, err := db.ListTeams(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	teamsBefore := teamCount()

	// Flag off: nothing is synced.
	login("off", "g-alpha")
	if got := sourcesOf(t, s, admin, ana.ID); !sameSources(got, map[string]string{manual.ID: "manual"}) {
		t.Fatal("flag off", got)
	}
	c.Features["idp_team_sync"] = true
	login("add", "g-alpha", "g-unknown", "g-missing", "g-manual")
	if got := sourcesOf(t, s, admin, ana.ID); !sameSources(got, map[string]string{manual.ID: "manual", alpha.ID: "idp:g-alpha"}) {
		t.Fatal("added", got)
	}
	if teamCount() != teamsBefore {
		t.Fatal("an unknown group or a missing team created a team")
	}
	// The membership is a member membership; the role is unchanged.
	u, _ := db.GetActiveConsoleUser(ctx, ana.ID)
	if u.Role != "user" || len(u.AdminTeamIDs) != 0 {
		t.Fatal("the IdP granted a role", u)
	}
	// Another group that maps the same team keeps it, tagged with that group.
	login("retag", "g-alpha-2", "g-beta")
	if got := sourcesOf(t, s, admin, ana.ID); !sameSources(got, map[string]string{manual.ID: "manual", alpha.ID: "idp:g-alpha-2", beta.ID: "idp:g-beta"}) {
		t.Fatal("retag", got)
	}
	// With the flag on, a console edit replaces manual memberships only.
	current, _ := db.GetActiveConsoleUser(ctx, ana.ID)
	if _, err := db.UpdateConsoleUser(store.WithIdPTeamSync(ctx), ana.ID, current.Name, "user", []string{manual.ID}, current.Version, "admin", "edit-ana"); err != nil {
		t.Fatal(err)
	}
	if got := sourcesOf(t, s, admin, ana.ID); !sameSources(got, map[string]string{manual.ID: "manual", alpha.ID: "idp:g-alpha-2", beta.ID: "idp:g-beta"}) {
		t.Fatal("console edit dropped synced memberships", got)
	}
	// Groups gone from the claims remove their memberships; the manual one
	// stays, even with a group that maps its team gone.
	login("remove")
	if got := sourcesOf(t, s, admin, ana.ID); !sameSources(got, map[string]string{manual.ID: "manual"}) {
		t.Fatal("removed", got)
	}
	conn := testDBConn(t, ctx)
	var actions []string
	if err := conn.QueryRow(ctx, `SELECT array_agg(action||' '||target_id ORDER BY id) FROM gateway_identity_audit WHERE action LIKE 'membership.idp_%' AND request_id NOT IN ('x')`).Scan(&actions); err != nil {
		t.Fatal(err)
	}
	want := []string{"membership.idp_add " + ana.ID + "/" + alpha.ID, "membership.idp_add " + ana.ID + "/" + beta.ID, "membership.idp_remove " + ana.ID + "/" + alpha.ID, "membership.idp_remove " + ana.ID + "/" + beta.ID, "membership.idp_retag " + ana.ID + "/" + alpha.ID}
	sort.Strings(actions)
	sort.Strings(want)
	if strings.Join(actions, ",") != strings.Join(want, ",") {
		t.Fatal("audit", actions)
	}
	// A malformed claim counts as no groups: it can only remove.
	login("again", "g-beta")
	f.Extra = map[string]any{"sub": "ana", "groups": []any{"g-beta", 7}}
	if w := oidcLogin(t, s, f, "malformed"); w.Code != 303 {
		t.Fatal(w.Code)
	}
	if got := sourcesOf(t, s, admin, ana.ID); !sameSources(got, map[string]string{manual.ID: "manual"}) {
		t.Fatal("malformed claim", got)
	}
	// A team administrator is never synced: without membership_roles each
	// of its memberships administers the team.
	bo, err := db.CreateConsoleUser(ctx, "Bo Admin", "team_admin", []string{manual.ID}, sha256Sum("bo-secret"), "admin", "sync-bo")
	if err != nil {
		t.Fatal(err)
	}
	c.Admin.OIDC.SubjectUsers["bo"] = bo.ID
	f.Extra = map[string]any{"sub": "bo", "groups": []string{"g-beta"}}
	if w := oidcLogin(t, s, f, "bo"); w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	if got := sourcesOf(t, s, admin, bo.ID); !sameSources(got, map[string]string{manual.ID: "manual"}) {
		t.Fatal("team admin synced", got)
	}
	// Promoting a synced user to team admin drops its synced memberships, so
	// the IdP never ends up granting administration.
	login("before-promotion", "g-beta")
	current, _ = db.GetActiveConsoleUser(ctx, ana.ID)
	if _, err := db.UpdateConsoleUser(store.WithIdPTeamSync(ctx), ana.ID, current.Name, "team_admin", []string{manual.ID}, current.Version, "admin", "promote-ana"); err != nil {
		t.Fatal(err)
	}
	if got := sourcesOf(t, s, admin, ana.ID); !sameSources(got, map[string]string{manual.ID: "manual"}) {
		t.Fatal("promotion kept synced memberships", got)
	}
	current, _ = db.GetActiveConsoleUser(ctx, ana.ID)
	if _, err := db.UpdateConsoleUser(ctx, ana.ID, current.Name, "user", []string{manual.ID}, current.Version, "admin", "demote-ana"); err != nil {
		t.Fatal(err)
	}
	// With the flag off, a console edit replaces every membership, synced
	// ones included, so nothing is frozen.
	login("before-flag-off", "g-beta")
	c.Features["idp_team_sync"] = false
	current, _ = db.GetActiveConsoleUser(ctx, ana.ID)
	if _, err := db.UpdateConsoleUser(ctx, ana.ID, current.Name, "user", []string{manual.ID}, current.Version, "admin", "flag-off-edit"); err != nil {
		t.Fatal(err)
	}
	if got := sourcesOf(t, s, admin, ana.ID); !sameSources(got, map[string]string{manual.ID: "manual"}) {
		t.Fatal("flag-off edit kept synced memberships", got)
	}
	c.Features["idp_team_sync"] = true
	// A disabled user loses synced memberships but never gains one.
	login("before-disable", "g-beta")
	if err := db.DisableConsoleUser(ctx, ana.ID, "admin", "disable-ana"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.SyncIdPTeams(ctx, ana.ID, map[string]string{alpha.ID: "g-alpha"}, "scim", "disabled-sync"); err != nil {
		t.Fatal(err)
	}
	var rows []string
	if err := testDBConn(t, ctx).QueryRow(ctx, `SELECT COALESCE(array_agg(team_id||'='||source ORDER BY team_id),ARRAY[]::text[]) FROM gateway_console_user_teams WHERE user_id=$1`, ana.ID).Scan(&rows); err != nil || len(rows) != 1 || rows[0] != manual.ID+"=manual" {
		t.Fatal("disabled sync", rows, err)
	}
	if _, err := testDBConn(t, ctx).Exec(ctx, `UPDATE gateway_console_users SET disabled_at=NULL,disabled_by=NULL,sessions_not_before=NULL WHERE id=$1`, ana.ID); err != nil {
		t.Fatal(err)
	}
	// With source scim, sign-in does not sync.
	s.base.Admin.IdPTeamSync.Source = "scim"
	login("scim-source", "g-beta")
	if got := sourcesOf(t, s, admin, ana.ID); !sameSources(got, map[string]string{manual.ID: "manual"}) {
		t.Fatal("login synced with source scim", got)
	}
}

// A provider that sends groups only when the groups scope is asked for, as
// Dex does with its LDAP connector: with the default request (openid, the
// authorize URL as before) the ID token carries no groups and nothing is
// synced; with admin.oidc.scopes naming groups the authorize URL asks for
// it, the claim arrives, and idp_team_sync adds the mapped membership.
func TestIdPTeamSyncDexGroupsScopePostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	t.Setenv("TEST_OWNERSHIP_DATABASE_URL", databaseURL)
	f := gatewaytest.NewFakeOIDC(t)
	s := oidcGateway(t, f)
	s.SetStore(db, 0)
	gatewaytest.InitFederatedMFAAuthority(t, s)
	c := s.config.Load()
	for _, flag := range []string{"granular_rbac", "team_scoped_console", "team_admin_console", "team_management", "identity_management", "idp_team_sync"} {
		c.Features[flag] = true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	manual, _ := db.CreateTeam(ctx, "Manual team", "dex-manual")
	ldap, _ := db.CreateTeam(ctx, "LDAP engineers", "dex-ldap")
	ana, err := db.CreateConsoleUser(ctx, "Ana Dex", "user", []string{manual.ID}, sha256Sum("dex-ana-secret"), "admin", "dex-ana")
	if err != nil {
		t.Fatal(err)
	}
	c.Admin.OIDC.SubjectUsers = map[string]string{"ana": ana.ID}
	s.base.Admin.IdPTeamSync = &config.IdPTeamSync{Mappings: []config.IdPTeamMapping{{Group: "engineers", Team: ldap.ID}}}
	f.Extra = map[string]any{"sub": "ana"}
	f.ScopedClaims = map[string]map[string]any{"groups": {"groups": []string{"engineers"}}}
	adminToken := "gw_admin_test_token_with_enough_entropy"
	hash := sha256.Sum256([]byte(adminToken))
	t.Setenv("TEST_ADMIN_HASH", hex.EncodeToString(hash[:]))
	c.Admin.TokenSHA256Env = "TEST_ADMIN_HASH"
	adminLogin := adminProviderRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+adminToken+`"}`)
	if adminLogin.Code != 200 {
		t.Fatal(adminLogin.Code, adminLogin.Body.String())
	}
	admin := adminLogin.Result().Cookies()[0].String()

	if w := oidcLogin(t, s, f, "default-scopes"); w.Code != 303 {
		t.Fatal("sign-in", w.Code, w.Body.String())
	}
	if f.Scope != "openid" {
		t.Fatalf("the default request changed: scope=%q", f.Scope)
	}
	if got := sourcesOf(t, s, admin, ana.ID); !sameSources(got, map[string]string{manual.ID: "manual"}) {
		t.Fatal("synced without the groups claim", got)
	}

	c.Admin.OIDC.Scopes = []string{"openid", "profile", "email", "groups"}
	if w := oidcLogin(t, s, f, "groups-scope"); w.Code != 303 {
		t.Fatal("sign-in", w.Code, w.Body.String())
	}
	if f.Scope != "openid profile email groups" {
		t.Fatalf("the configured request: scope=%q", f.Scope)
	}
	if got := sourcesOf(t, s, admin, ana.ID); !sameSources(got, map[string]string{manual.ID: "manual", ldap.ID: "idp:engineers"}) {
		t.Fatal("the Dex groups claim did not reach idp_team_sync", got)
	}
}

// With SCIM groups: a mapped externalId adds the membership when the IdP
// adds the member, and removing the member or the group removes it.
func TestIdPTeamSyncFromSCIMPostgres(t *testing.T) {
	s, db, admin := ownershipFixture(t, "http://127.0.0.1:1")
	const token = "scim_provisioning_token_with_entropy"
	hash := sha256.Sum256([]byte(token))
	t.Setenv("TEST_SCIM_HASH", hex.EncodeToString(hash[:]))
	c := s.config.Load()
	c.Admin.SCIMSHA256Env = "TEST_SCIM_HASH"
	for _, flag := range []string{"scim", "scim_groups", "granular_rbac", "idp_team_sync"} {
		c.Features[flag] = true
	}
	ctx := context.Background()
	team, _ := db.CreateTeam(ctx, "SCIM synced", "scim-sync")
	s.base.Admin.IdPTeamSync = &config.IdPTeamSync{Source: "scim", Mappings: []config.IdPTeamMapping{{Group: "ext-eng", Team: team.ID}}}
	w := gatewaytest.SCIMRequest(s, "POST", "/scim/v2/Users", token, `{"userName":"cai@example.com","externalId":"sub-cai"}`)
	var user struct{ ID string }
	json.Unmarshal(w.Body.Bytes(), &user)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	w = gatewaytest.SCIMRequest(s, "POST", "/scim/v2/Groups", token, `{"displayName":"Engineering","externalId":"ext-eng","members":[{"value":"`+user.ID+`"}]}`)
	var group struct{ ID string }
	json.Unmarshal(w.Body.Bytes(), &group)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	if got := sourcesOf(t, s, admin, user.ID); !sameSources(got, map[string]string{team.ID: "idp:ext-eng"}) {
		t.Fatal("SCIM add", got)
	}
	w = gatewaytest.SCIMRequest(s, "PATCH", "/scim/v2/Groups/"+group.ID, token, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"remove","path":"members[value eq \"`+user.ID+`\"]"}]}`)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if got := sourcesOf(t, s, admin, user.ID); len(got) != 0 {
		t.Fatal("SCIM remove", got)
	}
	w = gatewaytest.SCIMRequest(s, "PATCH", "/scim/v2/Groups/"+group.ID, token, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"add","path":"members","value":[{"value":"`+user.ID+`"}]}]}`)
	if w.Code != 200 || !sameSources(sourcesOf(t, s, admin, user.ID), map[string]string{team.ID: "idp:ext-eng"}) {
		t.Fatal("SCIM re-add", w.Code, sourcesOf(t, s, admin, user.ID))
	}
	if w := gatewaytest.SCIMRequest(s, "DELETE", "/scim/v2/Groups/"+group.ID, token, ""); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if got := sourcesOf(t, s, admin, user.ID); len(got) != 0 {
		t.Fatal("SCIM group deletion", got)
	}
}

// RFC 7644 section 3.5.2.2: a PATCH remove on members with no value (absent or
// null) removes every member, and operations apply in order. Team sync then
// removes only that group's idp: memberships: manual memberships, in the
// synced team or another, and memberships another group holds stay. The
// same PATCH twice leaves the same state and writes no second removal.
func TestSCIMPatchRemovesAllMembersPostgres(t *testing.T) {
	s, db, admin := ownershipFixture(t, "http://127.0.0.1:1")
	const token = "scim_provisioning_token_with_entropy"
	hash := sha256.Sum256([]byte(token))
	t.Setenv("TEST_SCIM_HASH", hex.EncodeToString(hash[:]))
	c := s.config.Load()
	c.Admin.SCIMSHA256Env = "TEST_SCIM_HASH"
	for _, flag := range []string{"scim", "scim_groups", "granular_rbac", "idp_team_sync"} {
		c.Features[flag] = true
	}
	ctx := context.Background()
	eng, _ := db.CreateTeam(ctx, "SCIM engineering", "scim-remove-all")
	ops, _ := db.CreateTeam(ctx, "SCIM operations", "scim-remove-all")
	other, _ := db.CreateTeam(ctx, "Manual only", "scim-remove-all")
	s.base.Admin.IdPTeamSync = &config.IdPTeamSync{Source: "scim", Mappings: []config.IdPTeamMapping{{Group: "ext-eng", Team: eng.ID}, {Group: "ext-ops", Team: ops.ID}}}
	newUser := func(name string, manual ...string) string {
		t.Helper()
		w := gatewaytest.SCIMRequest(s, "POST", "/scim/v2/Users", token, `{"userName":"`+name+`@example.com","externalId":"sub-`+name+`"}`)
		var u struct{ ID string }
		if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &u) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		if len(manual) > 0 {
			current, err := db.GetActiveConsoleUser(ctx, u.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.UpdateConsoleUser(store.WithIdPTeamSync(ctx), u.ID, current.Name, "user", manual, current.Version, "admin", "manual-"+name); err != nil {
				t.Fatal(err)
			}
		}
		return u.ID
	}
	// ana has a manual membership elsewhere, bia a manual one in the synced
	// team itself, cai is also in another synced group.
	ana, bia, cai := newUser("ana", other.ID), newUser("bia", eng.ID), newUser("cai")
	member := func(ids ...string) string {
		var out []string
		for _, id := range ids {
			out = append(out, `{"value":"`+id+`"}`)
		}
		return "[" + strings.Join(out, ",") + "]"
	}
	group := func(body string) string {
		t.Helper()
		w := gatewaytest.SCIMRequest(s, "POST", "/scim/v2/Groups", token, body)
		var g struct{ ID string }
		if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &g) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		return g.ID
	}
	engGroup := group(`{"displayName":"Engineering","externalId":"ext-eng","members":` + member(ana, bia, cai) + `}`)
	group(`{"displayName":"Operations","externalId":"ext-ops","members":` + member(cai) + `}`)
	patch := func(ops string) []string {
		t.Helper()
		w := gatewaytest.SCIMRequest(s, "PATCH", "/scim/v2/Groups/"+engGroup, token, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[`+ops+`]}`)
		var g struct {
			Members []struct{ Value string } `json:"members"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &g) != nil {
			t.Fatal(ops, w.Code, w.Body.String())
		}
		got := []string{}
		for _, m := range g.Members {
			got = append(got, m.Value)
		}
		sort.Strings(got)
		return got
	}
	full := map[string]map[string]string{
		ana: {other.ID: "manual", eng.ID: "idp:ext-eng"},
		bia: {eng.ID: "manual"},
		cai: {eng.ID: "idp:ext-eng", ops.ID: "idp:ext-ops"},
	}
	emptied := map[string]map[string]string{
		ana: {other.ID: "manual"},
		bia: {eng.ID: "manual"},
		cai: {ops.ID: "idp:ext-ops"},
	}
	expect := func(step string, want map[string]map[string]string) {
		t.Helper()
		for id, sources := range want {
			if got := sourcesOf(t, s, admin, id); !sameSources(got, sources) {
				t.Fatal(step, id, got, sources)
			}
		}
	}
	conn := testDBConn(t, ctx)
	removals := func() int {
		t.Helper()
		var n int
		if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit WHERE action='membership.idp_remove' AND target_id=ANY($1)`, []string{ana + "/" + eng.ID, cai + "/" + eng.ID}).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	all := []string{ana, bia, cai}
	sort.Strings(all)
	expect("created", full)
	for _, removeAll := range []string{`{"op":"remove","path":"members"}`, `{"op":"remove","path":"members","value":null}`} {
		before := removals()
		if got := patch(removeAll); len(got) != 0 {
			t.Fatal(removeAll, "kept members", got)
		}
		expect(removeAll, emptied)
		if removals() != before+2 {
			t.Fatal(removeAll, "audit rows of the removals", removals()-before)
		}
		// Idempotent: the same PATCH again changes nothing and audits no
		// second removal.
		if got := patch(removeAll); len(got) != 0 {
			t.Fatal(removeAll, "second run", got)
		}
		expect(removeAll+" twice", emptied)
		if removals() != before+2 {
			t.Fatal(removeAll, "second run audited a removal")
		}
		if got := patch(`{"op":"add","path":"members","value":` + member(ana, bia, cai) + `}`); strings.Join(got, ",") != strings.Join(all, ",") {
			t.Fatal("re-add", got)
		}
		expect("re-added", full)
	}
	// Order within one PATCH: remove all then add keeps only what was added;
	// add then remove all leaves none.
	if got := patch(`{"op":"remove","path":"members"},{"op":"add","path":"members","value":` + member(cai) + `}`); strings.Join(got, ",") != cai {
		t.Fatal("remove all, then add", got)
	}
	expect("remove all, then add", map[string]map[string]string{ana: emptied[ana], bia: emptied[bia], cai: full[cai]})
	if got := patch(`{"op":"add","path":"members","value":` + member(ana) + `},{"op":"remove","path":"members"}`); len(got) != 0 {
		t.Fatal("add, then remove all", got)
	}
	expect("add, then remove all", emptied)
	// A filtered remove then an add of the same member keeps it.
	patch(`{"op":"add","path":"members","value":` + member(cai) + `}`)
	if got := patch(`{"op":"remove","path":"members[value eq \"` + cai + `\"]"},{"op":"add","path":"members","value":` + member(cai) + `}`); strings.Join(got, ",") != cai {
		t.Fatal("remove then add one member", got)
	}
	var updates int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit WHERE action='scim_group_update' AND target_id=$1`, engGroup).Scan(&updates); err != nil || updates == 0 {
		t.Fatal("no group audit row", updates, err)
	}
}

// A SCIM group change whose team sync fails answers 503 and changes nothing,
// so the IdP's retry of the same PATCH or DELETE does the whole work: the
// group change and the removal of the membership it drops. Before, the group
// change committed first, the retry saw an empty (or deleted) group, synced
// nobody and answered 200 (or 404), and the removed member kept the team.
func TestSCIMGroupRetryAfterFailedTeamSyncPostgres(t *testing.T) {
	for _, tc := range []struct{ name, method, body string }{
		{"patch remove all", "PATCH", `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"remove","path":"members"}]}`},
		{"delete", "DELETE", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, db, admin := ownershipFixture(t, "http://127.0.0.1:1")
			const token = "scim_provisioning_token_with_entropy"
			hash := sha256.Sum256([]byte(token))
			t.Setenv("TEST_SCIM_HASH", hex.EncodeToString(hash[:]))
			c := s.config.Load()
			c.Admin.SCIMSHA256Env = "TEST_SCIM_HASH"
			for _, flag := range []string{"scim", "scim_groups", "granular_rbac", "idp_team_sync"} {
				c.Features[flag] = true
			}
			ctx := context.Background()
			eng, _ := db.CreateTeam(ctx, "SCIM engineering", "scim-retry")
			s.base.Admin.IdPTeamSync = &config.IdPTeamSync{Source: "scim", Mappings: []config.IdPTeamMapping{{Group: "ext-eng", Team: eng.ID}}}
			w := gatewaytest.SCIMRequest(s, "POST", "/scim/v2/Users", token, `{"userName":"ana@example.com","externalId":"sub-ana"}`)
			var u struct{ ID string }
			if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &u) != nil {
				t.Fatal(w.Code, w.Body.String())
			}
			w = gatewaytest.SCIMRequest(s, "POST", "/scim/v2/Groups", token, `{"displayName":"Engineering","externalId":"ext-eng","members":[{"value":"`+u.ID+`"}]}`)
			var g struct{ ID string }
			if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &g) != nil {
				t.Fatal(w.Code, w.Body.String())
			}
			if got := sourcesOf(t, s, admin, u.ID); !sameSources(got, map[string]string{eng.ID: "idp:ext-eng"}) {
				t.Fatal("setup", got)
			}
			conn := testDBConn(t, ctx)
			if _, err := conn.Exec(ctx, `CREATE FUNCTION scim_retry_fail() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'injected'; END$$;
CREATE TRIGGER scim_retry_fail BEFORE DELETE ON gateway_console_user_teams FOR EACH ROW EXECUTE FUNCTION scim_retry_fail()`); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_, _ = conn.Exec(context.Background(), `DROP TRIGGER IF EXISTS scim_retry_fail ON gateway_console_user_teams; DROP FUNCTION IF EXISTS scim_retry_fail()`)
			})
			if w := gatewaytest.SCIMRequest(s, tc.method, "/scim/v2/Groups/"+g.ID, token, tc.body); w.Code != 503 {
				t.Fatal("failed sync", w.Code, w.Body.String())
			}
			if _, err := conn.Exec(ctx, `DROP TRIGGER scim_retry_fail ON gateway_console_user_teams`); err != nil {
				t.Fatal(err)
			}
			want := 200
			if tc.method == "DELETE" {
				want = 204
			}
			if w := gatewaytest.SCIMRequest(s, tc.method, "/scim/v2/Groups/"+g.ID, token, tc.body); w.Code != want {
				t.Fatal("retry", w.Code, w.Body.String())
			}
			if got := sourcesOf(t, s, admin, u.ID); len(got) != 0 {
				t.Fatal("the member removed by the IdP keeps the mapped team after the retry", got)
			}
		})
	}
}

// The mapping API: global administrators only, exact team IDs that exist,
// versioned, revertible.
func TestIdPTeamSyncSettingsPostgres(t *testing.T) {
	s, db, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	c := s.config.Load()
	c.Features["granular_rbac"] = true
	team, _ := db.CreateTeam(context.Background(), "Mapped", "mapped")
	if got := adminGet(s, "/api/v1/admin/idp-team-sync", admin); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["idp_team_sync"] = true })
	put := func(cookie, token string, version int64, mappings string) (int, string) {
		got := adminPut(s, "/api/v1/admin/idp-team-sync", cookie, token, `{"version":`+strconv.FormatInt(version, 10)+`,"mappings":`+mappings+`}`)
		return got.Code, got.Body.String()
	}
	if code, body := put(admin, csrf, 0, `[{"group":"g","team":"team_missing"}]`); code != 400 {
		t.Fatal("unknown team accepted", code, body)
	}
	if code, body := put(admin, csrf, 0, `[{"group":"g","team":"`+team.ID+`"},{"group":"g","team":"`+team.ID+`"}]`); code != 400 {
		t.Fatal("duplicate accepted", code, body)
	}
	if code, body := put(admin, csrf, 0, `[{"group":"g","team":"`+team.ID+`","role":"admin"}]`); code != 400 {
		t.Fatal("a mapping cannot carry a role", code, body)
	}
	if code, body := put(admin, csrf, 0, `[{"group":"g","team":"`+team.ID+`"}]`); code != 200 || !strings.Contains(body, `"source":"console"`) {
		t.Fatal("save", code, body)
	}
	if code, _ := put(admin, csrf, 0, `[]`); code != 409 {
		t.Fatal("stale version", code)
	}
	_, teamAdmin := namedConsoleUser(t, s, admin, csrf, "team_admin", team.ID)
	if code, _ := put(teamAdmin, strings.Split(teamAdmin, ".")[2], 1, `[]`); code != 403 {
		t.Fatal("team admin changed the mapping", code)
	}
	if got := adminDeleteBody(s, "/api/v1/admin/idp-team-sync", admin, csrf, `{"version":1}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"source":"none"`) {
		t.Fatal("revert", got.Code, got.Body.String())
	}
}

// Over SAML: the groups attribute of the signed assertion syncs, and a
// replayed assertion is refused before it could restore an old group set.
func TestIdPTeamSyncAtSAMLLoginPostgres(t *testing.T) {
	f := newSAMLFixture(t)
	c := f.Server.config.Load()
	for _, flag := range []string{"granular_rbac", "team_scoped_console", "team_management", "identity_management", "usage_analytics", "request_logs", "idp_team_sync"} {
		c.Features[flag] = true
	}
	ctx := context.Background()
	manual, _ := f.DB.CreateTeam(ctx, "SAML manual", "saml-manual")
	synced, _ := f.DB.CreateTeam(ctx, "SAML synced", "saml-synced")
	current, _ := f.DB.GetActiveConsoleUser(ctx, f.UserID)
	if _, err := f.DB.UpdateConsoleUser(ctx, f.UserID, current.Name, "user", []string{manual.ID}, current.Version, "admin", "saml-user"); err != nil {
		t.Fatal(err)
	}
	f.Server.base.Admin.IdPTeamSync = &config.IdPTeamSync{SAMLGroupsAttribute: "memberOf", Mappings: []config.IdPTeamMapping{{Group: "cn=eng", Team: synced.ID}}}
	nameID := "persistent-subject"
	teams := func() map[string]bool {
		u, err := f.DB.GetActiveConsoleUser(ctx, f.UserID)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, id := range u.TeamIDs {
			out[id] = true
		}
		return out
	}
	flow, relay, requestID := f.Start(t)
	withGroup := f.WithAttributes(t, requestID, nameID, map[string][]string{"memberOf": {"cn=eng", "cn=unknown"}})
	if w := f.Callback(t, flow, relay, withGroup); w.Code != 303 {
		t.Fatal("sign-in", w.Code, w.Body.String())
	}
	if got := teams(); !got[manual.ID] || !got[synced.ID] || len(got) != 2 {
		t.Fatal("SAML add", got)
	}
	flow2, relay2, requestID2 := f.Start(t)
	if w := f.Callback(t, flow2, relay2, f.WithAttributes(t, requestID2, nameID, nil)); w.Code != 303 {
		t.Fatal("second sign-in", w.Code, w.Body.String())
	}
	if got := teams(); !got[manual.ID] || got[synced.ID] {
		t.Fatal("SAML remove", got)
	}
	// Replaying the first assertion is refused and does not bring the group back.
	if w := f.Callback(t, flow, relay, withGroup); w.Code != 401 {
		t.Fatal("replay", w.Code)
	}
	if got := teams(); got[synced.ID] {
		t.Fatal("a replayed assertion restored a synced membership")
	}
}

// scimSyncWorld is a gateway with SCIM groups and IdP team sync from SCIM
// on, teams named by the mapping's groups, and helpers that provision users
// and groups and read memberships.
type scimSyncWorld struct {
	s     *Server
	db    *store.Store
	admin string
	teams map[string]string
}

const scimSyncToken = "scim_provisioning_token_with_entropy"

func newSCIMSyncWorld(t *testing.T, groups ...string) *scimSyncWorld {
	t.Helper()
	s, db, admin := ownershipFixture(t, "http://127.0.0.1:1")
	hash := sha256.Sum256([]byte(scimSyncToken))
	t.Setenv("TEST_SCIM_HASH", hex.EncodeToString(hash[:]))
	c := s.config.Load()
	c.Admin.SCIMSHA256Env = "TEST_SCIM_HASH"
	for _, flag := range []string{"scim", "scim_groups", "granular_rbac", "idp_team_sync"} {
		c.Features[flag] = true
	}
	w := &scimSyncWorld{s: s, db: db, admin: admin, teams: map[string]string{}}
	mappings := []config.IdPTeamMapping{}
	for i, group := range groups {
		team, err := db.CreateTeam(context.Background(), "SCIM team "+group, "scim-team-"+strconv.Itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		w.teams[group] = team.ID
		mappings = append(mappings, config.IdPTeamMapping{Group: group, Team: team.ID})
	}
	s.base.Admin.IdPTeamSync = &config.IdPTeamSync{Source: "scim", Mappings: mappings}
	return w
}

func (w *scimSyncWorld) user(t *testing.T, name string) string {
	t.Helper()
	got := gatewaytest.SCIMRequest(w.s, "POST", "/scim/v2/Users", scimSyncToken, `{"userName":"`+name+`@example.com","externalId":"sub-`+name+`"}`)
	var u struct{ ID string }
	if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &u) != nil {
		t.Fatal(got.Code, got.Body.String())
	}
	return u.ID
}

func (w *scimSyncWorld) group(t *testing.T, body string) string {
	t.Helper()
	got := gatewaytest.SCIMRequest(w.s, "POST", "/scim/v2/Groups", scimSyncToken, body)
	var g struct{ ID string }
	if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &g) != nil {
		t.Fatal(got.Code, got.Body.String())
	}
	return g.ID
}

func (w *scimSyncWorld) patch(t *testing.T, group, operations string) {
	t.Helper()
	if got := gatewaytest.SCIMRequest(w.s, "PATCH", "/scim/v2/Groups/"+group, scimSyncToken, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":`+operations+`}`); got.Code != 200 {
		t.Fatal("patch", got.Code, got.Body.String())
	}
}

// A membership an earlier failure left behind (a user holding a group's
// idp: tag without being in the group) is reconciled at the group's next
// change, whoever that change moves.
func TestSCIMGroupChangeReconcilesLeftoverMembershipsPostgres(t *testing.T) {
	w := newSCIMSyncWorld(t, "ext-eng")
	ana, bob, carol := w.user(t, "ana"), w.user(t, "bob"), w.user(t, "carol")
	group := w.group(t, `{"displayName":"Engineering","externalId":"ext-eng","members":[{"value":"`+ana+`"}]}`)
	ctx := context.Background()
	conn := testDBConn(t, ctx)
	if _, err := conn.Exec(ctx, `INSERT INTO gateway_console_user_teams(user_id,team_id,role,source) VALUES($1,$2,'member','idp:ext-eng')`, carol, w.teams["ext-eng"]); err != nil {
		t.Fatal(err)
	}
	w.patch(t, group, `[{"op":"add","path":"members","value":[{"value":"`+bob+`"}]}]`)
	if got := sourcesOf(t, w.s, w.admin, carol); len(got) != 0 {
		t.Fatal("a leftover membership outlived the group's next change", got)
	}
	for _, user := range []string{ana, bob} {
		if got := sourcesOf(t, w.s, w.admin, user); !sameSources(got, map[string]string{w.teams["ext-eng"]: "idp:ext-eng"}) {
			t.Fatal("a member's membership", user, got)
		}
	}
}

// Under the mapping a group was last synced with, a change of the group
// syncs only the members it added or removed: a member it left as it was
// keeps what it has, so a large group's change is one small transaction. A
// change of the group's identity (the displayName of a group without an
// externalId, which its memberships carry as a tag) syncs every member, and
// so does the first change after the mapping changed
// (TestSCIMGroupRepushAfterAMappingChangeSyncsEveryMemberPostgres).
func TestSCIMGroupChangeSyncsOnlyWhoItMovesPostgres(t *testing.T) {
	w := newSCIMSyncWorld(t, "ext-eng", "Platform", "Platform core")
	ana, bob, carol := w.user(t, "ana"), w.user(t, "bob"), w.user(t, "carol")
	group := w.group(t, `{"displayName":"Engineering","externalId":"ext-eng","members":[{"value":"`+ana+`"}]}`)
	ctx := context.Background()
	conn := testDBConn(t, ctx)
	// A drift the change does not cause: ana's membership gone.
	if _, err := conn.Exec(ctx, `DELETE FROM gateway_console_user_teams WHERE user_id=$1`, ana); err != nil {
		t.Fatal(err)
	}
	w.patch(t, group, `[{"op":"add","path":"members","value":[{"value":"`+bob+`"}]}]`)
	if got := sourcesOf(t, w.s, w.admin, bob); !sameSources(got, map[string]string{w.teams["ext-eng"]: "idp:ext-eng"}) {
		t.Fatal("the member added", got)
	}
	if got := sourcesOf(t, w.s, w.admin, ana); len(got) != 0 {
		t.Fatal("a member the change left as it was was synced", got)
	}
	platform := w.group(t, `{"displayName":"Platform","members":[{"value":"`+carol+`"},{"value":"`+ana+`"}]}`)
	if _, err := conn.Exec(ctx, `DELETE FROM gateway_console_user_teams WHERE user_id=$1 AND team_id=$2`, ana, w.teams["Platform"]); err != nil {
		t.Fatal(err)
	}
	w.patch(t, platform, `[{"op":"replace","path":"displayName","value":"Platform core"}]`)
	// Each synced member gets every team its groups map to: ana's second
	// group's team came back with the first sync of her.
	for user, want := range map[string]map[string]string{
		carol: {w.teams["Platform core"]: "idp:Platform core"},
		ana:   {w.teams["Platform core"]: "idp:Platform core", w.teams["ext-eng"]: "idp:ext-eng"},
	} {
		if got := sourcesOf(t, w.s, w.admin, user); !sameSources(got, want) {
			t.Fatal("a member after the group's identity changed", user, got)
		}
	}
	// The same drift under a mapping the group was not synced with: its
	// next change syncs every member, ana included.
	if _, err := conn.Exec(ctx, `DELETE FROM gateway_console_user_teams WHERE user_id=$1 AND team_id=$2`, ana, w.teams["ext-eng"]); err != nil {
		t.Fatal(err)
	}
	mapping := w.s.base.Admin.IdPTeamSync
	w.s.base.Admin.IdPTeamSync = &config.IdPTeamSync{Source: "scim", Mappings: append([]config.IdPTeamMapping{{Group: "unused", Team: w.teams["Platform"]}}, mapping.Mappings...)}
	w.patch(t, group, `[{"op":"remove","path":"members[value eq \"`+bob+`\"]"}]`)
	if got := sourcesOf(t, w.s, w.admin, ana); got[w.teams["ext-eng"]] != "idp:ext-eng" {
		t.Fatal("a member after the mapping changed", got)
	}
}

// A mapping change followed by the identity provider's identical re-push of
// a group syncs every member, though the push moves none: each group
// records the mapping it was last synced under, and a push under another
// one takes the de-mapped team from every member and gives the team mapped
// now. The next identical push, under the same mapping, again syncs only
// who it moves, so a drift it does not cause stays.
func TestSCIMGroupRepushAfterAMappingChangeSyncsEveryMemberPostgres(t *testing.T) {
	w := newSCIMSyncWorld(t, "ext-eng", "ext-ops")
	ana, bob := w.user(t, "ana"), w.user(t, "bob")
	body := `{"displayName":"Engineering","externalId":"ext-eng","members":[{"value":"` + ana + `"},{"value":"` + bob + `"}]}`
	group := w.group(t, body)
	repush := func() {
		t.Helper()
		if got := gatewaytest.SCIMRequest(w.s, "PUT", "/scim/v2/Groups/"+group, scimSyncToken, body); got.Code != 200 {
			t.Fatal("re-push", got.Code, got.Body.String())
		}
	}
	for _, user := range []string{ana, bob} {
		if got := sourcesOf(t, w.s, w.admin, user); !sameSources(got, map[string]string{w.teams["ext-eng"]: "idp:ext-eng"}) {
			t.Fatal("a member before the mapping changed", user, got)
		}
	}
	// The administrator maps the group to the ops team instead.
	w.s.base.Admin.IdPTeamSync = &config.IdPTeamSync{Source: "scim", Mappings: []config.IdPTeamMapping{{Group: "ext-eng", Team: w.teams["ext-ops"]}}}
	repush()
	for _, user := range []string{ana, bob} {
		if got := sourcesOf(t, w.s, w.admin, user); !sameSources(got, map[string]string{w.teams["ext-ops"]: "idp:ext-eng"}) {
			t.Fatal("a member after an identical re-push under the new mapping", user, got)
		}
	}
	ctx := context.Background()
	conn := testDBConn(t, ctx)
	if _, err := conn.Exec(ctx, `DELETE FROM gateway_console_user_teams WHERE user_id=$1`, ana); err != nil {
		t.Fatal(err)
	}
	repush()
	if got := sourcesOf(t, w.s, w.admin, ana); len(got) != 0 {
		t.Fatal("an identical re-push under the same mapping synced a member it did not move", got)
	}
}

// The first change of a large group under a mapping it was not synced
// with (its first after an upgrade, or after the mapping changed) syncs
// every member in the change's transaction, under the admin bound at its
// default (5 s): here 10,001 members. The sync reads and writes in sets, a
// fixed number of statements; one sync a member took several times the
// bound.
func TestSCIMLargeGroupWholeSyncFitsTheAdminBoundPostgres(t *testing.T) {
	w := newSCIMSyncWorld(t, "ext-eng")
	w.s.databaseBounds.admin.Store(int64(5 * time.Second))
	ctx := context.Background()
	conn := testDBConn(t, ctx)
	rows, err := conn.Query(ctx, `WITH u AS (INSERT INTO gateway_console_users(name,role,token_sha256)
 SELECT 'bulk-'||n||'@example.com','user',sha256(convert_to('bulk-'||n,'UTF8')) FROM generate_series(1,10000) n RETURNING id,name)
INSERT INTO gateway_scim_users(user_id,user_name) SELECT id,name FROM u RETURNING user_id`)
	if err != nil {
		t.Fatal(err)
	}
	members := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		members = append(members, id)
	}
	if rows.Close(); rows.Err() != nil || len(members) != 10000 {
		t.Fatal(rows.Err(), len(members))
	}
	// The group as a release that did not record mappings left it.
	g, err := w.db.CreateSCIMGroup(ctx, "Engineering", "ext-eng", members, "req-bulk", nil)
	if err != nil {
		t.Fatal(err)
	}
	ana := w.user(t, "ana")
	start := time.Now()
	got := gatewaytest.SCIMRequest(w.s, "PATCH", "/scim/v2/Groups/"+g.ID, scimSyncToken, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"add","path":"members","value":[{"value":"`+ana+`"}]}]}`)
	took := time.Since(start)
	t.Logf("SCIM whole sync of %d members: %s (admin bound 5 s)", len(members)+1, took)
	if got.Code != 200 {
		t.Fatalf("the change of a 10,000-member group: %d after %s %s", got.Code, took, got.Body.String())
	}
	var synced int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_console_user_teams WHERE team_id=$1 AND source='idp:ext-eng'`, w.teams["ext-eng"]).Scan(&synced); err != nil || synced != len(members)+1 {
		t.Fatal("synced members:", synced, err)
	}
}

// A group change and its team sync are one admin store step under its
// named bound: a change that waits for a lock past the bound answers 503
// and changes nothing, instead of holding the IdP's request open.
func TestSCIMGroupChangeRunsUnderTheAdminBoundPostgres(t *testing.T) {
	w := newSCIMSyncWorld(t, "ext-eng")
	ana := w.user(t, "ana")
	group := w.group(t, `{"displayName":"Engineering","externalId":"ext-eng","members":[{"value":"`+ana+`"}]}`)
	w.s.databaseBounds.admin.Store(int64(time.Second))
	ctx := context.Background()
	conn := testDBConn(t, ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT 1 FROM gateway_scim_groups WHERE id=$1 FOR UPDATE`, group); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		done <- gatewaytest.SCIMRequest(w.s, "PATCH", "/scim/v2/Groups/"+group, scimSyncToken, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"remove","path":"members"}]}`).Code
	}()
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	select {
	case code := <-done:
		if code != 503 {
			t.Fatalf("a change past its bound: %d", code)
		}
	case <-timer.C:
		_ = tx.Rollback(ctx)
		<-done
		t.Fatal("the change waited for the lock past its bound")
	}
	_ = tx.Rollback(ctx)
	if got := sourcesOf(t, w.s, w.admin, ana); !sameSources(got, map[string]string{w.teams["ext-eng"]: "idp:ext-eng"}) {
		t.Fatal("a refused change changed the membership", got)
	}
}
