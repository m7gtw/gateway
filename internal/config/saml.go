package config

import (
	"bytes"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// SAMLSettings is explicit SP trust, never fetched metadata or an identity grant.
// This profile requires signed Response + Assertion; encrypted assertions and
// SP-initiated Single Logout are opt-in (saml_encrypted_assertions and
// saml_single_logout); approved JIT users come from federated_jit.
type SAMLSettings struct {
	MaxConcurrentCallbacks    int               `yaml:"max_concurrent_callbacks" json:"max_concurrent_callbacks"`
	Label                     string            `yaml:"label" json:"label"`
	EntityID                  string            `yaml:"entity_id" json:"entity_id"`
	ACSURL                    string            `yaml:"acs_url" json:"acs_url"`
	IDPEntityID               string            `yaml:"idp_entity_id" json:"idp_entity_id"`
	IDPSSOURL                 string            `yaml:"idp_sso_url" json:"idp_sso_url"`
	IDPSigningCertificatesPEM []string          `yaml:"idp_signing_certificates_pem" json:"idp_signing_certificates_pem"`
	SubjectUsers              map[string]string `yaml:"subject_users" json:"subject_users"`
	SessionEpoch              string            `yaml:"session_epoch" json:"session_epoch"`
	RequestTTL                string            `yaml:"request_ttl" json:"request_ttl"`
	AssertionMaxAge           string            `yaml:"assertion_max_age" json:"assertion_max_age"`
	ClockSkew                 string            `yaml:"clock_skew" json:"clock_skew"`
	MaxResponseBytes          int64             `yaml:"max_response_bytes" json:"max_response_bytes"`
	MaxXMLTokens              int64             `yaml:"max_xml_tokens" json:"max_xml_tokens"`
	// RequireEncryptedAssertions refuses a plain assertion once the IdP
	// encrypts (saml_encrypted_assertions). Omitted is false.
	RequireEncryptedAssertions bool `yaml:"require_encrypted_assertions,omitempty" json:"require_encrypted_assertions,omitempty"`
	// IDPSLOURL is the IdP SingleLogoutService (HTTP-Redirect binding) and
	// SLOURL this gateway's own endpoint for the LogoutResponse
	// (saml_single_logout). Both empty means sign-out stays local.
	IDPSLOURL string `yaml:"idp_slo_url,omitempty" json:"idp_slo_url,omitempty"`
	SLOURL    string `yaml:"slo_url,omitempty" json:"slo_url,omitempty"`
}

func SAMLDefaults() SAMLSettings {
	return SAMLSettings{MaxConcurrentCallbacks: 4, Label: "Corporate SAML", RequestTTL: "5m", AssertionMaxAge: "5m", ClockSkew: "30s", MaxResponseBytes: 262144, MaxXMLTokens: 20000}
}
func (p SAMLSettings) Effective() SAMLSettings {
	d := SAMLDefaults()
	if p.MaxConcurrentCallbacks == 0 {
		p.MaxConcurrentCallbacks = d.MaxConcurrentCallbacks
	}
	if p.Label == "" {
		p.Label = d.Label
	}
	if p.RequestTTL == "" {
		p.RequestTTL = d.RequestTTL
	}
	if p.AssertionMaxAge == "" {
		p.AssertionMaxAge = d.AssertionMaxAge
	}
	if p.ClockSkew == "" {
		p.ClockSkew = d.ClockSkew
	}
	if p.MaxResponseBytes == 0 {
		p.MaxResponseBytes = d.MaxResponseBytes
	}
	if p.MaxXMLTokens == 0 {
		p.MaxXMLTokens = d.MaxXMLTokens
	}
	return p
}
func CloneSAML(p *SAMLSettings) *SAMLSettings {
	if p == nil {
		return nil
	}
	v := *p
	v.SubjectUsers = maps.Clone(p.SubjectUsers)
	v.IDPSigningCertificatesPEM = slices.Clone(p.IDPSigningCertificatesPEM)
	return &v
}

var samlUserID = lazyregexp.New(`^usr_[a-f0-9]{32}$`)

func samlText(v string, max int) bool {
	return v != "" && len(v) <= max && utf8.ValidString(v) && strings.TrimSpace(v) == v && !strings.ContainsFunc(v, unicode.IsControl)
}
func samlHTTPS(v string, callback bool) bool {
	u, e := url.Parse(v)
	return e == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && (!callback || u.Path == "/api/v1/admin/saml/callback")
}

// SAMLSLOPath is the only path accepted for slo_url.
const SAMLSLOPath = "/api/v1/admin/saml/slo"

// SingleLogoutConfigured says both logout endpoints are set.
func (p SAMLSettings) SingleLogoutConfigured() bool { return p.IDPSLOURL != "" && p.SLOURL != "" }
func (p SAMLSettings) Validate() error {
	p = p.Effective()
	bad := func() error { return errors.New("invalid SAML SP trust or bounded login policy") }
	if !samlText(p.Label, 80) || !samlText(p.EntityID, 2048) || !samlText(p.IDPEntityID, 2048) || !samlText(p.SessionEpoch, 64) || !samlHTTPS(p.ACSURL, true) || !samlHTTPS(p.IDPSSOURL, false) {
		return bad()
	}
	for _, v := range []string{p.EntityID, p.IDPEntityID} {
		u, e := url.Parse(v)
		if e != nil || u.Scheme == "" || u.User != nil || u.Fragment != "" {
			return bad()
		}
	}
	for _, item := range []struct {
		value    string
		min, max time.Duration
	}{{p.RequestTTL, time.Minute, 10 * time.Minute}, {p.AssertionMaxAge, time.Minute, 10 * time.Minute}, {p.ClockSkew, 0, 2 * time.Minute}} {
		d, e := time.ParseDuration(item.value)
		if e != nil || d < item.min || d > item.max {
			return bad()
		}
	}
	if p.MaxConcurrentCallbacks < 1 || p.MaxConcurrentCallbacks > 64 {
		return bad()
	}
	if (p.IDPSLOURL == "") != (p.SLOURL == "") || p.IDPSLOURL != "" && (len(p.IDPSLOURL) > 2048 || len(p.SLOURL) > 2048 || !samlHTTPS(p.IDPSLOURL, false) || !samlHTTPS(p.SLOURL, false)) {
		return bad()
	}
	if p.SLOURL != "" {
		slo, e1 := url.Parse(p.SLOURL)
		acs, e2 := url.Parse(p.ACSURL)
		// The logout endpoint lives on the ACS origin, where the sealed
		// browser flow cookie was set.
		if e1 != nil || e2 != nil || slo.Path != SAMLSLOPath || slo.Host != acs.Host {
			return bad()
		}
	}
	if p.MaxResponseBytes < 16384 || p.MaxResponseBytes > 1048576 || p.MaxXMLTokens < 1000 || p.MaxXMLTokens > 50000 || len(p.IDPSigningCertificatesPEM) < 1 || len(p.IDPSigningCertificatesPEM) > 8 || len(p.SubjectUsers) > 1000 {
		return bad()
	}
	seen := map[string]bool{}
	for _, raw := range p.IDPSigningCertificatesPEM {
		block, rest := pem.Decode([]byte(raw))
		if block == nil || block.Type != "CERTIFICATE" || len(strings.TrimSpace(string(rest))) != 0 {
			return bad()
		}
		cert, e := x509.ParseCertificate(block.Bytes)
		if e != nil || cert.PublicKeyAlgorithm != x509.RSA || cert.PublicKey.(*rsa.PublicKey).N.BitLen() < 2048 || cert.SignatureAlgorithm == x509.MD5WithRSA {
			return bad()
		}
		sum := sha256.Sum256(cert.Raw)
		key := hex.EncodeToString(sum[:])
		if seen[key] {
			return bad()
		}
		seen[key] = true
	}
	for sub, user := range p.SubjectUsers {
		if !samlText(sub, 255) || !samlUserID.MatchString(user) {
			return bad()
		}
	}
	raw, e := json.Marshal(p)
	if e != nil || len(raw) > 98304 {
		return bad()
	}
	return nil
}
func (p SAMLSettings) Fingerprint() string {
	raw, _ := json.Marshal(p.Effective())
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func (c *Config) ValidateSAML() error {
	if e := c.validateSAMLServiceProvider(); e != nil {
		return e
	}
	if c.Admin.SAML != nil {
		if e := c.Admin.SAML.Validate(); e != nil {
			return e
		}
		if c.Features["saml_login"] && c.Admin.SAML.RequireEncryptedAssertions && !c.Features["saml_encrypted_assertions"] {
			return errors.New("admin.saml.require_encrypted_assertions requires saml_encrypted_assertions")
		}
		// With JIT a first login creates the binding; without it an
		// empty map would let nobody sign in.
		if len(c.Admin.SAML.SubjectUsers) == 0 && !c.Features["federated_jit"] {
			return errors.New("SAML requires 1–1000 explicit subject mappings (or federated_jit)")
		}
	}
	if c.Features["saml_login"] || c.Features["saml_management"] {
		if !c.Features["ui"] || !c.Features["console_users"] || c.Admin.SessionKeyEnv == "" {
			return errors.New("SAML login/management requires UI, local users and session secret")
		}
	}
	return nil
}

func (p *SAMLSettings) UnmarshalJSON(raw []byte) error {
	fields, e := realtimeObject(raw)
	if e != nil {
		return e
	}
	allowed := map[string]bool{"max_concurrent_callbacks": true, "label": true, "entity_id": true, "acs_url": true, "idp_entity_id": true, "idp_sso_url": true, "idp_signing_certificates_pem": true, "subject_users": true, "session_epoch": true, "request_ttl": true, "assertion_max_age": true, "clock_skew": true, "max_response_bytes": true, "max_xml_tokens": true, "require_encrypted_assertions": true, "idp_slo_url": true, "slo_url": true}
	for k, v := range fields {
		if !allowed[k] || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return errors.New("SAML settings require exact nonnull typed fields")
		}
	}
	type plain SAMLSettings
	var out plain
	if e = json.Unmarshal(raw, &out); e != nil {
		return e
	}
	value := SAMLSettings(out)
	if e = value.Validate(); e != nil {
		return e
	}
	*p = value.Effective()
	return nil
}
