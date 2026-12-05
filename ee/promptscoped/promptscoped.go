// Package promptscoped is the Enterprise team-scoped prompt registry
// (prompt_scoped_read, prompt_scoped_write, prompt_scoped_publish,
// prompt_entitlements), under the m7gtw Enterprise License: the
// registry as a team role reads it, under its teams and its plan, what its
// teams delegate to it, and the context its writes run in. The gateway
// checks the flags and the role before it calls in here.
package promptscoped

import (
	"context"
	"net/http"
	"sort"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

type module struct{ h eehooks.ScopedPromptsHost }

func init() {
	eehooks.ScopedPromptEntries = func(h eehooks.ScopedPromptsHost, ctx context.Context, r *http.Request, teams []string) ([]eehooks.PromptEntry, error) {
		return (&module{h: h}).entries(ctx, r, teams)
	}
	eehooks.ScopedPromptDetail = func(h eehooks.ScopedPromptsHost, w http.ResponseWriter, r *http.Request, ctx context.Context, id string, revision int, historical bool) {
		(&module{h: h}).detail(w, r, ctx, id, revision, historical)
	}
	eehooks.ScopedPromptHistory = func(h eehooks.ScopedPromptsHost, w http.ResponseWriter, r *http.Request, ctx context.Context, id string) {
		(&module{h: h}).history(w, r, ctx, id)
	}
	eehooks.PromptAccess = func(h eehooks.ScopedPromptsHost, ctx context.Context, r *http.Request) (store.PromptDelegatedAccess, error) {
		return (&module{h: h}).access(ctx, r)
	}
	eehooks.ScopedPromptWriteContext = func(h eehooks.ScopedPromptsHost, w http.ResponseWriter, r *http.Request, budget context.Context, cancelBudget context.CancelFunc) (context.Context, context.CancelFunc, bool) {
		return (&module{h: h}).writeContext(w, r, budget, cancelBudget)
	}
}

func entryOf(state store.PromptState, bases []config.PromptDefinition) eehooks.PromptEntry {
	declared := false
	for _, base := range bases {
		if base.ID == state.ID && base.Team == state.Team {
			declared = true
			break
		}
	}
	source := "yaml"
	if state.Override {
		source = "console"
	}
	return eehooks.PromptEntry{PromptState: state, Source: source, Declared: declared}
}

func (m *module) entries(ctx context.Context, r *http.Request, teams []string) ([]eehooks.PromptEntry, error) {
	bases := m.h.Config(r).Prompts
	snapshot, err := m.h.Store().ScopedPromptInventory(ctx, teams, bases, m.entitlementPolicy(r))
	if err != nil {
		return nil, err
	}
	entries := []eehooks.PromptEntry{}
	for _, state := range snapshot.States {
		entries = append(entries, entryOf(state, bases))
	}
	for _, base := range snapshot.YAML {
		fp, _ := config.PromptFingerprint(base)
		entries = append(entries, eehooks.PromptEntry{PromptState: store.PromptState{ID: base.ID, Team: base.Team, Name: base.Name, Description: base.Description, BaseFingerprint: fp, OwnerActive: true}, Source: "yaml", Declared: true})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].ID != entries[j].ID {
			return entries[i].ID < entries[j].ID
		}
		return entries[i].Team < entries[j].Team
	})
	return entries, nil
}

func (m *module) detail(w http.ResponseWriter, r *http.Request, ctx context.Context, id string, revision int, historical bool) {
	bases := m.h.Config(r).Prompts
	state, version, err := m.h.Store().ScopedPromptDetail(ctx, id, r.URL.Query().Get("team"), revision, m.h.SessionTeams(r), bases, m.entitlementPolicy(r), store.PromptProfileAccess{JSONSchema: m.h.Config(r).Features["prompt_json_schema"]})
	if err != nil {
		m.h.PromptFailure(w, r, err)
		return
	}
	if historical {
		m.h.AdminJSON(w, version)
		return
	}
	entry, accessErr := m.withActions(ctx, r, entryOf(state, bases))
	if accessErr != nil {
		m.h.PromptFailure(w, r, accessErr)
		return
	}
	m.h.AdminJSON(w, map[string]any{"entry": entry, "prompt": version.Prompt, "published_revision": state.PublishedRevision})
}

func (m *module) history(w http.ResponseWriter, r *http.Request, ctx context.Context, id string) {
	bases := m.h.Config(r).Prompts
	state, versions, err := m.h.Store().ScopedPromptVersions(ctx, id, r.URL.Query().Get("team"), m.h.SessionTeams(r), bases, m.entitlementPolicy(r))
	if err != nil {
		m.h.PromptFailure(w, r, err)
		return
	}
	entry, accessErr := m.withActions(ctx, r, entryOf(state, bases))
	if accessErr != nil {
		m.h.PromptFailure(w, r, accessErr)
		return
	}
	m.h.AdminJSON(w, map[string]any{"items": versions, "entry": entry})
}

// withActions adds what the session may do with the prompt. Existing
// read-only profiles remain independent of the authoring state. The host
// applies the flag and the role (PromptAccess).
func (m *module) withActions(ctx context.Context, r *http.Request, entry eehooks.PromptEntry) (eehooks.PromptEntry, error) {
	if _, role, _ := m.h.Session(r); role == "admin" || !m.h.Config(r).Features["prompt_scoped_write"] {
		return entry, nil
	}
	access, err := m.h.PromptAccess(ctx, r)
	if err != nil {
		return entry, err
	}
	actions := access.Prompts[store.PromptRef{Team: entry.Team, ID: entry.ID}]
	entry.Actions = &actions
	return entry, nil
}

// A non-nil policy enables the additional ceiling, including an empty catalog.
// Admin readers never call this scoped path. The immutable request snapshot is
// passed into the same transaction that revalidates role and memberships.
func (m *module) entitlementPolicy(r *http.Request) *config.PlanEntitlementsConfig {
	c := m.h.Config(r)
	if !c.Features["prompt_entitlements"] && !c.Features["feature_plan_entitlements"] {
		return nil
	}
	policy := c.EntitlementPolicy()
	return &policy
}

// access is what the session's teams delegate to it.
func (m *module) access(ctx context.Context, r *http.Request) (store.PromptDelegatedAccess, error) {
	current := m.h.Config(r)
	version, err := m.h.ControlVersion(current)
	if err != nil {
		return store.PromptDelegatedAccess{}, store.ErrConflict
	}
	ctx = store.WithPromptDelegationContext(ctx, current, version, m.h.Base().PromptDelegations)
	return m.h.Store().PromptWriteAccess(ctx, m.h.SessionTeams(r), current.Prompts)
}

// writeContext is the context of a team role's prompt write: the current
// prompt authority, reread, pinned for the request and carried into the
// write's transaction.
func (m *module) writeContext(w http.ResponseWriter, r *http.Request, budget context.Context, cancelBudget context.CancelFunc) (context.Context, context.CancelFunc, bool) {
	if err := m.h.RefreshPromptControl(budget); err != nil {
		cancelBudget()
		m.h.Fail(w, r, 503, "configuration_unavailable", "Current prompt authority unavailable", err)
		return nil, func() {}, false
	}
	current := m.h.Running()
	version, err := m.h.ControlVersion(current)
	if err != nil {
		cancelBudget()
		m.h.Problem(w, 409, "version_conflict", "Configuration changed; refresh current prompt authority")
		return nil, func() {}, false
	}
	if !current.Features["prompt_registry"] || !current.Features["prompt_management"] || !current.Features["prompt_scoped_write"] || !current.Features["prompt_scoped_read"] {
		cancelBudget()
		m.h.Problem(w, 404, "feature_disabled", "Scoped prompt writing is disabled")
		return nil, func() {}, false
	}
	m.h.PinRequestConfig(r, budget, current)
	ctx, cancel, ok := m.h.EntitlementWriteContext(w, r)
	if !ok {
		cancelBudget()
		return nil, func() {}, false
	}
	ctx = store.WithPromptDelegationContext(ctx, current, version, m.h.Base().PromptDelegations)
	return ctx, func() { cancel(); cancelBudget() }, true
}
