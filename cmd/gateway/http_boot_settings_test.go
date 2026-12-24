package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/netlisten"
)

// readTimeoutEnv sets only GATEWAY_HTTP_READ_TIMEOUT.
func readTimeoutEnv(value string) func(string) string {
	return func(k string) string {
		if k == "GATEWAY_HTTP_READ_TIMEOUT" {
			return value
		}
		return ""
	}
}

func TestHTTPOptionsConsumeCapturedBudgets(t *testing.T) {
	options, err := loadHTTPOptions(readTimeoutEnv("45s"), config.ServerConfig{ReadTimeout: "30s", ReadHeaderTimeout: "8s", IdleTimeout: "2m"})
	if err != nil {
		t.Fatal(err)
	}
	server := newHTTPServer("127.0.0.1:0", http.NotFoundHandler(), options, nil)
	if server.ReadTimeout != 45*time.Second || server.ReadHeaderTimeout != 8*time.Second || server.IdleTimeout != 2*time.Minute || server.WriteTimeout != 0 {
		t.Fatal("http.Server did not consume the resolved budgets independently of response writes")
	}
	independent, err := loadHTTPOptions(nil, config.ServerConfig{ReadTimeout: "5s", ReadHeaderTimeout: "60s", IdleTimeout: "60s"})
	if err != nil {
		t.Fatal(err)
	}
	independentServer := newHTTPServer("127.0.0.1:0", http.NotFoundHandler(), independent, nil)
	if independentServer.ReadTimeout != 5*time.Second || independentServer.ReadHeaderTimeout != time.Minute {
		t.Fatal("independent Go header/read deadlines were clamped")
	}
	defaults := newHTTPServer("127.0.0.1:0", http.NotFoundHandler(), httpOptions{}, nil)
	if defaults.ReadTimeout != 30*time.Second || defaults.ReadHeaderTimeout != 5*time.Second || defaults.IdleTimeout != time.Minute || defaults.WriteTimeout != 0 {
		t.Fatal("constructor defaults or streaming write behavior changed")
	}
	limits, captured := options.server.AppliedHTTP()
	if !captured || limits.ReadTimeout != server.ReadTimeout || limits.ReadHeaderTimeout != server.ReadHeaderTimeout || limits.IdleTimeout != server.IdleTimeout {
		t.Fatal("metadata differs from actual server settings")
	}
}

func TestRunHTTPSettingsCapturedOnceAndLoggedSafely(t *testing.T) {
	t.Setenv("GATEWAY_DATABASE_URL", bootDatabase(t))
	previous := slog.Default()
	defer slog.SetDefault(previous)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	t.Setenv("HTTP_BOOT_PROVIDER", "synthetic-key")
	raw := fmt.Sprintf(`version: 1
listen: %q
server: {read_timeout: 30s, read_header_timeout: 7s, idle_timeout: 60s, listen_backlog: 300}
features: {chat_completions: true}
providers: [{id: provider, protocol: openai, base_url: "http://127.0.0.1:1/v1", api_key_env: HTTP_BOOT_PROVIDER}]
models: [{id: public, targets: [{provider: provider, model: exact-model}]}]
keys: [{id: local, kind: virtual, team: platform, principal: app, sha256: %q, allowed_models: [public], scopes: [route:chat]}]
`, listener.Addr().String(), strings.Repeat("c", 64))
	file := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	getenv := func(name string) string {
		switch name {
		case "GATEWAY_CONFIG":
			return file
		case "GATEWAY_HTTP_READ_TIMEOUT":
			calls++
			if calls > 1 {
				return "invalid-private-second-read"
			}
			return "45s"
		}
		return ""
	}
	stdout, stderr := &lockedBuffer{}, &lockedBuffer{}
	if code := run(nil, getenv, stdout, stderr); code != 1 {
		t.Fatalf("owned listener should fail late: %d", code)
	}
	if calls != 1 {
		t.Fatal("HTTP override reread")
	}
	count := 0
	for _, line := range strings.Split(stdout.String(), "\n") {
		var record struct {
			Message  string               `json:"msg"`
			Settings []config.BootSetting `json:"settings"`
		}
		if json.Unmarshal([]byte(line), &record) != nil || record.Message != "config_applied" {
			continue
		}
		count++
		if len(record.Settings) != 4 || record.Settings[0].Value == nil || *record.Settings[0].Value != "45s" || record.Settings[0].Source == nil || *record.Settings[0].Source != "environment" {
			t.Fatal("captured log values not actual")
		}
		if backlog := record.Settings[3]; backlog.Key != "server.listen_backlog" || backlog.Value == nil || *backlog.Value != "300" || backlog.Source == nil || *backlog.Source != "yaml" {
			t.Fatal("captured backlog not logged as applied")
		}
		for _, private := range []string{"GATEWAY_", "HTTP_BOOT_PROVIDER", "127.0.0.1", "invalid-private"} {
			if strings.Contains(line, private) {
				t.Fatal("configuration log exposed private input")
			}
		}
	}
	if count != 1 {
		t.Fatalf("config_applied count %d", count)
	}
}

func TestHTTPRestartPolicySelectedOptionsReachActualServer(t *testing.T) {
	captured, err := (config.ServerConfig{ReadTimeout: "45s", ReadHeaderTimeout: "8s", IdleTimeout: "2m"}).Capture(readTimeoutEnv("50s"))
	if err != nil {
		t.Fatal(err)
	}
	selected, err := captured.SelectHTTPBootPolicy(&config.HTTPBootPolicy{ReadTimeout: "30s", ReadHeaderTimeout: "9s", IdleTimeout: "3m", ListenBacklog: 300})
	if err != nil {
		t.Fatal(err)
	}
	limits, known := selected.AppliedHTTP()
	if !known {
		t.Fatal("owned capture lost")
	}
	options := structHTTPOptions(limits, selected)
	actual := newHTTPServer("127.0.0.1:0", http.NotFoundHandler(), options, nil)
	if actual.ReadTimeout != 50*time.Second || actual.ReadHeaderTimeout != 9*time.Second || actual.IdleTimeout != 3*time.Minute || actual.WriteTimeout != 0 {
		t.Fatal("selected policy did not reach actual HTTP server")
	}
	if options.ListenBacklog != 300 {
		t.Fatal("selected backlog did not reach the listener options")
	}
	rows := options.logSettings()
	for i, want := range []string{"50s", "9s", "3m", "300"} {
		if rows[i].Value == nil || *rows[i].Value != want || rows[i].Source == nil {
			t.Fatal("startup logger lost actual applied values")
		}
		if i > 0 && *rows[i].Source != "console" {
			t.Fatal("startup logger hid console provenance")
		}
	}
	for i, row := range selected.Settings() {
		if i > 0 && (row.Value != nil || row.Source != nil) {
			t.Fatal("logging changed legacy API metadata")
		}
	}
	old, _ := captured.AppliedHTTP()
	if old.ReadHeaderTimeout != 8*time.Second || old.IdleTimeout != 2*time.Minute {
		t.Fatal("original capture mutated")
	}
}

// The listener package and the operator registry each own a copy of the
// Windows bounds; this ties them so neither can drift alone.
func TestListenBacklogRegistryMatchesListener(t *testing.T) {
	if config.DefaultHTTPServerLimits().ListenBacklog != netlisten.DefaultBacklog {
		t.Fatal("registry default differs from netlisten.DefaultBacklog")
	}
	for _, d := range config.ParameterDefinitionsV25().Parameters {
		if d, ok := d.(config.IntegerParameterDefinition); ok && d.Key == "server.listen_backlog" {
			if d.Default != fmt.Sprint(netlisten.DefaultBacklog) || d.Minimum != fmt.Sprint(netlisten.MinBacklog) || d.Maximum != fmt.Sprint(netlisten.MaxBacklog) || !d.ZeroIsDefault {
				t.Fatal("registry bounds differ from netlisten", d)
			}
			for _, tc := range []struct{ raw, want int }{{0, netlisten.DefaultBacklog}, {netlisten.MinBacklog, netlisten.MinBacklog}, {8192, 8192}, {netlisten.MaxBacklog, netlisten.MaxBacklog}} {
				options, err := loadHTTPOptions(nil, config.ServerConfig{ListenBacklog: tc.raw})
				if err != nil || options.ListenBacklog != tc.want {
					t.Fatal("captured backlog", tc, options.ListenBacklog, err)
				}
			}
			for _, raw := range []int{-1, netlisten.MinBacklog - 1, netlisten.MaxBacklog + 1} {
				if _, err := loadHTTPOptions(nil, config.ServerConfig{ListenBacklog: raw}); err == nil || !strings.Contains(err.Error(), "server.listen_backlog") {
					t.Fatal("out-of-range backlog reached the listener", raw)
				}
			}
			return
		}
	}
	t.Fatal("V25 lacks server.listen_backlog")
}
