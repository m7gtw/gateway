package teamconsole

import (
	"testing"

	"github.com/m7gtw/gateway/internal/store"
)

func TestMembershipRoles(t *testing.T) {
	teams := []string{"a", "b"}
	if roles, ok := membershipRoles("team_admin", teams, []store.Membership{{TeamID: "a", Role: "admin"}, {TeamID: "b", Role: "member"}}); !ok || roles["a"] != "admin" || roles["b"] != "member" {
		t.Fatalf("valid roles refused: %v %v", roles, ok)
	}
	for name, memberships := range map[string][]store.Membership{
		"unlisted team":       {{TeamID: "c", Role: "member"}},
		"repeated team":       {{TeamID: "a", Role: "member"}, {TeamID: "a", Role: "member"}},
		"unknown role":        {{TeamID: "a", Role: "owner"}},
		"synchronized source": {{TeamID: "a", Role: "member", Source: "scim"}},
	} {
		if _, ok := membershipRoles("team_admin", teams, memberships); ok {
			t.Errorf("%s accepted", name)
		}
	}
	// admin narrows a team administrator; it never promotes another role.
	if _, ok := membershipRoles("user", teams, []store.Membership{{TeamID: "a", Role: "admin"}}); ok {
		t.Error("a membership admin was accepted for a plain user")
	}
}
