package store

import (
	"context"
	"errors"
	"testing"

	"github.com/m7gtw/gateway/internal/controlrepo"
	"github.com/m7gtw/gateway/internal/identityrepo"
)

func TestIdentityContractAliasesPreserveAuthorityAndContext(t *testing.T) {
	if ErrIdentityNotFound != identityrepo.ErrIdentityNotFound || ErrConflict != identityrepo.ErrConflict || ErrConflict != controlrepo.ErrConflict {
		t.Fatal("shared identity errors lost their identity")
	}
	if !errors.Is(ErrActionNotDelegated, ErrTeamForbidden) || !errors.Is(identityrepo.ErrActionNotDelegated, controlrepo.ErrTeamForbidden) {
		t.Fatal("delegation denial no longer unwraps to team denial")
	}
	root := context.Background()
	if membershipRolesEnabled(root) || identityrepo.MembershipRolesEnabled(root) {
		t.Fatal("roles enabled without context grant")
	}
	if !membershipRolesEnabled(identityrepo.WithMembershipRoles(root)) || !identityrepo.MembershipRolesEnabled(WithMembershipRoles(root)) {
		t.Fatal("engine and neutral membership contexts do not interoperate")
	}
	user := ConsoleUser{TeamIDs: []string{"first", "second"}}
	user.FillMemberships("team_admin", map[string]string{"second": "member"})
	if len(user.Memberships) != 2 || user.Memberships[0].Role != "admin" || user.Memberships[1].Role != "member" || len(user.AdminTeamIDs) != 1 || user.AdminTeamIDs[0] != "first" {
		t.Fatal("explicit per-team role did not override the legacy team-admin role")
	}
	user.TeamIDs = []string{"second"}
	user.FillMemberships("user", nil)
	if len(user.AdminTeamIDs) != 0 || len(user.Memberships) != 1 || user.Memberships[0].Role != "member" {
		t.Fatal("refill retained stale elevated membership")
	}
}
