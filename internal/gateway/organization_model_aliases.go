package gateway

import (
	"context"
	"github.com/m7gtw/gateway/internal/eehooks"
	"net/http"

	"github.com/m7gtw/gateway/internal/config"
)

// Organization model aliases (organization_model_aliases). A key of
// an organization's team resolves the organization's aliases first, then
// the gateway-wide ones. They are read with the organization ceiling on
// every request (one query), joined to a copy of the published
// configuration as alias_of entries, and so served exactly as gateway
// aliases: same targets, policies, prices and recorded requested_model.

// keyOrganization is what a request read of its key's organization: the ID,
// and its model ceiling.
type keyOrganization struct {
	read         bool
	organization string
	models       []string
	restricted   bool
}

// teamOrganizationAliasReader also reads the organization's enabled model
// aliases in the same query.
type teamOrganizationAliasReader interface {
	TeamOrganizationCeilingAliases(ctx context.Context, teamID string) (string, []string, bool, []config.OrganizationModelAlias, error)
}

// organizationRead reports whether a request of the team's keys reads an
// organization at all: with organizations on, for a key that has a team.
func organizationRead(c *config.Config, team string) bool {
	return c.Features["organizations"] && team != ""
}

// stampedOrganization is the organization a request of the team's keys is
// stamped with (usageState.organization), read as readKeyOrganization reads
// it, for a caller outside the request path that must derive what the
// request path derived: the purge of a cache group.
func (s *Server) stampedOrganization(ctx context.Context, team string) (string, error) {
	if team == "" {
		return "", nil
	}
	reader, ok := s.identityRepository().(teamOrganizationReader)
	if !ok {
		// Another adapter names no organization on the request path either.
		return "", nil
	}
	organization, _, _, err := reader.TeamOrganizationCeiling(ctx, team)
	return organization, err
}

// readKeyOrganization reads the organization of the key's team and, with
// organization_model_aliases on, binds the request to the configuration
// that holds its aliases.
func (s *Server) readKeyOrganization(w http.ResponseWriter, r *http.Request, k *config.Key) (keyOrganization, bool) {
	c := s.current(r)
	enforce := organizationRead(c, k.Team)
	if !enforce {
		if k.OrganizationID != "" || k.Team == "" {
			return keyOrganization{read: k.OrganizationID != "", organization: k.OrganizationID}, true
		}
		if _, ok := s.identityRepository().(teamOrganizationReader); !ok {
			return keyOrganization{}, true
		}
		ctx, cancel := s.admissionContext(r.Context())
		defer cancel()
		organization, err := s.stampedOrganization(ctx, k.Team)
		if err != nil {
			s.failAs(w, r, "organization_lookup_failed", 503, "organization_unavailable", "Organization storage unavailable", err)
			return keyOrganization{}, false
		}
		return keyOrganization{read: true, organization: organization}, true
	}
	if s.identityRepository() == nil {
		s.fail(w, r, 503, "organization_unavailable", "Organization storage unavailable", errNoStorage)
		return keyOrganization{}, false
	}
	ctx, cancel := s.admissionContext(r.Context())
	defer cancel()
	out := keyOrganization{read: true}
	var aliases []config.OrganizationModelAlias
	var err error
	// The PostgreSQL store also names the organization, from the same row,
	// for the request event; another adapter leaves it out.
	if reader, ok := s.identityRepository().(teamOrganizationAliasReader); ok && c.OrganizationModelAliasesActive() {
		out.organization, out.models, out.restricted, aliases, err = reader.TeamOrganizationCeilingAliases(ctx, k.Team)
	} else if withID, ok := s.identityRepository().(teamOrganizationReader); ok {
		out.organization, out.models, out.restricted, err = withID.TeamOrganizationCeiling(ctx, k.Team)
	} else {
		out.models, out.restricted, err = s.identityRepository().OrganizationCeiling(ctx, k.Team)
	}
	if err != nil {
		s.failAs(w, r, "organization_lookup_failed", 503, "organization_unavailable", "Organization storage unavailable", err)
		return keyOrganization{}, false
	}
	// The aliases are an Enterprise module (ee/orgmodelaliases).
	if len(aliases) > 0 && out.organization != "" && eehooks.OrganizationAliasConfig != nil {
		// A second caller in the same request derives from the snapshot again.
		if derived := eehooks.OrganizationAliasConfig(c.Snapshot(), out.organization, aliases); derived != c.Snapshot() {
			*r = *r.WithContext(context.WithValue(r.Context(), configContextKey{}, derived))
		}
	}
	return out, true
}
