package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// JWTAuthConfig is boot trust for inference access tokens. It is deliberately
// independent of console OIDC trust and never maps claims to scopes or roles.
type JWTAuthConfig struct {
	IssuerURL           string              `yaml:"issuer_url" json:"issuer_url"`
	Audience            string              `yaml:"audience" json:"audience"`
	JWKSURL             string              `yaml:"jwks_url" json:"jwks_url"`
	Algorithms          []string            `yaml:"algorithms" json:"algorithms"`
	AllowedOrigins      []string            `yaml:"allowed_origins" json:"allowed_origins"`
	AllowedPrivateCIDRs []string            `yaml:"allowed_private_cidrs" json:"allowed_private_cidrs"`
	AllowLoopbackHTTP   bool                `yaml:"allow_loopback_http" json:"allow_loopback_http"`
	MaxTTLSeconds       int                 `yaml:"max_ttl_seconds" json:"max_ttl_seconds"`
	ClockSkewSeconds    int                 `yaml:"clock_skew_seconds" json:"clock_skew_seconds"`
	Bindings            []JWTSubjectBinding `yaml:"bindings" json:"-"`
}

type JWTSubjectBinding struct {
	Subject string `yaml:"subject" json:"subject"`
	KeyID   string `yaml:"key_id" json:"key_id"`
}

func ValidJWTSubject(subject string) bool {
	if len(subject) == 0 || len(subject) > 255 || !utf8.ValidString(subject) || strings.TrimSpace(subject) != subject {
		return false
	}
	for _, r := range subject {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
func (j *JWTAuthConfig) TrustFingerprint() string {
	if j == nil {
		return ""
	}
	copy := *j
	copy.Bindings = nil
	copy.Algorithms = slices.Clone(j.Algorithms)
	slices.Sort(copy.Algorithms)
	copy.AllowedOrigins = slices.Clone(j.AllowedOrigins)
	slices.Sort(copy.AllowedOrigins)
	copy.AllowedPrivateCIDRs = slices.Clone(j.AllowedPrivateCIDRs)
	slices.Sort(copy.AllowedPrivateCIDRs)
	raw, _ := json.Marshal(copy)
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}
func (j *JWTAuthConfig) BaseKey(subject string) string {
	if j != nil {
		for _, b := range j.Bindings {
			if b.Subject == subject {
				return b.KeyID
			}
		}
	}
	return ""
}

func (c *Config) ValidateJWTAuth() error {
	j := c.JWTAuth
	if j == nil {
		if c.Features["jwt_inference"] {
			return errors.New("jwt_inference requires jwt_auth boot trust")
		}
		return nil
	}
	if c.Features["jwt_inference"] && !c.Features["identity_management"] {
		return errors.New("jwt_inference requires identity management")
	}
	issuer, e := mcpEndpointURL(j.IssuerURL, j.AllowLoopbackHTTP)
	if e != nil || issuer == nil || j.Audience == "" || len(j.Audience) > 255 || strings.TrimSpace(j.Audience) != j.Audience || strings.ContainsAny(j.Audience, "\r\n\x00") {
		return errors.New("jwt_auth requires exact issuer and audience")
	}
	for _, p := range c.Admin.OIDCProviders {
		if j.Audience == p.ClientID {
			return errors.New("JWT inference audience must differ from named console OIDC client ID")
		}
	}
	if c.Admin.OIDC != nil && j.Audience == c.Admin.OIDC.ClientID {
		return errors.New("JWT inference audience must differ from console OIDC client ID")
	}
	if !validBootstrapInteger(jwtTTLDomain, j.MaxTTLSeconds) || !validBootstrapInteger(jwtSkewDomain, j.ClockSkewSeconds) {
		return errors.New("jwt_auth TTL must be 60–3600 seconds and clock skew 0–60 seconds")
	}
	if len(j.Algorithms) < 1 || len(j.Algorithms) > 2 {
		return errors.New("jwt_auth requires RS256 and/or ES256")
	}
	seen := map[string]bool{}
	for _, alg := range j.Algorithms {
		if alg != "RS256" && alg != "ES256" || seen[alg] {
			return errors.New("jwt_auth algorithms must be unique RS256/ES256")
		}
		seen[alg] = true
	}
	origins, e := validatePinnedNetwork(j.AllowedOrigins, j.AllowedPrivateCIDRs, j.AllowLoopbackHTTP)
	if e != nil {
		return errors.New("jwt_auth JWKS network trust is invalid")
	}
	endpoint, e := mcpEndpointURL(j.JWKSURL, j.AllowLoopbackHTTP)
	if e != nil || !origins[endpoint.Scheme+"://"+endpoint.Host] {
		return errors.New("jwt_auth requires a fixed JWKS URL in allowed origins")
	}
	if len(j.Bindings) > 1000 {
		return errors.New("jwt_auth bindings exceed 1000 entries")
	}
	subjects := map[string]bool{}
	for _, b := range j.Bindings {
		if !ValidJWTSubject(b.Subject) || b.KeyID == "" || len(b.KeyID) > 128 || strings.ContainsAny(b.KeyID, " \r\n\x00") || subjects[b.Subject] {
			return errors.New("jwt_auth bindings require unique subjects and explicit managed key IDs")
		}
		subjects[b.Subject] = true
	}
	return nil
}
