package config

import (
	"bytes"
	"encoding/hex"
	"errors"
	"gopkg.in/yaml.v3"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/secretcrypto"
)

// ProviderKeyring is immutable boot state. The pointer can be shared by private
// configuration clones; no key or envelope fingerprint enters public status.
type ProviderKeyring struct {
	ring                    *secretcrypto.Ring
	rotation                bool
	currentRef, previousRef string
}

func (c *Config) CaptureProviderKeyring() error {
	if e := c.Storage.Reencrypt.Validate(); e != nil {
		return e
	}
	if c.ProviderKeyring != nil {
		return c.ValidateProviderKeyring()
	}
	names := []string{c.Storage.ProviderEncryptionKeyEnv, c.Storage.ProviderEncryptionPreviousKeyEnv}
	keys := make([][]byte, 2)
	for i, name := range names {
		if name == "" {
			continue
		}
		raw := Secret(name)
		if raw == "" {
			if i == 0 && !c.Features["provider_key_rotation"] && names[1] == "" {
				continue
			}
			return errors.New("provider encryption key reference is unavailable")
		}
		key, e := hex.DecodeString(raw)
		if e != nil || len(key) != 32 {
			return errors.New("provider encryption keys require 32 bytes in hex")
		}
		keys[i] = key
		defer clear(key)
	}
	if names[1] != "" && (names[0] == "" || len(keys[0]) == 0 || bytes.Equal(keys[0], keys[1])) {
		return errors.New("previous provider encryption key requires a distinct current key")
	}
	captured := &ProviderKeyring{rotation: c.Features["provider_key_rotation"], currentRef: names[0], previousRef: names[1]}
	if len(keys[0]) != 0 {
		previous := keys[1]
		if !captured.rotation {
			previous = nil
		}
		r, e := secretcrypto.New(keys[0], previous, captured.rotation)
		if e != nil {
			return e
		}
		captured.ring = r
	} else if captured.rotation {
		return errors.New("provider key rotation requires a current encryption key")
	}
	c.ProviderKeyring = captured
	return nil
}

// ValidateProviderKeyring checks only captured metadata. Candidate validation
// never resolves a possibly changed environment, file or vault credential.
func (c *Config) ValidateProviderKeyring() error {
	if e := c.Storage.Reencrypt.Validate(); e != nil {
		return e
	}
	if c.ProviderKeyring == nil {
		if c.Features["provider_key_rotation"] {
			return errors.New("provider encryption keyring was not captured at startup")
		}
		return nil
	}
	p := c.ProviderKeyring
	if p.currentRef != c.Storage.ProviderEncryptionKeyEnv || p.previousRef != c.Storage.ProviderEncryptionPreviousKeyEnv || p.rotation != c.Features["provider_key_rotation"] {
		return errors.New("provider encryption keyring changes require a restart")
	}
	return nil
}
func (c *Config) ProviderSecretRing() (*secretcrypto.Ring, error) {
	if c.ProviderKeyring != nil {
		if c.ProviderKeyring.ring == nil {
			return nil, errors.New("provider encryption key unavailable")
		}
		return c.ProviderKeyring.ring, nil
	}
	if c.Features["provider_key_rotation"] {
		return nil, errors.New("provider encryption keyring was not captured at startup")
	}
	// Compatibility for manually constructed legacy callers. Loaded gateway and
	// command configurations always use the immutable captured state above.
	key, e := hex.DecodeString(Secret(c.Storage.ProviderEncryptionKeyEnv))
	if e != nil || len(key) != 32 {
		return nil, errors.New("provider encryption key unavailable")
	}
	defer clear(key)
	return secretcrypto.New(key, nil, false)
}
func (c *Config) ProviderKeyringCaptured() bool { return c.ProviderKeyring != nil }
func (c *Config) ProviderCurrentKeyAvailable() bool {
	return c.ProviderKeyring != nil && c.ProviderKeyring.ring != nil
}
func (c *Config) ProviderPreviousKeyAvailable() bool {
	return c.ProviderKeyring != nil && c.ProviderKeyring.rotation && c.ProviderKeyring.ring != nil && c.ProviderKeyring.ring.PreviousRef() != ""
}

type ReencryptConfig struct {
	PageSize         int    `yaml:"page_size" json:"page_size"`
	Timeout          string `yaml:"timeout" json:"timeout"`
	MaxCiphertextMiB int    `yaml:"max_ciphertext_mib" json:"max_ciphertext_mib"`
}

func (p ReencryptConfig) Effective() ReencryptConfig {
	if p.PageSize == 0 {
		p.PageSize = 256
	}
	if p.Timeout == "" {
		p.Timeout = "2m"
	}
	if p.MaxCiphertextMiB == 0 {
		p.MaxCiphertextMiB = 128
	}
	return p
}
func (p ReencryptConfig) Validate() error {
	p = p.Effective()
	d, e := time.ParseDuration(p.Timeout)
	if p.PageSize < 1 || p.PageSize > 1000 || len(p.Timeout) > 64 || e != nil || d < time.Second || d > 30*time.Minute || d%time.Millisecond != 0 || p.MaxCiphertextMiB < 1 || p.MaxCiphertextMiB > 1024 {
		return errors.New("reencrypt requires page_size 1..1000, timeout 1s..30m in whole milliseconds, max_ciphertext_mib 1..1024")
	}
	return nil
}
func (p ReencryptConfig) Duration() time.Duration {
	d, _ := time.ParseDuration(p.Effective().Timeout)
	return d
}

func (p *ReencryptConfig) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode || len(n.Content) > 6 {
		return errors.New("reencrypt requires an object with canonical fields")
	}
	seen := map[string]bool{}
	for i := 0; i < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Tag != "!!str" || seen[k.Value] {
			return errors.New("reencrypt fields require unique canonical names")
		}
		seen[k.Value] = true
		switch k.Value {
		case "timeout":
			if v.Kind != yaml.ScalarNode || v.Tag != "!!str" || len(v.Value) > 64 {
				return errors.New("reencrypt timeout requires a bounded duration string")
			}
		case "page_size", "max_ciphertext_mib":
			num, e := strconv.Atoi(v.Value)
			if v.Kind != yaml.ScalarNode || v.Tag != "!!int" || e != nil || strconv.Itoa(num) != v.Value {
				return errors.New("reencrypt capacities require exact decimal integers")
			}
		default:
			return errors.New("unknown reencryption parameter")
		}
	}
	type raw ReencryptConfig
	var value raw
	if n.Decode(&value) != nil {
		return errors.New("invalid reencryption parameters")
	}
	*p = ReencryptConfig(value)
	return nil
}
func validateProviderKeyringYAML(doc *yaml.Node) error {
	var root map[string]promptYAMLField
	if doc.Decode(&root) != nil {
		return errors.New("invalid provider keyring configuration")
	}
	storage, ok := root["storage"]
	if !ok || storage.node == nil || storage.node.Tag == "!!null" {
		return nil
	}
	var fields map[string]promptYAMLField
	if storage.node.Decode(&fields) != nil {
		return errors.New("invalid storage configuration")
	}
	if f, ok := fields["provider_encryption_previous_key_env"]; ok && (f.node == nil || f.node.Kind != yaml.ScalarNode || f.node.Tag != "!!str") {
		return errors.New("previous provider key reference requires a string")
	}
	if f, ok := fields["reencrypt"]; ok {
		if f.node == nil || f.node.Kind != yaml.MappingNode {
			return errors.New("reencrypt requires an object")
		}
		var value ReencryptConfig
		if f.node.Decode(&value) != nil {
			return errors.New("invalid reencryption parameters")
		}
	}
	return nil
}
