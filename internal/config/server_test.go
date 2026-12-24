package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHTTPServerYAMLParametersAreAccepted(t *testing.T) {
	t.Setenv("HTTP_SERVER_TEST_KEY", "synthetic-key")
	t.Setenv(DefaultDatabaseURLEnv, "postgres://127.0.0.1:1/gateway")
	raw := `version: 1
listen: ":8080"
server: {read_timeout: 30s, read_header_timeout: 5s, idle_timeout: 60s}
features: {chat_completions: true}
providers: [{id: p, protocol: openai, base_url: "https://example.com/v1", api_key_env: HTTP_SERVER_TEST_KEY}]
models: [{id: public, capabilities: [chat], targets: [{provider: p, model: upstream}]}]
keys: [{id: k, principal: app, team: platform, kind: service_account, scopes: ["route:chat"], sha256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", allowed_models: [public]}]
`
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatalf("supported three-field server YAML rejected: %v", err)
	}
}

func TestHTTPServerCapturePrecedenceAndPrivacy(t *testing.T) {
	cases := []struct {
		name    string
		raw     ServerConfig
		env     string
		want    []string
		sources []string
	}{
		{"omitted", ServerConfig{}, "", []string{"30s", "5s", "1m", "4096"}, []string{"default", "default", "default", "default"}},
		{"explicit-equal-defaults", ServerConfig{ReadTimeout: "30s", ReadHeaderTimeout: "5s", IdleTimeout: "60s", ListenBacklog: 4096}, "", []string{"30s", "5s", "1m", "4096"}, []string{"yaml", "yaml", "yaml", "yaml"}},
		{"yaml", ServerConfig{ReadTimeout: "45s", ReadHeaderTimeout: "7s", IdleTimeout: "2m", ListenBacklog: 8192}, "", []string{"45s", "7s", "2m", "8192"}, []string{"yaml", "yaml", "yaml", "yaml"}},
		{"explicit-zero-backlog", ServerConfig{ListenBacklog: 0, backlogExplicit: true}, "", []string{"30s", "5s", "1m", "4096"}, []string{"default", "default", "default", "yaml"}},
		{"equal-env", ServerConfig{ReadTimeout: "30s"}, "30s", []string{"30s", "5s", "1m", "4096"}, []string{"environment", "default", "default", "default"}},
		{"env-wins", ServerConfig{ReadTimeout: "45s"}, "50s", []string{"50s", "5s", "1m", "4096"}, []string{"environment", "default", "default", "default"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			current := tc.env
			captured, err := tc.raw.Capture(func(k string) string {
				if k != "GATEWAY_HTTP_READ_TIMEOUT" {
					return ""
				}
				calls++
				return current
			})
			if err != nil {
				t.Fatal(err)
			}
			current = "99s"
			if rows := captured.Settings(); len(rows) != 4 {
				t.Fatal("HTTP cardinality changed")
			}
			for i, row := range captured.Settings() {
				if row.Value == nil || row.Source == nil || *row.Value != tc.want[i] || *row.Source != tc.sources[i] {
					t.Fatalf("wrong applied row %v", row)
				}
				if row.Group != "server" || !row.RestartRequired {
					t.Fatal("wrong row contract")
				}
			}
			captured.Settings()
			if calls != 1 {
				t.Fatal("environment selection was not captured once")
			}
		})
	}
	for _, tc := range []struct {
		raw   ServerConfig
		env   string
		field string
	}{
		{ServerConfig{ReadTimeout: "4s"}, "", "server.read_timeout"}, {ServerConfig{ReadTimeout: "301s"}, "", "server.read_timeout"},
		{ServerConfig{ReadHeaderTimeout: "0s"}, "", "server.read_header_timeout"}, {ServerConfig{ReadHeaderTimeout: "61s"}, "", "server.read_header_timeout"},
		{ServerConfig{IdleTimeout: "0s"}, "", "server.idle_timeout"}, {ServerConfig{IdleTimeout: "31m"}, "", "server.idle_timeout"},
		{ServerConfig{}, "secret-private-input", "server.read_timeout"}, {ServerConfig{ReadTimeout: "invalid-private-yaml"}, "30s", "server.read_timeout"},
		{ServerConfig{ListenBacklog: 199}, "", "server.listen_backlog"}, {ServerConfig{ListenBacklog: 65536}, "", "server.listen_backlog"},
		{ServerConfig{ListenBacklog: -1}, "", "server.listen_backlog"}, {ServerConfig{ListenBacklog: -4096}, "", "server.listen_backlog"},
	} {
		_, err := tc.raw.Capture(func(string) string { return tc.env })
		if err == nil || !strings.Contains(err.Error(), tc.field) || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "GATEWAY_") {
			t.Fatalf("invalid field not safely rejected: %v", err)
		}
	}
	for _, raw := range []ServerConfig{{ReadTimeout: "5s", ReadHeaderTimeout: "1s", IdleTimeout: "1s", ListenBacklog: 200}, {ReadTimeout: "5m", ReadHeaderTimeout: "1m", IdleTimeout: "30m", ListenBacklog: 65535}} {
		captured, err := raw.Capture(nil)
		if err != nil {
			t.Fatal(err)
		}
		if limits, _ := captured.AppliedHTTP(); limits.ListenBacklog != raw.ListenBacklog {
			t.Fatal("backlog bound clamped", limits.ListenBacklog)
		}
	}
}

func TestHTTPServerViewFlagRequiresUI(t *testing.T) {
	c := &Config{Version: 1, Features: map[string]bool{"boot_settings_view": true}}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "boot_settings_view requires ui") {
		t.Fatalf("missing UI accepted: %v", err)
	}
	if !RuntimeMutableFeature("boot_settings_view") {
		t.Fatal("visibility flag should be runtime mutable")
	}
}

// The metadata registry must feed the actual default listener values, not only
// describe a separate copy used by the console.
func TestHTTPRegistryMatchesAppliedDefaults(t *testing.T) {
	c, err := (ServerConfig{}).Capture(nil)
	if err != nil {
		t.Fatal(err)
	}
	got, known := c.AppliedHTTP()
	if !known || got.ReadTimeout != 30*time.Second || got.ReadHeaderTimeout != 5*time.Second || got.IdleTimeout != 60*time.Second || got.ListenBacklog != 4096 || DefaultHTTPServerLimits() != got {
		t.Fatal("applied listener defaults changed")
	}
	defaults := map[string]string{}
	for _, d := range ParameterDefinitionsV25().Parameters {
		key, fallback := d.bootSpec()
		defaults[key] = fallback
	}
	for i, row := range c.Settings() {
		if i < 3 && row.Key != ParameterDefinitions().Parameters[i].Key {
			t.Fatal("listener rows left the released V1 order")
		}
		if fallback, ok := defaults[row.Key]; !ok || row.Default != fallback || row.Group != "server" {
			t.Fatal("listener metadata has a separate definition", row.Key)
		}
	}
}

// A YAML zero keeps YAML ownership of the default, like the network integers;
// omission is the compiled default. Out-of-range values fail at load.
func TestHTTPServerListenBacklogYAML(t *testing.T) {
	t.Setenv("HTTP_SERVER_TEST_KEY", "synthetic-key")
	t.Setenv(DefaultDatabaseURLEnv, "postgres://127.0.0.1:1/gateway")
	load := func(server string) (*Config, error) {
		raw := `version: 1
listen: ":8080"
server: ` + server + `
features: {chat_completions: true}
providers: [{id: p, protocol: openai, base_url: "https://example.com/v1", api_key_env: HTTP_SERVER_TEST_KEY}]
models: [{id: public, capabilities: [chat], targets: [{provider: p, model: upstream}]}]
keys: [{id: k, principal: app, team: platform, kind: service_account, scopes: ["route:chat"], sha256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", allowed_models: [public]}]
`
		path := filepath.Join(t.TempDir(), "gateway.yaml")
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	for _, tc := range []struct{ server, value, source string }{
		{"{read_timeout: 30s}", "4096", "default"},
		{"{listen_backlog: 0}", "4096", "yaml"},
		{"{listen_backlog: 4096}", "4096", "yaml"},
		{"{listen_backlog: 200}", "200", "yaml"},
		{"{listen_backlog: 65535}", "65535", "yaml"},
	} {
		c, err := load(tc.server)
		if err != nil {
			t.Fatal(tc.server, err)
		}
		captured, err := c.Server.Capture(nil)
		if err != nil {
			t.Fatal(err)
		}
		row := captured.Settings()[3]
		if row.Key != "server.listen_backlog" || row.Default != "4096" || !row.RestartRequired || *row.Value != tc.value || *row.Source != tc.source {
			t.Fatal(tc.server, *row.Value, *row.Source)
		}
	}
	for _, server := range []string{"{listen_backlog: 199}", "{listen_backlog: 65536}", "{listen_backlog: -1}", `{listen_backlog: "4096"}`, "{listen_backlog: 4096.5}"} {
		if _, err := load(server); err == nil {
			t.Fatal("accepted", server)
		}
	}
}
