package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

// PromptScopedInventory contains only currently authorized rows and bare YAML
// definitions. No foreign inventory is returned for a caller-side filter.
type PromptScopedInventory struct {
	States []PromptState
	YAML   []config.PromptDefinition
}

type scopedPromptBase struct {
	Team        string `json:"team"`
	Fingerprint string `json:"fingerprint"`
	Disabled    bool   `json:"disabled"`
}

func lockPromptReader(ctx context.Context, tx pgx.Tx, ingress []string) ([]string, error) {
	actor := auditActor(ctx)
	if actor == "" || actor == "bootstrap_admin" || actor == "bootstrap_viewer" || len(ingress) == 0 || len(ingress) > 20 {
		return nil, ErrTeamForbidden
	}
	var role string
	err := tx.QueryRow(ctx, `SELECT role FROM gateway_console_users WHERE id=$1 AND disabled_at IS NULL FOR SHARE`, actor).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTeamForbidden
	}
	if err != nil {
		return nil, err
	}
	if role != "user" && role != "team_viewer" && role != "team_admin" {
		return nil, ErrTeamForbidden
	}
	rows, err := tx.Query(ctx, `SELECT t.id FROM gateway_teams t JOIN gateway_effective_user_teams m ON m.team_id=t.id WHERE m.user_id=$1 AND t.deleted_at IS NULL AND t.id=ANY($2::text[]) ORDER BY t.id FOR SHARE OF t`, actor, ingress)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	teams := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		teams = append(teams, id)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(teams) == 0 {
		return nil, ErrTeamForbidden
	}
	return teams, nil
}

// User then ordered team locks fence role/membership changes. State locks fence
// disable/delete while a detail or historical revision is being selected.
func scopedPromptSnapshot(ctx context.Context, tx pgx.Tx, ingress []string, bases []config.PromptDefinition, entitlements *config.PlanEntitlementsConfig) (PromptScopedInventory, error) {
	result := PromptScopedInventory{States: []PromptState{}, YAML: []config.PromptDefinition{}}
	teams, err := lockPromptReader(ctx, tx, ingress)
	if err != nil {
		return result, err
	}
	if entitlements != nil {
		teams, err = entitledPromptTeams(ctx, tx, teams, *entitlements)
		if err != nil {
			return result, err
		}
	}
	if len(bases) > config.MaxPromptEntries {
		return result, ErrPromptCapacity
	}
	metadata := map[string]scopedPromptBase{}
	definitions := map[string]config.PromptDefinition{}
	for _, base := range bases {
		fp, e := config.PromptFingerprint(base)
		if e != nil {
			return result, e
		}
		metadata[base.ID] = scopedPromptBase{base.Team, fp, base.Disabled}
		definitions[base.ID] = base
	}
	raw, err := json.Marshal(metadata)
	if err != nil {
		return result, err
	}
	// Filtering precedes LIMIT and the YAML merge. A persisted/base mismatch is
	// hidden even for the same owner; it needs explicit administrator
	// reconciliation. A YAML definition is the base of its own team's prompt
	// only: another team's prompt of the same ID has no base.
	rows, err := tx.Query(ctx, `SELECT `+promptStateColumns+` FROM gateway_prompt_states
 WHERE team=ANY($1::text[]) AND NOT disabled AND NOT deleted
 AND base_fingerprint=CASE WHEN $2::jsonb->id->>'team'=team THEN $2::jsonb->id->>'fingerprint' ELSE '' END
 AND NOT COALESCE($2::jsonb->id->>'team'=team AND ($2::jsonb->id->>'disabled')::boolean,false)
 AND EXISTS(SELECT 1 FROM gateway_prompt_revisions v WHERE v.team=gateway_prompt_states.team AND v.prompt_id=gateway_prompt_states.id AND v.revision=current_revision AND v.body::jsonb->>'team'=team)
 ORDER BY id,team LIMIT 1001 FOR SHARE`, teams, string(raw))
	if err != nil {
		return result, err
	}
	for rows.Next() {
		state, e := scanPromptState(rows)
		if e != nil {
			rows.Close()
			return result, e
		}
		result.States = append(result.States, state)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return result, err
	}
	if len(result.States) > config.MaxPromptEntries {
		return result, ErrPromptCapacity
	}
	// A bare YAML definition is listed while its team stores no prompt of
	// its ID: stored state, including disabled, deleted, stale and corrupt
	// state, is never resurrected as its base.
	rows, err = tx.Query(ctx, `SELECT b.key FROM jsonb_each($2::jsonb) b WHERE b.value->>'team'=ANY($1::text[]) AND NOT (b.value->>'disabled')::boolean AND NOT EXISTS(SELECT 1 FROM gateway_prompt_states s WHERE s.team=b.value->>'team' AND s.id=b.key) ORDER BY b.key LIMIT 1001`, teams, string(raw))
	if err != nil {
		return result, err
	}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return result, err
		}
		result.YAML = append(result.YAML, definitions[id])
	}
	err = rows.Err()
	rows.Close()
	if len(result.States)+len(result.YAML) > config.MaxPromptEntries {
		return result, ErrPromptCapacity
	}
	return result, err
}
func (s *Store) ScopedPromptInventory(ctx context.Context, ingress []string, bases []config.PromptDefinition, entitlements *config.PlanEntitlementsConfig) (PromptScopedInventory, error) {
	tx, err := beginScopedPromptRead(ctx, s.pool, entitlements != nil)
	if err != nil {
		return PromptScopedInventory{}, err
	}
	defer tx.Rollback(ctx)
	result, err := scopedPromptSnapshot(ctx, tx, ingress, bases, entitlements)
	if err != nil {
		return result, err
	}
	return result, tx.Commit(ctx)
}

// scopedPromptFind is the reader's prompt of the ID: its team's when team
// is given, else the only one among the reader's teams (ErrPromptAmbiguous
// when several of them hold one).
func scopedPromptFind(snapshot PromptScopedInventory, id, team string) (PromptState, *config.PromptDefinition, error) {
	var found []PromptState
	var definition *config.PromptDefinition
	for _, state := range snapshot.States {
		if state.ID == id && (team == "" || state.Team == team) {
			found = append(found, state)
		}
	}
	for _, base := range snapshot.YAML {
		if base.ID == id && (team == "" || base.Team == team) {
			fp, _ := config.PromptFingerprint(base)
			found = append(found, PromptState{ID: id, Team: base.Team, Name: base.Name, Description: base.Description, OwnerActive: true, BaseFingerprint: fp})
			definition = &base
		}
	}
	// The snapshot lists a bare definition only while its team stores no
	// prompt of its ID, so a single match is either a stored prompt or a
	// definition.
	switch len(found) {
	case 0:
		return PromptState{}, nil, ErrPromptNotFound
	case 1:
		return found[0], definition, nil
	}
	return PromptState{}, nil, ErrPromptAmbiguous
}

// ScopedPromptDetail reads a revision of the reader's prompt of the ID (its
// team's when team is given; see scopedPromptFind).
func (s *Store) ScopedPromptDetail(ctx context.Context, id, team string, revision int, ingress []string, bases []config.PromptDefinition, entitlements *config.PlanEntitlementsConfig, profile ...PromptProfileAccess) (PromptState, PromptVersion, error) {
	tx, err := beginScopedPromptRead(ctx, s.pool, entitlements != nil)
	if err != nil {
		return PromptState{}, PromptVersion{}, err
	}
	defer tx.Rollback(ctx)
	snapshot, err := scopedPromptSnapshot(ctx, tx, ingress, bases, entitlements)
	if err != nil {
		return PromptState{}, PromptVersion{}, err
	}
	state, base, err := scopedPromptFind(snapshot, id, team)
	if err != nil {
		return state, PromptVersion{}, err
	}
	var v PromptVersion
	if base != nil {
		if revision != 0 {
			return state, v, ErrPromptNotFound
		}
		v.Prompt = *base
	} else {
		if revision == 0 {
			revision = state.CurrentRevision
		}
		v, err = promptVersion(ctx, tx, id, state.Team, revision)
		if err != nil {
			return state, PromptVersion{}, err
		}
		if v.Prompt.Team != state.Team {
			return state, PromptVersion{}, ErrPromptNotFound
		}
	}
	access := PromptProfileAccess{Entitlements: entitlements}
	if len(profile) > 0 {
		access.JSONSchema = profile[0].JSONSchema
	}
	if err = checkPromptProfileAccess(ctx, tx, v.Prompt, access); err != nil {
		return state, PromptVersion{}, err
	}
	v.Actor = ""
	v.RequestID = ""
	return state, v, tx.Commit(ctx)
}

// ScopedPromptVersions lists the revisions of the reader's prompt of the ID
// (its team's when team is given; see scopedPromptFind).
func (s *Store) ScopedPromptVersions(ctx context.Context, id, team string, ingress []string, bases []config.PromptDefinition, entitlements *config.PlanEntitlementsConfig) (PromptState, []PromptRevision, error) {
	tx, err := beginScopedPromptRead(ctx, s.pool, entitlements != nil)
	if err != nil {
		return PromptState{}, nil, err
	}
	defer tx.Rollback(ctx)
	snapshot, err := scopedPromptSnapshot(ctx, tx, ingress, bases, entitlements)
	if err != nil {
		return PromptState{}, nil, err
	}
	state, _, err := scopedPromptFind(snapshot, id, team)
	if err != nil {
		return state, nil, err
	}
	items := []PromptRevision{}
	if state.CurrentRevision > 0 {
		rows, e := tx.Query(ctx, `SELECT revision,content_hash,base_fingerprint,source,created_at,actor,request_id FROM gateway_prompt_revisions WHERE team=$1 AND prompt_id=$2 AND body::jsonb->>'team'=$1 ORDER BY revision DESC LIMIT 100`, state.Team, id)
		if e != nil {
			return state, nil, e
		}
		for rows.Next() {
			var v PromptRevision
			if e = rows.Scan(&v.Revision, &v.ContentHash, &v.BaseFingerprint, &v.Source, &v.CreatedAt, &v.Actor, &v.RequestID); e != nil {
				rows.Close()
				return state, nil, e
			}
			v.Actor = ""
			v.RequestID = ""
			items = append(items, v)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return state, nil, e
		}
	}
	return state, items, tx.Commit(ctx)
}
