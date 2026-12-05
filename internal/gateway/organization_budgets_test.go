package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// orgQuotaVersion reads the quota catalog version and base fingerprint a
// quota write carries.
func (l *orgAdminLab) orgQuotaVersion(cookie string) (int64, string, []config.QuotaPolicy) {
	l.t.Helper()
	got := adminGet(l.s, "/api/admin/quota-policies", cookie)
	var v struct {
		Version         int64                `json:"version"`
		BaseFingerprint string               `json:"base_fingerprint"`
		Policies        []config.QuotaPolicy `json:"policies"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &v) != nil {
		l.t.Fatal("quota catalog", got.Code, got.Body.String())
	}
	return v.Version, v.BaseFingerprint, v.Policies
}

func (l *orgAdminLab) putQuota(cookie, csrf, id, policy string) *httptest.ResponseRecorder {
	version, fingerprint, _ := l.orgQuotaVersion(cookie)
	return l.do(cookie, csrf, "PUT", "/api/admin/quota-policies/"+id, `{"version":`+strconv.FormatInt(version, 10)+`,"base_fingerprint":"`+fingerprint+`","policy":`+policy+`}`)
}

func (l *orgAdminLab) deleteQuota(cookie, csrf, id string) *httptest.ResponseRecorder {
	version, fingerprint, _ := l.orgQuotaVersion(cookie)
	return l.do(cookie, csrf, "DELETE", "/api/admin/quota-policies/"+id, `{"version":`+strconv.FormatInt(version, 10)+`,"base_fingerprint":"`+fingerprint+`"}`)
}

func (l *orgAdminLab) putRate(cookie, csrf, id, policy string) *httptest.ResponseRecorder {
	return l.do(cookie, csrf, "PUT", "/api/admin/rate-policies/"+id, `{"version":`+strconv.FormatInt(l.s.version.Load(), 10)+`,"policy":`+policy+`}`)
}

func (l *orgAdminLab) managedKey(team string, models ...string) (string, string) {
	l.t.Helper()
	list, _ := json.Marshal(models)
	got := l.asAdmin("POST", "/api/admin/keys", `{"alias":"k-`+team+`-`+corekit.RandomHex(3)+`","kind":"service_account","principal":"svc","team":"`+team+`","allowed_models":`+string(list)+`,"scopes":["route:*"]}`)
	var v struct {
		Key struct {
			ID string `json:"id"`
		} `json:"key"`
		Secret string `json:"secret"`
	}
	if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &v) != nil {
		l.t.Fatal("key", got.Code, got.Body.String())
	}
	return v.Key.ID, v.Secret
}

func quotaIDs(policies []config.QuotaPolicy) string {
	ids := []string{}
	for _, p := range policies {
		ids = append(ids, p.ID)
	}
	return strings.Join(ids, ",")
}

// An organization admin manages the budgets and rate limits of its
// organization's teams, keys and users, within its tenant ceilings, and
// never another organization's, a tenant ceiling or a gateway-wide policy.
func TestOrganizationAdminBudgetsPostgres(t *testing.T) {
	l := newOrgAdminLab(t)
	editLiveConfig(l.s, func(c *config.Config) {
		for _, flag := range []string{"quota_management", "rate_limits", "rate_policy_management"} {
			c.Features[flag] = true
		}
	})
	acmeKey, _ := l.managedKey(l.acmeTeam, "public")
	globexKey, _ := l.managedKey(l.globTeam, "public")
	member, _ := l.user(`{"name":"Acme member","role":"user","organization_id":"` + l.acme + `","team_ids":["` + l.acmeTeam + `"]}`)
	outsider, _ := l.user(`{"name":"Globex member","role":"user","organization_id":"` + l.globex + `","team_ids":["` + l.globTeam + `"]}`)
	_, secret := l.user(`{"name":"Acme admin","role":"org_admin","organization_id":"` + l.acme + `"}`)
	oa, oaCSRF := l.login(secret)

	// Its own teams, keys and users.
	for id, policy := range map[string]string{
		"acme-team": `{"id":"acme-team","subject":"team","subject_id":"` + l.acmeTeam + `","budget_usd":"5","budget_period":"month"}`,
		"acme-key":  `{"id":"acme-key","subject":"key","subject_id":"` + acmeKey + `","tpm":50}`,
		"acme-user": `{"id":"acme-user","subject":"user","subject_id":"` + member + `","tpd":500}`,
	} {
		if got := l.putQuota(oa, oaCSRF, id, policy); got.Code != 200 {
			t.Fatal("own policy", id, got.Code, got.Body.String())
		}
	}
	// Never another organization's subject, a ceiling or a gateway-wide one.
	for id, policy := range map[string]string{
		"x-team":   `{"id":"x-team","subject":"team","subject_id":"` + l.globTeam + `","budget_usd":"5","budget_period":"month"}`,
		"x-key":    `{"id":"x-key","subject":"key","subject_id":"` + globexKey + `","tpm":50}`,
		"x-user":   `{"id":"x-user","subject":"user","subject_id":"` + outsider + `","tpd":5}`,
		"x-tenant": `{"id":"x-tenant","subject":"tenant","subject_id":"` + l.acme + `","budget_usd":"5","budget_period":"month"}`,
		"x-global": `{"id":"x-global","subject":"global","subject_id":"gateway","budget_usd":"5","budget_period":"month"}`,
		"x-model":  `{"id":"x-model","subject":"model","subject_id":"public","tpm":5}`,
		"x-ghost":  `{"id":"x-ghost","subject":"team","subject_id":"team_missing","tpm":5}`,
	} {
		if got := l.putQuota(oa, oaCSRF, id, policy); got.Code != 403 || !strings.Contains(got.Body.String(), "organization_forbidden") {
			t.Fatal("foreign policy", id, got.Code, got.Body.String())
		}
	}
	// A policy the global admin keeps on another organization cannot be
	// pulled in, and its own policy cannot be pushed out.
	if got := l.putQuota(l.admin, l.csrf, "globex-team", `{"id":"globex-team","subject":"team","subject_id":"`+l.globTeam+`","budget_usd":"7","budget_period":"month"}`); got.Code != 200 {
		t.Fatal("admin policy", got.Code, got.Body.String())
	}
	if got := l.putQuota(oa, oaCSRF, "globex-team", `{"id":"globex-team","subject":"team","subject_id":"`+l.acmeTeam+`","budget_usd":"1","budget_period":"month"}`); got.Code != 403 {
		t.Fatal("pulled a foreign policy", got.Code, got.Body.String())
	}
	if got := l.putQuota(oa, oaCSRF, "acme-team", `{"id":"acme-team","subject":"team","subject_id":"`+l.globTeam+`","budget_usd":"1","budget_period":"month"}`); got.Code != 403 {
		t.Fatal("pushed a policy out", got.Code, got.Body.String())
	}
	if got := l.deleteQuota(oa, oaCSRF, "globex-team"); got.Code != 403 {
		t.Fatal("deleted a foreign policy", got.Code, got.Body.String())
	}
	// Lists: the organization admin sees its own only; the global admin all.
	if _, _, own := l.orgQuotaVersion(oa); quotaIDs(own) != "acme-key,acme-team,acme-user" {
		t.Fatal("org admin list", quotaIDs(own))
	}
	if _, _, all := l.orgQuotaVersion(l.admin); !strings.Contains(quotaIDs(all), "globex-team") || !strings.Contains(quotaIDs(all), "acme-team") {
		t.Fatal("admin list", quotaIDs(all))
	}
	if got := adminGet(l.s, "/api/admin/organization", oa); got.Code != 200 || !strings.Contains(got.Body.String(), `"acme-team"`) || strings.Contains(got.Body.String(), "globex-team") {
		t.Fatal("own organization budgets", got.Code, got.Body.String())
	}

	// Tenant ceilings bound what it writes, compared on the same or a
	// longer period.
	if got := l.putQuota(l.admin, l.csrf, "acme-ceiling", `{"id":"acme-ceiling","subject":"tenant","subject_id":"`+l.acme+`","budget_usd":"10","budget_period":"month","tpm":100}`); got.Code != 200 {
		t.Fatal("tenant ceiling", got.Code, got.Body.String())
	}
	for policy, want := range map[string]int{
		`{"id":"acme-team","subject":"team","subject_id":"` + l.acmeTeam + `","budget_usd":"10.000001","budget_period":"month"}`: 422,
		`{"id":"acme-team","subject":"team","subject_id":"` + l.acmeTeam + `","budget_usd":"11","budget_period":"day"}`:          422,
		`{"id":"acme-team","subject":"team","subject_id":"` + l.acmeTeam + `","budget_usd":"11","budget_period":"year"}`:         200,
		`{"id":"acme-team","subject":"team","subject_id":"` + l.acmeTeam + `","tpm":101}`:                                        422,
		`{"id":"acme-team","subject":"team","subject_id":"` + l.acmeTeam + `","tpm":101,"disabled":true}`:                        200,
		`{"id":"acme-team","subject":"team","subject_id":"` + l.acmeTeam + `","budget_usd":"10","budget_period":"month"}`:        200,
	} {
		if got := l.putQuota(oa, oaCSRF, "acme-team", policy); got.Code != want {
			t.Fatal("tenant ceiling check", policy, got.Code, got.Body.String())
		}
	}
	// The global administrator is not bound by it.
	if got := l.putQuota(l.admin, l.csrf, "acme-big", `{"id":"acme-big","subject":"team","subject_id":"`+l.acmeTeam+`","budget_usd":"1000","budget_period":"month"}`); got.Code != 200 {
		t.Fatal("admin above the ceiling", got.Code, got.Body.String())
	}

	// A team moved out keeps its policy; the old organization admin loses it.
	second := l.team("Acme second", l.acme)
	if got := l.putQuota(oa, oaCSRF, "acme-second", `{"id":"acme-second","subject":"team","subject_id":"`+second+`","budget_usd":"2","budget_period":"month"}`); got.Code != 200 {
		t.Fatal("second team", got.Code, got.Body.String())
	}
	l.exec(`UPDATE gateway_teams SET organization_id=$1 WHERE id=$2`, l.globex, second)
	if _, _, own := l.orgQuotaVersion(oa); strings.Contains(quotaIDs(own), "acme-second") {
		t.Fatal("moved team still listed", quotaIDs(own))
	}
	if got := l.putQuota(oa, oaCSRF, "acme-second", `{"id":"acme-second","subject":"team","subject_id":"`+second+`","budget_usd":"1","budget_period":"month"}`); got.Code != 403 {
		t.Fatal("edited a moved team's policy", got.Code, got.Body.String())
	}
	if _, _, all := l.orgQuotaVersion(l.admin); !strings.Contains(quotaIDs(all), "acme-second") {
		t.Fatal("global admin lost the policy", quotaIDs(all))
	}
	if got := l.deleteQuota(oa, oaCSRF, "acme-user"); got.Code != 204 {
		t.Fatal("delete own", got.Code, got.Body.String())
	}

	// Rate policies: its teams and keys, within the tenant rate ceiling.
	if got := l.putRate(oa, oaCSRF, "acme-rpm", `{"id":"acme-rpm","subject":"team","subject_id":"`+l.acmeTeam+`","rpm":5}`); got.Code != 200 {
		t.Fatal("own rate", got.Code, got.Body.String())
	}
	for id, policy := range map[string]string{
		"x-rpm":    `{"id":"x-rpm","subject":"team","subject_id":"` + l.globTeam + `","rpm":5}`,
		"x-key":    `{"id":"x-key","subject":"key","subject_id":"` + globexKey + `","rpm":5}`,
		"x-tenant": `{"id":"x-tenant","subject":"tenant","subject_id":"` + l.acme + `","rpm":5}`,
		"x-model":  `{"id":"x-model","subject":"model","subject_id":"public","rpm":5}`,
	} {
		if got := l.putRate(oa, oaCSRF, id, policy); got.Code != 403 {
			t.Fatal("foreign rate", id, got.Code, got.Body.String())
		}
	}
	if got := l.putRate(l.admin, l.csrf, "globex-rpm", `{"id":"globex-rpm","subject":"team","subject_id":"`+l.globTeam+`","rpm":5}`); got.Code != 200 {
		t.Fatal("admin rate", got.Code, got.Body.String())
	}
	if got := l.putRate(oa, oaCSRF, "globex-rpm", `{"id":"globex-rpm","subject":"team","subject_id":"`+l.acmeTeam+`","rpm":5}`); got.Code != 403 {
		t.Fatal("pulled a foreign rate", got.Code, got.Body.String())
	}
	if got := l.do(oa, oaCSRF, "DELETE", "/api/admin/rate-policies/globex-rpm", `{"version":`+strconv.FormatInt(l.s.version.Load(), 10)+`}`); got.Code != 403 {
		t.Fatal("deleted a foreign rate", got.Code, got.Body.String())
	}
	if got := l.putRate(l.admin, l.csrf, "acme-tenant-rpm", `{"id":"acme-tenant-rpm","subject":"tenant","subject_id":"`+l.acme+`","rpm":1}`); got.Code != 200 {
		t.Fatal("tenant rate", got.Code, got.Body.String())
	}
	if got := l.putRate(oa, oaCSRF, "acme-rpm", `{"id":"acme-rpm","subject":"team","subject_id":"`+l.acmeTeam+`","rpm":2}`); got.Code != 422 {
		t.Fatal("rate above the tenant ceiling", got.Code, got.Body.String())
	}
	// A larger team limit (here the global admin's) never lifts the tenant
	// counter on the request path.
	if got := l.putRate(l.admin, l.csrf, "acme-rpm", `{"id":"acme-rpm","subject":"team","subject_id":"`+l.acmeTeam+`","rpm":100}`); got.Code != 200 {
		t.Fatal("admin team rate", got.Code, got.Body.String())
	}
	_, acmeSecret := l.managedKey(l.acmeTeam, "public")
	chat := `{"model":"public","messages":[{"role":"user","content":"hi"}]}`
	if got := call(l.s, "POST", "/v1/chat/completions", acmeSecret, chat); got.Code != 200 {
		t.Fatal("first request", got.Code, got.Body.String())
	}
	if got := call(l.s, "POST", "/v1/chat/completions", acmeSecret, chat); got.Code != 429 {
		t.Fatal("tenant counter caps the team limit", got.Code, got.Body.String())
	}

	// The audit view shows its organization's policy writes, no other's.
	audit := adminGet(l.s, "/api/admin/audit", oa)
	body := audit.Body.String()
	if audit.Code != 200 || !strings.Contains(body, `"target_id":"acme-team"`) || !strings.Contains(body, `"target_id":"acme-rpm"`) || !strings.Contains(body, `"target_id":"acme-ceiling"`) || strings.Contains(body, "globex-team") || strings.Contains(body, "globex-rpm") {
		t.Fatal("org admin audit", audit.Code, body)
	}
}
