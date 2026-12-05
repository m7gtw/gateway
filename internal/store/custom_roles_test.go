package store

import (
	"context"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"testing"
)

func TestCustomRoleLiveProofNoFallback(t *testing.T) {
	base := config.CustomRolesConfig{Bindings: []config.CustomRoleBinding{{UserID: "user", RoleID: "rotator"}}}
	role := config.CustomRole{ID: "rotator", Name: "Rotator", BaseRole: "team_admin", Permissions: []string{"keys:rotate"}}
	raw, _ := json.Marshal(role)
	ctx := WithCustomRoleContext(context.Background(), base, true)
	d := customRoleUserData{id: role.ID, body: raw, fingerprint: base.Fingerprint(), oldBinding: role.ID, declaredRaw: []byte(`"rotator"`)}
	u := &ConsoleUser{ID: "user", Role: "team_admin"}
	applyCustomRoleUser(ctx, u, d)
	if !u.CustomRoleValid || u.CustomRoleID != role.ID || len(u.CustomPermissions) != 1 {
		t.Fatal("valid proof")
	}
	off := false
	d.enabled = &off
	u = &ConsoleUser{ID: "user", Role: "team_admin"}
	applyCustomRoleUser(ctx, u, d)
	if u.CustomRoleID == "" || u.CustomRoleValid {
		t.Fatal("OFF restoredbuiltin")
	}
	d.enabled = nil
	d.id = ""
	d.fingerprint = "old-base"
	u = &ConsoleUser{ID: "user", Role: "team_admin"}
	applyCustomRoleUser(ctx, u, d)
	if u.CustomRoleID == "" || u.CustomRoleValid {
		t.Fatal("YAML removal/mask drift restoredbuiltin")
	}
	d.id = role.ID
	d.fingerprint = base.Fingerprint()
	u = &ConsoleUser{ID: "user", Role: "viewer"}
	applyCustomRoleUser(ctx, u, d)
	if u.CustomRoleValid {
		t.Fatal("base mismatch")
	}
	u = &ConsoleUser{ID: "user", Role: "team_admin"}
	applyCustomRoleUser(context.Background(), u, d)
	if u.CustomRoleValid {
		t.Fatal("unknowncontext granted")
	}
}

func TestCustomRoleMalformedDeclaredBindingIsNotClearingMask(t *testing.T) {
	base := config.CustomRolesConfig{Bindings: []config.CustomRoleBinding{{UserID: "user", RoleID: "rotator"}}}
	ctx := WithCustomRoleContext(context.Background(), base, true)
	for _, raw := range []string{"null", "{}", "[]", "false", `"other-role"`, ""} {
		u := &ConsoleUser{ID: "user", Role: "team_admin"}
		applyCustomRoleUser(ctx, u, customRoleUserData{fingerprint: base.Fingerprint(), declaredRaw: []byte(raw)})
		if u.CustomRoleID == "" || u.CustomRoleValid {
			t.Fatal("malformed declaration became builtin", raw)
		}
	}
	u := &ConsoleUser{ID: "user", Role: "team_admin"}
	applyCustomRoleUser(ctx, u, customRoleUserData{fingerprint: base.Fingerprint(), oldBinding: "rotator", declaredRaw: []byte(`"rotator"`)})
	if u.CustomRoleID != "" || !u.CustomRoleValid {
		t.Fatal("legitimate console NULL clearing mask denied")
	}
	if !keyActivationPolicyError(ErrCustomRoleDenied) || keyActivationErrorCode(ErrCustomRoleDenied) != "custom_role_denied" {
		t.Fatal("withdrawn actor capability must terminally block activation")
	}
}
