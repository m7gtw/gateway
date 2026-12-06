package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

// promptEntry is one prompt of a registry listing.
type promptEntry = eehooks.PromptEntry

func (s *Server) promptsEnabled(w http.ResponseWriter, r *http.Request, write, render bool) bool {
	w.Header().Set("Cache-Control", "private, no-store")
	if !s.requireSession(w, r, write || render) {
		return false
	}
	session, _ := s.readSession(r)
	if session.Role != "admin" && (render || !corekit.ScopedConsoleRole(session.Role) || (write && session.Role != "user" && session.Role != "team_admin")) {
		problem(w, 403, "role_forbidden", "Prompt content requires a global administrator")
		return false
	}
	c := s.current(r)
	if session.Role != "admin" && !c.Features["prompt_scoped_read"] {
		problem(w, 404, "feature_disabled", "Scoped prompt reading is disabled")
		return false
	}
	if write && session.Role != "admin" && !c.Features["prompt_scoped_write"] {
		problem(w, 404, "feature_disabled", "Scoped prompt writing is disabled")
		return false
	}
	if !c.Features["prompt_registry"] || (write && !c.Features["prompt_management"]) || (render && !c.Features["prompt_render"]) {
		problem(w, 404, "feature_disabled", "This prompt operation is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Prompt registry unavailable", errNoStorage)
		return false
	}
	return true
}

// promptBase is the YAML base of the team's prompt of the ID: the YAML
// definition of the ID when it is that team's (any team's when team is
// empty), since a definition is the base of its own team's prompt only.
func (s *Server) promptBase(r *http.Request, id, team string) (store.PromptBase, error) {
	base := store.PromptBase{Declared: []store.PromptRef{}}
	for _, entry := range s.current(r).Prompts {
		base.Declared = append(base.Declared, store.PromptRef{Team: entry.Team, ID: entry.ID})
		if entry.ID == id && (team == "" || entry.Team == team) {
			copy := entry
			base.Definition = &copy
			fingerprint, err := config.PromptFingerprint(entry)
			if err != nil {
				return base, err
			}
			base.Fingerprint = fingerprint
		}
	}
	return base, nil
}

func (s *Server) promptFailure(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrPromptDelegationDisabled):
		problem(w, 404, "feature_disabled", "Scoped prompt writing or publication is disabled")
	case errors.Is(err, store.ErrPromptDelegationDenied), errors.Is(err, store.ErrEntitlementLicense):
		problem(w, 403, "prompt_action_forbidden", "Current delegated authority, plan and license must admit this action")
	case errors.Is(err, store.ErrPromptDelegationBaseChanged):
		problem(w, 409, "delegation_base_changed", "Declared delegation policy changed; a global administrator must review it")
	case errors.Is(err, store.ErrPromptProtected):
		problem(w, 409, "prompt_protected", "Current operator policy depends on this published prompt revision")
	case errors.Is(err, store.ErrPromptDraftOnly):
		problem(w, 409, "draft_only", "Scoped saving may append only an active owned draft without changing publication or availability")
	case errors.Is(err, store.ErrPromptProfileDisabled):
		problem(w, 404, "feature_disabled", "Typed prompt schemas are disabled")
	case errors.Is(err, store.ErrPromptEntitlement):
		problem(w, 403, "entitlement_forbidden", "The plan does not include typed prompt content")
	case errors.Is(err, config.ErrPromptVariableShape):
		problem(w, 400, "invalid_request", "Variables must be an object of strings for flat_strings_v1")
	case errors.Is(err, store.ErrPromptNotFound):
		problem(w, 404, "prompt_not_found", "Prompt or revision not found")
	case errors.Is(err, store.ErrPromptAmbiguous):
		problem(w, 409, "prompt_ambiguous", "Several teams hold a prompt of this ID; name its team with the team parameter")
	case errors.Is(err, store.ErrTeamForbidden):
		problem(w, 403, "role_forbidden", "Global administrator role is required")
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 409, "owner_inactive", "Prompt owner must be an active team")
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Prompt version or immutable ownership changed; refresh before retrying")
	case errors.Is(err, store.ErrPromptBaseChanged):
		problem(w, 409, "base_changed", "YAML base changed; review the current fingerprint before saving or publishing")
	case errors.Is(err, store.ErrPromptDisabled):
		problem(w, 409, "prompt_unavailable", "Prompt is disabled, deleted or not published")
	case errors.Is(err, store.ErrPromptCapacity):
		problem(w, 409, "prompt_capacity", "Prompt or revision capacity reached; no history was removed")
	case errors.Is(err, store.ErrPromptVariables):
		problem(w, 422, "invalid_variables", "Variables violate the prompt profile or output bounds")
	default:
		s.fail(w, r, 503, "storage_unavailable", "Prompt registry temporarily unavailable", err)
	}
}

func promptIDFromRequest(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !config.ValidPromptID(id) {
		problem(w, 400, "invalid_id", "Invalid prompt ID")
		return "", false
	}
	return id, true
}

func (s *Server) promptEntries(ctx context.Context, r *http.Request) ([]promptEntry, error) {
	session, _ := s.readSession(r)
	if session.Role != "admin" {
		entries, err := s.scopedPromptEntries(ctx, r, session.TeamIDs)
		if err != nil {
			return nil, err
		}
		return s.withPromptActions(ctx, r, entries)
	}
	persisted, err := s.store.PromptInventory(ctx)
	if err != nil {
		return nil, err
	}
	// A prompt is its team's and its ID: a YAML definition merges with the
	// stored prompt of its own team only.
	entries := map[store.PromptRef]promptEntry{}
	teams := []string{}
	seenTeams := map[string]bool{}
	for _, p := range s.current(r).Prompts {
		hash, err := config.PromptFingerprint(p)
		if err != nil {
			return nil, err
		}
		entries[store.PromptRef{Team: p.Team, ID: p.ID}] = promptEntry{PromptState: store.PromptState{ID: p.ID, Team: p.Team, Name: p.Name, Description: p.Description, Disabled: p.Disabled, BaseFingerprint: hash}, Source: "yaml", Declared: true}
		if !seenTeams[p.Team] {
			teams = append(teams, p.Team)
			seenTeams[p.Team] = true
		}
	}
	activity, err := s.store.PromptOwnerActivity(ctx, teams)
	if err != nil {
		return nil, err
	}
	for id, entry := range entries {
		entry.OwnerActive = activity[entry.Team]
		entries[id] = entry
	}
	for _, state := range persisted {
		ref := store.PromptRef{Team: state.Team, ID: state.ID}
		base, declared := entries[ref]
		source := "yaml"
		if state.Override {
			source = "console"
		}
		entry := promptEntry{PromptState: state, Source: source, Declared: declared, BaseChanged: state.BaseFingerprint != base.BaseFingerprint}
		entry.BaseFingerprint = base.BaseFingerprint
		if declared && !state.Override {
			entry.Name = base.Name
			entry.Description = base.Description
			entry.Disabled = base.Disabled || state.Deleted
		}
		entries[ref] = entry
	}
	if len(entries) > config.MaxPromptEntries {
		return nil, store.ErrPromptCapacity
	}
	result := make([]promptEntry, 0, len(entries))
	for _, entry := range entries {
		result = append(result, entry)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].ID != result[j].ID {
			return result[i].ID < result[j].ID
		}
		return result[i].Team < result[j].Team
	})
	return result, nil
}

func (s *Server) promptsList(w http.ResponseWriter, r *http.Request) {
	if !s.promptsEnabled(w, r, false, false) {
		return
	}
	offset := 0
	var err error
	q := r.URL.Query()
	if q.Get("offset") != "" {
		offset, err = strconv.Atoi(q.Get("offset"))
	}
	if err != nil || len(q["offset"]) > 1 || offset < 0 || offset > 1000 {
		problem(w, 400, "invalid_offset", "Offset must be 0–1000")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	entries, err := s.promptEntries(ctx, r)
	if err != nil {
		s.promptFailure(w, r, err)
		return
	}
	end := offset + 50
	if end > len(entries) {
		end = len(entries)
	}
	if offset > len(entries) {
		offset = len(entries)
	}
	page := entries[offset:end]
	s.promptTrafficCounts(ctx, r, page)
	more := end < len(entries)
	next := 0
	if more {
		next = end
	}
	adminJSONResponse(w, map[string]any{"items": page, "has_more": more, "next_offset": next, "limits": map[string]int{"templates": config.MaxPromptEntries, "revisions": config.MaxPromptRevisions, "json_bytes": config.MaxPromptJSONBytes}})
}

func (s *Server) promptEntry(ctx context.Context, r *http.Request, id string) (promptEntry, error) {
	entries, err := s.promptEntries(ctx, r)
	if err != nil {
		return promptEntry{}, err
	}
	return pickPromptEntry(entries, id, r.URL.Query().Get("team"))
}

// pickPromptEntry is the prompt a route names among the entries the
// session sees: the one of the ID and, when team is given, of that team. A
// prompt ID is its team's own, so without a team the ID may name several
// prompts (store.ErrPromptAmbiguous).
func pickPromptEntry(entries []promptEntry, id, team string) (promptEntry, error) {
	var found []promptEntry
	for _, entry := range entries {
		if entry.ID == id && entry.Team != "" && (team == "" || entry.Team == team) {
			found = append(found, entry)
		}
	}
	switch len(found) {
	case 0:
		return promptEntry{}, store.ErrPromptNotFound
	case 1:
		return found[0], nil
	}
	return promptEntry{}, store.ErrPromptAmbiguous
}

// All mutating and preview operations reject ambiguous JSON keys, unknown
// fields and deeply nested input before typed decoding. Values are never logged.
func decodePromptInput(w http.ResponseWriter, r *http.Request, out any) bool {
	return decodePromptInputProfile(w, r, out, false)
}
func decodePromptInputProfile(w http.ResponseWriter, r *http.Request, out any, typedVariables bool) bool {
	raw, ok := readAdminJSONObjectDepth(w, r, config.MaxPromptJSONBytes, 24)
	if !ok {
		return false
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope == nil {
		problem(w, 400, "invalid_request", "A JSON object is required")
		return false
	}
	for name := range envelope {
		if name != "version" && name != "expected_base_fingerprint" && name != "prompt" && name != "revision" && name != "variables" {
			problem(w, 400, "invalid_request", "Unknown prompt request field")
			return false
		}
	}
	if variables, present := envelope["variables"]; present {
		var err error
		if typedVariables {
			err = config.ValidatePromptVariablesJSON(variables)
		} else {
			var checked promptRenderVariables
			err = checked.UnmarshalJSON(variables)
		}
		if err != nil {
			problem(w, 400, "invalid_request", "Render variables must be a bounded JSON object")
			return false
		}
	}
	return decodeAdminJSONBytes(w, raw, out)
}
