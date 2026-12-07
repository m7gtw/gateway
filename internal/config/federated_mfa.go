package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

const MaxFederatedMFAPolicies = 10

type OIDCMFAProof struct {
	ContextClaim      string   `yaml:"context_claim" json:"context_claim"`
	AllowedACR        []string `yaml:"allowed_acr" json:"allowed_acr"`
	RequiredAMR       []string `yaml:"required_amr" json:"required_amr"`
	MaxAuthAgeSeconds *int64   `yaml:"max_auth_age_seconds" json:"max_auth_age_seconds"`
}
type SAMLMFAProof struct {
	AllowedAuthnContexts []string `yaml:"allowed_authn_contexts" json:"allowed_authn_contexts"`
	MaxAuthAgeSeconds    *int64   `yaml:"max_auth_age_seconds" json:"max_auth_age_seconds"`
}
type FederatedMFAPolicy struct {
	ProviderID string        `yaml:"provider_id" json:"provider_id"`
	OIDC       *OIDCMFAProof `yaml:"oidc,omitempty" json:"oidc,omitempty"`
	SAML       *SAMLMFAProof `yaml:"saml,omitempty" json:"saml,omitempty"`
}
type FederatedMFAPolicies []FederatedMFAPolicy

func CloneFederatedMFAPolicies(p []FederatedMFAPolicy) []FederatedMFAPolicy {
	out := append([]FederatedMFAPolicy{}, p...)
	for i, v := range out {
		if v.OIDC != nil {
			x := *v.OIDC
			x.AllowedACR = append([]string{}, x.AllowedACR...)
			x.RequiredAMR = append([]string{}, x.RequiredAMR...)
			if x.ContextClaim == "" {
				x.ContextClaim = "acr"
			}
			if x.MaxAuthAgeSeconds != nil {
				n := *x.MaxAuthAgeSeconds
				x.MaxAuthAgeSeconds = &n
			}
			out[i].OIDC = &x
		}
		if v.SAML != nil {
			x := *v.SAML
			x.AllowedAuthnContexts = append([]string{}, x.AllowedAuthnContexts...)
			if x.MaxAuthAgeSeconds != nil {
				n := *x.MaxAuthAgeSeconds
				x.MaxAuthAgeSeconds = &n
			}
			out[i].SAML = &x
		}
	}
	return out
}
func mfaValues(values []string) bool {
	if len(values) > 16 {
		return false
	}
	seen := map[string]bool{}
	for _, s := range values {
		if len(s) < 1 || len(s) > 256 || !utf8.ValidString(s) || strings.TrimSpace(s) != s || strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) || seen[s] {
			return false
		}
		seen[s] = true
	}
	return true
}
func ValidateFederatedMFAPolicies(p []FederatedMFAPolicy) error {
	bad := errors.New("invalid federated MFA policy")
	if len(p) > 10 {
		return bad
	}
	seen := map[string]bool{}
	for _, v := range p {
		if v.ProviderID != "oidc" && v.ProviderID != "saml" && !ValidNamedOIDCID(v.ProviderID) || seen[v.ProviderID] || (v.OIDC == nil) == (v.SAML == nil) {
			return bad
		}
		seen[v.ProviderID] = true
		var age *int64
		if v.OIDC != nil {
			x := v.OIDC
			if v.ProviderID == "saml" || (x.ContextClaim != "" && x.ContextClaim != "acr" && x.ContextClaim != "acrs") || !mfaValues(x.AllowedACR) || !mfaValues(x.RequiredAMR) || len(x.AllowedACR)+len(x.RequiredAMR) == 0 {
				return bad
			}
			age = x.MaxAuthAgeSeconds
		}
		if v.SAML != nil {
			x := v.SAML
			if v.ProviderID != "saml" || len(x.AllowedAuthnContexts) == 0 || !mfaValues(x.AllowedAuthnContexts) {
				return bad
			}
			age = x.MaxAuthAgeSeconds
		}
		if age != nil && (*age < 0 || *age > 86400) {
			return bad
		}
	}
	return nil
}
func (c *Config) ValidateFederatedMFA() error {
	if e := ValidateFederatedMFAPolicies(c.Admin.FederatedMFA); e != nil {
		return e
	}
	refs := map[string]bool{}
	for _, p := range FederatedMFAProviders(c) {
		refs[p.ID] = true
	}
	for _, p := range c.Admin.FederatedMFA {
		if !refs[p.ProviderID] {
			return errors.New("federated MFA provider is not configured")
		}
	}
	return nil
}
func FederatedMFAFingerprint(p []FederatedMFAPolicy) string {
	p = CloneFederatedMFAPolicies(p)
	slices.SortFunc(p, func(a, b FederatedMFAPolicy) int { return strings.Compare(a.ProviderID, b.ProviderID) })
	for _, v := range p {
		if v.OIDC != nil {
			slices.Sort(v.OIDC.AllowedACR)
			slices.Sort(v.OIDC.RequiredAMR)
		}
		if v.SAML != nil {
			slices.Sort(v.SAML.AllowedAuthnContexts)
		}
	}
	raw, _ := json.Marshal(p)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func FederatedMFAPolicyFor(p []FederatedMFAPolicy, id string) *FederatedMFAPolicy {
	for _, v := range CloneFederatedMFAPolicies(p) {
		if v.ProviderID == id {
			return &v
		}
	}
	return nil
}

type FederatedMFAProvider struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Protocol string `json:"protocol"`
}

func FederatedMFAProviders(c *Config) []FederatedMFAProvider {
	out := []FederatedMFAProvider{}
	if c.Admin.OIDC != nil {
		out = append(out, FederatedMFAProvider{"oidc", mfaDisplayLabel(c.Admin.OIDC.Label, "Legacy OIDC"), "oidc"})
	}
	if c.Admin.SAML != nil {
		out = append(out, FederatedMFAProvider{"saml", mfaDisplayLabel(c.Admin.SAML.Effective().Label, "Corporate SAML"), "saml"})
	}
	for _, p := range c.Admin.OIDCProviders {
		out = append(out, FederatedMFAProvider{p.ID, mfaDisplayLabel(p.Label, p.ID), "oidc"})
	}
	return out
}

type FederatedMFALimitValues struct {
	MaxPolicies       int `json:"max_policies"`
	MaxContexts       int `json:"max_contexts"`
	MaxMethods        int `json:"max_methods"`
	MaxValueBytes     int `json:"max_value_bytes"`
	MaxAuthAgeSeconds int `json:"max_auth_age_seconds"`
}

func FederatedMFALimits() FederatedMFALimitValues {
	return FederatedMFALimitValues{10, 16, 16, 256, 86400}
}
func FederatedMFADefaults() map[string]any {
	return map[string]any{"policies": []FederatedMFAPolicy{}, "oidc_context_claim": "acr", "max_auth_age_seconds": nil, "clock_skew_seconds": 30}
}

// The authority decoder rejects duplicate/unknown/null members before typed
// decoding, so damaged persisted policy cannot become a weaker requirement.
func mfaObject(raw []byte, required []string, allowed ...string) error {
	if len(raw) > 128<<10 {
		return errors.New("MFA object too large")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	t, e := d.Token()
	if e != nil || t != json.Delim('{') {
		return errors.New("MFA object required")
	}
	keys := map[string]bool{}
	permit := map[string]bool{}
	for _, k := range allowed {
		permit[k] = true
	}
	for d.More() {
		t, e = d.Token()
		k, ok := t.(string)
		if e != nil || !ok || keys[k] || !permit[k] {
			return errors.New("invalid MFA member")
		}
		keys[k] = true
		var v json.RawMessage
		if d.Decode(&v) != nil {
			return errors.New("invalid MFA value")
		}
		if k != "max_auth_age_seconds" && bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return errors.New("MFA null member")
		}
	}
	if _, e = d.Token(); e != nil {
		return e
	}
	if _, e = d.Token(); e != io.EOF {
		return errors.New("MFA trailing content")
	}
	for _, k := range required {
		if !keys[k] {
			return errors.New("missing MFA member")
		}
	}
	return nil
}
func (v *OIDCMFAProof) UnmarshalJSON(raw []byte) error {
	if e := mfaObject(raw, []string{"context_claim", "allowed_acr", "required_amr", "max_auth_age_seconds"}, "context_claim", "allowed_acr", "required_amr", "max_auth_age_seconds"); e != nil {
		return e
	}
	type plain OIDCMFAProof
	var x plain
	if e := json.Unmarshal(raw, &x); e != nil {
		return e
	}
	if x.ContextClaim == "" {
		return errors.New("explicit empty MFA context claim")
	}
	*v = OIDCMFAProof(x)
	return nil
}
func (v *SAMLMFAProof) UnmarshalJSON(raw []byte) error {
	if e := mfaObject(raw, []string{"allowed_authn_contexts", "max_auth_age_seconds"}, "allowed_authn_contexts", "max_auth_age_seconds"); e != nil {
		return e
	}
	type plain SAMLMFAProof
	return json.Unmarshal(raw, (*plain)(v))
}
func (v *FederatedMFAPolicy) UnmarshalJSON(raw []byte) error {
	if e := mfaObject(raw, []string{"provider_id"}, "provider_id", "oidc", "saml"); e != nil {
		return e
	}
	type plain FederatedMFAPolicy
	var x plain
	if e := json.Unmarshal(raw, &x); e != nil {
		return e
	}
	*v = FederatedMFAPolicy(x)
	return ValidateFederatedMFAPolicies([]FederatedMFAPolicy{*v})
}
func (v *FederatedMFAPolicies) UnmarshalJSON(raw []byte) error {
	if len(raw) > 128<<10 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return errors.New("MFA list required")
	}
	var x []FederatedMFAPolicy
	if e := json.Unmarshal(raw, &x); e != nil {
		return e
	}
	if e := ValidateFederatedMFAPolicies(x); e != nil {
		return e
	}
	*v = CloneFederatedMFAPolicies(x)
	return nil
}
func (v *FederatedMFAPolicies) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.SequenceNode {
		return errors.New("MFA YAML list required")
	}
	type plain []FederatedMFAPolicy
	var x plain
	if e := n.Decode(&x); e != nil {
		return e
	}
	if e := ValidateFederatedMFAPolicies(x); e != nil {
		return e
	}
	*v = CloneFederatedMFAPolicies(x)
	return nil
}

// YAML may omit fields with defaults, but explicit null/unknown/duplicate
// authority and scalar coercion are not equivalent to omission.
func (p *FederatedMFAPolicy) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return errors.New("MFA policy mapping required")
	}
	seen := map[string]bool{}
	for i := 0; i < len(n.Content); i += 2 {
		k, v := n.Content[i].Value, n.Content[i+1]
		if seen[k] {
			return errors.New("duplicate MFA YAML field")
		}
		seen[k] = true
		if k == "provider_id" {
			if v.Kind != yaml.ScalarNode || v.Tag != "!!str" {
				return errors.New("MFA provider string required")
			}
			continue
		}
		if k != "oidc" && k != "saml" || v.Kind != yaml.MappingNode {
			return errors.New("invalid MFA protocol mapping")
		}
		fields := map[string]bool{}
		for j := 0; j < len(v.Content); j += 2 {
			key, value := v.Content[j].Value, v.Content[j+1]
			if fields[key] {
				return errors.New("duplicate MFA proof field")
			}
			fields[key] = true
			switch key {
			case "context_claim":
				if k != "oidc" || value.Kind != yaml.ScalarNode || value.Tag != "!!str" || (value.Value != "acr" && value.Value != "acrs") {
					return errors.New("invalid MFA context claim")
				}
			case "allowed_acr", "required_amr", "allowed_authn_contexts":
				if (k == "oidc") == (key == "allowed_authn_contexts") || value.Kind != yaml.SequenceNode {
					return errors.New("MFA string list required")
				}
				for _, s := range value.Content {
					if s.Kind != yaml.ScalarNode || s.Tag != "!!str" {
						return errors.New("MFA string required")
					}
				}
			case "max_auth_age_seconds":
				if value.Tag != "!!null" && (value.Kind != yaml.ScalarNode || value.Tag != "!!int") {
					return errors.New("MFA integer age required")
				}
			default:
				return errors.New("unknown MFA proof field")
			}
		}
	}
	type plain FederatedMFAPolicy
	var v plain
	if e := n.Decode(&v); e != nil {
		return e
	}
	*p = FederatedMFAPolicy(v)
	return ValidateFederatedMFAPolicies([]FederatedMFAPolicy{*p})
}

// Read-only display fallback; incomplete staged trust is not rewritten or
// admitted by a presentation helper.
func mfaDisplayLabel(label, fallback string) string {
	if strings.TrimSpace(label) == "" || len(label) > 80 || !utf8.ValidString(label) || strings.ContainsFunc(label, unicode.IsControl) {
		return fallback
	}
	return label
}
