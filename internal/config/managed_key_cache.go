package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// SecurityConfig holds operator security policies, never credentials.
type SecurityConfig struct {
	KeyPolicy       *KeyPolicy             `yaml:"key_policy,omitempty" json:"key_policy,omitempty"`
	KeyLifecycle    *KeyLifecycle          `yaml:"key_lifecycle,omitempty" json:"key_lifecycle,omitempty"`
	ManagedKeyCache *ManagedKeyCachePolicy `yaml:"managed_key_cache,omitempty" json:"managed_key_cache,omitempty"`
	// ProviderErrors is how provider error answers are cleaned.
	ProviderErrors *ProviderErrorPolicy `yaml:"provider_errors,omitempty" json:"provider_errors,omitempty"`
}

type ManagedKeyCachePolicy struct {
	TTL                  string `yaml:"ttl,omitempty" json:"ttl"`
	StaleOnDatabaseError string `yaml:"stale_on_database_error,omitempty" json:"stale_on_database_error"`
	MaxEntries           int    `yaml:"max_entries,omitempty" json:"max_entries"`
	MaxBytesMiB          int    `yaml:"max_bytes_mib,omitempty" json:"max_bytes_mib"`
}

type ManagedKeyCacheOverride struct {
	Policy          ManagedKeyCachePolicy
	BaseFingerprint string
}

func (p ManagedKeyCachePolicy) Effective() ManagedKeyCachePolicy {
	if p.TTL == "" {
		p.TTL = "0s"
	}
	if p.StaleOnDatabaseError == "" {
		p.StaleOnDatabaseError = "0s"
	}
	if d, e := time.ParseDuration(p.TTL); e == nil {
		p.TTL = d.String()
	}
	if d, e := time.ParseDuration(p.StaleOnDatabaseError); e == nil {
		p.StaleOnDatabaseError = d.String()
	}
	if p.MaxEntries == 0 {
		p.MaxEntries = 4096
	}
	if p.MaxBytesMiB == 0 {
		p.MaxBytesMiB = 8
	}
	return p
}
func (p ManagedKeyCachePolicy) Durations() (time.Duration, time.Duration) {
	p = p.Effective()
	ttl, _ := time.ParseDuration(p.TTL)
	stale, _ := time.ParseDuration(p.StaleOnDatabaseError)
	return ttl, stale
}
func (p ManagedKeyCachePolicy) Validate() error {
	p = p.Effective()
	for _, v := range []struct {
		s   string
		max time.Duration
	}{{p.TTL, time.Minute}, {p.StaleOnDatabaseError, 5 * time.Minute}} {
		d, e := time.ParseDuration(v.s)
		if len(v.s) > 64 || e != nil || d < 0 || d > v.max || d%time.Millisecond != 0 {
			return errors.New("managed key cache durations require whole milliseconds within ttl 0s..60s and stale 0s..5m")
		}
	}
	if p.MaxEntries < 1 || p.MaxEntries > 65536 || p.MaxBytesMiB < 1 || p.MaxBytesMiB > 64 {
		return errors.New("managed key cache capacity requires 1..65536 entries and 1..64 MiB")
	}
	return nil
}
func (s SecurityConfig) Clone() SecurityConfig {
	if s.KeyPolicy != nil {
		p := s.KeyPolicy.Normalized()
		s.KeyPolicy = &p
	}
	if s.KeyLifecycle != nil {
		p := s.KeyLifecycle.Normalized()
		s.KeyLifecycle = &p
	}
	if s.ManagedKeyCache != nil {
		p := *s.ManagedKeyCache
		s.ManagedKeyCache = &p
	}
	return s
}
func (s SecurityConfig) ManagedKeyCachePolicy() ManagedKeyCachePolicy {
	if s.ManagedKeyCache == nil {
		return (ManagedKeyCachePolicy{}).Effective()
	}
	return s.ManagedKeyCache.Effective()
}
func (s SecurityConfig) ManagedKeyCacheFingerprint() string {
	raw, _ := json.Marshal(s.ManagedKeyCachePolicy())
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func (p *ManagedKeyCachePolicy) UnmarshalJSON(raw []byte) error {
	if len(raw) > 4096 {
		return errors.New("managed key cache policy exceeds limit")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	t, e := d.Token()
	if e != nil || t != json.Delim('{') {
		return errors.New("managed key cache policy requires an object")
	}
	seen := map[string]bool{}
	for d.More() {
		t, e = d.Token()
		name, ok := t.(string)
		if e != nil || !ok || seen[name] {
			return errors.New("managed key cache fields must be unique")
		}
		seen[name] = true
		switch name {
		case "ttl", "stale_on_database_error", "max_entries", "max_bytes_mib":
		default:
			return errors.New("unknown managed key cache field")
		}
		var value json.RawMessage
		if d.Decode(&value) != nil || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return errors.New("managed key cache fields cannot be null")
		}
	}
	if _, e = d.Token(); e != nil {
		return errors.New("invalid managed key cache policy")
	}
	if _, e = d.Token(); e != io.EOF {
		return errors.New("invalid managed key cache policy")
	}
	type plain ManagedKeyCachePolicy
	var value plain
	if json.Unmarshal(raw, &value) != nil {
		return errors.New("invalid managed key cache field types")
	}
	*p = ManagedKeyCachePolicy(value)
	return nil
}

var managedCacheDecimal = lazyregexp.New(`^-?(0|[1-9][0-9]*)$`)

func (p *ManagedKeyCachePolicy) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return errors.New("managed key cache policy requires an object")
	}
	seen := map[string]bool{}
	for i := 0; i < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Tag != "!!str" || seen[k.Value] {
			return errors.New("managed key cache fields must be unique canonical names")
		}
		seen[k.Value] = true
		switch k.Value {
		case "ttl", "stale_on_database_error":
			if v.Tag != "!!str" || v.Kind != yaml.ScalarNode {
				return errors.New("managed key cache durations require strings")
			}
		case "max_entries", "max_bytes_mib":
			if v.Tag != "!!int" || v.Kind != yaml.ScalarNode || !managedCacheDecimal.MatchString(v.Value) {
				return errors.New("managed key cache capacities require decimal integers")
			}
			if _, e := strconv.Atoi(v.Value); e != nil {
				return errors.New("invalid managed key cache capacity")
			}
		default:
			return errors.New("unknown managed key cache field")
		}
	}
	type plain ManagedKeyCachePolicy
	var value plain
	if n.Decode(&value) != nil {
		return errors.New("invalid managed key cache policy")
	}
	*p = ManagedKeyCachePolicy(value)
	return nil
}
func (s *SecurityConfig) UnmarshalJSON(raw []byte) error {
	var value SecurityConfig
	e := keySecurityObject(raw, map[string]func(json.RawMessage) error{
		"managed_key_cache": func(v json.RawMessage) error {
			var p ManagedKeyCachePolicy
			if e := json.Unmarshal(v, &p); e != nil {
				return e
			}
			value.ManagedKeyCache = &p
			return nil
		},
		"key_policy": func(v json.RawMessage) error {
			var p KeyPolicy
			if e := json.Unmarshal(v, &p); e != nil {
				return e
			}
			value.KeyPolicy = &p
			return nil
		},
		"key_lifecycle": func(v json.RawMessage) error {
			var p KeyLifecycle
			if e := json.Unmarshal(v, &p); e != nil {
				return e
			}
			value.KeyLifecycle = &p
			return nil
		},
		"provider_errors": func(v json.RawMessage) error {
			var p ProviderErrorPolicy
			if e := p.UnmarshalJSON(v); e != nil {
				return e
			}
			value.ProviderErrors = &p
			return nil
		},
	})
	if e != nil {
		return e
	}
	*s = value
	return nil
}
func (s *SecurityConfig) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return errors.New("security requires an object")
	}
	var value SecurityConfig
	seen := map[string]bool{}
	for i := 0; i < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Tag != "!!str" || seen[k.Value] {
			return errors.New("security requires unique canonical fields")
		}
		seen[k.Value] = true
		switch k.Value {
		case "managed_key_cache":
			var p ManagedKeyCachePolicy
			if e := p.UnmarshalYAML(v); e != nil {
				return e
			}
			value.ManagedKeyCache = &p
		case "key_policy":
			var p KeyPolicy
			if e := p.UnmarshalYAML(v); e != nil {
				return e
			}
			value.KeyPolicy = &p
		case "key_lifecycle":
			var p KeyLifecycle
			if e := p.UnmarshalYAML(v); e != nil {
				return e
			}
			value.KeyLifecycle = &p
		case "provider_errors":
			var p ProviderErrorPolicy
			if e := p.UnmarshalYAML(v); e != nil {
				return e
			}
			value.ProviderErrors = &p
		default:
			return errors.New("unknown security field")
		}
	}
	*s = value
	return nil
}
func validateManagedKeyCacheYAMLPresence(doc *yaml.Node) error {
	var root map[string]promptYAMLField
	if doc.Decode(&root) != nil {
		return errors.New("invalid security configuration")
	}
	if f, ok := root["security"]; ok && (f.node == nil || f.node.Tag == "!!null") {
		return errors.New("security requires an object")
	}
	return nil
}
