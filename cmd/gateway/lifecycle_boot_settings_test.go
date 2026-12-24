package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func lifecycleBootFixture(t *testing.T, settings string, features ...string) string {
	t.Helper()
	t.Setenv("LIFECYCLE_FIXTURE_PROVIDER", "synthetic")
	raw := fmt.Sprintf(`version: 1
listen: "127.0.0.1:0"
features:
%s%s
keys: [{id: test, team: platform, principal: synthetic, kind: virtual, sha256: %q, allowed_models: [public], scopes: [route:chat]}]
providers: [{id: provider, protocol: openai, base_url: "http://127.0.0.1:1/v1", api_key_env: LIFECYCLE_FIXTURE_PROVIDER}]
models: [{id: public, capabilities: [chat], targets: [{provider: provider, model: exact-model}]}]
`, bootFixtureFlags(append([]string{"chat_completions"}, features...)...), settings, strings.Repeat("c", 64))
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLifecycleYAMLConsumedByValidate(t *testing.T) {
	path := lifecycleBootFixture(t, "lifecycle: {drain_delay: 0s, shutdown_timeout: 3s}")
	var stdout, stderr bytes.Buffer
	if run([]string{"validate"}, envOf(map[string]string{"GATEWAY_CONFIG": path}), &stdout, &stderr) != 0 || !strings.Contains(stdout.String(), "configuration valid") {
		t.Fatal("declarative lifecycle parameters not consumed by validation")
	}
}

func TestLifecycleOptionsConsumeExactPair(t *testing.T) {
	calls := map[string]int{}
	options, err := loadLifecycleOptions(func(name string) string {
		calls[name]++
		if name == "GATEWAY_DRAIN_DELAY" {
			return "0s"
		}
		return "130s"
	}, config.LifecycleConfig{DrainDelay: "30s", ShutdownTimeout: "5m"})
	if err != nil || options.DrainDelay != 0 || options.ShutdownTimeout != 130*time.Second {
		t.Fatal("selected pair not consumed")
	}
	if len(calls) != 3 || calls["GATEWAY_DRAIN_DELAY"] != 1 || calls["GATEWAY_SHUTDOWN_TIMEOUT"] != 1 || calls["KUBERNETES_SERVICE_HOST"] != 1 {
		t.Fatal("override re-read")
	}
	rows := options.lifecycle.Settings()
	if len(rows) != 2 || rows[0].Value == nil || rows[1].Value == nil || rows[0].Source == nil || rows[1].Source == nil ||
		*rows[0].Value != "0s" || *rows[1].Value != "2m10s" || *rows[0].Source != "environment" || *rows[1].Source != "environment" {
		t.Fatal("selected source not retained")
	}
}

func TestLifecycleValidateRejectsLatentAndOverride(t *testing.T) {
	for _, tc := range []struct{ raw, override string }{
		{"lifecycle: {drain_delay: private-yaml-canary}", "0s"},
		{"lifecycle: {drain_delay: 0s}", "private-env-canary"},
	} {
		path := lifecycleBootFixture(t, tc.raw)
		var stdout, stderr bytes.Buffer
		if run([]string{"validate"}, envOf(map[string]string{"GATEWAY_CONFIG": path, "GATEWAY_DRAIN_DELAY": tc.override}), &stdout, &stderr) != 1 {
			t.Fatal("invalid lifecycle accepted")
		}
		for _, private := range []string{"private-yaml-canary", "private-env-canary", "GATEWAY_DRAIN_DELAY"} {
			if strings.Contains(stderr.String(), private) {
				t.Fatal("validation disclosed invalid input")
			}
		}
	}
}

func TestLifecycleBootLogCapturedOnce(t *testing.T) {
	t.Setenv("GATEWAY_DATABASE_URL", bootDatabase(t))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	path := lifecycleBootFixture(t, "lifecycle: {drain_delay: 2s, shutdown_timeout: 3s}")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw = []byte(strings.Replace(string(raw), `listen: "127.0.0.1:0"`, fmt.Sprintf("listen: %q", listener.Addr().String()), 1))
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	getenv := func(name string) string {
		switch name {
		case "GATEWAY_CONFIG":
			return path
		case "GATEWAY_DRAIN_DELAY", "GATEWAY_SHUTDOWN_TIMEOUT":
			calls[name]++
			if calls[name] > 1 {
				return "private-second-read-canary"
			}
			if name == "GATEWAY_DRAIN_DELAY" {
				return "0s"
			}
			return "9s"
		}
		return ""
	}
	stdout, stderr := &lockedBuffer{}, &lockedBuffer{}
	if run(nil, getenv, stdout, stderr) != 1 {
		t.Fatal("retained listener must cause controlled late startup failure")
	}
	if calls["GATEWAY_DRAIN_DELAY"] != 1 || calls["GATEWAY_SHUTDOWN_TIMEOUT"] != 1 {
		t.Fatal("startup reread lifecycle ENV")
	}
	count := 0
	for _, line := range strings.Split(stdout.String(), "\n") {
		var event struct {
			Message string               `json:"msg"`
			Life    []config.BootSetting `json:"lifecycle_settings"`
			HTTP    []config.BootSetting `json:"settings"`
		}
		if json.Unmarshal([]byte(line), &event) != nil || event.Message != "config_applied" {
			continue
		}
		count++
		if len(event.Life) != 2 || len(event.HTTP) != 4 || event.Life[0].Value == nil || *event.Life[0].Value != "0s" || event.Life[1].Value == nil || *event.Life[1].Value != "9s" ||
			event.Life[0].Source == nil || event.Life[1].Source == nil || *event.Life[0].Source != "environment" || *event.Life[1].Source != "environment" {
			t.Fatal("boot log did not reflect captured values")
		}
		for _, private := range []string{"GATEWAY_", "LIFECYCLE_FIXTURE_PROVIDER", "127.0.0.1", "private-second-read-canary"} {
			if strings.Contains(line, private) {
				t.Fatal("applied log leaked private input")
			}
		}
	}
	if count != 1 {
		t.Fatal("expected exactly one applied-settings event")
	}
}
