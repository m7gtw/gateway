package config

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestHealthcheckURLAuthorityAndPrivacy(t *testing.T) {
	for _, raw := range []string{"http://127.0.0.1:8080/health/ready", "https://internal_service:443/private/path", "http://localhost./health", "http://[::1]:8080/health", "http://[fe80::1%25lo0]:8080/health"} {
		if err := ValidHealthcheckURL(raw); err != nil {
			t.Errorf("valid authority rejected: %v", err)
		}
	}
	for _, raw := range []string{"", "HTTP://localhost/", "ftp://localhost/", "http:///private-canary", "http://user:private-canary@localhost/", "http://localhost/?private-canary", "http://localhost/?", "http://localhost/#", "http://localhost/#private-canary", "http://host]:4318/", "http://[host]:123/", "http://::1/", "http://[::1]:0/", "http://localhost:/", "http://localhost:65536/", "http://localhost:invalid/", "http://local..host/", "http://-host/", "http://localhost/\nprivate-canary", "http://localhost/" + strings.Repeat("x", 2048)} {
		if err := ValidHealthcheckURL(raw); err == nil || strings.Contains(err.Error(), "private-canary") || strings.Contains(err.Error(), "localhost") {
			t.Errorf("invalid authority not safely rejected")
		}
	}
}

func TestHealthcheckSelectionDerivationAndCapture(t *testing.T) {
	for _, tc := range []struct{ listen, target string }{
		{"", "http://127.0.0.1:8080/health/ready"}, {":8181", "http://127.0.0.1:8181/health/ready"}, {"0.0.0.0:8181", "http://127.0.0.1:8181/health/ready"}, {"[::]:8181", "http://[::1]:8181/health/ready"}, {"[::1]:8181", "http://[::1]:8181/health/ready"}, {"internal_service:8181", "http://internal_service:8181/health/ready"}, {":http", "http://127.0.0.1:80/health/ready"}, {":https", "http://127.0.0.1:443/health/ready"},
	} {
		target, source, err := (ServerConfig{}).SelectHealthcheckURL(tc.listen, "")
		if err != nil || target != tc.target || source != "derived" {
			t.Fatalf("derivation failed: %v", err)
		}
	}
	for _, listen := range []string{":0", "127.0.0.1:00", "[::1]:0000", "[::]:0", "bad", "host:", "host:65536", "host:-1", "host:unknown-private-service-canary"} {
		if _, _, err := (ServerConfig{}).SelectHealthcheckURL(listen, ""); err == nil {
			t.Fatal("invalid derivation silently selected target")
		}
	}
	yaml := ServerConfig{HealthcheckURL: "http://yaml-canary:8081/private"}
	calls := 0
	captured, err := yaml.CaptureHealthcheck(":0", func(key string) string {
		calls++
		if key != "GATEWAY_HEALTHCHECK_URL" {
			t.Fatal("unexpected ENV")
		}
		return "https://environment-canary/private"
	})
	if err != nil || calls != 1 {
		t.Fatal("capture failed")
	}
	summary := captured.HealthcheckSummary()
	if summary.Selection == nil || *summary.Selection != "configured" || summary.Source == nil || *summary.Source != "environment" || !summary.RestartRequired {
		t.Fatal("wrong applied source")
	}
	*summary.Source = "tampered"
	if *captured.HealthcheckSummary().Source != "environment" {
		t.Fatal("summary aliases private capture")
	}
	for _, listen := range []string{":0", "127.0.0.1:00", "[::1]:0000", "[::]:0", "host:unknown-private-service-canary", "bad"} {
		c, err := (ServerConfig{}).CaptureHealthcheck(listen, func(string) string { return "" })
		if err != nil || !reflect.DeepEqual(c.HealthcheckSummary(), (ServerConfig{}).HealthcheckSummary()) {
			t.Fatal("ephemeral listener must remain valid but unavailable")
		}
	}
	if _, err := (ServerConfig{HealthcheckURL: "http://user:private-canary@host"}).CaptureHealthcheck(":8080", func(string) string { return "http://valid/" }); err == nil {
		t.Fatal("latent invalid YAML bypassed")
	}
	for _, s := range []ServerConfig{yaml, captured} {
		raw, _ := json.Marshal(Config{Server: s})
		if strings.Contains(string(raw), "canary") {
			t.Fatal("private target serialized")
		}
	}
}
