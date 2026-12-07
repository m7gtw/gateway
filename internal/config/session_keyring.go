package config

import (
	"bytes"
	"errors"
	"time"

	"go.yaml.in/yaml/v3"
)

// sessionKeyringCapture is immutable boot trust, never a public projection.
type sessionKeyringCapture struct {
	current, previous                 []byte
	previousUntil                     time.Time
	currentEnv, previousEnv, rawUntil string
}

type SessionKeyringStatus struct {
	Enabled                    bool    `json:"enabled"`
	CurrentConfigured          bool    `json:"current_configured"`
	PreviousConfigured         bool    `json:"previous_configured"`
	PreviousValidUntil         *string `json:"previous_valid_until"`
	PreviousVerificationActive bool    `json:"previous_verification_active"`
	Source                     string  `json:"source"`
	RestartRequired            bool    `json:"restart_required"`
}

func (c *Config) resolveSessionKeyring() (*sessionKeyringCapture, error) {
	a := c.Admin
	if a.SessionPreviousKeyEnv != "" && !storageEnvName.MatchString(a.SessionPreviousKeyEnv) || (c.Features["session_key_rotation"] || a.SessionPreviousKeyEnv != "") && a.SessionKeyEnv != "" && !storageEnvName.MatchString(a.SessionKeyEnv) {
		return nil, errors.New("session rotation key references must be environment variable names of at most 128 characters")
	}
	if (a.SessionPreviousKeyEnv == "") != (a.SessionPreviousKeyValidUntil == "") {
		return nil, errors.New("session previous key and absolute validity deadline must be configured together")
	}
	keys := &sessionKeyringCapture{current: []byte(Secret(a.SessionKeyEnv)), currentEnv: a.SessionKeyEnv, previousEnv: a.SessionPreviousKeyEnv, rawUntil: a.SessionPreviousKeyValidUntil}
	if a.SessionPreviousKeyEnv != "" {
		if len(a.SessionPreviousKeyValidUntil) > 64 {
			return nil, errors.New("session previous key validity deadline must be a bounded RFC3339 timestamp")
		}
		until, err := time.Parse(time.RFC3339, a.SessionPreviousKeyValidUntil)
		if err != nil {
			return nil, errors.New("session previous key validity deadline must be RFC3339")
		}
		keys.previousUntil = until
		keys.previous = []byte(Secret(a.SessionPreviousKeyEnv))
		if len(keys.current) < 32 || len(keys.previous) < 32 || bytes.Equal(keys.current, keys.previous) {
			return nil, errors.New("session rotation requires distinct current and previous keys of at least 32 bytes")
		}
	}
	if c.Features["session_key_rotation"] && len(keys.current) < 32 {
		return nil, errors.New("session rotation requires a current key of at least 32 bytes")
	}
	return keys, nil
}

// New key references are exact string scalars. A YAML timestamp may express
// the deadline naturally, but null/bool/numeric coercions are never policy.
func validateSessionKeyringYAML(doc *yaml.Node) error {
	var root map[string]promptYAMLField
	if err := doc.Decode(&root); err != nil {
		return errors.New("invalid session rotation configuration")
	}
	admin, ok := root["admin"]
	if !ok || admin.node == nil || admin.node.Kind != yaml.MappingNode {
		return nil
	}
	var fields map[string]promptYAMLField
	if err := admin.node.Decode(&fields); err != nil {
		return errors.New("invalid session rotation configuration")
	}
	for _, key := range []string{"session_previous_key_env", "session_previous_key_valid_until"} {
		if field, ok := fields[key]; ok {
			n := field.node
			if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!str" && !(key == "session_previous_key_valid_until" && n.Tag == "!!timestamp") {
				return errors.New("session rotation references and deadline require typed scalar values")
			}
		}
	}
	return nil
}

func (c *Config) ValidateSessionKeyring() error {
	if keys := c.Admin.sessionKeys; keys != nil {
		if keys.currentEnv != c.Admin.SessionKeyEnv || keys.previousEnv != c.Admin.SessionPreviousKeyEnv || keys.rawUntil != c.Admin.SessionPreviousKeyValidUntil {
			return errors.New("captured session key policy requires a restart")
		}
		return nil // captured boot trust is not a fresh secret-store lookup
	}
	_, err := c.resolveSessionKeyring()
	return err
}

// CaptureSessionKeyring is startup-only and idempotent. A control-plane clone
// preserves the snapshot; changing a mounted secret cannot rotate it in place.
func (c *Config) CaptureSessionKeyring() error {
	if c.Admin.sessionKeys != nil {
		return c.ValidateSessionKeyring()
	}
	keys, err := c.resolveSessionKeyring()
	if err != nil {
		return err
	}
	if c.Features["session_key_rotation"] {
		c.Admin.sessionKeys = keys
	}
	return nil
}

func (a *Admin) CloneSessionKeyringFrom(source Admin) {
	a.sessionKeys = nil
	if source.sessionKeys != nil {
		keys := *source.sessionKeys
		keys.current = bytes.Clone(keys.current)
		keys.previous = bytes.Clone(keys.previous)
		a.sessionKeys = &keys
	}
}

func (c *Config) SessionSigningKey() []byte {
	if !c.Features["session_key_rotation"] {
		return []byte(Secret(c.Admin.SessionKeyEnv))
	}
	if keys := c.Admin.sessionKeys; keys != nil {
		return bytes.Clone(keys.current)
	}
	return nil
}

func (c *Config) SessionVerificationKeys(now time.Time) [][]byte {
	current := c.SessionSigningKey()
	if len(current) == 0 {
		return nil
	}
	out := [][]byte{current}
	if c.Features["session_key_rotation"] {
		if keys := c.Admin.sessionKeys; keys != nil && len(keys.previous) > 0 && now.Before(keys.previousUntil) {
			out = append(out, bytes.Clone(keys.previous))
		}
	}
	return out
}

func (c *Config) SessionKeyringStatus(now time.Time) SessionKeyringStatus {
	status := SessionKeyringStatus{Enabled: c.Features["session_key_rotation"], CurrentConfigured: c.Admin.SessionKeyEnv != "", Source: "default", RestartRequired: true}
	if c.Admin.SessionKeyEnv != "" || c.Admin.SessionPreviousKeyEnv != "" || c.Admin.SessionPreviousKeyValidUntil != "" || c.DeclaredFeatures["session_key_rotation"] {
		status.Source = "yaml"
	}
	status.PreviousConfigured = c.Admin.SessionPreviousKeyEnv != ""
	if raw := c.Admin.SessionPreviousKeyValidUntil; raw != "" {
		if until, err := time.Parse(time.RFC3339, raw); err == nil {
			canonical := until.UTC().Format(time.RFC3339Nano)
			status.PreviousValidUntil = &canonical
		}
	}
	keys := c.Admin.sessionKeys
	status.PreviousVerificationActive = status.Enabled && keys != nil && len(keys.previous) >= 32 && now.Before(keys.previousUntil)
	return status
}
