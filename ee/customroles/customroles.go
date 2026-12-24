// Package customroles is the Enterprise custom role management
// (custom_roles_management), under the m7gtw Enterprise License:
// the role catalog, role and user binding writes, and adopting a
// changed YAML base. Sessions resolve a user's custom role in the core,
// under the custom_roles flag.
package customroles

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

type module struct{ h eehooks.CustomRolesHost }

var errNoStorage = errors.New("no database configured")

func lowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func init() {
	eehooks.RevalueAccessPolicies = append(eehooks.RevalueAccessPolicies, func(c *config.Config, access *store.RevalueAccess) {
		access.CustomRoles = c.Features["custom_roles"]
	})
	route := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.CustomRolesRoute {
		return eehooks.CustomRolesRoute{Pattern: pattern, Handler: func(h eehooks.CustomRolesHost) http.HandlerFunc { return handler(&module{h: h}) }}
	}
	eehooks.CustomRolesRoutes = append(eehooks.CustomRolesRoutes,
		route("GET /api/admin/custom-roles", func(m *module) http.HandlerFunc { return m.getCustomRoles }),
		route("PUT /api/admin/custom-roles/{id}", func(m *module) http.HandlerFunc { return m.putCustomRole }),
		route("DELETE /api/admin/custom-roles/{id}", func(m *module) http.HandlerFunc { return m.deleteCustomRole }),
		route("PUT /api/admin/users/{id}/custom-role", func(m *module) http.HandlerFunc { return m.putUserCustomRole }),
		route("DELETE /api/admin/users/{id}/custom-role", func(m *module) http.HandlerFunc { return m.revertUserCustomRole }),
		route("POST /api/admin/custom-roles/adopt-base", func(m *module) http.HandlerFunc { return m.adoptCustomRoleBase }),
	)
}

func (m *module) customRolesReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !m.h.RequireSession(w, r, write) {
		return false
	}
	if _, role, _ := m.h.Session(r); role != "admin" {
		m.h.Problem(w, 403, "forbidden", "Only builtin global administrators manage custom roles")
		return false
	}
	if !m.h.Config(r).Features["console_users"] {
		m.h.Problem(w, 404, "feature_disabled", "Named user management is disabled")
		return false
	}
	if write && !m.h.Config(r).Features["custom_roles_management"] {
		m.h.Problem(w, 404, "feature_disabled", "Custom role management is disabled")
		return false
	}
	if m.h.Store() == nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Custom role storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}
func (m *module) getCustomRoles(w http.ResponseWriter, r *http.Request) {
	if !m.customRolesReady(w, r, false) {
		return
	}
	if r.URL.RawQuery != "" {
		m.h.Problem(w, 400, "invalid_request", "Custom role catalog accepts no query")
		return
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if err := m.h.RefreshControl(ctx); err != nil {
		m.h.Fail(w, r, 503, "configuration_unavailable", "Current custom role configuration unavailable", err)
		return
	}
	c := m.h.Running()
	v, err := m.h.Store().CustomRoleCatalog(ctx, m.h.Base().CustomRoles)
	if err != nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Custom role catalog unavailable", err)
		return
	}
	observed, snapshotErr := m.h.ControlVersion(c)
	if snapshotErr != nil || observed != v.Version {
		m.h.Problem(w, 409, "version_conflict", "Configuration changed; reload the role catalog")
		return
	}
	m.h.AdminJSON(w, struct {
		store.CustomRoleCatalog
		Enabled           bool            `json:"enabled"`
		ManagementEnabled bool            `json:"management_enabled"`
		Access            map[string]bool `json:"access"`
		Limits            any             `json:"limits"`
	}{v, c.Features["custom_roles"], c.Features["custom_roles_management"], map[string]bool{"write": c.Features["custom_roles_management"] && m.h.LicenseAvailable(c, "custom_roles") && m.h.LicenseAvailable(c, "custom_roles_management")}, config.CustomRoleDefinitionLimits()})
}

type customRoleWriteInput struct {
	Version     *int64             `json:"version"`
	Base        *string            `json:"expected_base_fingerprint"`
	Role        *config.CustomRole `json:"role"`
	UserVersion *int64             `json:"user_version"`
	RoleID      *string            `json:"role_id"`
}

func (m *module) decodeCustomRoleWrite(w http.ResponseWriter, r *http.Request, kind string) (customRoleWriteInput, bool) {
	var in customRoleWriteInput
	raw, ok := m.h.ReadAdminJSON(w, r, 16<<10)
	if !ok {
		return in, false
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	allowed := map[string]bool{"version": true, "expected_base_fingerprint": true}
	if kind == "role" {
		allowed["role"] = true
	}
	if kind == "binding" || kind == "revert_binding" {
		allowed["user_version"] = true
	}
	if kind == "binding" {
		allowed["role_id"] = true
	}
	if len(fields) != len(allowed) {
		m.h.Problem(w, 400, "invalid_custom_role", "Complete canonical writer fields are required")
		return in, false
	}
	for k, v := range fields {
		if !allowed[k] || string(v) == "null" && k != "role_id" {
			m.h.Problem(w, 400, "invalid_custom_role", "Unexpected or null custom role field")
			return in, false
		}
	}
	if !m.h.DecodeJSONBytes(w, raw, &in) {
		return in, false
	}
	if in.Version == nil || *in.Version < 0 || in.Base == nil || !lowerHex64(*in.Base) || (kind == "binding" || kind == "revert_binding") && (in.UserVersion == nil || *in.UserVersion < 0) {
		m.h.Problem(w, 400, "invalid_custom_role", "Current versions and reviewed YAML base are required")
		return in, false
	}
	if kind == "role" {
		nested, e := m.h.StrictFields(fields["role"])
		if e != nil || len(nested) != 5 || in.Role == nil || in.Role.Validate() != nil {
			m.h.Problem(w, 400, "invalid_custom_role", "Complete valid role profile required")
			return in, false
		}
		for _, key := range []string{"id", "name", "base_role", "permissions", "disabled"} {
			if nested[key] == nil || string(nested[key]) == "null" {
				m.h.Problem(w, 400, "invalid_custom_role", "Complete valid role profile required")
				return in, false
			}
		}
	}
	if kind == "binding" && in.RoleID != nil && !config.ValidCustomRoleID(*in.RoleID) {
		m.h.Problem(w, 400, "invalid_custom_role", "Choose a valid custom role ID or explicit null")
		return in, false
	}
	return in, true
}
func (m *module) customRoleWriteContext(w http.ResponseWriter, r *http.Request, base string, version int64) (context.Context, context.CancelFunc, bool) {
	budget, cancelBudget := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	if err := m.h.RefreshControl(budget); err != nil {
		cancelBudget()
		m.h.Fail(w, r, 503, "configuration_unavailable", "Current custom role configuration unavailable", err)
		return nil, func() {}, false
	}
	current := m.h.Running()
	observed, err := m.h.ControlVersion(current)
	if err != nil || observed != version || base != m.h.Base().CustomRoles.Fingerprint() {
		cancelBudget()
		m.h.Problem(w, 409, "version_conflict", "Configuration or YAML base changed; review before saving")
		return nil, func() {}, false
	}
	if !current.Features["custom_roles_management"] {
		cancelBudget()
		m.h.Problem(w, 404, "feature_disabled", "Custom role management is disabled")
		return nil, func() {}, false
	}
	ctx, cancel, ok := m.h.EntitlementWriteContext(w, r.WithContext(budget))
	if !ok {
		cancelBudget()
		return nil, func() {}, false
	}
	ctx = store.WithCustomRoleContext(ctx, m.h.Base().CustomRoles, m.h.Base().FeatureOn("custom_roles"))
	ctx = store.WithCustomRoleManagement(ctx, m.h.Base().FeatureOn("custom_roles_management"))
	return ctx, func() { cancel(); cancelBudget() }, true
}
func (m *module) putCustomRole(w http.ResponseWriter, r *http.Request) {
	m.writeCustomRole(w, r, false)
}
func (m *module) deleteCustomRole(w http.ResponseWriter, r *http.Request) {
	m.writeCustomRole(w, r, true)
}
func (m *module) writeCustomRole(w http.ResponseWriter, r *http.Request, revert bool) {
	if !m.customRolesReady(w, r, true) {
		return
	}
	id := r.PathValue("id")
	if !config.ValidCustomRoleID(id) {
		m.h.Problem(w, 400, "invalid_custom_role", "Invalid role ID")
		return
	}
	kind := "role"
	if revert {
		kind = "revert"
	}
	in, ok := m.decodeCustomRoleWrite(w, r, kind)
	if !ok {
		return
	}
	if !revert && in.Role.ID != id {
		m.h.Problem(w, 400, "invalid_custom_role", "Role ID must match URL")
		return
	}
	ctx, cancel, ok := m.customRoleWriteContext(w, r, *in.Base, *in.Version)
	if !ok {
		return
	}
	defer cancel()
	var err error
	if revert {
		_, err = m.h.Store().DeleteCustomRoleOverride(ctx, id, *in.Version, m.h.RequestID(r))
	} else {
		_, err = m.h.Store().UpsertCustomRole(ctx, *in.Role, *in.Version, m.h.RequestID(r))
	}
	m.finishCustomRoleWrite(w, r, ctx, err)
}
func (m *module) putUserCustomRole(w http.ResponseWriter, r *http.Request) {
	m.writeUserCustomRole(w, r, false)
}
func (m *module) revertUserCustomRole(w http.ResponseWriter, r *http.Request) {
	m.writeUserCustomRole(w, r, true)
}
func (m *module) writeUserCustomRole(w http.ResponseWriter, r *http.Request, revert bool) {
	if !m.customRolesReady(w, r, true) {
		return
	}
	id := r.PathValue("id")
	if !config.ValidConsoleUserID(id) {
		m.h.Problem(w, 400, "invalid_user", "Invalid named user ID")
		return
	}
	kind := "binding"
	if revert {
		kind = "revert_binding"
	}
	in, ok := m.decodeCustomRoleWrite(w, r, kind)
	if !ok {
		return
	}
	ctx, cancel, ok := m.customRoleWriteContext(w, r, *in.Base, *in.Version)
	if !ok {
		return
	}
	defer cancel()
	var err error
	if revert {
		_, err = m.h.Store().DeleteUserCustomRoleOverride(ctx, id, *in.UserVersion, *in.Version, m.h.RequestID(r))
	} else {
		_, err = m.h.Store().SetUserCustomRole(ctx, id, in.RoleID, *in.UserVersion, *in.Version, m.h.RequestID(r))
	}
	m.finishCustomRoleWrite(w, r, ctx, err)
}
func (m *module) adoptCustomRoleBase(w http.ResponseWriter, r *http.Request) {
	if !m.customRolesReady(w, r, true) {
		return
	}
	in, ok := m.decodeCustomRoleWrite(w, r, "adopt")
	if !ok {
		return
	}
	ctx, cancel, ok := m.customRoleWriteContext(w, r, *in.Base, *in.Version)
	if !ok {
		return
	}
	defer cancel()
	_, err := m.h.Store().AdoptCustomRoleBase(ctx, m.h.Base().CustomRoles, *in.Version, m.h.RequestID(r))
	m.finishCustomRoleWrite(w, r, ctx, err)
}
func (m *module) finishCustomRoleWrite(w http.ResponseWriter, r *http.Request, ctx context.Context, err error) {
	if errors.Is(err, store.ErrCustomRolesManagementDisabled) {
		m.h.Problem(w, 404, "feature_disabled", "Custom role management is disabled")
		return
	}
	if errors.Is(err, store.ErrCustomRoleInvalid) {
		m.h.Problem(w, 422, "invalid_custom_role", "Role or assignment is incompatible with the current catalog or user base role")
		return
	}
	if errors.Is(err, store.ErrCustomRoleUnavailable) {
		m.h.Problem(w, 409, "base_changed", "Review and adopt the changed YAML base before editing")
		return
	}
	if errors.Is(err, store.ErrCustomRoleDenied) {
		m.h.Problem(w, 403, "forbidden", "Current role does not permit this action")
		return
	}
	if errors.Is(err, store.ErrCustomRoleReferenced) {
		m.h.Problem(w, 409, "role_referenced", "A user still references this role")
		return
	}
	if errors.Is(err, store.ErrConflict) {
		m.h.Problem(w, 409, "version_conflict", "Configuration or user version changed; review before retrying")
		return
	}
	if errors.Is(err, store.ErrEntitlementLicense) {
		m.h.Problem(w, 403, "license_read_only", "Custom role configuration is read only under the current license")
		return
	}
	if errors.Is(err, store.ErrIdentityNotFound) {
		m.h.Problem(w, 404, "not_found", "Role, user or override not found")
		return
	}
	if errors.Is(err, store.ErrTeamForbidden) {
		m.h.Problem(w, 403, "forbidden", "Current global administrator authority required")
		return
	}
	if err != nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Custom role update unavailable; reload before retrying", err)
		return
	}
	if err = m.h.RefreshControl(ctx); err != nil {
		m.h.Fail(w, r, 503, "configuration_sync_pending", "Custom role change committed; reload before retrying", err)
		return
	}
	w.WriteHeader(204)
}
