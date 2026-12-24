package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestFeatureFlagsNeverDistortData owns contract D4. Every catalog flag
// carries the data-integrity class its audit measured (scripts/
// flag-integrity-audit.py: the gateway binary on PostgreSQL, flag on and off,
// the recorded rows compared with the usage the upstream reported), and a flag
// that keeps data correct holds its safe value as the compiled default and in
// the shipped YAML and its Helm copy; set away from it, the gateway announces
// the risk.
func TestFeatureFlagsNeverDistortData(t *testing.T) {
	known := map[string]bool{}
	for _, item := range FeatureCatalog {
		known[item.ID] = true
		f, ok := FeatureIntegrityOf(item.ID)
		if !ok {
			t.Errorf("flag %s has no data-integrity class: run scripts/flag-integrity-audit.py --only %s and record it in internal/config/feature_integrity_audit.json or feature_integrity.go", item.ID, item.ID)
			continue
		}
		switch f.Class {
		case IntegrityFree, IntegrityOn, IntegrityOff, IntegrityAfterUse:
		case IntegrityUntested:
			t.Errorf("flag %s is untested: every flag is exercised by scripts/flag-integrity-audit.py, with the services it needs run for real", item.ID)
		default:
			t.Errorf("flag %s: unknown class %q", item.ID, f.Class)
		}
		if strings.TrimSpace(f.Evidence) == "" {
			t.Errorf("flag %s: a class needs its evidence", item.ID)
		}
		if f.Class != IntegrityFree && strings.TrimSpace(f.Risk) == "" {
			t.Errorf("flag %s: an integrity class states its risk", item.ID)
		}
	}
	for id := range integrityAudit {
		if !known[id] {
			t.Errorf("feature_integrity_audit.json names %s, which is not a flag", id)
		}
		if _, dup := integrityFlags[id]; dup {
			t.Errorf("%s is classified twice", id)
		}
	}
	for id := range integrityFlags {
		if !known[id] {
			t.Errorf("feature_integrity.go names %s, which is not a flag", id)
		}
	}

	root := filepath.Join("..", "..")
	shipped := map[string]string{}
	for _, file := range []string{"config/gateway.yaml", "deploy/helm/gateway/files/gateway.yaml"} {
		b, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			t.Fatal(err)
		}
		shipped[file] = string(b)
	}
	for _, id := range IntegrityFlags() {
		safe, ok := IntegritySafeValue(id)
		if !ok {
			continue
		}
		want := "false"
		if safe {
			want = "true"
		}
		for file, text := range shipped {
			m := regexp.MustCompile(`(?m)^  ` + regexp.QuoteMeta(id) + `: (true|false)\b`).FindStringSubmatch(text)
			if m == nil || m[1] != want {
				t.Errorf("%s must ship %s: %s", file, id+": "+want, "it keeps data correct")
			}
		}
		if got := (&Config{}).FeatureOn(id); got != safe {
			t.Errorf("compiled default of %s is %v, want its safe value %v", id, got, safe)
		}
	}
	if w := IntegrityWarnings(&Config{Features: map[string]bool{"stream_usage": false}}); len(w) == 0 || !strings.Contains(strings.Join(w, "\n"), "stream_usage") {
		t.Errorf("stream_usage off must be announced: %v", w)
	}
}
