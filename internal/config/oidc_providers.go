package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"go.yaml.in/yaml/v3"
	"io"
	"maps"
	"net"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

const MaxNamedOIDCProviders = 8

var namedOIDCID = lazyregexp.New(`^[a-z][a-z0-9_-]{0,63}$`)
var namedOIDCEpoch = lazyregexp.New(`^[A-Za-z0-9_-]{1,64}$`)

type NamedOIDCProvider struct {
	ID       string `yaml:"id" json:"id"`
	OIDC     `yaml:",inline" json:"-"`
	Disabled bool `yaml:"disabled" json:"disabled"`
}
type OIDCProviderPolicy struct {
	Label        string            `yaml:"label" json:"label"`
	Disabled     bool              `yaml:"disabled" json:"disabled"`
	SessionEpoch string            `yaml:"session_epoch" json:"session_epoch"`
	SubjectUsers map[string]string `yaml:"subject_users" json:"subject_users"`
	GroupPolicy  *OIDCGroupPolicy  `yaml:"group_policy,omitempty" json:"group_policy"`
	// Scopes is omitted while empty (openid alone), so the fingerprints of
	// providers stored before the setting existed stay as they were.
	Scopes []string `yaml:"scopes,omitempty" json:"scopes,omitempty"`
}
type OIDCProviderLimitValues struct {
	MaxProviders         int `json:"max_providers"`
	IDMaxBytes           int `json:"id_max_bytes"`
	LabelMaxBytes        int `json:"label_max_bytes"`
	SessionEpochMaxBytes int `json:"session_epoch_max_bytes"`
	MaxSubjectUsers      int `json:"max_subject_users"`
	SubjectMaxBytes      int `json:"subject_max_bytes"`
	MaxGroups            int `json:"max_groups"`
	GroupMaxBytes        int `json:"group_max_bytes"`
	GroupClaimMaxBytes   int `json:"group_claim_max_bytes"`
	MaxScopes            int `json:"max_scopes"`
	ScopeMaxBytes        int `json:"scope_max_bytes"`
}

func OIDCProviderLimits() OIDCProviderLimitValues {
	return OIDCProviderLimitValues{8, 64, 80, 64, 1000, 255, 20, 256, 64, MaxOIDCScopes, OIDCScopeMaxBytes}
}
func ValidNamedOIDCID(id string) bool {
	return namedOIDCID.MatchString(id) && id != "oidc" && id != "saml"
}
func CloneOIDCProviderPolicy(p OIDCProviderPolicy) OIDCProviderPolicy {
	p.SubjectUsers = maps.Clone(p.SubjectUsers)
	if p.SubjectUsers == nil {
		p.SubjectUsers = map[string]string{}
	}
	p.GroupPolicy = CloneOIDCGroupPolicy(p.GroupPolicy)
	p.Scopes = slices.Clone(p.Scopes)
	if len(p.Scopes) == 0 {
		p.Scopes = nil
	}
	return p
}
func (p NamedOIDCProvider) Policy() OIDCProviderPolicy {
	return CloneOIDCProviderPolicy(OIDCProviderPolicy{p.Label, p.Disabled, p.SessionEpoch, p.SubjectUsers, p.GroupPolicy, p.Scopes})
}
func (p NamedOIDCProvider) WithPolicy(v OIDCProviderPolicy) NamedOIDCProvider {
	v = CloneOIDCProviderPolicy(v)
	p.Label, p.Disabled, p.SessionEpoch, p.SubjectUsers, p.GroupPolicy, p.Scopes = v.Label, v.Disabled, v.SessionEpoch, v.SubjectUsers, v.GroupPolicy, v.Scopes
	return p
}
func CloneNamedOIDCProviders(p []NamedOIDCProvider) []NamedOIDCProvider {
	out := slices.Clone(p)
	for i := range out {
		out[i] = out[i].WithPolicy(p[i].Policy())
		out[i].AllowedEndpointOrigins = slices.Clone(p[i].AllowedEndpointOrigins)
	}
	return out
}
func ValidateOIDCProviderPolicy(p OIDCProviderPolicy) error {
	bad := errors.New("invalid named OIDC policy")
	if strings.TrimSpace(p.Label) != p.Label || p.Label == "" || len(p.Label) > 80 || !utf8.ValidString(p.Label) || strings.ContainsFunc(p.Label, unicode.IsControl) || !namedOIDCEpoch.MatchString(p.SessionEpoch) || len(p.SubjectUsers) > 1000 || !p.Disabled && len(p.SubjectUsers) == 0 {
		return bad
	}
	for sub, id := range p.SubjectUsers {
		if sub == "" || len(sub) > 255 || !utf8.ValidString(sub) || strings.ContainsFunc(sub, unicode.IsControl) || !samlUserID.MatchString(id) {
			return bad
		}
	}
	if ValidateOIDCScopes(p.Scopes) != nil {
		return bad
	}
	if p.GroupPolicy != nil {
		return ValidateOIDCGroupPolicy(p.GroupPolicy)
	}
	return nil
}
func NamedOIDCProvidersFingerprint(p []NamedOIDCProvider) string {
	// Explicit wire shape: OIDC intentionally hides trust in ordinary JSON.
	rows := []any{}
	p = CloneNamedOIDCProviders(p)
	slices.SortFunc(p, func(a, b NamedOIDCProvider) int { return strings.Compare(a.ID, b.ID) })
	for _, v := range p {
		rows = append(rows, []any{v.ID, v.IssuerURL, v.ClientID, v.ClientSecretEnv, v.RedirectURL, canonicalOIDCOrigins(v.AllowedEndpointOrigins), v.AllowLoopbackHTTP, v.PostLogoutRedirectURL, v.Policy()})
	}
	raw, _ := json.Marshal(rows)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func NamedOIDCSecurityFingerprint(p NamedOIDCProvider) string {
	p.Label = ""
	v := p.Policy()
	v.Label = ""
	raw, _ := json.Marshal([]any{p.ID, p.IssuerURL, p.ClientID, p.ClientSecretEnv, p.RedirectURL, canonicalOIDCOrigins(p.AllowedEndpointOrigins), p.AllowLoopbackHTTP, p.PostLogoutRedirectURL, v})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func (c *Config) ValidateNamedOIDCProviders() error {
	if len(c.Admin.OIDCProviders) > 8 {
		return errors.New("at most 8 named OIDC providers")
	}
	seen := map[string]bool{}
	pairs := map[string]bool{}
	if c.Features["oidc_login"] && c.Admin.OIDC != nil {
		pairs[c.Admin.OIDC.IssuerURL+"\x00"+c.Admin.OIDC.ClientID] = true
	}
	for _, p := range c.Admin.OIDCProviders {
		if !ValidNamedOIDCID(p.ID) || seen[p.ID] || ValidateOIDCProviderPolicy(p.Policy()) != nil {
			return errors.New("invalid named OIDC provider")
		}
		seen[p.ID] = true
		o := p.OIDC
		if len(o.IssuerURL) > 2048 || len(o.ClientID) > 512 || strings.TrimSpace(o.ClientID) == "" || !envName.MatchString(o.ClientSecretEnv) {
			return errors.New("invalid named OIDC trust")
		}
		if secret := Secret(o.ClientSecretEnv); secret != "" && len(secret) < 8 {
			return errors.New("named OIDC client secret is too short")
		}
		if _, e := OIDCURL(o.IssuerURL, o.AllowLoopbackHTTP); e != nil {
			return e
		}
		u, e := OIDCURL(o.RedirectURL, o.AllowLoopbackHTTP)
		if e != nil || u.Path != "/api/v1/admin/auth/oidc/"+p.ID+"/callback" {
			return errors.New("invalid named OIDC callback")
		}
		if o.AllowLoopbackHTTP && !(u.Hostname() == "localhost" || net.ParseIP(u.Hostname()) != nil && net.ParseIP(u.Hostname()).IsLoopback()) {
			return errors.New("named OIDC insecure redirect requires loopback")
		}
		if o.AllowLoopbackHTTP && !c.Admin.AllowInsecureHTTP {
			return errors.New("named OIDC loopback requires admin.allow_insecure_http")
		}
		if len(o.AllowedEndpointOrigins) > 8 {
			return errors.New("too many OIDC endpoint origins")
		}
		for _, raw := range o.AllowedEndpointOrigins {
			x, e := OIDCURL(raw, o.AllowLoopbackHTTP)
			if e != nil || (x.Path != "" && x.Path != "/") {
				return errors.New("invalid OIDC endpoint origin")
			}
		}
		if o.PostLogoutRedirectURL != "" {
			x, e := OIDCURL(o.PostLogoutRedirectURL, o.AllowLoopbackHTTP)
			if e != nil || x.Scheme != u.Scheme || x.Host != u.Host {
				return errors.New("invalid OIDC logout redirect")
			}
		}
		if !p.Disabled && c.Features["oidc_providers"] {
			if e := ValidateNamedOIDCVendorTrust(o); e != nil {
				return e
			}
			pair := o.IssuerURL + "\x00" + o.ClientID
			if pairs[pair] {
				return errors.New("duplicate active OIDC issuer/client")
			}
			pairs[pair] = true
			if c.Features["oidc_group_policy"] && ValidateOIDCGroupPolicy(o.GroupPolicy) != nil {
				return errors.New("named OIDC group policy required")
			}
		}
	}
	if c.Features["oidc_providers"] && (!c.Features["oidc_login"] || !c.Features["ui"] || !c.Features["console_users"]) {
		return errors.New("oidc_providers requires oidc_login, ui and console_users")
	}
	return nil
}

// Typed finite JSON is also used for persisted boot contexts; it contains only
// a secret reference, never resolved client secret material.
func (p NamedOIDCProvider) MarshalJSON() ([]byte, error) {
	v := map[string]any{"id": p.ID, "label": p.Label, "disabled": p.Disabled, "session_epoch": p.SessionEpoch, "subject_users": p.Policy().SubjectUsers, "group_policy": p.GroupPolicy, "issuer_url": p.IssuerURL, "client_id": p.ClientID, "client_secret_env": p.ClientSecretEnv, "redirect_url": p.RedirectURL, "allowed_endpoint_origins": append([]string{}, p.AllowedEndpointOrigins...), "allow_loopback_http": p.AllowLoopbackHTTP, "post_logout_redirect_url": p.PostLogoutRedirectURL}
	// Only when set: a stored base body written before the setting reads
	// back, and fingerprints, the same.
	if len(p.Scopes) > 0 {
		v["scopes"] = slices.Clone(p.Scopes)
	}
	return json.Marshal(v)
}

func oidcProviderObject(raw []byte, fields map[string]any, required ...string) error {
	if len(raw) > 512<<10 {
		return errors.New("OIDC object exceeds limit")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	token, e := d.Token()
	if e != nil || token != json.Delim('{') {
		return errors.New("OIDC object required")
	}
	seen := map[string]bool{}
	for d.More() {
		token, e = d.Token()
		k, ok := token.(string)
		if e != nil || !ok || seen[k] || fields[k] == nil {
			return errors.New("invalid OIDC field")
		}
		seen[k] = true
		var v json.RawMessage
		if d.Decode(&v) != nil || k != "group_policy" && bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return errors.New("invalid OIDC value")
		}
		if k == "subject_users" {
			if e := strictOIDCSubjects(v, fields[k].(*map[string]string)); e != nil {
				return e
			}
			continue
		}
		if k == "group_policy" && !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			var policy OIDCGroupPolicy
			if e := customRoleObject(v, map[string]func(json.RawMessage) error{"claim": func(b json.RawMessage) error { return json.Unmarshal(b, &policy.Claim) }, "match": func(b json.RawMessage) error { return json.Unmarshal(b, &policy.Match) }, "required_groups": func(b json.RawMessage) error { return json.Unmarshal(b, &policy.RequiredGroups) }}, "claim", "match", "required_groups"); e != nil {
				return e
			}
			*(fields[k].(**OIDCGroupPolicy)) = &policy
			continue
		}
		if json.Unmarshal(v, fields[k]) != nil {
			return errors.New("invalid OIDC value")
		}
	}
	if _, e = d.Token(); e != nil {
		return e
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("invalid OIDC object")
	}
	for _, k := range required {
		if !seen[k] {
			return errors.New("incomplete OIDC object")
		}
	}
	return nil
}
func (p *OIDCProviderPolicy) UnmarshalJSON(raw []byte) error {
	var v OIDCProviderPolicy
	if e := oidcProviderObject(raw, map[string]any{"label": &v.Label, "disabled": &v.Disabled, "session_epoch": &v.SessionEpoch, "subject_users": &v.SubjectUsers, "group_policy": &v.GroupPolicy, "scopes": &v.Scopes}, "label", "disabled", "session_epoch", "subject_users", "group_policy"); e != nil {
		return e
	}
	if e := ValidateOIDCProviderPolicy(v); e != nil {
		return e
	}
	*p = CloneOIDCProviderPolicy(v)
	return nil
}
func (p *NamedOIDCProvider) UnmarshalJSON(raw []byte) error {
	var v NamedOIDCProvider
	if e := oidcProviderObject(raw, map[string]any{"id": &v.ID, "label": &v.Label, "disabled": &v.Disabled, "session_epoch": &v.SessionEpoch, "subject_users": &v.SubjectUsers, "group_policy": &v.GroupPolicy, "issuer_url": &v.IssuerURL, "client_id": &v.ClientID, "client_secret_env": &v.ClientSecretEnv, "redirect_url": &v.RedirectURL, "allowed_endpoint_origins": &v.AllowedEndpointOrigins, "allow_loopback_http": &v.AllowLoopbackHTTP, "post_logout_redirect_url": &v.PostLogoutRedirectURL, "scopes": &v.Scopes}, "id", "label", "session_epoch", "subject_users", "issuer_url", "client_id", "client_secret_env", "redirect_url"); e != nil {
		return e
	}
	if !ValidNamedOIDCID(v.ID) {
		return errors.New("invalid OIDC provider ID")
	}
	if e := ValidateOIDCProviderPolicy(v.Policy()); e != nil {
		return e
	}
	*p = v
	return nil
}
func (p *NamedOIDCProvider) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return errors.New("OIDC object required")
	}
	seen := map[string]bool{}
	for i := 0; i < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Tag != "!!str" || seen[k.Value] || v.Tag == "!!null" && k.Value != "group_policy" {
			return errors.New("invalid OIDC field")
		}
		seen[k.Value] = true
	}
	var raw any
	if e := n.Decode(&raw); e != nil {
		return e
	}
	b, e := json.Marshal(raw)
	if e != nil {
		return e
	}
	return p.UnmarshalJSON(b)
}

func strictOIDCSubjects(raw []byte, out *map[string]string) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	v, e := d.Token()
	if e != nil || v != json.Delim('{') {
		return errors.New("subject object required")
	}
	m := map[string]string{}
	for d.More() {
		v, e = d.Token()
		k, ok := v.(string)
		if e != nil || !ok || len(m) >= 1000 {
			return errors.New("invalid subject object")
		}
		if _, exists := m[k]; exists {
			return errors.New("duplicate subject")
		}
		var id string
		if d.Decode(&id) != nil {
			return errors.New("invalid subject")
		}
		m[k] = id
	}
	if _, e = d.Token(); e != nil {
		return e
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("invalid subject object")
	}
	*out = m
	return nil
}

type NamedOIDCProviders []NamedOIDCProvider

func (p *NamedOIDCProviders) UnmarshalJSON(raw []byte) error {
	if len(raw) > 4<<20 || len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '[' {
		return errors.New("named OIDC array required")
	}
	var v []NamedOIDCProvider
	if e := json.Unmarshal(raw, &v); e != nil {
		return e
	}
	if len(v) > 8 {
		return errors.New("too many named OIDC providers")
	}
	*p = v
	return nil
}
func (p *NamedOIDCProviders) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.SequenceNode || len(n.Content) > 8 {
		return errors.New("named OIDC array required")
	}
	out := []NamedOIDCProvider{}
	for _, item := range n.Content {
		var v NamedOIDCProvider
		if e := item.Decode(&v); e != nil {
			return e
		}
		out = append(out, v)
	}
	*p = out
	return nil
}
func validateNamedOIDCPresence(doc *yaml.Node) error {
	if len(doc.Content) != 1 {
		return nil
	}
	n := doc.Content[0]
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value != "admin" {
			continue
		}
		a := n.Content[i+1]
		if a.Kind != yaml.MappingNode {
			continue
		}
		for j := 0; j+1 < len(a.Content); j += 2 {
			if a.Content[j].Value == "oidc_providers" && a.Content[j+1].Kind != yaml.SequenceNode {
				return errors.New("named OIDC array required")
			}
		}
	}
	return nil
}

func canonicalOIDCOrigins(v []string) []string {
	out := append([]string{}, v...)
	slices.Sort(out)
	return out
}

// Private authority correspondence only; never project this hash in an API.
func NamedOIDCAuthenticationFingerprint(p NamedOIDCProvider, features map[string]bool) string {
	values := []any{NamedOIDCSecurityFingerprint(p), features["oidc_providers"], features["oidc_login"], features["ui"], features["console_users"], features["oidc_group_policy"], features["oidc_backchannel_logout"]}
	if vendor, _ := NamedOIDCVendor(p.IssuerURL); vendor != "" && !(&Config{Features: features}).FeatureOn(vendor+"_oidc_login") {
		values = append(values, vendor+"_oidc_login", false)
	}
	raw, _ := json.Marshal(values)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
