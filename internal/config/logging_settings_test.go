package config

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestLoggingSettingsOriginsAndImmutableCapture(t *testing.T) {
	for _, tc := range []struct{ name, raw, level, source string }{
		{"omitted", "version: 1", "info", "default"},
		{"null", "logging: {level: null}", "info", "default"},
		{"empty", "logging: {level: ''}", "info", "default"},
		{"explicitdefault", "logging: {level: info}", "info", "yaml"},
		{"warn", "logging: {level: warn}", "warn", "yaml"},
		{"error", "logging: {level: error}", "error", "yaml"},
		{"merged", "logging:\n  <<: {level: error}\n  level: info\n", "info", "yaml"},
		{"alias", "logging: {<<: &base {level: warn}}", "warn", "yaml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := decodeConfig([]byte(tc.raw), true)
			if err != nil {
				t.Fatal(err)
			}
			if rows := c.Logging.Settings(); len(rows) != 1 || rows[0].Value != nil || rows[0].Source != nil {
				t.Fatal("decoding invented active logger")
			}
			c.Logging, err = c.Logging.CaptureLevel(tc.level)
			if err != nil {
				t.Fatal(err)
			}
			rows := c.Logging.Settings()
			row := rows[0]
			if row.Key != "logging.level" || row.Group != "logging" || row.Default != "info" || !row.RestartRequired || row.Value == nil || *row.Value != tc.level || row.Source == nil || *row.Source != tc.source {
				t.Fatal("captured threshold/source/default incorrect")
			}
			before := c.Logging.Settings()
			c.Logging.Level = "error"
			*rows[0].Value = "private-canary"
			*rows[0].Source = "tampered"
			if !reflect.DeepEqual(before, c.Logging.Settings()) {
				t.Fatal("raw mutation or DTO alias changed applied snapshot")
			}
			raw, _ := json.Marshal(c.Logging)
			if strings.Contains(string(raw), "private-canary") || strings.Contains(string(raw), "originKnown") || strings.Contains(string(raw), "captured") {
				t.Fatal("private logging capture serialized")
			}
		})
	}
}

func TestLoggingSettingsUnknownAndValidationPrivacy(t *testing.T) {
	for _, level := range []string{"info", "warn", "error"} {
		l, err := (Logging{Level: level}).CaptureLevel(level)
		if err != nil {
			t.Fatal(err)
		}
		if l.Settings()[0].Value != nil || l.Settings()[0].Source != nil {
			t.Fatal("programmatic/injected factory manufactured owned capture")
		}
	}
	for _, raw := range []string{"logging: {private-canary: true}", "logging: {level: [info]}", "logging: {level: info}\n---\n{}"} {
		if _, err := decodeConfig([]byte(raw), true); err == nil || strings.Contains(err.Error(), "private-canary") {
			t.Fatal("strict decode weakened or values leaked")
		}
	}
	for _, level := range []string{"debug", "INFO", "private-canary"} {
		c, err := decodeConfig([]byte("logging: {level: "+level+"}"), true)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.ValidateNetwork(); err == nil || strings.Contains(err.Error(), level) {
			t.Fatal("existing level validation weakened or disclosed value")
		}
		if _, err := c.Logging.CaptureLevel(level); err == nil || strings.Contains(err.Error(), level) {
			t.Fatal("invalid active level accepted or disclosed")
		}
	}
	if _, err := (Logging{Level: "warn"}).CaptureLevel("info"); err == nil {
		t.Fatal("actual handler mismatch accepted")
	}
}

func TestApplicationLoggingEffectiveEnum(t *testing.T) {
	for _, v := range []string{"", "info", "warn", "error"} {
		l := Logging{Level: v}
		if !validLoggingLevel(l.EffectiveLevel()) {
			t.Fatal("effective enum")
		}
	}
	for _, v := range []string{"INFO", "debug", "private"} {
		if validLoggingLevel((Logging{Level: v}).EffectiveLevel()) {
			t.Fatal("invalid enum")
		}
	}
}
