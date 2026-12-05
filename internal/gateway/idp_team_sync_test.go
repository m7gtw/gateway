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
