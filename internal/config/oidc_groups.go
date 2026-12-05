package config

import (
	"errors"
	"slices"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// OIDCGroupPolicy is an additional sign-in restriction, never a role or membership source.
type OIDCGroupPolicy struct {
	Claim          string   `yaml:"claim" json:"claim"`
	Match          string   `yaml:"match" json:"match"`
	RequiredGroups []string `yaml:"required_groups" json:"required_groups"`
}

var oidcGroupClaimName = lazyregexp.New(`^[A-Za-z_][A-Za-z0-9_.-]{0,63}$`)

func ValidOIDCGroupName(value string) bool {
	if len(value) == 0 || len(value) > 256 || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
func CloneOIDCGroupPolicy(p *OIDCGroupPolicy) *OIDCGroupPolicy {
	if p == nil {
		return nil
	}
	copy := *p
	copy.RequiredGroups = append([]string(nil), p.RequiredGroups...)
	return &copy
}
func ValidateOIDCGroupPolicy(p *OIDCGroupPolicy) error {
	if p == nil {
		return errors.New("OIDC group policy is required")
	}
	if !oidcGroupClaimName.MatchString(p.Claim) || !slices.Contains(oidcGroupMatchDomain, p.Match) || len(p.RequiredGroups) < 1 || len(p.RequiredGroups) > 20 {
		return errors.New("OIDC group policy requires an exact claim, any/all and 1..20 groups")
	}
	for _, reserved := range []string{"iss", "sub", "aud", "exp", "nbf", "iat", "nonce", "azp", "sid", "auth_time", "acr", "amr", "email", "email_verified", "preferred_username", "roles", "realm_access", "resource_access"} {
		if p.Claim == reserved {
			return errors.New("OIDC group claim cannot reuse identity, role or protocol claims")
		}
	}
	seen := map[string]bool{}
	for _, group := range p.RequiredGroups {
		if !ValidOIDCGroupName(group) || seen[group] {
			return errors.New("OIDC group names must be unique nonempty UTF-8 strings up to 256 bytes without controls")
		}
		seen[group] = true
	}
	return nil
}
func (c *Config) ValidateOIDCGroups() error {
	var p *OIDCGroupPolicy
	if c.Admin.OIDC != nil {
		p = c.Admin.OIDC.GroupPolicy
	}
	if p != nil {
		if err := ValidateOIDCGroupPolicy(p); err != nil {
			return err
		}
	}
	if !c.Features["oidc_group_policy"] {
		return nil
	}
	if c.Admin.OIDC == nil && len(c.Admin.OIDCProviders) > 0 {
		if !c.Features["oidc_login"] {
			return errors.New("oidc_group_policy requires oidc_login")
		}
		return nil
	}
	if !c.Features["oidc_login"] || c.Admin.OIDC == nil || c.Admin.OIDC.SessionEpoch == "" {
		return errors.New("oidc_group_policy requires oidc_login and an explicit session_epoch")
	}
	return ValidateOIDCGroupPolicy(p)
}
