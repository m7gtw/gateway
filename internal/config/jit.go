package config

import (
	"errors"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// JITProvisioning creates a local console user on the first verified
// federated login of an allowlisted identity. The user always
// starts with the user role and no teams: the identity provider never grants
// a role or a membership. It stays pending until an administrator approves it
// unless require_approval is explicitly false.
type JITProvisioning struct {
	// RequireApproval is true when omitted.
	RequireApproval *bool `yaml:"require_approval,omitempty" json:"require_approval"`
	// AllowedEmailDomains admit a verified e-mail whose domain matches exactly.
	AllowedEmailDomains []string `yaml:"allowed_email_domains" json:"allowed_email_domains"`
	// AllowedGroups admit an identity that carries at least one of them.
	AllowedGroups []string `yaml:"allowed_groups" json:"allowed_groups"`
	// OIDCGroupsClaim names the ID-token claim with the groups (default groups).
	OIDCGroupsClaim string `yaml:"oidc_groups_claim" json:"oidc_groups_claim"`
	// SAMLEmailAttribute and SAMLGroupsAttribute name the assertion
	// attributes (defaults email and groups).
	SAMLEmailAttribute  string `yaml:"saml_email_attribute" json:"saml_email_attribute"`
	SAMLGroupsAttribute string `yaml:"saml_groups_attribute" json:"saml_groups_attribute"`
	// SAMLEmailVerifiedAttribute, when set, names an attribute whose single
	// value must be "true" for the SAML e-mail to count (empty: not required).
	SAMLEmailVerifiedAttribute string `yaml:"saml_email_verified_attribute" json:"saml_email_verified_attribute"`
	// MaxPending caps the users waiting for approval (default 1000), so an
	// allowlisted population cannot flood the user list; past it, a new first
	// login is refused until administrators decide.
	MaxPending int `yaml:"max_pending" json:"max_pending"`
}

const (
	DefaultJITOIDCGroupsClaim     = "groups"
	DefaultJITSAMLEmailAttribute  = "email"
	DefaultJITSAMLGroupsAttribute = "groups"
	DefaultJITMaxPending          = 1000
)

var jitDomain = lazyregexp.New(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
var samlAttributeName = lazyregexp.New(`^[A-Za-z0-9_:./-]{1,256}$`)

// CloneJIT copies the policy so a snapshot never shares its lists.
func CloneJIT(j *JITProvisioning) *JITProvisioning {
	if j == nil {
		return nil
	}
	out := *j
	if j.RequireApproval != nil {
		approval := *j.RequireApproval
		out.RequireApproval = &approval
	}
	out.AllowedEmailDomains = append([]string(nil), j.AllowedEmailDomains...)
	out.AllowedGroups = append([]string(nil), j.AllowedGroups...)
	return &out
}

// Effective fills the defaults; the receiver is never changed.
func (j JITProvisioning) Effective() JITProvisioning {
	if j.RequireApproval == nil {
		approval := true
		j.RequireApproval = &approval
	}
	if j.OIDCGroupsClaim == "" {
		j.OIDCGroupsClaim = DefaultJITOIDCGroupsClaim
	}
	if j.SAMLEmailAttribute == "" {
		j.SAMLEmailAttribute = DefaultJITSAMLEmailAttribute
	}
	if j.SAMLGroupsAttribute == "" {
		j.SAMLGroupsAttribute = DefaultJITSAMLGroupsAttribute
	}
	if j.MaxPending == 0 {
		j.MaxPending = DefaultJITMaxPending
	}
	j.AllowedEmailDomains = append([]string(nil), j.AllowedEmailDomains...)
	j.AllowedGroups = append([]string(nil), j.AllowedGroups...)
	return j
}

// Admits reports whether a verified identity is on the allowlist: its
// verified e-mail domain, or one of its groups. An empty e-mail means none
// was verified.
func (j JITProvisioning) Admits(verifiedEmail string, groups []string) bool {
	if at := strings.LastIndexByte(verifiedEmail, '@'); at > 0 && at < len(verifiedEmail)-1 && asciiDomain(verifiedEmail[at+1:]) {
		domain := strings.ToLower(verifiedEmail[at+1:])
		for _, allowed := range j.AllowedEmailDomains {
			if domain == allowed {
				return true
			}
		}
	}
	for _, group := range groups {
		for _, allowed := range j.AllowedGroups {
			if group == allowed {
				return true
			}
		}
	}
	return false
}

// asciiDomain refuses non-ASCII domains before case folding: Unicode
// lowering maps characters such as the Kelvin sign onto ASCII letters.
func asciiDomain(domain string) bool {
	for i := 0; i < len(domain); i++ {
		b := domain[i]
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '.' || b == '-') {
			return false
		}
	}
	return true
}

func (c *Config) ValidateJIT() error {
	j := c.Admin.JIT
	if j != nil {
		if j.MaxPending < 0 || j.MaxPending > 100000 {
			return errors.New("admin.jit.max_pending must be 1-100000 (0 or omitted is 1000)")
		}
		if len(j.AllowedEmailDomains) > 50 || len(j.AllowedGroups) > 50 {
			return errors.New("admin.jit allows at most 50 e-mail domains and 50 groups")
		}
		seen := map[string]bool{}
		for _, domain := range j.AllowedEmailDomains {
			if len(domain) > 253 || !jitDomain.MatchString(domain) || seen["d:"+domain] {
				return errors.New("admin.jit.allowed_email_domains must be unique lowercase DNS names")
			}
			seen["d:"+domain] = true
		}
		for _, group := range j.AllowedGroups {
			if !ValidOIDCGroupName(group) || seen["g:"+group] {
				return errors.New("admin.jit.allowed_groups must be unique nonempty UTF-8 strings up to 256 bytes without controls")
			}
			seen["g:"+group] = true
		}
		e := j.Effective()
		if !oidcGroupClaimName.MatchString(e.OIDCGroupsClaim) {
			return errors.New("admin.jit.oidc_groups_claim must be a top-level claim name")
		}
		for _, reserved := range []string{"iss", "sub", "aud", "exp", "nbf", "iat", "nonce", "azp", "sid", "auth_time", "acr", "amr", "email", "email_verified", "preferred_username", "roles", "realm_access", "resource_access"} {
			if e.OIDCGroupsClaim == reserved {
				return errors.New("admin.jit.oidc_groups_claim cannot reuse identity, role or protocol claims")
			}
		}
		verified := e.SAMLEmailVerifiedAttribute
		if !samlAttributeName.MatchString(e.SAMLEmailAttribute) || !samlAttributeName.MatchString(e.SAMLGroupsAttribute) || e.SAMLEmailAttribute == e.SAMLGroupsAttribute || verified != "" && (!samlAttributeName.MatchString(verified) || verified == e.SAMLEmailAttribute || verified == e.SAMLGroupsAttribute) {
			return errors.New("admin.jit SAML attribute names must be distinct names of up to 256 characters")
		}
	}
	if !c.Features["federated_jit"] {
		return nil
	}
	// Every JIT user has the user role, which reaches the console only through
	// team-scoped access.
	if !c.Features["console_users"] || !c.Features["granular_rbac"] || !c.Features["team_scoped_console"] || !c.Features["oidc_login"] && !c.Features["saml_login"] {
		return errors.New("federated_jit requires console_users, granular_rbac, team_scoped_console and oidc_login or saml_login")
	}
	if j == nil || len(j.AllowedEmailDomains)+len(j.AllowedGroups) == 0 {
		return errors.New("federated_jit requires admin.jit with at least one allowed e-mail domain or group")
	}
	if c.Features["oidc_login"] && c.Admin.OIDC != nil && len(c.Admin.OIDC.IssuerURL) > 2048 {
		return errors.New("federated_jit requires an OIDC issuer of at most 2048 bytes")
	}
	if Secret(c.Storage.DatabaseURLEnv) == "" {
		return c.Storage.DatabaseRequired()
	}
	return nil
}
