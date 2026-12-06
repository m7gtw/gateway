package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func validTeamPolicy(p config.TeamPolicy, c *config.Config) bool {
	if len(p.AllowedModels) > 100 || len(p.Scopes) > 16 {
		return false
	}
	models := map[string]bool{}
	for _, model := range c.Models {
		models[model.ID] = true
	}
	seen := map[string]bool{}
	for _, id := range p.AllowedModels {
		if (!models[id] && !(c.Features["access_groups"] && c.KnownGroupRef(id))) || seen["model:"+id] {
			return false
		}
		seen["model:"+id] = true
	}
	for _, scope := range p.Scopes {
		if scope == "route:*" || !routeScopes[scope] || seen["scope:"+scope] {
			return false
		}
		seen["scope:"+scope] = true
	}
	return true
}

func (s *Server) setTeamPolicy(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "team_policy_management", true) {
		return
	}
	id := r.PathValue("id")
	if !corekit.SafeIdentityID.MatchString(id) {
		problem(w, 400, "invalid_team", "Invalid team ID")
		return
	}
	var input struct {
		Version       *int64    `json:"version"`
		AllowedModels *[]string `json:"allowed_models"`
		Scopes        *[]string `json:"scopes"`
	}
	if !decodeIdentity(w, r, &input) {
		return
	}
	if input.Version == nil || *input.Version < 0 || input.AllowedModels == nil || input.Scopes == nil {
		problem(w, 400, "invalid_team_policy", "Version, allowed_models and scopes are required")
		return
	}
	p := config.TeamPolicy{Team: id, AllowedModels: *input.AllowedModels, Scopes: *input.Scopes}
	if !validTeamPolicy(p, s.current(r)) {
		problem(w, 400, "invalid_team_policy", "Policy references unknown or duplicate models/scopes")
		return
	}
	if err := s.current(r).RoutingHelperGap(p.AllowedModels, p.Scopes); err != nil {
		problem(w, 400, "invalid_team_policy", "Policy "+err.Error())
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	version, err := s.store.SetTeamPolicy(ctx, p, *input.Version, requestIDOf(r))
	switch {
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "team_not_found", "Active team not found")
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Team changed; reload before saving")
	case err != nil:
		s.fail(w, r, 503, "storage_unavailable", "Team policy could not be saved", err)
	default:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"team_id": id, "version": version, "policy": store.TeamPolicyView{AllowedModels: p.AllowedModels, Scopes: p.Scopes, Source: "console"}})
	}
}

func (s *Server) revertTeamPolicy(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "team_policy_management", true) {
		return
	}
	id := r.PathValue("id")
	if !corekit.SafeIdentityID.MatchString(id) {
		problem(w, 400, "invalid_team", "Invalid team ID")
		return
	}
	var input struct {
		Version *int64 `json:"version"`
	}
	if !decodeIdentity(w, r, &input) {
		return
	}
	if input.Version == nil || *input.Version < 0 {
		problem(w, 400, "invalid_team_policy", "Current team version is required")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	version, err := s.store.DeleteTeamPolicyOverride(ctx, id, *input.Version, requestIDOf(r))
	switch {
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "team_not_found", "Active team not found")
	case errors.Is(err, store.ErrTeamPolicyNotFound):
		problem(w, 404, "team_policy_not_found", "No console policy override exists")
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Team changed; reload before reverting")
	case err != nil:
		s.fail(w, r, 503, "storage_unavailable", "Team policy could not be reverted", err)
	default:
		policy := baseTeamPolicy(s.current(r), id)
		view := store.TeamPolicyView{AllowedModels: []string{}, Scopes: []string{}, Source: "default"}
		if policy != nil {
			view.AllowedModels = policy.AllowedModels
			view.Scopes = policy.Scopes
			view.Source = "yaml"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"team_id": id, "version": version, "policy": view})
	}
}

// storedRoutingHelperGap checks the model ceilings kept in storage (console
// team policies and organizations) against a candidate configuration, which
// Validate cannot see: an auto-routing alias edited to use a helper alias a
// stored ceiling leaves out would otherwise route every request to its
// default. The string is the gap; the error is a storage failure.
func (s *Server) storedRoutingHelperGap(ctx context.Context, c *config.Config) (string, error) {
	if c.Features["team_policy_enforcement"] {
		teams, err := s.store.ListTeams(ctx)
		if err != nil {
			return "", err
		}
		ids := make([]string, 0, len(teams))
		for _, t := range teams {
			ids = append(ids, t.ID)
		}
		overrides, err := s.store.TeamPolicyOverrides(ctx, ids)
		if err != nil {
			return "", err
		}
		for _, id := range ids {
			if p, ok := overrides[id]; ok {
				if err := c.RoutingHelperGap(p.AllowedModels, p.Scopes); err != nil {
					return fmt.Sprintf("team policy %q %v", id, err), nil
				}
			}
		}
	}
	if c.Features["organizations"] {
		orgs, err := s.store.ListOrganizations(ctx)
		if err != nil {
			return "", err
		}
		for _, o := range orgs {
			if o.Restricted {
				if err := c.RoutingHelperGap(o.AllowedModels, nil); err != nil {
					return fmt.Sprintf("organization %s: the model ceiling %v", o.ID, err), nil
				}
			}
		}
	}
	return "", nil
}
