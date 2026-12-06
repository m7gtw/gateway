package gateway

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestQuotaCalendarStrictInputKeepsLegacy(t *testing.T) {
	good := `{"version":0,"base_fingerprint":"` + strings.Repeat("a", 64) + `","policy":{"id":"weekly","subject":"key","subject_id":"test","budget_usd":"1","budget_period":"week"}}`
	decode := func(raw string) bool {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PUT", "/", strings.NewReader(raw))
		bytes, ok := readAdminJSONObject(w, r, 32<<10)
		if !ok {
			return false
		}
		_, ok = decodeQuotaPolicyInput(w, bytes)
		return ok
	}
	for _, raw := range []string{good, strings.Replace(good, `"week"`, `"quarter"`, 1), strings.Replace(good, `"week"`, `"year"`, 1), strings.Replace(strings.Replace(good, `"week"`, `"month"`, 1), `"policy":`, `"Policy":`, 1)} {
		if !decode(raw) {
			t.Fatal("valid input rejected", raw)
		}
	}
	for _, raw := range []string{strings.Replace(good, `"policy":`, `"Policy":`, 1), strings.Replace(good, `"budget_period":`, `"Budget_Period":`, 1), strings.Replace(good, `"budget_usd":"1"`, `"budget_usd":null`, 1), strings.Replace(good, `"week"`, `"week","budget_period":"year"`, 1), strings.Replace(good, `"version":0`, `"version":null`, 1), strings.Replace(good, `"week"`, `"week","source":"yaml"`, 1), strings.Replace(good, `"week"`, `"week","private":"secret"`, 1), good + `{}`} {
		if decode(raw) {
			t.Fatal("ambiguous input admitted", raw)
		}
	}
}
func TestQuotaCalendarCapabilitiesAndNarrowDeferral(t *testing.T) {
	c := &config.Config{}
	catalog := config.EnterpriseCatalog{Version: 1, Features: map[string][]string{"calendar_budget_periods": {"quotas:manage"}}}
	if quotaPolicyAccessFor(c, catalog, true).CalendarWrite {
		t.Fatal("readonly calendar write")
	}
	if !quotaBaseAccessFor(c, catalog, true, false).AdoptWrite {
		t.Fatal("legacy adoption blocked")
	}
	if quotaBaseAccessFor(c, catalog, true, true).AdoptWrite {
		t.Fatal("calendar removal/adoption bypass")
	}
	if quotaCalendarScopedCatalog(catalog, "PUT /api/admin/quota-policies/{id}").Protects("quotas:manage") {
		t.Fatal("legacy policy blocked")
	}
	if !quotaCalendarScopedCatalog(catalog, "PUT /api/admin/quota-rates").Protects("quotas:manage") {
		t.Fatal("unrelated writer lost broad scope")
	}
	catalog.Features["quota_management"] = []string{"quotas:manage"}
	if !quotaCalendarScopedCatalog(catalog, "POST /api/admin/quota-policies/adopt-base").Protects("quotas:manage") {
		t.Fatal("other classification lost")
	}
	if quotaBaseAccessFor(c, catalog, true, false).AdoptWrite {
		t.Fatal("broad license bypass")
	}
}
func TestQuotaCalendarV15NativeHandshakeAndSafeCaps(t *testing.T) {
	s, cookie := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["quota_management"] = true })
	for _, version := range []string{"14", "15"} {
		got := adminGet(s, "/api/v1/admin/config?parameter_catalog_version="+version, cookie)
		var out struct {
			Infrastructure struct {
				Catalog json.RawMessage `json:"parameter_catalog"`
			} `json:"infrastructure"`
			Access map[string]bool `json:"quota_policy_access"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
			t.Fatalf("handshake %d", got.Code)
		}
		var want []byte
		if version == "14" {
			want, _ = json.Marshal(config.ParameterDefinitionsV14())
		} else {
			want, _ = json.Marshal(config.ParameterDefinitionsV15())
		}
		if string(out.Infrastructure.Catalog) != string(want) {
			t.Fatal("catalog changed")
		}
		if len(out.Access) != 1 || !out.Access["calendar_write"] {
			t.Fatal("safe access")
		}
	}
}
func TestQuotaCalendarMutationRefreshIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := adminFixture(t)
		repository := &providerDeadlineRepository{}
		s.SetControlRepository(repository)
		r := httptest.NewRequest("PUT", "/api/v1/admin/quota-policies/p", nil)
		// The console step's own 5 s, or admin_timeout when larger.
		want := max(5*time.Second, s.adminBound())
		start := time.Now()
		snapshot, ok := s.quotaCalendarWriteContext(httptest.NewRecorder(), r)
		if ok {
			snapshot.Cancel()
		}
		if ok || repository.deadline != want || time.Since(start) != want {
			t.Fatal("unbounded context", ok, repository.deadline, time.Since(start))
		}
	})
}
