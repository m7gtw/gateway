package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCustomRolesFiniteCatalogAndClone(t *testing.T) {
	for _, p := range CustomRolePermissionCatalog() {
		for _, base := range p.BaseRoles {
			if !CustomRolePermissionAllowed(base, p.ID) {
				t.Fatal("catalog disagrees")
			}
		}
		if p.ID == "keys:manage" || p.ID == "content:read" || strings.Contains(p.ID, "*") || strings.HasSuffix(p.ID, ":manage") {
			t.Fatal("unqualified authority")
		}
	}
	r := CustomRole{ID: "key-rotator", Name: "Rotator", BaseRole: "team_admin", Permissions: []string{"keys:read", "keys:rotate", "session:read"}}
	if r.Validate() != nil {
		t.Fatal("qualifiedrole rejected")
	}
	base := CustomRolesConfig{Roles: []CustomRole{r}, Bindings: []CustomRoleBinding{{UserID: "usr_" + strings.Repeat("a", 32), RoleID: r.ID}}}
	a := base.Fingerprint()
	clone := CloneCustomRoles(base)
	clone.Roles[0].Permissions[0] = "keys:create"
	if base.Roles[0].Permissions[0] != "keys:read" || a == clone.Fingerprint() {
		t.Fatal("clone or fingerprint")
	}
	reordered := CloneCustomRoles(base)
	reordered.Roles[0].Permissions = []string{"session:read", "keys:rotate", "keys:read"}
	if a != reordered.Fingerprint() {
		t.Fatal("semantic fingerprint drift")
	}
	for _, p := range []string{"keys:manage", "providers:manage", "content:read", "route:*"} {
		bad := r
		bad.Permissions = []string{p}
		if bad.Validate() == nil {
			t.Fatal("unqualified grant", p)
		}
	}
	r.BaseRole = "admin"
	if r.Validate() == nil {
		t.Fatal("custom admin")
	}
}
func TestCustomRolesStrictInputAndPresence(t *testing.T) {
	for _, raw := range []string{`{"id":"rotator","name":"Rotator","base_role":"team_admin","permissions":["keys:rotate"],"disabled":null}`, `{"id":"rotator","name":"Rotator","base_role":"team_admin","permissions":[null]}`, `{"id":"rotator","name":"Rotator","base_role":"team_admin","permissions":[],"permissions":[]}`, `{"id":"rotator","name":"Rotator","base_role":"team_admin","permissions":["keys:rotate"],"Disabled":false}`} {
		var r CustomRole
		if json.Unmarshal([]byte(raw), &r) == nil {
			t.Fatal("invalidrole accepted")
		}
	}
	for _, raw := range []string{"version: 1\ncustom_roles: null\n", `{"version":1,"custom_roles":null}`, "version: 1\ncustom_roles:\n roles:\n - id: rotator\n   name: Rotator\n   base_role: team_admin\n   permissions: []\n   disabled: null\n", "version: 1\ncustom_roles:\n roles:\n - id: rotator\n   name: 123\n   base_role: team_admin\n   permissions: []\n"} {
		if _, e := decodeConfig([]byte(raw), true); e == nil {
			t.Fatal("invalidYAML accepted")
		}
	}
	c, e := decodeConfig([]byte("version: 1\ncustom_roles:\n roles:\n - id: rotator\n   name: Rotator\n   base_role: team_admin\n   permissions: [keys:read, keys:rotate]\n bindings: []\n"), true)
	if e != nil || len(c.CustomRoles.Roles) != 1 {
		t.Fatal("validYAML rejected", e)
	}
}
