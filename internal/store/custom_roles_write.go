package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

type customRoleManagementKey struct{}

func WithCustomRoleManagement(ctx context.Context, baseEnabled bool) context.Context {
	return context.WithValue(ctx, customRoleManagementKey{}, baseEnabled)
}
func customRoleMutationLock(ctx context.Context, tx pgx.Tx, expected int64) (int64, error) {
	if e := keySecurityAdmin(ctx, tx); e != nil {
		return 0, e
	}
	var version int64
	if e := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); e != nil {
		return 0, e
	}
	if expected != version {
		return version, ErrConflict
	}
	baseEnabled, _ := ctx.Value(customRoleManagementKey{}).(bool)
	var enabled bool
	if e := tx.QueryRow(ctx, `SELECT COALESCE((SELECT enabled FROM gateway_feature_overrides WHERE id='custom_roles_management'),$1::boolean)`, baseEnabled).Scan(&enabled); e != nil {
		return version, e
	}
	if !enabled {
		return version, ErrCustomRolesManagementDisabled
	}
	if e := checkEntitlementGrant(ctx, tx, nil, []string{"custom_roles", "custom_roles_management"}); e != nil {
		return version, e
	}
	return version, nil
}
func customRoleMutationBase(ctx context.Context, tx pgx.Tx) (adoptedCustomRoleBase, error) {
	base, fp, _, e := customRoleState(ctx, tx)
	if e != nil {
		return base, e
	}
	v, ok := ctx.Value(customRoleContextKey{}).(customRoleContext)
	if !ok || fp != v.fingerprint {
		return base, ErrCustomRoleUnavailable
	}
	return base, nil
}
func customRoleMutationFinish(ctx context.Context, tx pgx.Tx, version int64, action, target, request string) (int64, error) {
	version++
	if _, e := tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); e != nil {
		return 0, e
	}
	if _, e := tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version)VALUES($1,$2,$3,$4,$5)`, action, target, auditActor(ctx), request, version); e != nil {
		return 0, e
	}
	return version, tx.Commit(ctx)
}
func (s *Store) UpsertCustomRole(ctx context.Context, role config.CustomRole, expected int64, request string) (int64, error) {
	if role.Validate() != nil {
		return 0, ErrCustomRoleInvalid
	}
	role = config.CloneCustomRole(role)
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return 0, e
	}
	defer tx.Rollback(ctx)
	version, e := customRoleMutationLock(ctx, tx, expected)
	if e != nil {
		return version, e
	}
	base, e := customRoleMutationBase(ctx, tx)
	if e != nil {
		return version, e
	}
	if e = validateCustomRoleCatalog(ctx, tx, base, &role, nil); e != nil {
		return version, e
	}
	raw, _ := json.Marshal(role)
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_custom_role_overrides(id,body)VALUES($1,$2)ON CONFLICT(id)DO UPDATE SET body=EXCLUDED.body`, role.ID, raw); e != nil {
		return version, e
	}
	return customRoleMutationFinish(ctx, tx, version, "custom_role.set", role.ID, request)
}
func (s *Store) DeleteCustomRoleOverride(ctx context.Context, id string, expected int64, request string) (int64, error) {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return 0, e
	}
	defer tx.Rollback(ctx)
	version, e := customRoleMutationLock(ctx, tx, expected)
	if e != nil {
		return version, e
	}
	base, e := customRoleMutationBase(ctx, tx)
	if e != nil {
		return version, e
	}
	var previous config.CustomRole
	var raw []byte
	if e = tx.QueryRow(ctx, `DELETE FROM gateway_custom_role_overrides WHERE id=$1 RETURNING body`, id).Scan(&raw); errors.Is(e, pgx.ErrNoRows) {
		return version, ErrIdentityNotFound
	} else if e != nil {
		return version, e
	}
	if json.Unmarshal(raw, &previous) != nil {
		return version, ErrCustomRoleInvalid
	}
	if restored, ok := base.Roles[id]; ok && restored.BaseRole != previous.BaseRole {
		return version, ErrCustomRoleInvalid
	}
	if e = validateCustomRoleCatalog(ctx, tx, base, nil, nil); e != nil {
		return version, ErrCustomRoleReferenced
	}
	return customRoleMutationFinish(ctx, tx, version, "custom_role.revert", id, request)
}
func (s *Store) SetUserCustomRole(ctx context.Context, user string, roleID *string, expectedUser, expectedControl int64, request string) (CustomRoleBindingView, error) {
	return s.writeUserCustomRole(ctx, user, roleID, expectedUser, expectedControl, request, false)
}
func (s *Store) DeleteUserCustomRoleOverride(ctx context.Context, user string, expectedUser, expectedControl int64, request string) (CustomRoleBindingView, error) {
	return s.writeUserCustomRole(ctx, user, nil, expectedUser, expectedControl, request, true)
}
func (s *Store) writeUserCustomRole(ctx context.Context, user string, roleID *string, expectedUser, expectedControl int64, request string, revert bool) (CustomRoleBindingView, error) {
	out := CustomRoleBindingView{UserID: user, RoleID: roleID, Source: "console"}
	if !config.ValidConsoleUserID(user) || roleID != nil && !config.ValidCustomRoleID(*roleID) {
		return out, ErrCustomRoleInvalid
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if e = keySecurityAdmin(ctx, tx); e != nil {
		return out, e
	}
	var builtin string
	if e = tx.QueryRow(ctx, `SELECT CASE WHEN organization_admin THEN 'org_admin' ELSE role END,version FROM gateway_console_users WHERE id=$1 FOR UPDATE`, user).Scan(&builtin, &out.UserVersion); errors.Is(e, pgx.ErrNoRows) {
		return out, ErrIdentityNotFound
	} else if e != nil {
		return out, e
	}
	// An organization admin takes no custom role: its authority is
	// its organization, which no role ceiling describes.
	if builtin == "admin" || builtin == "org_admin" {
		return out, ErrCustomRoleInvalid
	}
	if out.UserVersion != expectedUser {
		return out, ErrConflict
	}
	version, e := customRoleMutationLock(ctx, tx, expectedControl)
	if e != nil {
		return out, e
	}
	base, e := customRoleMutationBase(ctx, tx)
	if e != nil {
		return out, e
	}
	_, out.Declared = base.Bindings[user]
	if revert {
		tag, err := tx.Exec(ctx, `DELETE FROM gateway_custom_role_binding_overrides WHERE user_id=$1`, user)
		if err != nil {
			return out, err
		}
		if tag.RowsAffected() == 0 {
			return out, ErrIdentityNotFound
		}
		out.Source = "yaml"
		out.RoleID = nil
		if id, ok := base.Bindings[user]; ok {
			v := id
			out.RoleID = &v
		} else {
			out.Source = "none"
		}
	} else {
		if _, e = tx.Exec(ctx, `INSERT INTO gateway_custom_role_binding_overrides(user_id,role_id)VALUES($1,$2)ON CONFLICT(user_id)DO UPDATE SET role_id=EXCLUDED.role_id`, user, roleID); e != nil {
			return out, e
		}
	}
	if e = validateCustomRoleCatalog(ctx, tx, base, nil, nil); e != nil {
		return out, e
	}
	if e = tx.QueryRow(ctx, `UPDATE gateway_console_users SET version=version+1 WHERE id=$1 RETURNING version`, user).Scan(&out.UserVersion); e != nil {
		return out, e
	}
	action := "custom_role.assign"
	if revert {
		action = "custom_role.assignment_revert"
	}
	_, e = customRoleMutationFinish(ctx, tx, version, action, user, request)
	return out, e
}
func (s *Store) AdoptCustomRoleBase(ctx context.Context, base config.CustomRolesConfig, expected int64, request string) (int64, error) {
	if base.Validate() != nil {
		return 0, ErrCustomRoleInvalid
	}
	v, ok := ctx.Value(customRoleContextKey{}).(customRoleContext)
	if !ok || v.fingerprint != base.Fingerprint() {
		return 0, ErrCustomRoleInvalid
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return 0, e
	}
	defer tx.Rollback(ctx)
	version, e := customRoleMutationLock(ctx, tx, expected)
	if e != nil {
		return version, e
	}
	if e = validateCustomRoleCatalog(ctx, tx, customBase(base), nil, nil); e != nil {
		return version, e
	}
	raw, _ := json.Marshal(customBase(base))
	if _, e = tx.Exec(ctx, `UPDATE gateway_custom_role_base SET initialized=true,body=$1,base_fingerprint=$2 WHERE id=1`, raw, base.Fingerprint()); e != nil {
		return version, e
	}
	return customRoleMutationFinish(ctx, tx, version, "custom_role.base_adopt", "custom_roles", request)
}

// The caller already owns the named user lock. The control exclusive lock fences
// definition/flag changes until the scoped key transaction finishes.
func checkCustomKeyAction(ctx context.Context, tx pgx.Tx, user, action string) error {
	if user == "" {
		return nil
	}
	if _, e := tx.Exec(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`); e != nil {
		return e
	}
	return checkCustomRoleActionLocked(ctx, tx, user, action)
}

// Actor and control are locked by the domain caller in the required order.
func checkCustomRoleActionLocked(ctx context.Context, tx pgx.Tx, user, action string) error {
	u := &ConsoleUser{}
	d := customRoleUserData{}
	args := append([]any{&u.ID, &u.Role}, d.targets()...)
	e := tx.QueryRow(ctx, `SELECT u.id,u.role`+customRoleUserColumns+` FROM gateway_console_users u`+customRoleUserJoins+` WHERE u.id=$1 AND u.disabled_at IS NULL`, user).Scan(args...)
	if e != nil {
		return e
	}
	applyCustomRoleUser(ctx, u, d)
	if u.CustomRoleID == "" {
		return nil
	}
	if !u.CustomRoleValid || action == "" {
		return ErrCustomRoleDenied
	}
	for _, p := range u.CustomPermissions {
		if p == action {
			return nil
		}
	}
	return ErrCustomRoleDenied
}
