package gateway

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestQuotaLifetimeMetadataCapabilitiesAndSelectorCompatibility(t *testing.T) {
	s, cookie := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["quota_management"] = true })
	for _, version := range []string{"15", "16"} {
		got := adminGet(s, "/api/v1/admin/config?parameter_catalog_version="+version, cookie)
		var out struct {
			Infrastructure struct {
				Catalog json.RawMessage `json:"parameter_catalog"`
			} `json:"infrastructure"`
			Access map[string]bool `json:"quota_policy_access"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
			t.Fatalf("metadata negotiation %d", got.Code)
		}
		var want []byte
		if version == "15" {
			want, _ = json.Marshal(config.ParameterDefinitionsV15())
			if len(out.Access) != 1 || out.Access["lifetime_write"] {
				t.Fatal("V15 capability widened")
			}
		} else {
			want, _ = json.Marshal(config.ParameterDefinitionsV16())
			if len(out.Access) != 2 || !out.Access["lifetime_write"] {
				t.Fatal("V16 capability missing")
			}
		}
		if string(out.Infrastructure.Catalog) != string(want) {
			t.Fatal("catalog changed")
		}
	}
	if _, ok := rateStatusVersion("status_version=3"); ok {
		t.Fatal("quota widened request-rate selector")
	}
	for _, raw := range []string{"", "status_version=1", "status_version=2", "status_version=3", "%73tatus_version=%33"} {
		if _, ok := quotaStatusVersion(raw); !ok {
			t.Fatal("quota version refused", raw)
		}
	}
	for _, raw := range []string{"status_version=6", "status_version=3&status_version=3", "status_version=3;bad=1", "status_version=", "status_version=%zz"} {
		if _, ok := quotaStatusVersion(raw); ok {
			t.Fatal("invalid quota version accepted", raw)
		}
	}
}
func TestQuotaLifetimeRawPolicyAndIndependentLicenseCaps(t *testing.T) {
	raw := `{"version":0,"base_fingerprint":"` + strings.Repeat("a", 64) + `","policy":{"id":"lifetime_limit","subject":"key","subject_id":"key_test","budget_usd":"1","budget_period":"lifetime"}}`
	decode := func(v string) bool {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PUT", "/", strings.NewReader(v))
		b, ok := readAdminJSONObject(w, r, 32<<10)
		if !ok {
			return false
		}
		in, ok := decodeQuotaPolicyInput(w, b)
		return ok && config.ValidateQuotaConfig(config.QuotaConfig{Policies: []config.QuotaPolicy{in.Policy}}) == nil
	}
	if !decode(raw) {
		t.Fatal("valid lifetime refused")
	}
	for _, v := range []string{strings.Replace(raw, "lifetime\"}", "Lifetime\"}", 1), strings.Replace(raw, `"policy":`, `"Policy":`, 1), strings.Replace(raw, `"budget_period":`, `"BUDGET_PERIOD":`, 1), strings.Replace(raw, `"budget_usd":"1"`, `"budget_usd":null`, 1), strings.Replace(raw, `"lifetime"`, `"lifetime","budget_period":"year"`, 1)} {
		if decode(v) {
			t.Fatal("invalid lifetime input", v)
		}
	}
	c := &config.Config{}
	catalog := config.EnterpriseCatalog{Version: 1, Features: map[string][]string{"lifetime_budget_limits": {"quotas:manage"}}}
	caps := quotaPolicyAccessFor(c, catalog, true)
	if !caps.CalendarWrite || caps.LifetimeWrite {
		t.Fatal("lifetime classification swallowed free calendar", caps)
	}
	if quotaBaseAccessFor(c, catalog, true, false, true).AdoptWrite || !quotaBaseAccessFor(c, catalog, true, true, false).AdoptWrite {
		t.Fatal("base markers merged")
	}
	catalog.Features = map[string][]string{"calendar_budget_periods": {"quotas:manage"}}
	caps = quotaPolicyAccessFor(c, catalog, true)
	if caps.CalendarWrite || !caps.LifetimeWrite {
		t.Fatal("calendar classification swallowed free lifetime", caps)
	}
	if quotaCalendarScopedCatalog(catalog, "PUT /api/admin/quota-policies/{id}").Protects("quotas:manage") {
		t.Fatal("body guard not deferred")
	}
}
