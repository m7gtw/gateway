package gateway

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTargetWhenModelInputStrictBranches(t *testing.T) {
	raw := `{"version":0,"model":{"id":"public","capabilities":["chat"],"targets":[{"provider":"openai","model":"exact","when":{"key_ids":["foo/bar"],"tags":{"tier":["gold"]}}}]}}`
	decode := func(v string) bool {
		w := httptest.NewRecorder()
		_, ok := decodeModelWriteInput(w, httptest.NewRequest("PUT", "/", strings.NewReader(v)))
		if !ok && w.Code < 400 {
			t.Fatal("invalidmodelwithoutproblem", w.Code)
		}
		return ok
	}
	if !decode(raw) {
		t.Fatal("validconditionrefused")
	}
	for _, bad := range []string{strings.Replace(raw, `"when":`, `"When":`, 1), strings.Replace(raw, `"key_ids":`, `"KEY_IDS":`, 1), strings.Replace(raw, `{"key_ids":["foo/bar"],"tags":{"tier":["gold"]}}`, `null`, 1), strings.Replace(raw, `"key_ids":["foo/bar"]`, `"key_ids":null`, 1), strings.Replace(raw, `"key_ids":["foo/bar"]`, `"key_ids":["foo/bar"],"key_ids":["other"]`, 1), strings.TrimSuffix(raw, "}") + `,"model":{"id":"public","targets":[]}}`, strings.TrimSuffix(raw, "}") + `,"Model":{"id":"public","targets":[]}}`, raw + `{}`} {
		if decode(bad) {
			t.Fatal("ambiguousconditionadmitted")
		}
	}
	legacy := `{"version":0,"model":{"id":"public","capabilities":["chat"],"targets":[{"provider":"openai","model":"exact"}]}}`
	if !decode(legacy) {
		t.Fatal("legacywriterchanged")
	}
}
func TestTargetWhenNativeV19CapabilityAndLegacyDefer(t *testing.T) {
	s, cookie := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["admin_model_editor"] = true })
	for _, v := range []string{"18", "19"} {
		got := adminGet(s, "/api/v1/admin/config?parameter_catalog_version="+v, cookie)
		var out struct {
			Infrastructure struct {
				Catalog json.RawMessage `json:"parameter_catalog"`
			} `json:"infrastructure"`
			Access map[string]bool `json:"target_condition_access"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
			t.Fatal("config", got.Code)
		}
		want, _ := json.Marshal(config.ParameterDefinitionsV18())
		if v == "19" {
			want, _ = json.Marshal(config.ParameterDefinitionsV19())
			if len(out.Access) != 1 || !out.Access["write"] {
				t.Fatal("V19capmissing")
			}
		} else if out.Access != nil {
			t.Fatal("oldcapshapechanged")
		}
		if string(want) != string(out.Infrastructure.Catalog) {
			t.Fatal("catalognegotiation")
		}
	}
	r := httptest.NewRequest("GET", "/", nil)
	for _, role := range []string{"admin", "operator"} {
		if !s.targetConditionAccessView(r, s.config.Load(), adminSession{Role: role})["write"] {
			t.Fatal("existingmodelmanagerblocked", role)
		}
	}
	if s.targetConditionAccessView(r, s.config.Load(), adminSession{Role: "viewer"})["write"] {
		t.Fatal("viewerwriter")
	}
	catalog := config.EnterpriseCatalog{Version: 1, Features: map[string][]string{"conditional_routing": {"models:manage"}}}
	if targetConditionScopedCatalog(catalog, "PUT /api/admin/models/{id}").Protects("models:manage") {
		t.Fatal("freelegacywriterblocked")
	}
	if !targetConditionScopedCatalog(catalog, "PUT /api/admin/providers/{id}").Protects("models:manage") {
		t.Fatal("unrelatedrouteclassificationremoved")
	}
}
