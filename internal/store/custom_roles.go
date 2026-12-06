package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"sort"
)

var ErrCustomRolesManagementDisabled = errors.New("custom role management disabled")
var ErrCustomRoleInvalid = errors.New("invalid custom role policy")
var ErrCustomRoleUnavailable = errors.New("custom role authority unavailable")
var ErrCustomRoleReferenced = errors.New("custom role is referenced")
var ErrCustomRoleDenied = errors.New("custom role does not permit action")

type CustomRoleView = identityrepo.CustomRoleView
type CustomRoleBindingView = identityrepo.CustomRoleBindingView
type CustomRoleCatalog = identityrepo.CustomRoleCatalog
type customRoleContextKey struct{}
type customRoleContext struct {
	base        config.CustomRolesConfig
	fingerprint string
	enabled     bool
	newBindings map[string]string
}

func WithCustomRoleContext(ctx context.Context, base config.CustomRolesConfig, enabled bool) context.Context {
	base = config.CloneCustomRoles(base)
	bindings := map[string]string{}
	for _, b := range base.Bindings {
		bindings[b.UserID] = b.RoleID
	}
	return context.WithValue(ctx, customRoleContextKey{}, customRoleContext{base, base.Fingerprint(), enabled, bindings})
}

type adoptedCustomRoleBase struct {
	Roles    map[string]config.CustomRole `json:"roles"`
	Bindings map[string]string            `json:"bindings"`
}

func customBase(c config.CustomRolesConfig) adoptedCustomRoleBase {
	v := adoptedCustomRoleBase{Roles: map[string]config.CustomRole{}, Bindings: map[string]string{}}
	for _, r := range c.Roles {
		v.Roles[r.ID] = config.CloneCustomRole(r)
	}
	for _, b := range c.Bindings {
		v.Bindings[b.UserID] = b.RoleID
	}
	return v
}
func migrateCustomRoles(ctx context.Context, tx pgx.Tx) error {
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_custom_role_base(id SMALLINT PRIMARY KEY CHECK(id=1),initialized BOOLEAN NOT NULL DEFAULT false,base_fingerprint TEXT NOT NULL DEFAULT '',body JSONB NOT NULL DEFAULT '{"roles":{},"bindings":{}}' CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=524288));INSERT INTO gateway_custom_role_base(id)VALUES(1);
CREATE TABLE gateway_custom_role_overrides(id TEXT PRIMARY KEY CHECK(id ~ '^[a-z][a-z0-9_-]{1,63}$'),body JSONB NOT NULL CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=16384));
CREATE TABLE gateway_custom_role_binding_overrides(user_id TEXT PRIMARY KEY REFERENCES gateway_console_users(id),role_id TEXT CHECK(role_id IS NULL OR role_id ~ '^[a-z][a-z0-9_-]{1,63}$'));
INSERT INTO gateway_schema_migrations(version)VALUES(126)`)
	return e
}

const customRoleBindingSQL = `CASE WHEN crb.user_id IS NOT NULL THEN COALESCE(crb.role_id,'') ELSE COALESCE(crs.body->'bindings'->>u.id,'') END`
const customRoleUserJoins = ` LEFT JOIN gateway_custom_role_base crs ON crs.id=1 LEFT JOIN gateway_custom_role_binding_overrides crb ON crb.user_id=u.id LEFT JOIN gateway_custom_role_overrides crr ON crr.id=(` + customRoleBindingSQL + `) `
const customRoleUserColumns = `,` + customRoleBindingSQL + `,COALESCE(crr.body,crs.body->'roles'->(` + customRoleBindingSQL + `)),COALESCE(crs.base_fingerprint,''),(SELECT enabled FROM gateway_feature_overrides WHERE id='custom_roles'),COALESCE(crs.body->'bindings'->>u.id,''),crs.body->'bindings'->u.id`

type customRoleUserData struct {
	id          string
	body        []byte
	fingerprint string
	enabled     *bool
	oldBinding  string
	declaredRaw []byte
}

func (d *customRoleUserData) targets() []any {
	return []any{&d.id, &d.body, &d.fingerprint, &d.enabled, &d.oldBinding, &d.declaredRaw}
}
func applyCustomRoleUser(ctx context.Context, u *ConsoleUser, d customRoleUserData) {
	u.CustomRoleChecked = true
	u.CustomRoleID = d.id
	v, ok := ctx.Value(customRoleContextKey{}).(customRoleContext)
	newBinding := v.newBindings[u.ID]
	// A console NULL is an explicit clearing mask. A malformed/missing adopted
	// binding is not: check declared authority independently of that mask.
	var declared string
	validDeclared := len(d.declaredRaw) == 0 || json.Unmarshal(d.declaredRaw, &declared) == nil && string(d.declaredRaw) != "null" && config.ValidCustomRoleID(declared)
	if !validDeclared || ok && d.fingerprint == v.fingerprint && declared != newBinding {
		if u.CustomRoleID == "" {
			u.CustomRoleID = "unavailable"
		}
		return
	}
	if d.fingerprint != v.fingerprint && (d.oldBinding != "" || newBinding != "" || d.id != "") {
		if u.CustomRoleID == "" {
			u.CustomRoleID = d.oldBinding
			if u.CustomRoleID == "" {
				u.CustomRoleID = newBinding
			}
		}
		return
	}
	if u.CustomRoleID == "" {
		u.CustomRoleValid = true
		return
	}
	enabled := v.enabled
	if d.enabled != nil {
		enabled = *d.enabled
	}
	if !ok || !enabled {
		return
	}
	var role config.CustomRole
	if json.Unmarshal(d.body, &role) != nil || role.Validate() != nil || role.ID != d.id || role.BaseRole != u.Role || role.Disabled {
		return
	}
	u.CustomPermissions = append([]string{}, role.Permissions...)
	u.CustomRoleValid = true
}
func customRoleState(ctx context.Context, tx pgx.Tx) (adoptedCustomRoleBase, string, bool, error) {
	var raw []byte
	var fp string
	var init bool
	e := tx.QueryRow(ctx, `SELECT body,base_fingerprint,initialized FROM gateway_custom_role_base WHERE id=1`).Scan(&raw, &fp, &init)
	v := adoptedCustomRoleBase{}
	if e != nil {
		return v, fp, init, e
	}
	if json.Unmarshal(raw, &v) != nil || v.Roles == nil || v.Bindings == nil {
		return v, fp, init, ErrCustomRoleInvalid
	}
	return v, fp, init, nil
}
func customRoleCatalogTx(ctx context.Context, tx pgx.Tx, base config.CustomRolesConfig) (CustomRoleCatalog, error) {
	out := CustomRoleCatalog{BaseFingerprint: base.Fingerprint(), Roles: []CustomRoleView{}, Bindings: []CustomRoleBindingView{}, PermissionCatalog: config.CustomRolePermissionCatalog()}
	adopted, fp, _, e := customRoleState(ctx, tx)
	if e != nil {
		return out, e
	}
	out.StoredBaseFingerprint = fp
	out.BaseMismatch = fp != "" && fp != out.BaseFingerprint
	if e = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&out.Version); e != nil {
		return out, e
	}
	roles := map[string]CustomRoleView{}
	for id, r := range adopted.Roles {
		if r.Validate() != nil {
			return out, ErrCustomRoleInvalid
		}
		roles[id] = CustomRoleView{CustomRole: r, Source: "yaml", Declared: true}
	}
	rows, e := tx.Query(ctx, `SELECT id,body FROM gateway_custom_role_overrides ORDER BY id LIMIT 65`)
	if e != nil {
		return out, e
	}
	for rows.Next() {
		var id string
		var raw []byte
		if e = rows.Scan(&id, &raw); e != nil {
			rows.Close()
			return out, e
		}
		var role config.CustomRole
		if json.Unmarshal(raw, &role) != nil || role.ID != id {
			rows.Close()
			return out, ErrCustomRoleInvalid
		}
		_, exists := adopted.Roles[id]
		roles[id] = CustomRoleView{CustomRole: role, Source: "console", Declared: exists}
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	if len(roles) > config.MaxCustomRoles {
		return out, ErrCustomRoleInvalid
	}
	for _, r := range roles {
		out.Roles = append(out.Roles, r)
	}
	sort.Slice(out.Roles, func(i, j int) bool { return out.Roles[i].ID < out.Roles[j].ID })
	bindings := map[string]CustomRoleBindingView{}
	for id, role := range adopted.Bindings {
		r := role
		bindings[id] = CustomRoleBindingView{UserID: id, RoleID: &r, Source: "yaml", Declared: true}
	}
	rows, e = tx.Query(ctx, `SELECT b.user_id,b.role_id,u.version FROM gateway_custom_role_binding_overrides b JOIN gateway_console_users u ON u.id=b.user_id ORDER BY b.user_id LIMIT 501`)
	if e != nil {
		return out, e
	}
	for rows.Next() {
		var v CustomRoleBindingView
		v.Source = "console"
		if e = rows.Scan(&v.UserID, &v.RoleID, &v.UserVersion); e != nil {
			rows.Close()
			return out, e
		}
		_, v.Declared = adopted.Bindings[v.UserID]
		bindings[v.UserID] = v
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	if len(bindings) > config.MaxCustomRoleBindings {
		return out, ErrCustomRoleInvalid
	}
	for id, v := range bindings {
		if v.Source == "yaml" {
			if e = tx.QueryRow(ctx, `SELECT version FROM gateway_console_users WHERE id=$1`, id).Scan(&v.UserVersion); e != nil {
				return out, ErrCustomRoleInvalid
			}
		}
		out.Bindings = append(out.Bindings, v)
	}
	sort.Slice(out.Bindings, func(i, j int) bool { return out.Bindings[i].UserID < out.Bindings[j].UserID })
	return out, nil
}
func (s *Store) CustomRoleCatalog(ctx context.Context, base config.CustomRolesConfig) (CustomRoleCatalog, error) {
	tx, e := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return CustomRoleCatalog{}, e
	}
	defer tx.Rollback(ctx)
	v, e := customRoleCatalogTx(ctx, tx, base)
	if e != nil {
		return v, e
	}
	return v, tx.Commit(ctx)
}
func (s *Store) EnsureCustomRoleBase(ctx context.Context, base config.CustomRolesConfig) error {
	if base.Validate() != nil {
		return ErrCustomRoleInvalid
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`); e != nil {
		return e
	}
	_, _, initialized, e := customRoleState(ctx, tx)
	if e != nil {
		return e
	}
	if !initialized {
		if e = validateCustomRoleCatalog(ctx, tx, customBase(base), nil, nil); e != nil {
			return e
		}
		raw, _ := json.Marshal(customBase(base))
		if _, e = tx.Exec(ctx, `UPDATE gateway_custom_role_base SET initialized=true,body=$1,base_fingerprint=$2 WHERE id=1`, raw, base.Fingerprint()); e != nil {
			return e
		}
	}
	return tx.Commit(ctx)
}
func validateCustomRoleCatalog(ctx context.Context, tx pgx.Tx, base adoptedCustomRoleBase, roleOverride *config.CustomRole, bindingOverride *CustomRoleBindingView) error {
	roles := map[string]config.CustomRole{}
	for id, r := range base.Roles {
		roles[id] = r
	}
	rows, e := tx.Query(ctx, `SELECT id,body FROM gateway_custom_role_overrides LIMIT 65`)
	if e != nil {
		return e
	}
	for rows.Next() {
		var id string
		var raw []byte
		if e = rows.Scan(&id, &raw); e != nil {
			rows.Close()
			return e
		}
		var r config.CustomRole
		if json.Unmarshal(raw, &r) != nil || r.ID != id {
			rows.Close()
			return ErrCustomRoleInvalid
		}
		roles[id] = r
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	if roleOverride != nil {
		roles[roleOverride.ID] = *roleOverride
	}
	if len(roles) > config.MaxCustomRoles {
		return ErrCustomRoleInvalid
	}
	bindings := map[string]string{}
	bindingUsers := map[string]bool{}
	for u, r := range base.Bindings {
		bindings[u] = r
		bindingUsers[u] = true
	}
	rows, e = tx.Query(ctx, `SELECT user_id,role_id FROM gateway_custom_role_binding_overrides LIMIT 501`)
	if e != nil {
		return e
	}
	for rows.Next() {
		var u string
		var r *string
		if e = rows.Scan(&u, &r); e != nil {
			rows.Close()
			return e
		}
		bindingUsers[u] = true
		if r == nil {
			delete(bindings, u)
		} else {
			bindings[u] = *r
		}
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	if bindingOverride != nil {
		bindingUsers[bindingOverride.UserID] = true
		if bindingOverride.RoleID == nil {
			delete(bindings, bindingOverride.UserID)
		} else {
			bindings[bindingOverride.UserID] = *bindingOverride.RoleID
		}
	}
	if len(bindingUsers) > config.MaxCustomRoleBindings {
		return ErrCustomRoleInvalid
	}
	// Declared references remain protected even when a console NULL or another
	// assignment masks them. Revert must never expose a dangling/base-mismatched role.
	allBindings := []map[string]string{base.Bindings, bindings}
	users := []string{}
	for _, refs := range allBindings {
		for u := range refs {
			users = append(users, u)
		}
	}
	// One read of every bound user's built-in role: the round trips do not
	// grow with the bindings (the boot seeds up to 500 of them).
	// A database that does not answer is not an invalid catalog: its error
	// is returned as it is, so the boot retries it and the API answers 503.
	builtins := map[string]string{}
	if users = sortedDistinct(users); len(users) > 0 {
		rows, e := tx.Query(ctx, `SELECT id,role FROM gateway_console_users WHERE id=ANY($1)`, users)
		if e != nil {
			return e
		}
		for rows.Next() {
			var u, builtin string
			if e = rows.Scan(&u, &builtin); e != nil {
				rows.Close()
				return e
			}
			builtins[u] = builtin
		}
		rows.Close()
		if e = rows.Err(); e != nil {
			return e
		}
	}
	for _, refs := range allBindings {
		for u, id := range refs {
			r, ok := roles[id]
			if !ok || r.Validate() != nil {
				return ErrCustomRoleInvalid
			}
			builtin, found := builtins[u]
			if !found || builtin != r.BaseRole || builtin == "admin" {
				return ErrCustomRoleInvalid
			}
		}
	}
	return nil
}

func checkCustomRoleUserBase(ctx context.Context, tx pgx.Tx, user, builtin string) error {
	var current, declared string
	e := tx.QueryRow(ctx, `SELECT `+customRoleBindingSQL+`,COALESCE(crs.body->'bindings'->>u.id,'') FROM gateway_console_users u`+customRoleUserJoins+` WHERE u.id=$1`, user).Scan(&current, &declared)
	if e != nil {
		return e
	}
	for _, id := range []string{current, declared} {
		if id == "" {
			continue
		}
		var raw []byte
		if e = tx.QueryRow(ctx, `SELECT COALESCE((SELECT body FROM gateway_custom_role_overrides WHERE id=$1),body->'roles'->$1) FROM gateway_custom_role_base WHERE id=1`, id).Scan(&raw); e != nil {
			return e
		}
		var r config.CustomRole
		if json.Unmarshal(raw, &r) != nil || r.BaseRole != builtin {
			return ErrCustomRoleInvalid
		}
	}
	return nil
}
