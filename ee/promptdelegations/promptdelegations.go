// Package promptdelegations is the Enterprise management of prompt
// delegations (prompt_delegation_management), under the m7gtw Enterprise
// License: the policy that lets a team's administrators write or
// publish its prompts, its console override and adopting a changed YAML
// base. The delegated rights themselves are checked in the core, under
// prompt_scoped_write and prompt_scoped_publish.
package promptdelegations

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

type module struct{ h eehooks.PromptDelegationHost }

var errNoStorage = errors.New("no database configured")

func lowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, v := range s {
		if !(v >= '0' && v <= '9' || v >= 'a' && v <= 'f') {
			return false
		}
	}
	return true
}

func init() {
	route := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.PromptDelegationRoute {
		return eehooks.PromptDelegationRoute{Pattern: pattern, Handler: func(h eehooks.PromptDelegationHost) http.HandlerFunc { return handler(&module{h: h}) }}
	}
	eehooks.PromptDelegationRoutes = append(eehooks.PromptDelegationRoutes,
		route("GET /api/admin/prompt-delegations", func(m *module) http.HandlerFunc { return m.promptDelegationsGet }),
		route("PUT /api/admin/prompt-delegations", func(m *module) http.HandlerFunc { return m.promptDelegationsPut }),
		route("DELETE /api/admin/prompt-delegations", func(m *module) http.HandlerFunc { return m.promptDelegationsRevert }),
		route("POST /api/admin/prompt-delegations/adopt-base", func(m *module) http.HandlerFunc { return m.promptDelegationsAdopt }),
	)
}

func (m *module) promptDelegationReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	w.Header().Set("Cache-Control", "private, no-store")
	if !m.h.RequireSession(w, r, write) {
		return false
	}
	if _, role, _ := m.h.Session(r); role != "admin" {
		m.h.Problem(w, 403, "role_forbidden", "Only global administrators manage prompt delegations")
		return false
	}
	if write && !m.h.Config(r).Features["prompt_delegation_management"] {
		m.h.Problem(w, 404, "feature_disabled", "Prompt delegation management is disabled")
		return false
	}
	if m.h.Store() == nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Prompt delegation storage unavailable", errNoStorage)
		return false
	}
	if r.URL.RawQuery != "" {
		m.h.Problem(w, 400, "invalid_request", "Prompt delegation policy accepts no query parameters")
		return false
	}
	return true
}
func (m *module) promptDelegationsGet(w http.ResponseWriter, r *http.Request) {
	if !m.promptDelegationReady(w, r, false) {
		return
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if e := m.h.RefreshPromptControl(ctx); e != nil {
		m.h.Fail(w, r, 503, "configuration_unavailable", "Current prompt policy unavailable", e)
		return
	}
	current := m.h.Running()
	version, e := m.h.ControlVersion(current)
	if e != nil {
		m.h.Problem(w, 409, "version_conflict", "Configuration changed; reload before reviewing policy")
		return
	}
	catalog, e := m.h.Store().PromptDelegationCatalog(ctx, m.h.Base().PromptDelegations)
	if e != nil {
		m.promptDelegationFailure(w, r, e)
		return
	}
	if catalog.Version != version {
		m.h.Problem(w, 409, "version_conflict", "Configuration changed; reload before reviewing policy")
		return
	}
	m.h.AdminJSON(w, struct {
		store.PromptDelegationCatalog
		Actions []string        `json:"actions"`
		Limits  map[string]int  `json:"limits"`
		Enabled map[string]bool `json:"enabled"`
		Access  map[string]bool `json:"access"`
	}{catalog, config.PromptDelegationActions(), map[string]int{"max_teams": config.MaxPromptDelegationTeams, "max_actions": len(config.PromptDelegationActions())}, map[string]bool{"write": current.Features["prompt_scoped_write"], "publish": current.Features["prompt_scoped_publish"], "management": current.Features["prompt_delegation_management"]}, m.h.PromptDelegationCapabilities(current, catalog.AdoptRequiresPublish)})
}

type promptDelegationInput struct {
	Version     *int64                    `json:"version"`
	Base        *string                   `json:"expected_base_fingerprint"`
	Delegations *config.PromptDelegations `json:"prompt_delegations"`
}

func (m *module) decodePromptDelegationInput(w http.ResponseWriter, r *http.Request, replace bool) (promptDelegationInput, bool) {
	var in promptDelegationInput
	raw, ok := m.h.ReadAdminJSON(w, r, config.MaxPromptJSONBytes)
	if !ok {
		return in, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return in, false
	}
	names := map[string]bool{"version": true, "expected_base_fingerprint": true}
	if replace {
		names["prompt_delegations"] = true
	}
	if len(fields) != len(names) {
		m.h.Problem(w, 400, "invalid_request", "Complete canonical policy fields are required")
		return in, false
	}
	for k, v := range fields {
		if !names[k] || string(v) == "null" {
			m.h.Problem(w, 400, "invalid_request", "Unexpected or null policy field")
			return in, false
		}
	}
	if !m.h.DecodeJSONBytes(w, raw, &in) {
		return in, false
	}
	if in.Version == nil || *in.Version < 0 || in.Base == nil || !lowerHex64(*in.Base) || replace && (in.Delegations == nil || in.Delegations.Validate() != nil) {
		m.h.Problem(w, 400, "invalid_request", "Current version, YAML fingerprint and bounded typed policy are required")
		return in, false
	}
	return in, true
}
func (m *module) promptDelegationsPut(w http.ResponseWriter, r *http.Request) {
	m.promptDelegationsWrite(w, r, "replace")
}
func (m *module) promptDelegationsRevert(w http.ResponseWriter, r *http.Request) {
	m.promptDelegationsWrite(w, r, "revert")
}
func (m *module) promptDelegationsAdopt(w http.ResponseWriter, r *http.Request) {
	m.promptDelegationsWrite(w, r, "adopt")
}
func (m *module) promptDelegationsWrite(w http.ResponseWriter, r *http.Request, action string) {
	if !m.promptDelegationReady(w, r, true) {
		return
	}
	in, ok := m.decodePromptDelegationInput(w, r, action == "replace")
	if !ok {
		return
	}
	ctx, cancel, ok := m.promptDelegationWriteContext(w, r, *in.Version, *in.Base)
	if !ok {
		return
	}
	defer cancel()
	var e error
	if action == "adopt" {
		_, e = m.h.Store().AdoptPromptDelegationBase(ctx, m.h.Base().PromptDelegations, *in.Version, m.h.RequestID(r))
	} else {
		_, e = m.h.Store().SetPromptDelegations(ctx, in.Delegations, *in.Version, m.h.RequestID(r))
	}
	if e != nil {
		m.promptDelegationFailure(w, r, e)
		return
	}
	if e = m.h.RefreshPromptControl(ctx); e != nil {
		m.h.Fail(w, r, 503, "configuration_sync_pending", "Policy committed; reload current configuration before retrying", e)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
func (m *module) promptDelegationWriteContext(w http.ResponseWriter, r *http.Request, expected int64, base string) (context.Context, context.CancelFunc, bool) {
	budget, cancelBudget := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	if e := m.h.RefreshPromptControl(budget); e != nil {
		cancelBudget()
		m.h.Fail(w, r, 503, "configuration_unavailable", "Current prompt policy unavailable", e)
		return nil, func() {}, false
	}
	current := m.h.Running()
	version, e := m.h.ControlVersion(current)
	if e != nil || version != expected || base != m.h.Base().PromptDelegations.Fingerprint() {
		cancelBudget()
		m.h.Problem(w, 409, "version_conflict", "Review current policy version and declared YAML before saving")
		return nil, func() {}, false
	}
	if !current.Features["prompt_delegation_management"] {
		cancelBudget()
		m.h.Problem(w, 404, "feature_disabled", "Prompt delegation management is disabled")
		return nil, func() {}, false
	}
	ctx, cancel, ok := m.h.EntitlementWriteContext(w, r.WithContext(budget))
	if !ok {
		cancelBudget()
		return nil, func() {}, false
	}
	return store.WithPromptDelegationContext(ctx, current, version, m.h.Base().PromptDelegations), func() { cancel(); cancelBudget() }, true
}
func (m *module) promptDelegationFailure(w http.ResponseWriter, r *http.Request, e error) {
	switch {
	case errors.Is(e, store.ErrPromptDelegationInvalid):
		m.h.Problem(w, 422, "invalid_prompt_delegation", "Choose active teams and unique admitted actions")
	case errors.Is(e, store.ErrIdentityNotFound):
		m.h.Problem(w, 404, "prompt_delegation_override_not_found", "No prompt delegation override exists to revert")
	case errors.Is(e, store.ErrPromptDelegationBaseChanged):
		m.h.Problem(w, 409, "base_changed", "Declared YAML changed; review and adopt the base before editing")
	case errors.Is(e, store.ErrPromptDelegationDenied), errors.Is(e, store.ErrTeamForbidden):
		m.h.Problem(w, 403, "role_forbidden", "Current prompt authority is required")
	case errors.Is(e, store.ErrPromptDelegationManagementDisabled):
		m.h.Problem(w, 404, "feature_disabled", "Prompt delegation management is disabled")
	case errors.Is(e, store.ErrConflict):
		m.h.Problem(w, 409, "version_conflict", "Configuration changed; review before retrying")
	case errors.Is(e, store.ErrEntitlementLicense):
		m.h.Problem(w, 403, "license_read_only", "Current license makes this policy change read only")
	default:
		m.h.Fail(w, r, 503, "storage_unavailable", "Prompt delegation policy unavailable", e)
	}
}
