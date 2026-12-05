package gateway

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestQuotaTemporaryRawPresenceAndStrictProfile(t *testing.T) {
	raw := `{"version":0,"base_fingerprint":"` + strings.Repeat("a", 64) + `","policy":{"id":"temp_limit","subject":"key","subject_id":"key_test","budget_usd":"1","budget_period":"month","temporary_budget_increase":{"amount_usd":"0.000001","expires_at":"2026-12-01T00:00:00.123456789Z"}}}`
	decode := func(raw string) (quotaPolicyInput, bool) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PUT", "/", strings.NewReader(raw))
		b, ok := readAdminJSONObject(w, r, 32<<10)
		if !ok {
			return quotaPolicyInput{}, false
		}
		return decodeQuotaPolicyInput(w, b)
	}
	p, ok := decode(raw)
	if !ok || !p.temporaryProvided || p.Policy.TemporaryBudgetIncrease == nil {
		t.Fatal("valid profile/presence refused")
	}
	clear := strings.Replace(raw, `{"amount_usd":"0.000001","expires_at":"2026-12-01T00:00:00.123456789Z"}`, `null`, 1)
	p, ok = decode(clear)
	if !ok || !p.temporaryProvided || p.Policy.TemporaryBudgetIncrease != nil {
		t.Fatal("explicit clear lost")
	}
	omitted := strings.Replace(clear, `,"temporary_budget_increase":null`, "", 1)
	p, ok = decode(omitted)
	if !ok || p.temporaryProvided {
		t.Fatal("omission lost")
	}
	for _, v := range []string{strings.Replace(raw, `"temporary_budget_increase":`, `"Temporary_Budget_Increase":`, 1), strings.Replace(raw, `"amount_usd":`, `"AMOUNT_USD":`, 1), strings.Replace(raw, `"amount_usd":"0.000001"`, `"amount_usd":null`, 1), strings.Replace(raw, `"amount_usd":"0.000001"`, `"amount_usd":"1","amount_usd":"2"`, 1), strings.Replace(raw, `"expires_at":"2026-12-01T00:00:00.123456789Z"`, `"expires_at":null`, 1)} {
		if _, ok := decode(v); ok {
			t.Fatal("ambiguous profile admitted")
		}
	}
}
func TestQuotaTemporaryNativeMetadataAndSelector(t *testing.T) {
	s, cookie := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["quota_management"] = true })
	for _, v := range []string{"16", "17"} {
		r := adminGet(s, "/api/v1/admin/config?parameter_catalog_version="+v, cookie)
		var out struct {
			Infrastructure struct {
				Catalog json.RawMessage `json:"parameter_catalog"`
			} `json:"infrastructure"`
			Access map[string]bool `json:"quota_policy_access"`
		}
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &out) != nil {
			t.Fatal("native config", r.Code)
		}
		want, _ := json.Marshal(config.ParameterDefinitionsV16())
		n := 2
		if v == "17" {
			want, _ = json.Marshal(config.ParameterDefinitionsV17())
			n = 3
		}
		if string(want) != string(out.Infrastructure.Catalog) || len(out.Access) != n {
			t.Fatal("catalog/caps negotiation")
		}
	}
	if v, ok := quotaStatusVersion("status_version=4"); !ok || v != 4 {
		t.Fatal("V4 missing")
	}
	if _, ok := rateStatusVersion("status_version=4"); ok {
		t.Fatal("rate selector widened")
	}
	c := &config.Config{}
	catalog := config.EnterpriseCatalog{Version: 1, Features: map[string][]string{"temporary_budget_increases": {"quotas:manage"}}}
	caps := quotaPolicyAccessFor(c, catalog, true)
	if caps.TemporaryWrite || !caps.CalendarWrite || !caps.LifetimeWrite {
		t.Fatal("cap classification flattened")
	}
	if quotaBaseAccessFor(c, catalog, true, false, false, true).AdoptWrite {
		t.Fatal("base temp bypass")
	}
}
