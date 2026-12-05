package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestFeatureIntegrityEveryFlagClassified: every catalog flag has a
// data-integrity class from an audit, and the audit names no unknown flag
// (AGENTS.md "Feature flags never distort data", rule 1).
func TestFeatureIntegrityEveryFlagClassified(t *testing.T) {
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
}

// TestFeatureIntegritySafeDefaults: an integrity flag's safe value is the
// compiled default (or, for one that records into PostgreSQL, the default
// whenever a database is configured), and the shipped YAML and its Helm copy
// hold it (rule 2).
func TestFeatureIntegritySafeDefaults(t *testing.T) {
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
		if integrityFlags[id].NeedsDatabase {
			continue
		}
		if got := (&Config{}).FeatureOn(id); got != safe {
			t.Errorf("compiled default of %s is %v, want its safe value %v", id, got, safe)
		}
	}
	// With a database and the flags omitted, the database-bound ones are on;
	// without one they stay off, and the configuration still loads.
	c := &Config{Features: map[string]bool{}}
	applyIntegrityDatabaseDefaults(c, map[string]bool{}, true)
	off := &Config{Features: map[string]bool{}}
	applyIntegrityDatabaseDefaults(off, map[string]bool{}, false)
	declared := &Config{Features: map[string]bool{"usage_valuation": false}}
	applyIntegrityDatabaseDefaults(declared, map[string]bool{"usage_valuation": true}, true)
	for _, id := range IntegrityFlags() {
		if !integrityFlags[id].NeedsDatabase {
			continue
		}
		if !c.Features[id] {
			t.Errorf("%s must default on with a database", id)
		}
		if off.Features[id] {
			t.Errorf("%s must stay off without a database", id)
		}
	}
	if declared.Features["usage_valuation"] {
		t.Error("an explicit value must win over the integrity default")
	}
	if w := IntegrityWarnings(&Config{Features: map[string]bool{"stream_usage": false}}); len(w) == 0 || !strings.Contains(strings.Join(w, "\n"), "stream_usage") {
		t.Errorf("stream_usage off must be announced: %v", w)
	}
}
