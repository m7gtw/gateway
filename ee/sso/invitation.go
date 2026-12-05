package sso

import (
	"context"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/russellhaering/gosaml2/types"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
)

// syncLoginTeams reconciles the idp: memberships of a user signing in;
// the mapping and the sync live in ee/scim, and a build without it
// syncs nothing.
func syncLoginTeams(h eehooks.SSOHost, ctx context.Context, c *config.Config, userID, origin string, groups func(config.IdPTeamSync) []string, requestID string) error {
	if eehooks.SyncLoginTeams == nil {
		return nil
	}
	return eehooks.SyncLoginTeams(h, ctx, c, userID, origin, groups, requestID)
}

// oidcInvitationEmail returns the verified e-mail and whether the ID token
// carried an e-mail claim at all.
func oidcInvitationEmail(id *oidc.IDToken) (string, bool) {
	var claims map[string]any
	if id.Claims(&claims) != nil {
		return "", true
	}
	raw, present := claims["email"]
	email, _ := oidcJITClaims(id, config.DefaultJITOIDCGroupsClaim)
	return email, present && raw != nil && raw != ""
}

// samlInvitationEmail returns the usable e-mail and whether the assertion
// carried the e-mail attribute at all.
func samlInvitationEmail(statement *types.AttributeStatement, j config.JITProvisioning) (string, bool) {
	email, _ := samlJITClaims(statement, j.SAMLEmailAttribute, j.SAMLGroupsAttribute, j.SAMLEmailVerifiedAttribute)
	if statement == nil {
		return email, false
	}
	for _, a := range statement.Attributes {
		if a.Name == j.SAMLEmailAttribute && len(a.Values) > 0 {
			return email, true
		}
	}
	return email, false
}
