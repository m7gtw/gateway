package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func (s *Server) accessGroupsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	c := s.current(r)
	if !c.Features["access_groups"] || (write && !c.Features["access_group_management"]) {
		problem(w, 404, "feature_disabled", "Access groups are disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Control storage unavailable", errNoStorage)
		return false
	}
	return true
}

type accessGroupView struct {
	config.AccessGroup
	Source       string `json:"source"`
	Declared     bool   `json:"declared"`
	ManagedKeys  int64  `json:"managed_key_references"`
	YAMLKeys     int    `json:"yaml_key_references"`
	TeamPolicies int64  `json:"team_policy_references"`
}

// listAccessGroups shows each group with the references it would affect, so an
// editor can see the blast radius of a change before saving it.
func (s *Server) listAccessGroups(w http.ResponseWriter, r *http.Request) {
	if !s.accessGroupsReady(w, r, false) {
		return
	}
	s.controlMu.Lock()
	c, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	items := make([]accessGroupView, 0, len(c.AccessGroups))
	for _, g := range c.AccessGroups {
		ref := config.AccessGroupPrefix + g.ID
		keys, policies, err := s.store.GroupReferences(ctx, ref)
		if err != nil {
			s.fail(w, r, 503, "storage_unavailable", "Access group references unavailable", err)
			return
		}
		yaml := 0
		for _, k := range c.Keys {
			for _, m := range k.AllowedModels {
				if m == ref {
					yaml++
					break
				}
			}
		}
		for _, p := range c.TeamPolicies {
			for _, m := range p.AllowedModels {
				if m == ref {
					policies++
					break
				}
			}
		}
		source := g.Source
		if source == "" {
			source = "yaml"
		}
		declared := false
		for _, base := range s.base.AccessGroups {
			declared = declared || base.ID == g.ID
		}
		items = append(items, accessGroupView{AccessGroup: g, Source: source, Declared: declared, ManagedKeys: keys, YAMLKeys: yaml, TeamPolicies: policies})
	}
	corekit.WriteJSON(w, 200, map[string]any{"version": version, "data": items, "note": "Group references expand on each request and are still intersected with team policies, plan rights and feature flags."})
}

var accessGroupFields = map[string]map[string]bool{"version": nil, "group": {"id": true, "name": true, "description": true, "models": true, "mcp_servers": true, "mcp_tools": true, "disabled": true}}

func (s *Server) upsertAccessGroup(w http.ResponseWriter, r *http.Request) {
	if !s.accessGroupsReady(w, r, true) {
		return
	}
	var input struct {
		Version *int64             `json:"version"`
		Group   config.AccessGroup `json:"group"`
	}
	if !decodeCanonical(w, r, &input, accessGroupFields) {
		return
	}
	input.Group.Name = strings.TrimSpace(input.Group.Name)
	if input.Version == nil || input.Group.ID != r.PathValue("id") {
		problem(w, 400, "invalid_access_group", "Version and matching group ID are required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	if *input.Version != s.version.Load() {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	c, err := cloneConfig(s.config.Load())
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	input.Group.Source = ""
	replaced := false
	for i := range c.AccessGroups {
		if c.AccessGroups[i].ID == input.Group.ID {
			c.AccessGroups[i], replaced = input.Group, true
		}
	}
	if !replaced {
		c.AccessGroups = append(c.AccessGroups, input.Group)
	}
	if err = c.Validate(); err != nil {
		problem(w, 422, "invalid_access_group", err.Error())
		return
	}
	version, err := s.store.UpsertAccessGroup(ctx, input.Group, *input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Access group could not be saved", err)
		return
	}
	if err = s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"version": version, "group": input.Group})
}

func (s *Server) deleteAccessGroup(w http.ResponseWriter, r *http.Request) {
	if !s.accessGroupsReady(w, r, true) {
		return
	}
	var input struct {
		Version *int64 `json:"version"`
	}
	if !decodeCanonical(w, r, &input, map[string]map[string]bool{"version": nil}) {
		return
	}
	if input.Version == nil {
		problem(w, 400, "invalid_version", "Version is required")
		return
	}
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	c, err := cloneConfig(s.config.Load())
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	declared := false
	for _, g := range s.base.AccessGroups {
		declared = declared || g.ID == id
	}
	// Reverting a YAML group restores the base; removing a console group must
	// not strand YAML references either, which whole-snapshot validation finds.
	kept := c.AccessGroups[:0]
	for _, g := range c.AccessGroups {
		if g.ID != id {
			kept = append(kept, g)
		}
	}
	c.AccessGroups = kept
	if declared {
		for _, g := range s.base.AccessGroups {
			if g.ID == id {
				c.AccessGroups = append(c.AccessGroups, g)
			}
		}
	}
	if err = c.Validate(); err != nil {
		problem(w, 409, "access_group_in_use", err.Error())
		return
	}
	version, err := s.store.DeleteAccessGroupOverride(ctx, id, !declared, *input.Version, requestIDOf(r))
	switch {
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
	case errors.Is(err, store.ErrAccessGroupInUse):
		problem(w, 409, "access_group_in_use", "Active managed keys or team policies still reference this group")
	case errors.Is(err, store.ErrAccessGroupNotFound):
		problem(w, 404, "access_group_not_found", "No console override for this group")
	case err != nil:
		s.fail(w, r, 503, "storage_unavailable", "Access group could not be removed", err)
	default:
		if err = s.RefreshControl(ctx); err != nil {
			s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
			return
		}
		corekit.WriteJSON(w, 200, map[string]any{"version": version, "reverted_to_yaml": declared})
	}
}
