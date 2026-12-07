package config

import (
	"errors"
	"slices"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

const MaxProviderCredentials = 16
const DefaultCredentialSelectionMaxBodyBytes = 65536

// ProviderCredential is one static identity within a provider connection.
// APIKey and Source are private snapshot state; public views are explicit DTOs.
type ProviderCredential struct {
	ID        string `yaml:"id" json:"id"`
	APIKeyEnv string `yaml:"api_key_env,omitempty" json:"api_key_env,omitempty"`
	APIKey    string `yaml:"-" json:"-"`
	Weight    *int   `yaml:"weight,omitempty" json:"weight,omitempty"`
	Cooldown  string `yaml:"cooldown,omitempty" json:"cooldown,omitempty"`
	Disabled  bool   `yaml:"disabled,omitempty" json:"disabled,omitempty"`
	Source    string `yaml:"-" json:"-"`
}

var providerCredentialID = lazyregexp.New(`^[a-z][a-z0-9_-]{0,63}$`)

func ValidProviderCredentialID(id string) bool { return providerCredentialID.MatchString(id) }
func (p ProviderCredential) EffectiveWeight() int {
	if p.Weight == nil {
		return 1
	}
	return *p.Weight
}
func (p ProviderCredential) CooldownDuration() time.Duration {
	if p.Cooldown == "" {
		return 30 * time.Second
	}
	d, _ := time.ParseDuration(p.Cooldown)
	return d
}
func (p Provider) HasCredentialPool() bool { return len(p.Credentials) > 0 }
func (p Provider) PrimaryCredential() (ProviderCredential, bool) {
	for _, c := range p.Credentials {
		if c.ID == p.PrimaryCredentialID {
			return c, true
		}
	}
	return ProviderCredential{}, false
}
func (p Provider) EffectiveCredentialCooldownStatuses() []int {
	if p.CredentialCooldownStatuses == nil {
		return []int{401, 429}
	}
	return append([]int{}, (*p.CredentialCooldownStatuses)...)
}
func (p Provider) CredentialSelectionBodyLimit() int64 {
	if p.CredentialSelectionMaxBodyBytes == 0 {
		return DefaultCredentialSelectionMaxBodyBytes
	}
	return int64(p.CredentialSelectionMaxBodyBytes)
}
func CloneProviderCredentials(in []ProviderCredential) []ProviderCredential {
	out := slices.Clone(in)
	for i := range out {
		if in[i].Weight != nil {
			v := *in[i].Weight
			out[i].Weight = &v
		}
	}
	return out
}

// ValidProviderCredentialHeaderValue rejects bytes net/http cannot transmit in
// a field value. Keep this independent of pool-specific length/UTF-8 policy:
// legacy environment credentials may contain obs-text or long signed tokens.
func ValidProviderCredentialHeaderValue(v string) bool {
	for i := 0; i < len(v); i++ {
		if v[i] < 0x20 && v[i] != '\t' || v[i] == 0x7f {
			return false
		}
	}
	return true
}

func ValidProviderCredentialSecret(v string) bool {
	return len(v) > 0 && len(v) <= 2048 && utf8.ValidString(v) && ValidProviderCredentialHeaderValue(v)
}

// ValidateProviderCredentialPool validates admitted references, not availability.
// Missing external material can recover without a rollout. If requested, known
// resolved material is checked without disclosing it in any error.
func ValidateProviderCredentialPool(p Provider, resolveSecrets bool) error {
	bad := func() error { return errors.New("invalid provider credential pool configuration") }
	if len(p.Credentials) > MaxProviderCredentials {
		return bad()
	}
	if p.CredentialSelectionBodyLimit() < 1024 || p.CredentialSelectionBodyLimit() > 1048576 {
		return bad()
	}
	statuses := p.EffectiveCredentialCooldownStatuses()
	if len(statuses) > 32 {
		return bad()
	}
	seenStatuses := map[int]bool{}
	for _, v := range statuses {
		if v < 400 || v > 599 || seenStatuses[v] {
			return bad()
		}
		seenStatuses[v] = true
	}
	if !p.HasCredentialPool() {
		if p.PrimaryCredentialID != "" {
			return bad()
		}
		return nil
	}
	if !p.UsesStaticSecret() || p.APIKeyEnv != "" || p.APIKey != "" {
		return bad()
	}
	if _, ok := p.PrimaryCredential(); !ok {
		return bad()
	}
	ids := map[string]bool{}
	values := map[string]bool{}
	for _, v := range p.Credentials {
		if !ValidProviderCredentialID(v.ID) || ids[v.ID] || v.EffectiveWeight() < 1 || v.EffectiveWeight() > 1000 {
			return bad()
		}
		ids[v.ID] = true
		d, e := time.ParseDuration(v.Cooldown)
		if v.Cooldown == "" {
			d, e = 30*time.Second, nil
		}
		if len(v.Cooldown) > 64 || e != nil || d < 0 || d > time.Hour || d%time.Millisecond != 0 {
			return bad()
		}
		if v.APIKeyEnv != "" && !networkEnvName.MatchString(v.APIKeyEnv) {
			return bad()
		}
		if v.APIKeyEnv == "" && v.APIKey == "" {
			return bad()
		}
		if v.APIKey != "" && !ValidProviderCredentialSecret(v.APIKey) {
			return bad()
		}
		value := v.APIKey
		if value == "" && resolveSecrets {
			value = Secret(v.APIKeyEnv)
		}
		if value != "" && resolveSecrets {
			if !ValidProviderCredentialSecret(value) {
				return bad()
			}
			if !v.Disabled {
				if values[value] {
					return bad()
				}
				values[value] = true
			}
		}
	}
	return nil
}

func validateProviderCredentialYAML(doc *yaml.Node) error {
	var root map[string]promptYAMLField
	if doc.Decode(&root) != nil {
		return errors.New("invalid provider credential YAML")
	}
	field, ok := root["providers"]
	if !ok || field.node == nil || field.node.Kind != yaml.SequenceNode {
		return nil
	}
	bad := func() error { return errors.New("provider credential fields require exact typed non-null values") }
	for _, node := range field.node.Content {
		var fields map[string]promptYAMLField
		if node.Decode(&fields) != nil {
			return bad()
		}
		for _, name := range []string{"credentials", "primary_credential_id", "credential_cooldown_statuses", "credential_selection_max_body_bytes"} {
			v, present := fields[name]
			if !present {
				continue
			}
			n := v.node
			if n == nil || n.Tag == "!!null" {
				return bad()
			}
			switch name {
			case "credentials":
				if n.Kind != yaml.SequenceNode || len(n.Content) > MaxProviderCredentials {
					return bad()
				}
				for _, entry := range n.Content {
					if entry.Kind != yaml.MappingNode {
						return bad()
					}
					var values map[string]promptYAMLField
					if entry.Decode(&values) != nil {
						return bad()
					}
					for k, x := range values {
						if x.node == nil || x.node.Kind != yaml.ScalarNode {
							return bad()
						}
						tag := "!!str"
						switch k {
						case "weight":
							tag = "!!int"
						case "disabled":
							tag = "!!bool"
						}
						if x.node.Tag != tag {
							return bad()
						}
					}
				}
			case "primary_credential_id":
				if n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
					return bad()
				}
			case "credential_cooldown_statuses":
				if n.Kind != yaml.SequenceNode {
					return bad()
				}
				for _, x := range n.Content {
					if x.Kind != yaml.ScalarNode || x.Tag != "!!int" {
						return bad()
					}
				}
			case "credential_selection_max_body_bytes":
				if n.Kind != yaml.ScalarNode || n.Tag != "!!int" {
					return bad()
				}
			}
		}
	}
	return nil
}

// WithCredentialPoolIdentity belongs only to an immutable dispatch handle; it
// is never serialized or used as an operator reference.
func (p Provider) WithCredentialPoolIdentity(identity []byte) Provider {
	p.credentialPoolIdentity = append([]byte(nil), identity...)
	return p
}
func (p Provider) CredentialPoolIdentity() []byte {
	return append([]byte(nil), p.credentialPoolIdentity...)
}
