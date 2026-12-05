package gateway

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"net/http/httptest"
	"strings"
	"testing"
)

func passthroughManagedModel() config.Model {
	return config.Model{ID: "native-action", Capabilities: []string{"passthrough"}, Targets: []config.Target{{Provider: "openai", Model: "reported"}}, Passthrough: &config.PassthroughPolicy{Method: "POST", UpstreamPath: "/native/action", UsageProfile: "none", AllowedQueryParams: []string{"page"}}}
}
func TestPassthroughModelInputPresenceAndAuthoritativePreservation(t *testing.T) {
	p := passthroughManagedModel()
	current := &config.Config{Models: []config.Model{p}}
	for _, tc := range []struct {
		raw               string
		provided, present bool
	}{{`{"version":0,"model":{"id":"native-action","capabilities":["passthrough"],"targets":[{"provider":"openai","model":"reported"}]}}`, false, true}, {`{"version":0,"model":{"id":"native-action","passthrough":null,"capabilities":["chat"],"targets":[{"provider":"openai","model":"reported"}]}}`, true, false}, {`{"version":0,"model":{"id":"native-action","passthrough":{"method":"HEAD","upstream_path":"/replacement"},"capabilities":["passthrough"],"targets":[{"provider":"openai","model":"reported"}]}}`, true, true}} {
		out, ok := decodeModelWriteInput(httptest.NewRecorder(), httptest.NewRequest("PUT", "/", strings.NewReader(tc.raw)))
		if !ok || out.PassthroughProvided != tc.provided {
			t.Fatalf("presence raw=%s ok=%v got=%v expected=%v", tc.raw, ok, out.PassthroughProvided, tc.provided)
		}
		preserveModelPassthrough(&out, current)
		if (out.Model.Passthrough != nil) != tc.present {
			t.Fatal("preserve/null")
		}
		if !tc.provided {
			out.Model.Passthrough.AllowedQueryParams[0] = "changed"
			if current.Models[0].Passthrough.AllowedQueryParams[0] != "page" {
				t.Fatal("aliasing")
			}
		}
	}
	for _, value := range []string{`{}`, `{"method":"POST","upstream_path":null}`, `{"Method":"POST","upstream_path":"/"}`, `{"method":"POST","method":"GET","upstream_path":"/"}`, `{"method":"POST","upstream_path":"/","include_subpath":null}`, `{"method":"POST","upstream_path":"/","allowed_query_params":null}`, `{"method":"POST","upstream_path":"/","usage_profile":""}`, `{"method":"POST","upstream_path":"/","origin":"https://private.invalid"}`} {
		raw := `{"version":0,"model":{"id":"native-action","passthrough":` + value + `}}`
		if _, ok := decodeModelWriteInput(httptest.NewRecorder(), httptest.NewRequest("PUT", "/", strings.NewReader(raw))); ok {
			t.Fatal("ambiguous policy accepted")
		}
	}
	raw := `{"version":0,"model":{"id":"x","passthrough":{"method":"POST","upstream_path":"/"}},"model":{"id":"x","targets":[]}}`
	if _, ok := decodeModelWriteInput(httptest.NewRecorder(), httptest.NewRequest("PUT", "/", strings.NewReader(raw))); ok {
		t.Fatal("collapsed duplicate hid policy")
	}
}
func TestPassthroughManagementEffectivePresenceAndLicenseCapability(t *testing.T) {
	m := passthroughManagedModel()
	m.Passthrough.UsageProfile = "openai_chat"
	c := &config.Config{Models: []config.Model{m, {ID: "public-action", AliasOf: m.ID}}, Features: map[string]bool{"admin_model_editor": true}}
	p := modelPolicyPresence(c, "public-action")
	if !p.Passthrough || !p.PassthroughUsage {
		t.Fatal("inherited policy missing")
	}
	full := passthroughAccessFor(c, config.EnterpriseCatalog{}, true)
	if !full.Write || !full.UsageWrite {
		t.Fatal("free permission")
	}
	child := config.EnterpriseCatalog{Version: 1, Features: map[string][]string{"provider_passthrough_usage": {"models:manage"}}}
	a := passthroughAccessFor(c, child, true)
	if !a.Write || a.UsageWrite {
		t.Fatal("child license escaped")
	}
	child.Features["provider_passthrough"] = []string{"features:manage"}
	a = passthroughAccessFor(c, child, true)
	if a.Write || a.UsageWrite {
		t.Fatal("parent license escaped")
	}
	if a = passthroughAccessFor(c, config.EnterpriseCatalog{}, false); a.Write || a.UsageWrite {
		t.Fatal("permission")
	}
	if targetConditionScopedCatalog(child, "PUT /api/admin/models/{id}").Protects("models:manage") || !targetConditionScopedCatalog(child, "POST /unrelated").Protects("models:manage") {
		t.Fatal("deferral scope")
	}
}
func TestPassthroughV22NegotiationAndPrivateProjection(t *testing.T) {
	s, cookie := adminFixture(t)
	s.base.Features["boot_settings_view"] = true
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = true })
	s.base.Features["admin_model_editor"] = true
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["admin_model_editor"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models = append(s.config.Load().Models, passthroughManagedModel()) })
	for _, version := range []string{"21", "22"} {
		w := adminGet(s, "/api/v1/admin/config?parameter_catalog_version="+version, cookie)
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		var out struct {
			Access         map[string]bool  `json:"passthrough_access"`
			Models         []map[string]any `json:"models"`
			Infrastructure struct {
				Catalog struct {
					Version    int   `json:"version"`
					Parameters []any `json:"parameters"`
				} `json:"parameter_catalog"`
			} `json:"infrastructure"`
		}
		if json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatal("JSON")
		}
		count := 109
		if version == "22" {
			count = 110
		}
		if len(out.Infrastructure.Catalog.Parameters) != count {
			t.Fatal("catalog")
		}
		if version == "21" && out.Access != nil || version == "22" && (len(out.Access) != 2 || !out.Access["write"] || !out.Access["usage_write"]) {
			t.Fatal("capability negotiation")
		}
		found := false
		for _, m := range out.Models {
			if m["id"] == "native-action" {
				found = m["passthrough"] != nil
			}
		}
		if !found {
			t.Fatal("whole-model save would erase policy")
		}
	}
}
