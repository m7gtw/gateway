package scim

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

// IdP groups to team membership (idp_team_sync). This revises the
// Decision for membership only: exact group IDs map to existing
// teams as member memberships tagged idp:<group>. The IdP still never
// grants a console role and never creates a team.

func init() {
	eehooks.SCIMRoutes = append(eehooks.SCIMRoutes,
		route("GET /api/admin/idp-team-sync", func(m *module) http.HandlerFunc { return m.getIdPTeamSync }),
		route("PUT /api/admin/idp-team-sync", func(m *module) http.HandlerFunc { return m.putIdPTeamSync }),
		route("DELETE /api/admin/idp-team-sync", func(m *module) http.HandlerFunc { return m.deleteIdPTeamSync }),
	)
	// A federated sign-in reconciles the user's teams from the groups its
	// assertion carries, read under the effective mapping.
	eehooks.SyncLoginTeams = func(h eehooks.SCIMHost, ctx context.Context, c *config.Config, userID, origin string, groups func(config.IdPTeamSync) []string, requestID string) error {
		m := &module{h: h}
		mapping, _, _, err := m.idpTeamMapping(ctx)
		if err != nil {
			return err
		}
		return m.syncIdPTeams(ctx, c, userID, origin, groups(mapping), requestID)
	}
}

// idpTeamMapping resolves the effective mapping and its source (console,
// yaml or none).
func (m *module) idpTeamMapping(ctx context.Context) (config.IdPTeamSync, string, *store.IdPTeamSyncRecord, error) {
	rec, err := m.h.Store().IdPTeamSyncSettings(ctx)
	if err != nil {
		return config.IdPTeamSync{}, "", nil, err
	}
	if rec.Body != nil {
		var policy config.IdPTeamSync
		if err := json.Unmarshal(rec.Body, &policy); err != nil {
			return policy, "console", rec, errors.New("stored IdP team mapping is malformed")
		}
		return policy.Effective(), "console", rec, nil
	}
	if m.h.Base().Admin.IdPTeamSync == nil {
		return config.IdPTeamSync{}.Effective(), "none", rec, nil
	}
	return m.h.Base().Admin.IdPTeamSync.Effective(), "yaml", rec, nil
}

func (m *module) idpTeamSyncReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !m.h.ConsoleUsers(w, r, write) {
		return false
	}
	if !m.h.Config(r).Features["idp_team_sync"] {
		m.h.Problem(w, 404, "feature_disabled", "IdP team sync is disabled")
		return false
	}
	return true
}

func (m *module) writeIdPTeamSync(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	policy, source, rec, err := m.idpTeamMapping(ctx)
	if rec == nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "IdP team mapping unavailable", err)
		return
	}
	base := config.IdPTeamSync{}.Effective()
	if m.h.Base().Admin.IdPTeamSync != nil {
		base = m.h.Base().Admin.IdPTeamSync.Effective()
	}
	body := map[string]any{"version": rec.Version, "source": source, "effective": policy, "base": base, "note": "Applied at the next sign-in or SCIM update of each user; only idp: memberships are added or removed."}
	if err != nil {
		body["error"] = err.Error()
	}
	if rec.Version > 0 {
		body["updated_by"], body["updated_at"] = rec.UpdatedBy, rec.UpdatedAt
	}
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, 200, body)
}

func (m *module) getIdPTeamSync(w http.ResponseWriter, r *http.Request) {
	if !m.idpTeamSyncReady(w, r, false) {
		return
	}
	m.writeIdPTeamSync(w, r)
}

func (m *module) putIdPTeamSync(w http.ResponseWriter, r *http.Request) {
	if !m.idpTeamSyncReady(w, r, true) {
		return
	}
	var body struct {
		Version             *int64                  `json:"version"`
		Source              string                  `json:"source"`
		OIDCGroupsClaim     string                  `json:"oidc_groups_claim"`
		SAMLGroupsAttribute string                  `json:"saml_groups_attribute"`
		Mappings            []config.IdPTeamMapping `json:"mappings"`
	}
	if !m.h.DecodeCanonicalLimit(w, r, &body, map[string]map[string]bool{"version": nil, "source": nil, "oidc_groups_claim": nil, "saml_groups_attribute": nil, "mappings": nil}, 128<<10) {
		return
	}
	if body.Version == nil || *body.Version < 0 {
		m.h.Problem(w, 400, "invalid_idp_team_sync", "Send the current version")
		return
	}
	policy := config.IdPTeamSync{Source: body.Source, OIDCGroupsClaim: body.OIDCGroupsClaim, SAMLGroupsAttribute: body.SAMLGroupsAttribute, Mappings: body.Mappings}
	if policy.Mappings == nil {
		policy.Mappings = []config.IdPTeamMapping{}
	}
	if err := policy.Validate(); err != nil {
		m.h.Problem(w, 400, "invalid_idp_team_sync", err.Error())
		return
	}
	raw, err := json.Marshal(policy)
	if err != nil {
		m.h.Fail(w, r, 500, "internal_error", "Cannot encode the IdP team mapping", err)
		return
	}
	teams := map[string]bool{}
	for _, mapping := range policy.Mappings {
		teams[mapping.Team] = true
	}
	list := make([]string, 0, len(teams))
	for t := range teams {
		list = append(list, t)
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if _, err := m.h.Store().SetIdPTeamSyncSettings(ctx, raw, list, *body.Version, m.h.ConsoleActor(r), m.h.RequestID(r)); err != nil {
		m.idpTeamSyncProblem(w, r, err)
		return
	}
	m.writeIdPTeamSync(w, r)
}

func (m *module) deleteIdPTeamSync(w http.ResponseWriter, r *http.Request) {
	if !m.idpTeamSyncReady(w, r, true) {
		return
	}
	var body struct {
		Version *int64 `json:"version"`
	}
	if !m.h.DecodeCanonical(w, r, &body, map[string]map[string]bool{"version": nil}) {
		return
	}
	if body.Version == nil || *body.Version < 0 {
		m.h.Problem(w, 400, "invalid_idp_team_sync", "Send the current version")
		return
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	if _, err := m.h.Store().SetIdPTeamSyncSettings(ctx, nil, nil, *body.Version, m.h.ConsoleActor(r), m.h.RequestID(r)); err != nil {
		m.idpTeamSyncProblem(w, r, err)
		return
	}
	m.writeIdPTeamSync(w, r)
}

func (m *module) idpTeamSyncProblem(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrConflict):
		m.h.Problem(w, 409, "version_conflict", "The mapping changed; reload before saving")
	case errors.Is(err, store.ErrIdentityNotFound):
		m.h.Problem(w, 400, "invalid_idp_team_sync", "Every mapped team must be an active team, and a revert needs a console override")
	default:
		m.h.Fail(w, r, 503, "storage_unavailable", "IdP team mapping could not be saved", err)
	}
}

// desiredIdPTeams maps each team to the smallest asserted group that maps
// it. Groups outside the mapping are ignored; nothing creates a team.
func desiredIdPTeams(m config.IdPTeamSync, groups []string) map[string]string {
	present := map[string]bool{}
	for _, g := range groups {
		present[g] = true
	}
	desired := map[string]string{}
	for _, mapping := range m.Mappings {
		if !present[mapping.Group] {
			continue
		}
		if current, ok := desired[mapping.Team]; !ok || mapping.Group < current {
			desired[mapping.Team] = mapping.Group
		}
	}
	return desired
}

// syncIdPTeams reconciles one user's idp: memberships with groups from
// origin (oidc, saml or scim). It runs only when the flag is on and the
// configured source matches.
func (m *module) syncIdPTeams(ctx context.Context, c *config.Config, userID, origin string, groups []string, requestID string) error {
	if !c.Features["idp_team_sync"] || m.h.Store() == nil || userID == "" {
		return nil
	}
	policy, _, _, err := m.idpTeamMapping(ctx)
	if err != nil {
		return err
	}
	wantSource := "login"
	if origin == "scim" {
		wantSource = "scim"
	}
	if policy.Source != wantSource {
		return nil
	}
	added, removed, err := m.h.Store().SyncIdPTeams(ctx, userID, desiredIdPTeams(policy, groups), origin, requestID)
	if err != nil {
		return err
	}
	if len(added)+len(removed) > 0 {
		m.h.Log().InfoContext(ctx, "idp_team_sync", "request_id", requestID, "user_id", userID, "origin", origin, "added", len(added), "removed", len(removed))
	}
	return nil
}

// syncSCIMTeams reconciles every listed user from its SCIM group data.
func (m *module) syncSCIMTeams(ctx context.Context, c *config.Config, userIDs []string, requestID string) error {
	if !c.Features["idp_team_sync"] || m.h.Store() == nil {
		return nil
	}
	seen := map[string]bool{}
	sort.Strings(userIDs)
	for _, id := range userIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		groups, err := m.h.Store().SCIMUserGroupIDs(ctx, id)
		if err != nil {
			return err
		}
		if err := m.syncIdPTeams(ctx, c, id, "scim", groups, requestID); err != nil {
			return err
		}
	}
	return nil
}
