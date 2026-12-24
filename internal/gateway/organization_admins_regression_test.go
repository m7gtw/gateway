package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

// orgAdminLab is a multi-tenant fixture: two organizations with one team
// each, a global admin session and helpers to act as other sessions.
type orgAdminLab struct {
	t                  *testing.T
	s                  *Server
	db                 *store.Store
	sql                *pgx.Conn
	admin, csrf        string
	acme, globex       string
	acmeTeam, globTeam string
}

func newOrgAdminLab(t *testing.T) *orgAdminLab {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	t.Cleanup(upstream.Close)
	return newOrgAdminLabWith(t, upstream.URL)
}

// newOrgAdminLabWith is newOrgAdminLab with the test's own upstream.
func newOrgAdminLabWith(t *testing.T, upstream string) *orgAdminLab {
	t.Helper()
	s, db, admin := ownershipFixture(t, upstream)
	csrf := cookieCSRF(admin)
	if csrf == "" {
		t.Fatal("bootstrap session is missing its CSRF token")
	}
	l := &orgAdminLab{t: t, s: s, db: db, admin: admin, csrf: csrf}
	editLiveConfig(s, func(c *config.Config) {
		for _, flag := range []string{"organizations", "organization_management", "granular_rbac", "team_deletion", "audit_explorer", "organization_admins"} {
			c.Features[flag] = true
		}
	})
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	l.sql = conn
	l.acme, l.globex = l.org("Acme"), l.org("Globex")
	l.acmeTeam, l.globTeam = l.team("Acme team", l.acme), l.team("Globex team", l.globex)
	return l
}

func (l *orgAdminLab) do(cookie, token, method, path, body string) *httptest.ResponseRecorder {
	return adminProviderRequest(l.s, method, path, cookie, token, body)
}

func (l *orgAdminLab) asAdmin(method, path, body string) *httptest.ResponseRecorder {
	return l.do(l.admin, l.csrf, method, path, body)
}

func (l *orgAdminLab) org(name string) string {
	got := l.asAdmin("POST", "/api/admin/organizations", `{"name":"`+name+`"}`)
	var o store.Organization
	_ = json.Unmarshal(got.Body.Bytes(), &o)
	if got.Code != 201 {
		l.t.Fatal("organization", got.Code, got.Body.String())
	}
	return o.ID
}

func (l *orgAdminLab) team(name, orgID string) string {
	got := l.asAdmin("POST", "/api/admin/teams", `{"name":"`+name+`","organization_id":"`+orgID+`"}`)
	var tm store.Team
	_ = json.Unmarshal(got.Body.Bytes(), &tm)
	if got.Code != 201 {
		l.t.Fatal("team", got.Code, got.Body.String())
	}
	return tm.ID
}

// user creates a console user as the global admin and returns its ID and
// one-time secret.
func (l *orgAdminLab) user(body string) (string, string) {
	got := l.asAdmin("POST", "/api/admin/users", body)
	var v struct {
		User   struct{ ID string } `json:"user"`
		Secret string              `json:"secret"`
	}
	_ = json.Unmarshal(got.Body.Bytes(), &v)
	if got.Code != 201 {
		l.t.Fatal("user", got.Code, got.Body.String())
	}
	return v.User.ID, v.Secret
}

// login opens a session and returns its cookie and CSRF token.
func (l *orgAdminLab) login(secret string) (string, string) {
	l.t.Helper()
	got := adminProviderRequest(l.s, "POST", "/api/admin/login", "", "", `{"token":"`+secret+`"}`)
	if got.Code != 200 {
		l.t.Fatal("login", got.Code, got.Body.String())
	}
	cookies := got.Result().Cookies()
	if len(cookies) == 0 {
		l.t.Fatal("login returned no session cookie")
	}
	cookie := cookies[0].String()
	csrf := cookieCSRF(cookie)
	if csrf == "" {
		l.t.Fatal("login session is missing its CSRF token")
	}
	return cookie, csrf
}

func (l *orgAdminLab) exec(query string, args ...any) {
	if _, err := l.sql.Exec(context.Background(), query, args...); err != nil {
		l.t.Fatal(query, err)
	}
}

func (l *orgAdminLab) version(userID string) string {
	var v int64
	if err := l.sql.QueryRow(context.Background(), `SELECT version FROM gateway_console_users WHERE id=$1`, userID).Scan(&v); err != nil {
		l.t.Fatal(err)
	}
	return itoa64(v)
}

func (l *orgAdminLab) teamVersion(teamID string) string {
	var v int64
	if err := l.sql.QueryRow(context.Background(), `SELECT version FROM gateway_teams WHERE id=$1`, teamID).Scan(&v); err != nil {
		l.t.Fatal(err)
	}
	return itoa64(v)
}

// Regressions on organization admins, each with the request that
// demonstrated it.
func TestOrganizationAdminsReviewPostgres(t *testing.T) {
	l := newOrgAdminLab(t)
	ctx := context.Background()

	// Global roles carry no organization (they would appear in the org
	// admin's user list and audit view).
	for _, role := range []string{"admin", "viewer", "operator"} {
		if got := l.asAdmin("POST", "/api/admin/users", `{"name":"Global `+role+`","role":"`+role+`","organization_id":"`+l.acme+`"}`); got.Code != 400 {
			t.Fatal("global role with an organization", role, got.Code, got.Body.String())
		}
	}

	orgAdminID, orgSecret := l.user(`{"name":"Acme admin","role":"org_admin","organization_id":"` + l.acme + `"}`)
	globexAdminID, globexSecret := l.user(`{"name":"Globex admin","role":"org_admin","organization_id":"` + l.globex + `"}`)
	_ = globexAdminID
	acmeUser, _ := l.user(`{"name":"Acme member","role":"team_viewer","team_ids":["` + l.acmeTeam + `"],"organization_id":"` + l.acme + `"}`)

	// A SCIM group bound to another organization's team never reaches an
	// organization admin or a user of another organization.
	l.exec(`INSERT INTO gateway_scim_groups(id,display_name,team_id) VALUES('grp_cross','Cross',$1)`, l.globTeam)
	l.exec(`INSERT INTO gateway_scim_group_members(group_id,user_id) VALUES('grp_cross',$1),('grp_cross',$2)`, orgAdminID, acmeUser)
	oa, oaCSRF := l.login(orgSecret)
	session := adminGet(l.s, "/api/admin/session", oa)
	if session.Code != 200 || strings.Contains(session.Body.String(), l.globTeam) || !strings.Contains(session.Body.String(), l.acmeTeam) {
		t.Fatal("SCIM group leaked another organization's team into the org admin session", session.Body.String())
	}
	key := l.do(oa, oaCSRF, "POST", "/api/admin/keys", `{"alias":"cross","kind":"service_account","principal":"svc","team":"`+l.globTeam+`","allowed_models":["public"],"scopes":["route:chat"]}`)
	if key.Code != 403 {
		t.Fatal("key in another organization's team through a SCIM group", key.Code, key.Body.String())
	}
	var leaked bool
	if err := l.sql.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_effective_user_teams WHERE user_id=$1 AND team_id=$2)`, acmeUser, l.globTeam).Scan(&leaked); err != nil || leaked {
		t.Fatal("SCIM group leaked another organization's team to an organization user", err, leaked)
	}
	l.exec(`DELETE FROM gateway_scim_group_members WHERE group_id='grp_cross'`)

	// Moving a team with members of its organization is refused; a team of
	// gateway-wide users moves.
	move := l.asAdmin("PUT", "/api/admin/teams/"+l.acmeTeam+"/organization", `{"organization_id":"`+l.globex+`","version":`+l.teamVersion(l.acmeTeam)+`}`)
	if move.Code != 409 || !strings.Contains(move.Body.String(), "team_has_organization_members") {
		t.Fatal("team moved with members of its organization", move.Code, move.Body.String())
	}
	movable := l.team("Movable", l.acme)
	l.user(`{"name":"Gateway member","role":"team_viewer","team_ids":["` + movable + `"]}`)
	// The org admin's audit view keeps the team's events recorded while it
	// belonged to Acme; Globex's admin does not inherit them.
	if got := l.do(oa, oaCSRF, "PUT", "/api/admin/teams/"+movable, `{"name":"Movable renamed","version":`+l.teamVersion(movable)+`}`); got.Code != 200 {
		t.Fatal("rename", got.Code, got.Body.String())
	}
	if got := l.asAdmin("PUT", "/api/admin/teams/"+movable+"/organization", `{"organization_id":"`+l.globex+`","version":`+l.teamVersion(movable)+`}`); got.Code != 200 {
		t.Fatal("move a team of gateway-wide users", got.Code, got.Body.String())
	}
	ga, _ := l.login(globexSecret)
	acmeAudit := adminGet(l.s, "/api/admin/audit?action=team.update&limit=100", oa)
	globexAudit := adminGet(l.s, "/api/admin/audit?action=team.update&limit=100", ga)
	if !strings.Contains(acmeAudit.Body.String(), movable) || strings.Contains(globexAudit.Body.String(), movable) {
		t.Fatal("audit followed the team to its new organization", acmeAudit.Body.String(), globexAudit.Body.String())
	}

	// Placing a user in an organization while it keeps an IdP-synced row in
	// another organization's team is refused.
	editLiveConfig(l.s, func(c *config.Config) { c.Features["idp_team_sync"] = true })
	floating, _ := l.user(`{"name":"Floating","role":"team_viewer","team_ids":["` + l.acmeTeam + `"]}`)
	l.exec(`INSERT INTO gateway_console_user_teams(user_id,team_id,role,source) VALUES($1,$2,'member','idp:globex-eng')`, floating, l.globTeam)
	if got := l.asAdmin("PUT", "/api/admin/users/"+floating, `{"version":`+l.version(floating)+`,"name":"Floating","role":"team_viewer","team_ids":["`+l.acmeTeam+`"],"organization_id":"`+l.acme+`"}`); got.Code != 403 {
		t.Fatal("organization placement kept a synced row of another organization", got.Code, got.Body.String())
	}
	// A sync drops a synced row of another organization even when the
	// group is still asserted.
	l.exec(`UPDATE gateway_console_users SET organization_id=$2 WHERE id=$1`, floating, l.acme)
	if _, removed, err := l.db.SyncIdPTeams(ctx, floating, map[string]string{l.globTeam: "globex-eng"}, "oidc", "sync"); err != nil || len(removed) != 1 || removed[0].TeamID != l.globTeam {
		t.Fatal("sync kept a synced row of another organization", removed, err)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["idp_team_sync"] = false })

	// A global admin clears an organization explicitly, and a global role
	// drops it.
	if got := l.asAdmin("PUT", "/api/admin/users/"+acmeUser, `{"version":`+l.version(acmeUser)+`,"name":"Now global","role":"viewer"}`); got.Code != 200 || strings.Contains(got.Body.String(), `"organization_id"`) {
		t.Fatal("global role kept the organization", got.Code, got.Body.String())
	}
	if got := l.asAdmin("PUT", "/api/admin/users/"+acmeUser, `{"version":`+l.version(acmeUser)+`,"name":"Back","role":"team_viewer","team_ids":["`+l.globTeam+`"],"organization_id":""}`); got.Code != 200 {
		t.Fatal("explicit clear", got.Code, got.Body.String())
	}

	// An organization admin takes no custom role.
	role := "any_role"
	var v int64
	if err := l.sql.QueryRow(ctx, `SELECT version FROM gateway_console_users WHERE id=$1`, orgAdminID).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if _, err := l.db.SetUserCustomRole(ctx, orgAdminID, &role, v+100, 0, "custom"); !errors.Is(err, store.ErrCustomRoleInvalid) {
		t.Fatal("custom role on an organization admin", err)
	}

	// A customer credential an organization admin issued is live only while
	// the mode is on.
	token := store.CustomerCredentialTokenPrefix + strings.Repeat("a", 40)
	digest := sha256.Sum256([]byte(token))
	l.exec(`INSERT INTO gateway_customer_credentials(id,team_id,name,access,token_hash,created_by) VALUES('cpc_0123456789abcdef',$1,'Portal','read',$2,$3)`, l.acmeTeam, digest[:], orgAdminID)
	if _, err := l.db.CustomerCredentialByToken(store.WithOrganizationAdmins(ctx), token, false); err != nil {
		t.Fatal("credential with the mode on", err)
	}
	if _, err := l.db.CustomerCredentialByToken(ctx, token, false); err == nil {
		t.Fatal("credential of an organization admin survived the mode")
	}

	// Native MFA names an organization admin org_admin at login and on every
	// request, and a policy may require it.
	if sessionMFARole(adminSession{Role: "team_admin", OrganizationID: l.acme}) != "org_admin" || sessionMFARole(adminSession{Role: "team_admin"}) != "team_admin" {
		t.Fatal("MFA subject")
	}
	if err := (config.LocalMFAPolicy{RequiredRoles: []string{"org_admin"}}).Validate(); err != nil {
		t.Fatal("org_admin MFA requirement", err)
	}

	// A disabled organization admin has no membership in the view.
	l.exec(`UPDATE gateway_console_users SET disabled_at=now() WHERE id=$1`, orgAdminID)
	var count int
	if err := l.sql.QueryRow(ctx, `SELECT count(*) FROM gateway_effective_user_teams WHERE user_id=$1`, orgAdminID).Scan(&count); err != nil || count != 0 {
		t.Fatal("disabled org admin memberships", count, err)
	}
	_ = time.Second
}

// The organization administration's database steps under a held lock on the
// organizations and their model aliases. Each step keeps its own bound (3 s
// or 5 s) or takes storage.database.admin_timeout when that is larger,
// like every administrative step: the test fixtures' 30 s had not reached
// them, and creating an organization answered 503 storage_unavailable after
// 3 s on a loaded machine. The timings only assert lower bounds, so a slow
// machine cannot fail them.
func TestOrganizationAdminStepsFollowTheDatabaseBoundsPostgres(t *testing.T) {
	l := newOrgAdminLab(t)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["organization_model_aliases"] = true
		c.Features["console_users"] = true
	})
	generous := l.s.adminBound()
	if generous < 10*time.Second {
		t.Fatal("the fixture's admission bound", generous)
	}
	// hold locks the organizations and their aliases for d and returns once
	// they are locked; the returned channel closes when they are released.
	hold := func(d time.Duration) <-chan struct{} {
		t.Helper()
		tx, err := l.sql.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(context.Background(), `LOCK TABLE gateway_organizations, gateway_organization_model_aliases IN ACCESS EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}
		released := make(chan struct{})
		time.AfterFunc(d, func() { _ = tx.Rollback(context.Background()); close(released) })
		return released
	}
	type step struct {
		method, path, body string
		want               int
	}
	type answer struct {
		name string
		w    *httptest.ResponseRecorder
		took time.Duration
	}
	run := func(steps map[string]step) <-chan answer {
		out := make(chan answer, len(steps))
		for name, s := range steps {
			go func() {
				start := time.Now()
				w := l.asAdmin(s.method, s.path, s.body)
				out <- answer{name, w, time.Since(start)}
			}()
		}
		return out
	}
	aliases := "/api/admin/organizations/" + l.acme + "/model-aliases"

	// The fixture's generous admin_timeout admits every step held 5.6 s; the
	// fixed 3 s and 5 s bounds refused them.
	steps := map[string]step{
		"create an organization":               {"POST", "/api/admin/organizations", `{"name":"Initech"}`, 201},
		"list the organizations":               {"GET", "/api/admin/organizations", "", 200},
		"list an organization's model aliases": {"GET", aliases, "", 200},
		"create a team in an organization":     {"POST", "/api/admin/teams", `{"name":"Initech team","organization_id":"` + l.acme + `"}`, 201},
		"create a user of an organization":     {"POST", "/api/admin/users", `{"name":"Initech admin","role":"org_admin","organization_id":"` + l.acme + `"}`, 201},
	}
	released := hold(5600 * time.Millisecond)
	answers := run(steps)
	for range steps {
		a := <-answers
		if a.w.Code != steps[a.name].want {
			t.Error(a.name, "held 5.6 s under the fixture's admission bound", a.w.Code, a.w.Body.String(), a.took)
		}
	}
	<-released
	if t.Failed() {
		t.FailNow()
	}

	// With the shipped bounds (admission 2 s, admin 5 s), a step held 3 s
	// keeps its 5 s.
	generousAdmission := l.s.admissionBound()
	l.s.databaseBounds.admission.Store(int64(2 * time.Second))
	l.s.databaseBounds.admin.Store(int64(5 * time.Second))
	defer func() {
		l.s.databaseBounds.admission.Store(int64(generousAdmission))
		l.s.databaseBounds.admin.Store(int64(generous))
	}()
	released = hold(3 * time.Second)
	if a := <-run(map[string]step{"list": {"GET", aliases, "", 200}}); a.w.Code != 200 {
		t.Error("a step held 3 s lost its own 5 s budget to a 2 s admission bound", a.w.Code, a.w.Body.String(), a.took)
	}
	<-released
}
