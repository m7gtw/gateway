package config

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

func sessionRotationConfig(t *testing.T) *Config {
	t.Helper()
	t.Setenv("SESSION_CURRENT_TEST", strings.Repeat("a", 32))
	t.Setenv("SESSION_PREVIOUS_TEST", strings.Repeat("b", 32))
	return &Config{Features: map[string]bool{"session_key_rotation": true}, Admin: Admin{SessionKeyEnv: "SESSION_CURRENT_TEST", SessionPreviousKeyEnv: "SESSION_PREVIOUS_TEST", SessionPreviousKeyValidUntil: "2030-01-01T00:00:00Z"}}
}

func TestSessionKeyringCaptureImmutableClonedAndAbsolute(t *testing.T) {
	c := sessionRotationConfig(t)
	if err := c.CaptureSessionKeyring(); err != nil {
		t.Fatal(err)
	}
	before := time.Date(2029, 12, 31, 23, 59, 59, 0, time.UTC)
	keys := c.SessionVerificationKeys(before)
	if len(keys) != 2 || string(keys[0]) != strings.Repeat("a", 32) || string(keys[1]) != strings.Repeat("b", 32) {
		t.Fatal("wrong current/previous keys")
	}
	keys[0][0], keys[1][0] = 0, 0
	t.Setenv("SESSION_CURRENT_TEST", "")
	t.Setenv("SESSION_PREVIOUS_TEST", strings.Repeat("c", 32))
	if err := c.CaptureSessionKeyring(); err != nil {
		t.Fatal(err)
	}
	if err := c.ValidateSessionKeyring(); err != nil {
		t.Fatal(err)
	}
	if string(c.SessionSigningKey()) != strings.Repeat("a", 32) || string(c.SessionVerificationKeys(before)[1]) != strings.Repeat("b", 32) {
		t.Fatal("environment or returned material changed captured trust")
	}
	clone := *c
	clone.Admin.CloneSessionKeyringFrom(c.Admin)
	clone.Admin.sessionKeys.current[0] = 'x'
	if bytes.Equal(clone.SessionSigningKey(), c.SessionSigningKey()) {
		t.Fatal("clone shares mutable key bytes")
	}
	at := before.Add(time.Second)
	if len(c.SessionVerificationKeys(at)) != 1 || c.SessionKeyringStatus(at).PreviousVerificationActive {
		t.Fatal("previous key active at absolute cutoff")
	}
	if !c.SessionKeyringStatus(before).PreviousVerificationActive {
		t.Fatal("previous key inactive before cutoff")
	}
	c.Admin.SessionPreviousKeyValidUntil = "2031-01-01T00:00:00Z"
	if c.ValidateSessionKeyring() == nil {
		t.Fatal("captured policy silently changed")
	}
}

func TestSessionKeyringStagedValidationAndPrivacy(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		for _, mutation := range []func(*Config){
			func(c *Config) { c.Admin.SessionPreviousKeyEnv = "" },
			func(c *Config) { c.Admin.SessionPreviousKeyValidUntil = "" },
			func(c *Config) { c.Admin.SessionPreviousKeyValidUntil = "not-a-time" },
			func(c *Config) { c.Admin.SessionPreviousKeyEnv = c.Admin.SessionKeyEnv },
			func(c *Config) { c.Admin.SessionPreviousKeyEnv = "MISSING_PREVIOUS" },
		} {
			c := sessionRotationConfig(t)
			c.Features["session_key_rotation"] = enabled
			mutation(c)
			if c.CaptureSessionKeyring() == nil {
				t.Fatal("invalid staged policy accepted", enabled)
			}
		}
	}
	c := sessionRotationConfig(t)
	c.Features["session_key_rotation"] = false
	if err := c.CaptureSessionKeyring(); err != nil {
		t.Fatal(err)
	}
	if len(c.SessionVerificationKeys(time.Time{})) != 1 || c.SessionKeyringStatus(time.Time{}).PreviousVerificationActive {
		t.Fatal("staged previous key active with flag off")
	}
	c.Features["session_key_rotation"] = true
	if len(c.SessionSigningKey()) != 0 || len(c.SessionVerificationKeys(time.Time{})) != 0 {
		t.Fatal("uncaptured keyring did not fail closed")
	}
	if err := c.CaptureSessionKeyring(); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(c.SessionKeyringStatus(time.Time{}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SESSION_") || strings.Contains(string(raw), strings.Repeat("a", 32)) || strings.Contains(string(raw), strings.Repeat("b", 32)) {
		t.Fatal("private keyring data exposed")
	}
}

func TestSessionKeyringYAMLTypesAndReferenceBounds(t *testing.T) {
	for _, raw := range []string{"admin: {session_previous_key_env: null}", "admin: {session_previous_key_env: true}", "admin: {session_previous_key_valid_until: 123}", "admin: {session_previous_key_valid_until: null}"} {
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
			t.Fatal(err)
		}
		if validateSessionKeyringYAML(&doc) == nil {
			t.Fatal("coerced scalar accepted", raw)
		}
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("admin: {session_previous_key_env: PREVIOUS_KEY, session_previous_key_valid_until: 2030-01-01T00:00:00.123456789Z}"), &doc); err != nil {
		t.Fatal(err)
	}
	if err := validateSessionKeyringYAML(&doc); err != nil {
		t.Fatal(err)
	}
	c := sessionRotationConfig(t)
	c.Admin.SessionPreviousKeyEnv = strings.Repeat("X", 129)
	if err := c.CaptureSessionKeyring(); err == nil {
		t.Fatal("unbounded secret reference accepted")
	}
	c = sessionRotationConfig(t)
	c.Admin.SessionPreviousKeyValidUntil = "2030-01-01T00:00:00.123456789Z"
	if err := c.CaptureSessionKeyring(); err != nil {
		t.Fatal(err)
	}
	if *c.SessionKeyringStatus(time.Time{}).PreviousValidUntil != c.Admin.SessionPreviousKeyValidUntil {
		t.Fatal("fractional deadline truncated")
	}
}
