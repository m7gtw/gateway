package gateway

import (
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Budget policies over a subject list and membership subjects through
// the policy API: flags, existence of every listed subject, and an
// organization admin confined to its own organization's subjects.
func TestQuotaSubjectListsAPIPostgres(t *testing.T) {
	l := newOrgAdminLab(t)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["quota_management"] = true
	})
	acmeKey, _ := l.managedKey(l.acmeTeam, "public")
	globexKey, _ := l.managedKey(l.globTeam, "public")
	member, _ := l.user(`{"name":"Acme member","role":"user","organization_id":"` + l.acme + `","team_ids":["` + l.acmeTeam + `"]}`)
	outsider, _ := l.user(`{"name":"Globex member","role":"user","organization_id":"` + l.globex + `","team_ids":["` + l.globTeam + `"]}`)
	_, secret := l.user(`{"name":"Acme admin","role":"org_admin","organization_id":"` + l.acme + `"}`)
	oa, oaCSRF := l.login(secret)
	list := func(id string, refs ...string) string {
		return `{"id":"` + id + `","subject":"subjects","subject_id":"","subjects":[` + strings.Join(refs, ",") + `],"tpm":50}`
	}
	ref := func(subject, id string) string { return `{"subject":"` + subject + `","id":"` + id + `"}` }
	membership := config.MembershipCounterID(member, l.acmeTeam)

	// Flags off: refused before anything is written.
	if got := l.putQuota(l.admin, l.csrf, "shared", list("shared", ref("key", acmeKey))); got.Code != 422 || !strings.Contains(got.Body.String(), "feature_disabled") {
		t.Fatal("list without its flag", got.Code, got.Body.String())
	}
	if got := l.putQuota(l.admin, l.csrf, "member", `{"id":"member","subject":"membership","subject_id":"`+membership+`","tpm":5}`); got.Code != 422 || !strings.Contains(got.Body.String(), "feature_disabled") {
		t.Fatal("membership without its flag", got.Code, got.Body.String())
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["budget_limits"], c.Features["quota_subject_lists"], c.Features["membership_budgets"] = true, true, true
	})

	// The global admin: every listed subject must exist.
	if got := l.putQuota(l.admin, l.csrf, "shared", list("shared", ref("key", acmeKey), ref("team", l.globTeam), ref("membership", membership))); got.Code != 200 {
		t.Fatal("global list", got.Code, got.Body.String())
	}
	if got := l.putQuota(l.admin, l.csrf, "ghost", list("ghost", ref("key", acmeKey), ref("team", "team_missing"))); got.Code != 422 || !strings.Contains(got.Body.String(), "unknown_quota_subject") {
		t.Fatal("list with a missing subject", got.Code, got.Body.String())
	}
	if got := l.putQuota(l.admin, l.csrf, "not-member", `{"id":"not-member","subject":"membership","subject_id":"`+config.MembershipCounterID(outsider, l.acmeTeam)+`","tpm":5}`); got.Code != 422 {
		t.Fatal("membership of a non-member", got.Code, got.Body.String())
	}

	const projectID = "research"
	if got := l.asAdmin("POST", "/api/v1/admin/projects", `{"id":"`+projectID+`","team_id":"`+l.globTeam+`","name":"Globex research","version":0,"disabled":false}`); got.Code != 200 {
		t.Fatal("create foreign project", got.Code, got.Body.String())
	}

	// The organization admin: its own keys, teams, users and memberships.
	if got := l.putQuota(oa, oaCSRF, "acme-shared", list("acme-shared", ref("key", acmeKey), ref("team", l.acmeTeam), ref("membership", membership))); got.Code != 200 {
		t.Fatal("own list", got.Code, got.Body.String())
	}
	if got := l.putQuota(oa, oaCSRF, "acme-member", `{"id":"acme-member","subject":"membership","subject_id":"`+membership+`","tpm":5}`); got.Code != 200 {
		t.Fatal("own membership", got.Code, got.Body.String())
	}
	for id, policy := range map[string]string{
		"x-list-key":    list("x-list-key", ref("key", acmeKey), ref("key", globexKey)),
		"x-list-team":   list("x-list-team", ref("team", l.globTeam)),
		"x-list-member": list("x-list-member", ref("membership", config.MembershipCounterID(outsider, l.globTeam))),
		"x-mixed":       list("x-mixed", ref("membership", config.MembershipCounterID(member, l.globTeam))),
		"x-project":     list("x-project", ref("project", config.ProjectSubjectID(l.globTeam, projectID))),
		"x-member":      `{"id":"x-member","subject":"membership","subject_id":"` + config.MembershipCounterID(outsider, l.globTeam) + `","tpm":5}`,
	} {
		if got := l.putQuota(oa, oaCSRF, id, policy); got.Code != 403 || !strings.Contains(got.Body.String(), "organization_forbidden") {
			t.Fatal("foreign list", id, got.Code, got.Body.String())
		}
	}
	// A membership of its own user in its own team the user is not in.
	otherTeam := l.team("Acme other", l.acme)
	if got := l.putQuota(oa, oaCSRF, "x-nonmember", `{"id":"x-nonmember","subject":"membership","subject_id":"`+config.MembershipCounterID(member, otherTeam)+`","tpm":5}`); got.Code != 403 {
		t.Fatal("membership of a non-member", got.Code, got.Body.String())
	}
	// The global admin's list naming another organization is not listed to
	// it, nor editable by it.
	if _, _, own := l.orgQuotaVersion(oa); quotaIDs(own) != "acme-member,acme-shared" {
		t.Fatal("org admin list", quotaIDs(own))
	}
	if got := l.putQuota(oa, oaCSRF, "shared", list("shared", ref("key", acmeKey))); got.Code != 403 {
		t.Fatal("pulled a global list", got.Code, got.Body.String())
	}
}
