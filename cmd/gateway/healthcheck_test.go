package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
)

func TestHealthcheckFailureDoesNotDiscloseTarget(t *testing.T) {
	seen := make(chan http.Header, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen <- r.Header.Clone(); w.WriteHeader(503) }))
	defer server.Close()
	var stderr bytes.Buffer
	code := healthcheck(envOf(map[string]string{"GATEWAY_HEALTHCHECK_URL": server.URL + "/private-probe-canary"}), &stderr)
	var event map[string]any
	if code != 1 || json.Unmarshal(stderr.Bytes(), &event) != nil {
		t.Fatal("probe failure must emit one structured event")
	}
	if strings.Contains(stderr.String(), server.URL) || strings.Contains(stderr.String(), "private-probe-canary") {
		t.Fatal("probe diagnostic disclosed private destination")
	}
	if event["status"] != float64(503) || event["code"] != "status" || event["request_id"] == "" || event["trace_id"] == "" {
		t.Fatal("missing safe status or correlation")
	}
	if strings.Count(strings.TrimSpace(stderr.String()), "\n") != 0 {
		t.Fatal("more than one failure event")
	}
	headers := <-seen
	trace, span, _, ok := telemetry.ParseTraceparent(headers.Get("traceparent"))
	if !ok || headers.Get("X-Request-Id") != event["request_id"] || trace != event["trace_id"] || span != event["span_id"] {
		t.Fatal("outbound request and failure log not correlated")
	}
}

func TestHealthcheckTargetCLISelectionCorrelationAndNoRedirect(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("X-Request-Id") == "" {
			t.Error("missing request correlation")
		}
		if _, _, _, ok := telemetry.ParseTraceparent(r.Header.Get("traceparent")); !ok {
			t.Error("invalid trace propagation")
		}
		if r.Header.Get("Authorization") != "" {
			t.Error("unexpected credentials")
		}
		if r.URL.Path == "/redirect" {
			w.Header().Set("Location", "/final")
			w.WriteHeader(302)
			return
		}
		w.WriteHeader(200)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(path, []byte("server:\n  healthcheck_url: "+server.URL+"/ready\nproviders:\n- api_key_env: MISSING_PROBE_SECRET\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if code := healthcheck(envOf(map[string]string{"GATEWAY_CONFIG": path}), &stderr); code != 0 || stderr.Len() != 0 || calls.Load() != 1 {
		t.Fatal("YAML target not consumed quietly")
	}
	// A portable ENV target does not open or semantically validate local YAML.
	for _, local := range []string{filepath.Join(t.TempDir(), "missing"), path} {
		if local == path {
			if err := os.WriteFile(path, []byte("malformed private-canary: ["), 0600); err != nil {
				t.Fatal(err)
			}
		}
		stderr.Reset()
		if code := healthcheck(envOf(map[string]string{"GATEWAY_CONFIG": local, "GATEWAY_HEALTHCHECK_URL": server.URL}), &stderr); code != 0 || stderr.Len() != 0 {
			t.Fatal("valid ENV target consulted local file")
		}
	}
	before := calls.Load()
	stderr.Reset()
	if code := healthcheck(envOf(map[string]string{"GATEWAY_HEALTHCHECK_URL": server.URL + "/redirect"}), &stderr); code != 1 || calls.Load() != before+1 || !strings.Contains(stderr.String(), `"status":302`) {
		t.Fatal("redirect followed or not reported safely")
	}
	before = calls.Load()
	for _, env := range []map[string]string{
		{"GATEWAY_CONFIG": path},
		{"GATEWAY_CONFIG": filepath.Join(t.TempDir(), "missing")},
		{"GATEWAY_HEALTHCHECK_URL": server.URL + "?private-canary"},
	} {
		stderr.Reset()
		if healthcheck(envOf(env), &stderr) != 1 || calls.Load() != before || strings.Contains(stderr.String(), "private-canary") {
			t.Fatal("invalid input sent probe or leaked input")
		}
	}
}

func TestHealthcheckCLIDerivesListenAndRejectsEphemeral(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health/ready" {
			t.Error("wrong derived path")
		}
		w.WriteHeader(200)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(path, []byte("listen: '"+strings.TrimPrefix(server.URL, "http://")+"'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if healthcheck(envOf(map[string]string{"GATEWAY_CONFIG": path}), &stderr) != 0 {
		t.Fatal("nondefault listen not derived")
	}
	if err := os.WriteFile(path, []byte("listen: ':0'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if healthcheck(envOf(map[string]string{"GATEWAY_CONFIG": path}), &stderr) != 1 || !strings.Contains(stderr.String(), `"code":"configuration"`) {
		t.Fatal("ephemeral target guessed")
	}
	// Empty ENV retains the strict YAML path, unlike a nonempty override.
	stderr.Reset()
	if healthcheck(envOf(map[string]string{"GATEWAY_CONFIG": path, "GATEWAY_HEALTHCHECK_URL": ""}), &stderr) != 1 {
		t.Fatal("empty override skipped derivation")
	}
}

func TestHealthcheckYAMLFieldIsConsumed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	t.Setenv("PROBE_FIELD_TEST_PROVIDER", "synthetic")
	raw := fmt.Sprintf(`version: 1
features: {chat_completions: true}
server:
  healthcheck_url: http://127.0.0.1:8888/health/ready
keys: [{id: test, principal: synthetic, kind: virtual, sha256: %q, allowed_models: [public], scopes: [route:chat]}]
providers: [{id: provider, protocol: openai, base_url: "http://127.0.0.1:1/v1", api_key_env: PROBE_FIELD_TEST_PROVIDER}]
models: [{id: public, capabilities: [chat], targets: [{provider: provider, model: exact-model}]}]
`, strings.Repeat("c", 64))
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(path); err != nil {
		t.Fatal("declarative probe target rejected")
	}
}

func TestHealthcheckStartupValidatesLatentTargetBeforeOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private-config-canary.yaml")
	if err := os.WriteFile(path, []byte("version: 1\nserver:\n  healthcheck_url: http://user:private-credential-canary@host/private-path-canary\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if run([]string{"validate"}, envOf(map[string]string{"GATEWAY_CONFIG": path, "GATEWAY_HEALTHCHECK_URL": "http://127.0.0.1:1/ready"}), &stdout, &stderr) != 1 {
		t.Fatal("normal boot accepted latent invalid target")
	}
	for _, secret := range []string{"private-credential-canary", "private-path-canary", "private-config-canary", "http://"} {
		if strings.Contains(stderr.String(), secret) {
			t.Fatal("startup target validation leaked input")
		}
	}
}
