package config

import (
	"reflect"
	"testing"
)

func TestLoggingRuntimeSelectorKeepsBootAndRawPolicy(t *testing.T) {
	c, err := decodeConfig([]byte("version: 1\nlogging: {level: warn}\n"), true)
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := c.Logging.CaptureLevel("warn")
	if err != nil {
		t.Fatal(err)
	}
	boot := baseline.Settings()
	managed, err := baseline.WithRuntimeLevel("error")
	if err != nil {
		t.Fatal(err)
	}
	if managed.Level != "warn" || managed.EffectiveLevel() != "error" || !reflect.DeepEqual(managed.Settings(), boot) || baseline.EffectiveLevel() != "warn" {
		t.Fatal("runtime selector rewrote raw/boot/base policy")
	}
	if source := managed.EffectiveSource(); source == nil || *source != "console" {
		t.Fatal("managed source")
	}
	if value := managed.RuntimeOverride(); value == nil || *value != "error" {
		t.Fatal("override missing")
	} else {
		*value = "info"
	}
	if managed.EffectiveLevel() != "error" {
		t.Fatal("selector leaked mutable ownership")
	}
	restored, err := managed.WithRuntimeLevel("")
	if err != nil || restored.EffectiveLevel() != "warn" || restored.RuntimeOverride() != nil || *restored.EffectiveSource() != "yaml" {
		t.Fatal("revert lost YAML policy")
	}
	if (Logging{}).EffectiveSource() != nil {
		t.Fatal("custom origin invented YAML/default")
	}
	for _, bad := range []string{"", "INFO", "debug", " warning", "warn ", "private-canary"} {
		if ValidateLoggingLevel(bad) == nil {
			t.Fatal("noncanonical runtime enum accepted")
		}
	}
}

func TestLoggingManagementFlagDependenciesAndStorage(t *testing.T) {
	if !KnownFeature("logging_management") || !RuntimeMutableFeature("logging_management") || !(&Config{}).FeatureOn("logging_management") {
		t.Fatal("management flag contract")
	}
	c := Config{Features: map[string]bool{"logging_management": true}}
	if c.Validate() == nil {
		t.Fatal("missing UI/storage accepted")
	}
}
