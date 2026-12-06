package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestRatePolicyStrictNewInputKeepsLegacyGrammar(t *testing.T) {
	good := `{"version":0,"policy":{"id":"model-hour","subject":"model","subject_id":"public","requests_per_window":60,"window":"1h","rpm":0,"max_concurrent":0}}`
	for _, raw := range []string{good, `{"version":0,"policy":{"id":"legacy","subject":"key","subject_id":"test","RPM":2}}`, `{"version":0,"policy":{"id":"convert","subject":"key","subject_id":"test","rpm":2,"requests_per_window":0,"window":"","model_id":""}}`} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PUT", "/", strings.NewReader(raw))
		in, ok := decodeRatePolicyInput(w, r)
		if !ok {
			t.Fatalf("valid input refused: %s", w.Body.String())
		}
		if in.Policy.ID == "convert" && !in.explicitLegacyConversion {
			t.Fatal("conversion missing")
		}
	}
	for _, raw := range []string{strings.Replace(good, `"requests_per_window":60`, `"requests_per_window":null`, 1), strings.Replace(good, `"window":"1h"`, `"Window":"1h"`, 1), strings.Replace(good, `"window":"1h"`, `"window":"1h","window":"1d"`, 1), strings.Replace(good, `"version":0`, `"Version":0`, 1), strings.Replace(good, `"subject_id":"public"`, `"subject_id":null`, 1), strings.Replace(good, `"version":0`, `"version":-1`, 1), good + `{}`, strings.Replace(good, `"window":"1h"`, `"window":"1h","private":1`, 1)} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PUT", "/", strings.NewReader(raw))
		if _, ok := decodeRatePolicyInput(w, r); ok || w.Code != 400 {
			t.Fatalf("ambiguous input admitted %s", raw)
		}
	}
}
func TestRateStatusNegotiationAndLocalOnlyV2(t *testing.T) {
	s, cookie := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["concurrency_limits"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["rate_limits"] = false })
	for _, q := range []string{"?status_version=2", "?%73tatus_version=%32"} {
		got := adminGet(s, "/api/v1/admin/rate-policies/status"+q, cookie)
		var out map[string]any
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil || out["schema_version"] != float64(2) || out["observed_at"] != nil || out["configuration_version"] != float64(s.version.Load()) || out["window_start"] != nil || out["resets_at"] != nil {
			t.Fatalf("V2 local %d %s", got.Code, got.Body.String())
		}
		if got.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("cache policy")
		}
	}
	for _, q := range []string{"?status_version=3", "?status_version=2&status_version=2", "?status_version=", "?status_version=2;bad=1"} {
		if got := adminGet(s, "/api/v1/admin/rate-policies/status"+q, cookie); got.Code != 400 {
			t.Fatalf("invalid query %s %d", q, got.Code)
		}
	}
	if got := adminGet(s, "/api/v1/admin/rate-policies/status?status_version=bad", ""); got.Code != 401 {
		t.Fatal("query before auth")
	}
	for _, q := range []string{"", "?status_version=1"} {
		got := adminGet(s, "/api/v1/admin/rate-policies/status"+q, cookie)
		if got.Code != 200 || strings.Contains(got.Body.String(), "schema_version") || !strings.Contains(got.Body.String(), "window_start") {
			t.Fatalf("legacy changed %s", got.Body.String())
		}
	}
}
func TestRateNewPolicyCapsAndNarrowLicenseDeferral(t *testing.T) {
	c := &config.Config{}
	catalog := config.EnterpriseCatalog{Version: 1, Features: map[string][]string{"long_window_rate_limits": {"rates:manage"}, "model_rate_limits": {"rates:manage"}}}
	got := ratePolicyAccessFor(c, catalog, true)
	if got.ModelWrite || !got.KeyModelWrite || got.WindowWrite {
		t.Fatalf("caps %+v", got)
	}
	if rateFieldScopedCatalog(catalog, "PUT /api/admin/rate-policies/{id}").Protects("rates:manage") {
		t.Fatal("new features blocked free legacy writer")
	}
	if !rateFieldScopedCatalog(catalog, "PUT /api/admin/providers/{id}").Protects("rates:manage") {
		t.Fatal("unrelated route lost guard")
	}
	catalog.Features["audit_export"] = []string{"rates:manage"}
	if !rateFieldScopedCatalog(catalog, "DELETE /api/admin/rate-policies/{id}").Protects("rates:manage") {
		t.Fatal("broad guard lost")
	}
	if ratePolicyAccessFor(c, catalog, true).KeyModelWrite {
		t.Fatal("broad readonly bypass")
	}
	if ratePolicyAccessFor(c, config.EnterpriseCatalog{Version: 1, Features: map[string][]string{}}, false).ModelWrite {
		t.Fatal("permission bypass")
	}
}
func TestRatePolicyProjectionAndV14NativeHandshake(t *testing.T) {
	s, cookie := adminFixture(t)
	c := s.config.Load()
	c.Features["boot_settings_view"] = true
	c.Features["rate_limits"] = true
	c.RatePolicies = []config.RatePolicy{{ID: "by-model", Subject: "model", SubjectID: "public", RequestsPerWindow: 10, Window: "1h"}, {ID: "by-key", Subject: "key_model", SubjectID: "test", ModelID: "public", RequestsPerWindow: 5, Window: "1d"}}
	for _, version := range []string{"13", "14"} {
		got := adminGet(s, "/api/v1/admin/config?parameter_catalog_version="+version, cookie)
		if got.Code != 200 {
			t.Fatalf("catalog %s %d %s", version, got.Code, got.Body.String())
		}
		var out struct {
			RatePolicies   []map[string]any `json:"rate_policies"`
			Infrastructure struct {
				ParameterCatalog struct {
					Version int `json:"version"`
				} `json:"parameter_catalog"`
			} `json:"infrastructure"`
		}
		if e := json.Unmarshal(got.Body.Bytes(), &out); e != nil {
			t.Fatal(e)
		}
		if len(out.RatePolicies) != 2 {
			t.Fatal("missing policies")
		}
		for _, p := range out.RatePolicies {
			if _, ok := p["rpm"]; ok {
				t.Fatal("fakeRPM")
			}
			if _, ok := p["max_concurrent"]; ok {
				t.Fatal("fake concurrency")
			}
			if p["window"] == nil || p["requests_per_window"] == nil {
				t.Fatal("missing explicit window")
			}
		}
		if version == "13" && out.Infrastructure.ParameterCatalog.Version != 13 {
			t.Fatal("V13 changed")
		}
		if version == "14" && out.Infrastructure.ParameterCatalog.Version != 14 {
			t.Fatal("V14 unavailable")
		}
	}
}

func TestRatePolicyMutationRefreshHasBoundedContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := adminFixture(t)
		repository := &providerDeadlineRepository{}
		s.SetControlRepository(repository)
		r := httptest.NewRequest("PUT", "/api/v1/admin/rate-policies/p", nil)
		// The console step's own 5 s, or admin_timeout when larger.
		want := max(5*time.Second, s.adminBound())
		start := time.Now()
		snapshot, ok := s.ratePolicyWriteContext(httptest.NewRecorder(), r, "p")
		if ok {
			snapshot.Cancel()
		}
		if ok || repository.deadline != want || time.Since(start) != want {
			t.Fatal("unbounded refresh", ok, repository.deadline, time.Since(start))
		}
	})
}
