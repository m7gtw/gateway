package config

import (
	"errors"
	"slices"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// The scopes an OIDC provider's sign-in asks for (admin.oidc.scopes,
// admin.oidc_providers[].scopes). Some identity providers put a claim in
// the ID token only when its scope was asked for: Dex sends groups only for
// the groups scope, so without a configurable list idp_team_sync and
// group_policy could never see them. A scope is a request to the provider,
// never a grant here: claims still never give a local role.
const (
	// MaxOIDCScopes bounds the list: the authorize URL carries it, and real
	// deployments ask for a handful.
	MaxOIDCScopes = 16
	// OIDCScopeMaxBytes bounds one scope.
	OIDCScopeMaxBytes = 64
)

// oidcScopeToken is RFC 6749 section 3.3's scope-token:
// 1*( %x21 / %x23-5B / %x5D-7E ), so a scope can never carry a space, a
// quote or a backslash into the space-separated scope parameter.
var oidcScopeToken = lazyregexp.New(`^[\x21\x23-\x5B\x5D-\x7E]{1,64}$`)

// ValidateOIDCScopes checks a configured scope list. Empty keeps the
// gateway's default request; a list is the whole request and must name
// openid, without which the provider answers OAuth, not OpenID Connect, and
// issues no ID token. Duplicates are refused rather than folded, so the
// stored list is exactly what is sent.
func ValidateOIDCScopes(scopes []string) error {
	if len(scopes) == 0 {
		return nil
	}
	if len(scopes) > MaxOIDCScopes {
		return errors.New("OIDC scopes allow at most 16 entries")
	}
	seen := map[string]bool{}
	for _, s := range scopes {
		if !oidcScopeToken.MatchString(s) {
			return errors.New("an OIDC scope is 1–64 RFC 6749 scope-token characters (printable ASCII without space, \" or \\)")
		}
		if seen[s] {
			return errors.New("OIDC scopes must be unique")
		}
		seen[s] = true
	}
	if !seen["openid"] {
		return errors.New("OIDC scopes must include openid")
	}
	return nil
}

// RequestedScopes is what the provider's sign-in asks for: the configured
// list, else openid alone, as every release before the setting asked.
func (o OIDC) RequestedScopes() []string {
	if len(o.Scopes) > 0 {
		return slices.Clone(o.Scopes)
	}
	return []string{"openid"}
}
