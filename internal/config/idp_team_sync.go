package config

import (
	"errors"
	"slices"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// IdPTeamSync maps exact identity-provider group IDs to existing teams
// (idp_team_sync). It grants team membership only, with the member
// role: it never creates a team and never grants a console role. Each
// membership it writes is tagged idp:<group>; a sync adds and removes only
// those, never manual memberships.
type IdPTeamSync struct {
	// Source is login (default: OIDC claims and SAML attributes at each
	// console sign-in) or scim (SCIM group membership updates).
	Source string `yaml:"source" json:"source"`
	// OIDCGroupsClaim and SAMLGroupsAttribute name where the groups are
	// (default groups).
	OIDCGroupsClaim     string           `yaml:"oidc_groups_claim" json:"oidc_groups_claim"`
	SAMLGroupsAttribute string           `yaml:"saml_groups_attribute" json:"saml_groups_attribute"`
	Mappings            []IdPTeamMapping `yaml:"mappings" json:"mappings"`
}

// IdPTeamMapping is one exact group to one existing team.
type IdPTeamMapping struct {
	Group string `yaml:"group" json:"group"`
	Team  string `yaml:"team" json:"team"`
}

const MaxIdPTeamMappings = 200

var idpTeamID = lazyregexp.New(`^[A-Za-z0-9_.:-]{1,128}$`)

// CloneIdPTeamSync copies the block so snapshots never share its list.
func CloneIdPTeamSync(s *IdPTeamSync) *IdPTeamSync {
	if s == nil {
		return nil
	}
	out := *s
	out.Mappings = slices.Clone(s.Mappings)
	return &out
}

// Effective fills the defaults; the receiver is never changed.
func (s IdPTeamSync) Effective() IdPTeamSync {
	if s.Source == "" {
		s.Source = "login"
	}
	if s.OIDCGroupsClaim == "" {
		s.OIDCGroupsClaim = DefaultJITOIDCGroupsClaim
	}
	if s.SAMLGroupsAttribute == "" {
		s.SAMLGroupsAttribute = DefaultJITSAMLGroupsAttribute
	}
	s.Mappings = slices.Clone(s.Mappings)
	return s
}

// Validate checks the shape; whether each team exists is checked when the
// console saves a mapping and, for YAML, at every sync (an unknown team is
// skipped).
func (s IdPTeamSync) Validate() error {
	e := s.Effective()
	if e.Source != "login" && e.Source != "scim" {
		return errors.New("idp_team_sync.source must be login or scim")
	}
	if !oidcGroupClaimName.MatchString(e.OIDCGroupsClaim) {
		return errors.New("idp_team_sync.oidc_groups_claim must be a top-level claim name")
	}
	for _, reserved := range []string{"iss", "sub", "aud", "exp", "nbf", "iat", "nonce", "azp", "sid", "auth_time", "acr", "amr", "email", "email_verified"} {
		if e.OIDCGroupsClaim == reserved {
			return errors.New("idp_team_sync.oidc_groups_claim cannot reuse identity or protocol claims")
		}
	}
	if !samlAttributeName.MatchString(e.SAMLGroupsAttribute) {
		return errors.New("idp_team_sync.saml_groups_attribute must be an attribute name of up to 256 characters")
	}
	if len(e.Mappings) > MaxIdPTeamMappings {
		return errors.New("idp_team_sync allows at most 200 mappings")
	}
	seen := map[IdPTeamMapping]bool{}
	for _, m := range e.Mappings {
		if !ValidOIDCGroupName(m.Group) {
			return errors.New("idp_team_sync.mappings[].group must be a nonempty UTF-8 string up to 256 bytes without controls")
		}
		if !idpTeamID.MatchString(m.Team) {
			return errors.New("idp_team_sync.mappings[].team must be a team ID")
		}
		if seen[m] {
			return errors.New("idp_team_sync.mappings must not repeat a group and team pair")
		}
		seen[m] = true
	}
	return nil
}

func (c *Config) validateIdPTeamSync() error {
	if s := c.Admin.IdPTeamSync; s != nil {
		if err := s.Validate(); err != nil {
			return err
		}
	}
	if !c.Features["idp_team_sync"] {
		return nil
	}
	if !c.Features["console_users"] || !c.Features["team_management"] || !c.Features["team_scoped_console"] {
		return errors.New("idp_team_sync requires console_users, team_management and team_scoped_console")
	}
	if !c.Features["oidc_login"] && !c.Features["saml_login"] && !c.Features["scim_groups"] {
		return errors.New("idp_team_sync requires oidc_login, saml_login or scim_groups")
	}
	if Secret(c.Storage.DatabaseURLEnv) == "" {
		return c.Storage.DatabaseRequired()
	}
	return nil
}
