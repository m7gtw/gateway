package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func (l *orgAdminLab) userOrg(userID string) string {
	var org string
	if err := l.sql.QueryRow(context.Background(), `SELECT COALESCE(organization_id,'') FROM gateway_console_users WHERE id=$1`, userID).Scan(&org); err != nil {
		l.t.Fatal(err)
	}
	return org
}

// An organization admin invites, imports, decides on JIT users and
// reads the paginated inventory and details, all filtered to its
// organization; nothing crosses to another one.
func TestOrganizationAdminPeoplePostgres(t *testing.T) {
	l := newOrgAdminLab(t)
	ctx := context.Background()
	editLiveConfig(l.s, func(c *config.Config) {
		for _, flag := range []string{"user_invitations", "user_bulk_management", "federated_jit"} {
			c.Features[flag] = true
		}
	})
	_, orgSecret := l.user(`{"name":"Acme admin","role":"org_admin","organization_id":"` + l.acme + `"}`)
	_, globexSecret := l.user(`{"name":"Globex admin","role":"org_admin","organization_id":"` + l.globex + `"}`)
	globexUser, _ := l.user(`{"name":"Globex viewer","role":"team_viewer","team_ids":["` + l.globTeam + `"],"organization_id":"` + l.globex + `"}`)
	acmeUser, _ := l.user(`{"name":"Acme viewer","role":"team_viewer","team_ids":["` + l.acmeTeam + `"],"organization_id":"` + l.acme + `"}`)
	oa, oaCSRF := l.login(orgSecret)
	ga, gaCSRF := l.login(globexSecret)
	as := func(method, path, body string) *responseView {
		got := l.do(oa, oaCSRF, method, path, body)
		return &responseView{got.Code, got.Body.String()}
	}

	// Invitations: team-scoped roles in its own teams only, and they join
	// its organization.
	for body, why := range map[string]string{
		`{"name":"Bad one","role":"team_viewer","team_ids":["` + l.globTeam + `"],"expires_in_hours":1}`:                                        "another organization's team",
		`{"name":"Bad two","role":"viewer","expires_in_hours":1}`:                                                                               "global role",
		`{"name":"Bad three","role":"team_viewer","team_ids":["` + l.acmeTeam + `"],"expires_in_hours":1,"organization_id":"` + l.globex + `"}`: "naming another organization",
	} {
		if got := as("POST", "/api/admin/invitations", body); got.code != 400 && got.code != 403 {
			t.Fatal(why, got.code, got.body)
		}
	}
	created := as("POST", "/api/admin/invitations", `{"name":"Invited Ana","role":"team_viewer","team_ids":["`+l.acmeTeam+`"],"expires_in_hours":1}`)
	var issued struct {
		Invitation store.Invitation `json:"invitation"`
		Token      string           `json:"token"`
	}
	_ = json.Unmarshal([]byte(created.body), &issued)
	if created.code != 201 || issued.Invitation.OrganizationID != l.acme {
		t.Fatal("org admin invitation", created.code, created.body)
	}
	global := l.asAdmin("POST", "/api/admin/invitations", `{"name":"Gateway Bea","role":"team_viewer","team_ids":["`+l.globTeam+`"],"expires_in_hours":1}`)
	var globalInv struct {
		Invitation store.Invitation `json:"invitation"`
	}
	_ = json.Unmarshal(global.Body.Bytes(), &globalInv)
	if global.Code != 201 || globalInv.Invitation.OrganizationID != "" {
		t.Fatal("global invitation", global.Code, global.Body.String())
	}
	if list := as("GET", "/api/admin/invitations", ""); list.code != 200 || !strings.Contains(list.body, issued.Invitation.ID) || strings.Contains(list.body, globalInv.Invitation.ID) {
		t.Fatal("invitation list scope", list.code, list.body)
	}
	if got := as("DELETE", "/api/admin/invitations/"+globalInv.Invitation.ID, ""); got.code != 404 {
		t.Fatal("revoke another organization's invitation", got.code)
	}
	if got := l.do(ga, gaCSRF, "DELETE", "/api/admin/invitations/"+issued.Invitation.ID, ""); got.Code != 404 {
		t.Fatal("other org admin revoked the invitation", got.Code)
	}
	accepted := adminProviderRequest(l.s, "POST", "/api/admin/invitations/accept", "", "", `{"token":"`+issued.Token+`"}`)
	var acceptedUser struct {
		User struct{ ID string } `json:"user"`
	}
	_ = json.Unmarshal(accepted.Body.Bytes(), &acceptedUser)
	if accepted.Code != 201 || l.userOrg(acceptedUser.User.ID) != l.acme {
		t.Fatal("accepted invitation joins the organization", accepted.Code, accepted.Body.String())
	}

	// Bulk import: rows of another organization are invalid; created ones
	// join its organization. A batch key is the importing organization's:
	// a key another organization used neither reads its row nor stands in
	// the way, and a retry returns the organization's own row.
	bulk := as("POST", "/api/admin/users/bulk", `{"dry_run":true,"expires_in_hours":1,"rows":[{"name":"Row one","role":"team_viewer","team_ids":["`+l.acmeTeam+`"]},{"name":"Row two","role":"team_viewer","team_ids":["`+l.globTeam+`"]}]}`)
	if bulk.code != 200 || !strings.Contains(bulk.body, "outside your organization") || !strings.Contains(bulk.body, `"invalid":1`) {
		t.Fatal("bulk dry run", bulk.code, bulk.body)
	}
	if got := l.do(ga, gaCSRF, "POST", "/api/admin/users/bulk", `{"dry_run":false,"idempotency_key":"batch-shared","expires_in_hours":1,"rows":[{"name":"Globex row","role":"team_viewer","team_ids":["`+l.globTeam+`"]}]}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"created":1`) {
		t.Fatal("globex bulk", got.Code, got.Body.String())
	}
	acmeBatch := `{"dry_run":false,"idempotency_key":"batch-shared","expires_in_hours":1,"rows":[{"name":"Acme row","role":"team_viewer","team_ids":["` + l.acmeTeam + `"]}]}`
	reuse := as("POST", "/api/admin/users/bulk", acmeBatch)
	if reuse.code != 200 || strings.Contains(reuse.body, "Globex row") || !strings.Contains(reuse.body, `"created":1`) {
		t.Fatal("a batch key another organization used must not block or leak", reuse.code, reuse.body)
	}
	retry := as("POST", "/api/admin/users/bulk", acmeBatch)
	if retry.code != 200 || strings.Contains(retry.body, "Globex row") || !strings.Contains(retry.body, "Acme row") || !strings.Contains(retry.body, `"existing":1`) {
		t.Fatal("a retry returns the organization's own batch row", retry.code, retry.body)
	}
	if got := l.do(ga, gaCSRF, "POST", "/api/admin/users/bulk", `{"dry_run":false,"idempotency_key":"batch-shared","expires_in_hours":1,"rows":[{"name":"Globex row","role":"team_viewer","team_ids":["`+l.globTeam+`"]}]}`); got.Code != 200 || strings.Contains(got.Body.String(), "Acme row") || !strings.Contains(got.Body.String(), `"existing":1`) {
		t.Fatal("globex retry", got.Code, got.Body.String())
	}

	// JIT: a new user whose verified domain an organization lists is routed
	// there; only that organization's admin decides on it.
	if got := l.asAdmin("PUT", "/api/admin/organizations/"+l.acme, `{"name":"Acme","jit_email_domains":["Acme.example"],"version":0}`); got.Code != 400 {
		t.Fatal("uppercase JIT domain", got.Code)
	}
	var version int64
	_ = l.sql.QueryRow(ctx, `SELECT version FROM gateway_organizations WHERE id=$1`, l.acme).Scan(&version)
	if got := l.asAdmin("PUT", "/api/admin/organizations/"+l.acme, `{"name":"Acme","jit_email_domains":["acme.example"],"version":`+itoa64(version)+`}`); got.Code != 200 || !strings.Contains(got.Body.String(), "acme.example") {
		t.Fatal("set JIT domains", got.Code, got.Body.String())
	}
	routed, _, err := l.db.CreateFederatedUser(store.WithOrganizationAdmins(ctx), "oidc", "https://idp.example", "sub-routed", "Routed", "routed@ACME.example", true, 10, "jit")
	if err != nil || l.userOrg(routed) != l.acme {
		t.Fatal("JIT routing", err, l.userOrg(routed))
	}
	stray, _, err := l.db.CreateFederatedUser(store.WithOrganizationAdmins(ctx), "oidc", "https://idp.example", "sub-stray", "Stray", "stray@other.example", true, 10, "jit")
	if err != nil || l.userOrg(stray) != "" {
		t.Fatal("JIT without a domain match", err, l.userOrg(stray))
	}
	if got := as("POST", "/api/admin/users/"+stray+"/approve", ""); got.code != 409 {
		t.Fatal("approve a gateway-wide JIT user", got.code)
	}
	if got := l.do(ga, gaCSRF, "POST", "/api/admin/users/"+routed+"/approve", ""); got.Code != 409 {
		t.Fatal("another organization approved the routed user", got.Code)
	}
	if got := as("POST", "/api/admin/users/"+routed+"/approve", ""); got.code != 204 {
		t.Fatal("approve the routed user", got.code, got.body)
	}

	// Inventory and detail are filtered to the organization.
	page := as("GET", "/api/admin/users/page?limit=50", "")
	if page.code != 200 || !strings.Contains(page.body, acmeUser) || strings.Contains(page.body, globexUser) || strings.Contains(page.body, stray) {
		t.Fatal("inventory scope", page.code, page.body)
	}
	if got := as("GET", "/api/admin/users/"+globexUser+"/detail", ""); got.code != 404 {
		t.Fatal("detail of another organization's user", got.code)
	}
	if got := as("GET", "/api/admin/users/"+acmeUser+"/detail", ""); got.code != 200 {
		t.Fatal("detail of its own user", got.code, got.body)
	}

	// require_verified_email refuses an SSO claim without a verified e-mail.
	token := "gw_invite_" + strings.Repeat("b", 64)
	if _, _, err := l.db.CreateInvitationDelivered(ctx, "inv_"+corekit.RandomHex(12), "SSO Cleo", "team_viewer", []string{l.acmeTeam}, nil, invitationDigest(token, true), time.Now().Add(time.Hour), "", 0, store.InvitationDelivery{SSOOnly: true}, "admin", "sso"); err != nil {
		t.Fatal(err)
	}
	roleOK := func(string) bool { return true }
	unusable := sha256Sum("gw_console_" + corekit.RandomHex(32))
	if _, err := l.db.AcceptInvitationFederated(store.WithRequireVerifiedEmail(ctx), invitationDigest(token, true), "oidc", "https://idp.example", "sub-cleo", "", false, roleOK, unusable, "claim"); !errors.Is(err, store.ErrInvitationInvalid) {
		t.Fatal("claim without a verified e-mail", err)
	}
	if _, err := l.db.AcceptInvitationFederated(ctx, invitationDigest(token, true), "oidc", "https://idp.example", "sub-cleo", "", false, roleOK, unusable, "claim"); err != nil {
		t.Fatal("claim with require_verified_email off", err)
	}
	if !(&config.InvitationEmail{}).VerifiedEmailRequired() || (&config.InvitationEmail{RequireVerifiedEmail: new(bool)}).VerifiedEmailRequired() {
		t.Fatal("require_verified_email default")
	}
}

type responseView struct {
	code int
	body string
}

// Second review: an organization admin's invitations die with its
// authority, a user detail shows only usage on the organization's teams,
// org admins are named as such, a global admin edits an org admin without
// resending its organization, org_admin is never invitable, and the
// organization's invitation events reach its audit view.
func TestOrganizationAdminsSecondReviewPostgres(t *testing.T) {
	l := newOrgAdminLab(t)
	ctx := context.Background()
	editLiveConfig(l.s, func(c *config.Config) { c.Features["user_invitations"] = true })
	orgAdminID, orgSecret := l.user(`{"name":"Acme admin","role":"org_admin","organization_id":"` + l.acme + `"}`)
	oa, oaCSRF := l.login(orgSecret)
	invite := func() (string, string) {
		got := l.do(oa, oaCSRF, "POST", "/api/admin/invitations", `{"name":"Invited `+corekit.RandomHex(3)+`","role":"team_admin","team_ids":["`+l.acmeTeam+`"],"expires_in_hours":24}`)
		var v struct {
			Invitation store.Invitation `json:"invitation"`
			Token      string           `json:"token"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &v)
		if got.Code != 201 {
			t.Fatal("invite", got.Code, got.Body.String())
		}
		return v.Invitation.ID, v.Token
	}
	accept := func(token string) int {
		return adminProviderRequest(l.s, "POST", "/api/admin/invitations/accept", "", "", `{"token":"`+token+`"}`).Code
	}
	invID, _ := invite()
	if audit := adminGet(l.s, "/api/admin/audit?action=invitation.create&limit=50", oa); !strings.Contains(audit.Body.String(), invID) {
		t.Fatal("invitation event missing from the organization audit", audit.Body.String())
	}
	if got := l.asAdmin("POST", "/api/admin/invitations", `{"name":"Org admin invite","role":"org_admin","organization_id":"`+l.acme+`","expires_in_hours":1}`); got.Code != 400 {
		t.Fatal("org_admin invitation", got.Code, got.Body.String())
	}
	// The mode turned off, then the issuer disabled: its tokens stop.
	_, offToken := invite()
	editLiveConfig(l.s, func(c *config.Config) { c.Features["organization_admins"] = false })
	if code := accept(offToken); code == 201 {
		t.Fatal("org admin invitation accepted with the mode off")
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["organization_admins"] = true })
	oa, oaCSRF = l.login(orgSecret)
	_, liveToken := invite()
	if got := l.asAdmin("PUT", "/api/admin/users/"+orgAdminID, `{"version":`+l.version(orgAdminID)+`,"name":"Acme chief","role":"org_admin"}`); got.Code != 200 {
		t.Fatal("rename an org admin without resending its organization", got.Code, got.Body.String())
	}
	if got := l.asAdmin("DELETE", "/api/admin/users/"+orgAdminID, ""); got.Code != 204 {
		t.Fatal("disable org admin", got.Code)
	}
	if code := accept(liveToken); code == 201 {
		t.Fatal("invitation of a disabled org admin accepted")
	}

	// Org admins are named org_admin in the inventory and left out of an
	// organization admin's own inventory.
	_, peerSecret := l.user(`{"name":"Acme peer","role":"org_admin","organization_id":"` + l.acme + `"}`)
	peer, _ := l.login(peerSecret)
	if page := adminGet(l.s, "/api/admin/users/page?limit=50", peer); page.Code != 200 || strings.Contains(page.Body.String(), "Acme chief") {
		t.Fatal("org admins in an org admin's inventory", page.Code, page.Body.String())
	}
	if page := adminGet(l.s, "/api/admin/users/page?limit=50", l.admin); !strings.Contains(page.Body.String(), `"role":"org_admin"`) {
		t.Fatal("org admin role in the global inventory", page.Body.String())
	}

	// A user's detail for an organization admin shows only usage on the
	// organization's teams.
	user, _ := l.user(`{"name":"Moved user","role":"team_viewer","team_ids":["` + l.acmeTeam + `"],"organization_id":"` + l.acme + `"}`)
	now := time.Now().UTC()
	l.exec(`INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,owner_kind,owner_id) VALUES($1,'acme-req','','p','k',$2,'chat','m','a',200,5,'user',$4),($1,'globex-req','','p','k',$3,'chat','m','a',200,5,'user',$4)`, now.Add(-time.Minute), l.acmeTeam, l.globTeam, user)
	snap, err := l.db.IdentityDetail(store.WithOrganizationScope(ctx, l.acme), store.IdentityDetailRead{Kind: "users", ID: user, TeamIDs: []string{l.acmeTeam}, From: now.Add(-time.Hour), To: now.Add(time.Hour), Recent: true, OwnerUsage: true})
	if err != nil || len(snap.Recent) != 1 || snap.Recent[0].RequestID != "acme-req" {
		t.Fatal("user detail leaked another organization's usage", err, snap.Recent)
	}
}
