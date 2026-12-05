package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"github.com/m7gtw/gateway/internal/store"
)

// Tenant ceilings: a tenant rate limit and budget, owned by the global
// administrator, bound every key of every team of one organization on the
// request path; the organization admin reads them and cannot change them.
func TestOrganizationTenantCeilingsPostgres(t *testing.T) {
	l := newOrgAdminLab(t)
	key := func(team string) string {
		got := l.asAdmin("POST", "/api/admin/keys", `{"alias":"k-`+team+`","kind":"service_account","principal":"svc","team":"`+team+`","allowed_models":["public"],"scopes":["route:chat"]}`)
		var v struct {
			Secret string `json:"secret"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &v)
		if got.Code != 201 {
			t.Fatal("key", got.Code, got.Body.String())
		}
		return v.Secret
	}
	second := l.team("Acme second", l.acme)
	acmeOne, acmeTwo, globexKey := key(l.acmeTeam), key(second), key(l.globTeam)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["rate_limits"] = true
		c.RatePolicies = append(c.RatePolicies, config.RatePolicy{ID: "acme-tenant", Subject: config.TenantSubject, SubjectID: l.acme, RPM: 1})
	})
	chat := `{"model":"public","messages":[{"role":"user","content":"hi"}]}`
	if got := call(l.s, "POST", "/v1/chat/completions", acmeOne, chat); got.Code != 200 {
		t.Fatal("first acme request", got.Code, got.Body.String())
	}
	// Another team of the same organization shares the tenant counter.
	if got := call(l.s, "POST", "/v1/chat/completions", acmeTwo, chat); got.Code != 429 {
		t.Fatal("tenant rate limit across teams", got.Code, got.Body.String())
	}
	if got := call(l.s, "POST", "/v1/chat/completions", globexKey, chat); got.Code != 200 {
		t.Fatal("another organization is not limited", got.Code, got.Body.String())
	}

	// The organization admin reads its ceilings and teams, read-only.
	_, secret := l.user(`{"name":"Acme admin","role":"org_admin","organization_id":"` + l.acme + `"}`)
	oa, oaCSRF := l.login(secret)
	view := adminGet(l.s, "/api/admin/organization", oa)
	if view.Code != 200 || !strings.Contains(view.Body.String(), "acme-tenant") || !strings.Contains(view.Body.String(), second) || strings.Contains(view.Body.String(), l.globTeam) || !strings.Contains(view.Body.String(), `"read_only":true`) {
		t.Fatal("organization view", view.Code, view.Body.String())
	}
	if got := adminGet(l.s, "/api/admin/organization", l.admin); got.Code != 404 {
		t.Fatal("a global admin has no own organization", got.Code)
	}
	// Since organization admins manage their own budgets, these routes
	// reach it; the tenant subject is still refused.
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["rate_policy_management"] = true
		c.Features["quota_management"] = true
	})
	for path, got := range map[string]*httptest.ResponseRecorder{
		"rate":         l.putRate(oa, oaCSRF, "acme-tenant", `{"id":"acme-tenant","subject":"tenant","subject_id":"`+l.acme+`","rpm":1000}`),
		"quota":        l.putQuota(oa, oaCSRF, "acme-budget", `{"id":"acme-budget","subject":"tenant","subject_id":"`+l.acme+`","budget_usd":"1000","budget_period":"month"}`),
		"organization": l.do(oa, oaCSRF, "PUT", "/api/admin/organizations/"+l.acme, `{"name":"Acme","version":0}`),
	} {
		if got.Code != 403 {
			t.Fatal("org admin changed a ceiling", path, got.Code, got.Body.String())
		}
	}

	// A tenant budget matches every key of the organization and no other.
	p := config.QuotaPolicy{ID: "acme-budget", Subject: config.TenantSubject, SubjectID: l.acme, BudgetUSD: "10", BudgetPeriod: "month"}
	if !quotarepo.Matching(p, store.QuotaAdmission{TeamID: second, Tenant: l.acme}, store.QuotaAttribution{}) || quotarepo.Matching(p, store.QuotaAdmission{TeamID: l.globTeam, Tenant: l.globex}, store.QuotaAttribution{}) {
		t.Fatal("tenant budget matching")
	}
	if err := config.ValidateQuotaConfig(config.QuotaConfig{Policies: []config.QuotaPolicy{p}}); err != nil {
		t.Fatal("tenant subject", err)
	}
	// The request path stamps the organization it read with the ceiling.
	u := &usageState{organization: l.acme}
	if got := rpmPolicies(l.s.config.Load(), &config.Key{ID: "k", Team: second}, u); len(got) != 1 || got[0].ID != "acme-tenant" {
		t.Fatal("tenant rpm policy", got)
	}
}
