package main

import (
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestRunOTLPCapturesEnvironmentOnceAndKeepsStartupCleanup(t *testing.T) {
	t.Setenv("GATEWAY_DATABASE_URL", bootDatabase(t))
	previous := slog.Default()
	defer slog.SetDefault(previous)
	var mu sync.Mutex
	paths := map[string]int{}
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		paths[r.URL.Path]++
		mu.Unlock()
		w.WriteHeader(200)
	}))
	defer collector.Close()
	// Retain the owned listener: startup must fail there after constructing
	// the exporters, without reserving/closing/rebinding a supposedly free port.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	t.Setenv("TEST_OTLP_BOOT_PROVIDER", "synthetic")
	text := fmt.Sprintf(`version: 1
listen: %q
telemetry: {otlp: {logs_endpoint: %q, traces_endpoint: %q}}
features: {otlp_logs: true, otlp_traces: true, chat_completions: true}
keys: [{id: local, kind: virtual, team: platform, principal: app, sha256: %q, allowed_models: [public], scopes: [route:chat]}]
providers: [{id: provider, protocol: openai, base_url: "http://127.0.0.1:1/v1", api_key_env: TEST_OTLP_BOOT_PROVIDER}]
models: [{id: public, targets: [{provider: provider, model: exact-model}]}]
`, listener.Addr().String(), collector.URL+"/yaml/logs", collector.URL+"/yaml/traces", strings.Repeat("c", 64))
	file := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(file, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	getenv := func(name string) string {
		switch name {
		case "GATEWAY_CONFIG":
			return file
		case "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT":
			calls[name]++
			if calls[name] > 1 {
				return "synthetic-invalid-after-capture"
			}
			return collector.URL + "/env/logs"
		case "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT":
			calls[name]++
			if calls[name] > 1 {
				return "synthetic-invalid-after-capture"
			}
			return collector.URL + "/env/traces"
		default:
			return ""
		}
	}
	stdout, stderr := &lockedBuffer{}, &lockedBuffer{}
	if code := run(nil, getenv, stdout, stderr); code != 1 {
		t.Fatalf("expected owned listener failure, exit=%d", code)
	}
	if calls["OTEL_EXPORTER_OTLP_LOGS_ENDPOINT"] != 1 || calls["OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"] != 1 {
		t.Fatal("main reread a signal override after capture")
	}
	mu.Lock()
	sentEnvironment, sentYAML := paths["/env/logs"], paths["/yaml/logs"]
	mu.Unlock()
	if sentEnvironment == 0 || sentYAML != 0 {
		t.Fatal("log exporter did not consume the captured endpoint")
	}
	out := stdout.String()
	if !strings.Contains(out, `"msg":"telemetry_boot"`) || !strings.Contains(out, `"logs_source":"environment"`) || !strings.Contains(out, `"traces_source":"environment"`) || !strings.Contains(out, `"msg":"server failed"`) {
		t.Fatal("safe boot metadata or late startup failure missing")
	}
	for _, private := range []string{collector.URL, "/env/logs", "/env/traces", "OTEL_EXPORTER_", "synthetic-invalid-after-capture"} {
		if strings.Contains(out, private) || strings.Contains(stderr.String(), private) {
			t.Fatal("startup disclosed an endpoint, override name or mutable value")
		}
	}
}
