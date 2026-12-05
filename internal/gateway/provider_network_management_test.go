package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestProviderNetworkInputPresenceAndStrictShape(t *testing.T) {
	prefix := `{"version":0,"provider":{"id":"p","protocol":"openai","base_url":"https://example.invalid"`
	for _, tc := range []struct {
		tail                 string
		provided, configured bool
	}{{`}}`, false, false}, {`,"network":null}}`, true, false}, {`,"network":{}}}`, true, true}, {`,"network":{"no_proxy":[]}}}`, true, true}, {`,"network":{"proxy_url_env":"NETWORK_PROXY"}}}`, true, true}} {
		out, ok := decodeProviderWriteInput(httptest.NewRecorder(), httptest.NewRequest("PUT", "/", strings.NewReader(prefix+tc.tail)))
		if !ok || out.NetworkProvided != tc.provided || (out.Provider.Network != nil) != tc.configured {
			t.Fatalf("presence %s", tc.tail)
		}
	}
	for _, tail := range []string{`,"Network":{}}}`, `,"network":[],"network":{}}}`, `,"network":{"ca_file_env":null}}}`, `,"network":{"ca_file_env":"A","CA_FILE_ENV":"B"}}}`, `,"network":{"ca_file_env":"A","ca_file_env":"B"}}}`, `,"network":{"ca_file_env":1}}}`, `,"network":{"no_proxy":null}}}`, `,"network":{"no_proxy":[null]}}}`, `,"network":{"path":"/private"}}}`} {
		if _, ok := decodeProviderWriteInput(httptest.NewRecorder(), httptest.NewRequest("PUT", "/", strings.NewReader(prefix+tail))); ok {
			t.Fatalf("ambiguous %s", tail)
		}
	}
}
func TestProviderNetworkProjectionNegotiationCloneAndScopedLicense(t *testing.T) {
	s, cookie := adminFixture(t)
	s.base.Features["provider_management"] = true
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["provider_management"] = true })
	s.base.Features["boot_settings_view"] = true
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = true })
	p := config.Provider{ID: "network-policy", Protocol: "openai", BaseURL: "https://example.invalid", Network: &config.ProviderNetwork{ProxyURLEnv: "NETWORK_PROXY", NoProxy: []string{".example.invalid"}}}
	s.base.Providers = append(s.base.Providers, p)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Providers = append(s.config.Load().Providers, p) })
	s.base.CaptureProviderNetworkGrants()
	for _, version := range []string{"20", "21"} {
		res := adminGet(s, "/api/v1/admin/config?parameter_catalog_version="+version, cookie)
		if res.Code != 200 {
			t.Fatalf("version%s %d", version, res.Code)
		}
		var out struct {
			Providers      []map[string]any `json:"providers"`
			Access         map[string]any   `json:"provider_network_access"`
			Infrastructure struct {
				Catalog struct {
					Version    int   `json:"version"`
					Parameters []any `json:"parameters"`
				} `json:"parameter_catalog"`
			} `json:"infrastructure"`
		}
		if e := json.Unmarshal(res.Body.Bytes(), &out); e != nil {
			t.Fatal(e)
		}
		count := 108
		if version == "21" {
			count = 109
		}
		if len(out.Infrastructure.Catalog.Parameters) != count {
			t.Fatal("catalog count")
		}
		var view map[string]any
		for _, v := range out.Providers {
			if v["id"] == p.ID {
				view = v
			}
		}
		if view == nil || view["network_policy"] == nil {
			t.Fatal("safe metadata absent")
		}
		_, private := view["network"]
		if private != (version == "21") {
			t.Fatal("private version boundary")
		}
		if version == "20" && (strings.Contains(res.Body.String(), "NETWORK_PROXY") || out.Access != nil) {
			t.Fatal("legacy reference disclosure")
		}
		if version == "21" && (out.Access["write"] != true || view["network_references"] == nil) {
			t.Fatal("writer grants")
		}
	}
	view := map[string]any{}
	s.addProviderNetworkView(view, p, s.config.Load(), false)
	raw, _ := json.Marshal(view)
	if strings.Contains(string(raw), "NETWORK_PROXY") || strings.Contains(string(raw), ".example.invalid") {
		t.Fatal("readonly disclosure")
	}
	cloned, e := cloneConfig(s.config.Load())
	if e != nil {
		t.Fatal(e)
	}
	for i := range cloned.Providers {
		if cloned.Providers[i].ID == p.ID {
			cloned.Providers[i].Network.NoProxy[0] = "changed"
		}
	}
	if p.Network.NoProxy[0] != ".example.invalid" {
		t.Fatal("shared clone")
	}
	c := s.config.Load()
	empty := config.EnterpriseCatalog{Version: 1, Features: map[string][]string{}}
	network := config.EnterpriseCatalog{Version: 1, Features: map[string][]string{"provider_network": {"providers:manage"}}}
	if !providerNetworkAccessFor(c, empty, true) || providerNetworkAccessFor(c, network, true) || providerNetworkAccessFor(c, empty, false) {
		t.Fatal("network license capability")
	}
	if providerFieldScopedCatalog(network, "PUT /api/admin/providers/{id}").Protects("providers:manage") || !providerFieldScopedCatalog(network, "PUT /api/admin/models/{id}").Protects("providers:manage") {
		t.Fatal("wide license deferral")
	}
}
