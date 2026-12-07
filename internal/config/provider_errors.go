package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"go.yaml.in/yaml/v3"
)

// ProviderErrorPolicy is security.provider_errors: how the gateway
// cleans a provider's error answer before relaying it, beyond the shape and
// credential layers that always run.
//
// CredentialFieldNames lists name fragments: a JSON string value whose key
// contains one of them, compared without case and without the characters
// between letters and digits ("connectionString", "connection_string" and
// "Connection-String" are all "connectionstring"), is relayed as
// [redacted]. Numbers, booleans, null, objects and lists pass, so a count
// under a credential-looking name stays readable. Absent means the default
// list; an empty list turns the layer off.
type ProviderErrorPolicy struct {
	CredentialFieldNames *[]string `yaml:"credential_field_names,omitempty" json:"credential_field_names,omitempty"`
}

// DefaultCredentialFieldNames are the fragments used when the list is not
// set. None is a bare "key" or "token": cache_key, key_id, token_count and
// token_type stay readable.
var DefaultCredentialFieldNames = []string{
	"password", "passwd", "passphrase", "secret",
	"apikey", "accesskey", "privatekey", "accountkey", "sharedkey",
	"subscriptionkey", "licensekey", "signingkey", "encryptionkey", "masterkey",
	"connectionstring", "authorization", "credential",
	"accesstoken", "refreshtoken", "sessiontoken", "bearertoken", "idtoken", "sastoken",
	"authtoken", "apitoken", "securitytoken", "clienttoken", "cookie",
}

const (
	minCredentialFieldName  = 6
	maxCredentialFieldName  = 64
	maxCredentialFieldNames = 64
)

// NormalizeCredentialFieldName lowercases ASCII letters and keeps only
// letters and digits, the form keys are compared in.
func NormalizeCredentialFieldName(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c + 'a' - 'A')
		case c >= 'a' && c <= 'z' || c >= '0' && c <= '9':
			b.WriteByte(c)
		}
	}
	return b.String()
}

// ProviderErrorPolicy returns the configured policy, or the zero one.
func (s SecurityConfig) ProviderErrorPolicy() ProviderErrorPolicy {
	if s.ProviderErrors == nil {
		return ProviderErrorPolicy{}
	}
	return *s.ProviderErrors
}

// FieldNames is the effective list, normalized: the default when unset.
func (p ProviderErrorPolicy) FieldNames() []string {
	names := DefaultCredentialFieldNames
	if p.CredentialFieldNames != nil {
		names = *p.CredentialFieldNames
	}
	out := make([]string, 0, len(names))
	seen := map[string]bool{}
	for _, n := range names {
		if v := NormalizeCredentialFieldName(n); v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// Validate refuses names too short to be specific (a bare "key" or "token"
// would hide cache_key and token_count) or too long to ever match.
func (p ProviderErrorPolicy) Validate() error {
	if p.CredentialFieldNames == nil {
		return nil
	}
	names := *p.CredentialFieldNames
	if len(names) > maxCredentialFieldNames {
		return fmt.Errorf("security.provider_errors.credential_field_names allows at most %d names", maxCredentialFieldNames)
	}
	for i, n := range names {
		v := NormalizeCredentialFieldName(n)
		if len(v) < minCredentialFieldName || len(v) > maxCredentialFieldName {
			return fmt.Errorf("security.provider_errors.credential_field_names[%d] must have %d to %d letters and digits", i, minCredentialFieldName, maxCredentialFieldName)
		}
	}
	return nil
}

var errProviderErrorPolicy = errors.New("security.provider_errors accepts only credential_field_names, a list of strings")

// UnmarshalYAML accepts only credential_field_names, a list of strings, so a
// misspelled key cannot silently leave the default in place.
func (p *ProviderErrorPolicy) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return errProviderErrorPolicy
	}
	var value ProviderErrorPolicy
	for i := 0; i < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Tag != "!!str" || k.Value != "credential_field_names" || value.CredentialFieldNames != nil || v.Kind != yaml.SequenceNode {
			return errProviderErrorPolicy
		}
		names := make([]string, 0, len(v.Content))
		for _, item := range v.Content {
			if item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
				return errProviderErrorPolicy
			}
			names = append(names, item.Value)
		}
		value.CredentialFieldNames = &names
	}
	*p = value
	return nil
}

// UnmarshalJSON is the same contract for the JSON form of the configuration.
func (p *ProviderErrorPolicy) UnmarshalJSON(raw []byte) error {
	// Read key by key, so a repeated credential_field_names is refused
	// instead of the last one silently winning.
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return errProviderErrorPolicy
	}
	var value ProviderErrorPolicy
	for d.More() {
		k, err := d.Token()
		if err != nil || k != "credential_field_names" || value.CredentialFieldNames != nil {
			return errProviderErrorPolicy
		}
		var names []string
		if d.Decode(&names) != nil || names == nil {
			return errProviderErrorPolicy
		}
		value.CredentialFieldNames = &names
	}
	if t, err := d.Token(); err != nil || t != json.Delim('}') {
		return errProviderErrorPolicy
	}
	if _, err := d.Token(); err == nil {
		return errProviderErrorPolicy
	}
	*p = value
	return nil
}
