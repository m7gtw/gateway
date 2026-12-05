package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProbeConfigStructuralDecodeWithoutSecrets(t *testing.T) {
	for _, raw := range []string{
		"listen: ':9191'\nserver:\n  healthcheck_url: http://localhost:9191/ready\nproviders:\n- id: unused\n  api_key_env: MISSING_PROBE_SECRET\n",
		"version: 1\nserver: &s\n  healthcheck_url: http://localhost:9191/ready\nlisten: ':9191'\n",
	} {
		path := filepath.Join(t.TempDir(), "probe.yaml")
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		s, listen, err := ReadProbeConfig(path, false)
		if err != nil || listen != ":9191" || s.HealthcheckURL != "http://localhost:9191/ready" {
			t.Fatalf("structural probe requires unrelated semantic/secret config: %v", err)
		}
	}
}

func TestProbeConfigStrictNoFallback(t *testing.T) {
	for _, raw := range []string{"", "# empty\n", "null\n", "[1,2]\n", "server: [\n", "server:\n  unknown: private-canary\n", "unknown: private-canary\n", "listen: ':8080'\n---\nlisten: ':9999'\n", "version: 1.5\n"} {
		path := filepath.Join(t.TempDir(), "private-canary.yaml")
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ReadProbeConfig(path, false); err == nil || strings.Contains(err.Error(), "private-canary") {
			t.Fatal("malformed present config not safely rejected")
		}
	}
	missing := filepath.Join(t.TempDir(), "private-canary.yaml")
	if _, listen, err := ReadProbeConfig(missing, true); err != nil || listen != ":8080" {
		t.Fatal("implicit missing default lost")
	}
	if _, _, err := ReadProbeConfig(missing, false); err == nil || strings.Contains(err.Error(), "private-canary") {
		t.Fatal("explicit missing config not safely rejected")
	}
	if _, _, err := ReadProbeConfig(t.TempDir(), true); err == nil {
		t.Fatal("unreadable existing default fell back")
	}
}
