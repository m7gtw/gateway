package sso

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/m7gtw/gateway/internal/config"
)

// Preserve legacy session fingerprints when disabled. Active policy is part of
// every flow/runtime/cookie/federated-session fingerprint, including its flag.
func oidcConfigFingerprint(c *config.Config) string {
	base := oidcFingerprint(c.Admin.OIDC)
	// The requested scopes are part of the client: asking for e-mail (JIT)
	// is a new configuration, like a group policy.
	if scopes := oidcScopes(c); len(scopes) > 1 {
		raw, _ := json.Marshal([]any{base, "oidc_scopes/v1", scopes})
		digest := sha256.Sum256(raw)
		base = hex.EncodeToString(digest[:16])
	}
	if !c.Features["oidc_group_policy"] {
		return base
	}
	var policy *config.OIDCGroupPolicy
	if c.Admin.OIDC != nil {
		policy = c.Admin.OIDC.GroupPolicy
	}
	raw, _ := json.Marshal([]any{base, "oidc_group_policy/v1", policy})
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:16])
}

// oidcScopes is admin.oidc.scopes (openid when unset), plus email when JIT
// provisioning admits by e-mail domain and the list lacks it: providers such
// as Google send the e-mail only for that scope.
func oidcScopes(c *config.Config) []string {
	scopes := []string{oidc.ScopeOpenID}
	if c.Admin.OIDC != nil {
		scopes = c.Admin.OIDC.RequestedScopes()
	}
	if c.Features["federated_jit"] && c.Admin.JIT != nil && len(c.Admin.JIT.AllowedEmailDomains) > 0 && !slices.Contains(scopes, "email") {
		scopes = append(scopes, "email")
	}
	return scopes
}

// id is produced by the existing cryptographic ID-token verifier, after issuer,
// audience and nonce checks. This function cannot provision or elevate anyone.
func verifyOIDCGroupAssertion(id *oidc.IDToken, policy *config.OIDCGroupPolicy) error {
	denied := errors.New("identity does not satisfy the configured group policy")
	if id == nil || config.ValidateOIDCGroupPolicy(policy) != nil {
		return denied
	}
	var raw json.RawMessage
	if id.Claims(&raw) != nil {
		return denied
	}
	claims, err := oidcStrictObject(raw)
	if err != nil {
		return denied
	}
	values, ok := claims[policy.Claim].([]any)
	if !ok || len(values) > 128 {
		return denied
	}
	actual := map[string]bool{}
	for _, value := range values {
		group, ok := value.(string)
		if !ok || !config.ValidOIDCGroupName(group) || actual[group] {
			return denied
		}
		actual[group] = true
	}
	matches := 0
	for _, required := range policy.RequiredGroups {
		if actual[required] {
			matches++
		}
	}
	if policy.Match == "any" && matches > 0 || policy.Match == "all" && matches == len(policy.RequiredGroups) {
		return nil
	}
	return denied
}

// oidcGroupsFromToken reads the groups claim of an ID token that
// verifyOIDCSubject has already verified. A malformed claim counts as no
// groups, which can only remove synced memberships.
func oidcGroupsFromToken(raw, claim string) []string {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return nil
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil
	}
	var claims map[string]any
	if json.Unmarshal(payload, &claims) != nil {
		return nil
	}
	list, ok := claims[claim].([]any)
	if !ok || len(list) > 128 {
		return nil
	}
	groups := make([]string, 0, len(list))
	for _, item := range list {
		g, ok := item.(string)
		if !ok || !config.ValidOIDCGroupName(g) {
			return nil
		}
		groups = append(groups, g)
	}
	return groups
}
