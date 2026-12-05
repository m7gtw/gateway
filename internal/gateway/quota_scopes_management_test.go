package gateway

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestQuotaScopesStrictRawAndMetadataNegotiation(t *testing.T) {
	raw := `{"version":0,"base_fingerprint":"` + strings.Repeat("a", 64) + `","policy":{"id":"global_limit","subject":"global","subject_id":"gateway","budget_usd":"1","budget_period":"month"}}`
	decode := func(raw string) bool {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PUT", "/", strings.NewReader(raw))
		b, ok := readAdminJSONObject(w, r, 32<<10)
		if !ok {
			return false
		}
		_, ok = decodeQuotaPolicyInput(w, b)
		return ok
	}
	if !decode(raw) {
		t.Fatal("globalrawrejected")
	}
	for _, v := range []string{strings.Replace(raw, `"subject":`, `"Subject":`, 1), strings.Replace(raw, `"subject_id":`, `"SUBJECT_ID":`, 1), strings.Replace(raw, `"budget_usd":"1"`, `"budget_usd":null`, 1), strings.Replace(raw, `"subject":"global"`, `"subject":"global","subject":"provider"`, 1)} {
		if decode(v) {
			t.Fatal("ambiguousnewscopeadmitted")
		}
	}
	s, cookie := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["quota_management"] = true })
	for _, v := range []string{"17", "18"} {
		r := adminGet(s, "/api/v1/admin/config?parameter_catalog_version="+v, cookie)
		var out struct {
			Infrastructure struct {
				Catalog json.RawMessage `json:"parameter_catalog"`
			} `json:"infrastructure"`
			Access map[string]bool `json:"quota_policy_access"`
		}
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &out) != nil {
			t.Fatal("nativeconfig", r.Code)
		}
		want, _ := json.Marshal(config.ParameterDefinitionsV17())
		count := 3
		if v == "18" {
			want, _ = json.Marshal(config.ParameterDefinitionsV18())
			count = 5
		}
		if string(want) != string(out.Infrastructure.Catalog) || len(out.Access) != count {
			t.Fatal("negotiationmismatch")
		}
	}
	if _, ok := parameterCatalogVersion("parameter_catalog_version=18&parameter_catalog_version=18"); ok {
		t.Fatal("duplicateselector")
	}
	if v, ok := quotaStatusVersion("status_version=5"); !ok || v != 5 {
		t.Fatal("V5missing")
	}
	if _, ok := rateStatusVersion("status_version=5"); ok {
		t.Fatal("ratewidened")
	}
}
func TestQuotaScopesIndependentLicenseAndBaseCapabilities(t *testing.T) {
	c := &config.Config{}
	catalog := config.EnterpriseCatalog{Version: 1, Features: map[string][]string{"global_budget_limits": {"quotas:manage"}}}
	caps := quotaPolicyAccessFor(c, catalog, true)
	if caps.GlobalWrite || !caps.ProviderWrite || !caps.CalendarWrite || !caps.LifetimeWrite || !caps.TemporaryWrite {
		t.Fatal("independentglobalcap")
	}
	if quotaBaseAccessFor(c, catalog, true, false, false, false, true, false).AdoptWrite {
		t.Fatal("globalbasebypass")
	}
	if !quotaBaseAccessFor(c, catalog, true, false, false, false, false, true).AdoptWrite {
		t.Fatal("providerfreeblocked")
	}
	if quotaCalendarScopedCatalog(catalog, "PUT /api/admin/quota-policies/{id}").Protects("quotas:manage") {
		t.Fatal("legacyfreeblocked")
	}
	if !quotaCalendarScopedCatalog(catalog, "PUT /api/admin/quota-rates").Protects("quotas:manage") {
		t.Fatal("unrelatedbroadclassificationlost")
	}
}
