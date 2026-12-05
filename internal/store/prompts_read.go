package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

// promptVersion reads one revision of the team's prompt.
func promptVersion(ctx context.Context, tx pgx.Tx, id, team string, revision int) (PromptVersion, error) {
	var v PromptVersion
	var body string
	err := tx.QueryRow(ctx, `SELECT revision,content_hash,base_fingerprint,source,created_at,actor,request_id,body FROM gateway_prompt_revisions WHERE team=$1 AND prompt_id=$2 AND revision=$3`, team, id, revision).Scan(&v.Revision, &v.ContentHash, &v.BaseFingerprint, &v.Source, &v.CreatedAt, &v.Actor, &v.RequestID, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrPromptNotFound
	}
	if err != nil {
		return v, err
	}
	if len(body) > config.MaxPromptJSONBytes {
		return v, ErrPromptCapacity
	}
	if err = json.Unmarshal([]byte(body), &v.Prompt); err != nil {
		return v, err
	}
	fingerprint, err := config.PromptFingerprint(v.Prompt)
	if err != nil {
		return v, err
	}
	if fingerprint != v.ContentHash || v.Prompt.ID != id || v.Prompt.Team != team {
		return v, ErrConflict
	}
	return v, nil
}

func (s *Store) PromptInventory(ctx context.Context) ([]PromptState, error) {
	items := []PromptState{}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err = lockPromptAdmin(ctx, tx, false); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT `+promptStateColumns+` FROM gateway_prompt_states ORDER BY id,team LIMIT 1001`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		state, err := scanPromptState(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		items = append(items, state)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(items) > config.MaxPromptEntries {
		return nil, ErrPromptCapacity
	}
	return items, tx.Commit(ctx)
}

// PromptDetail reads a revision of the team's prompt (0: the current one,
// or the published one when the profile asks); an empty team means the
// only stored prompt of the ID (ErrPromptAmbiguous when several teams hold
// one).
func (s *Store) PromptDetail(ctx context.Context, id, team string, revision int, profile ...PromptProfileAccess) (PromptState, PromptVersion, error) {
	tx, err := beginScopedPromptRead(ctx, s.pool, len(profile) > 0 && profile[0].Entitlements != nil)
	if err != nil {
		return PromptState{}, PromptVersion{}, err
	}
	defer tx.Rollback(ctx)
	if err = lockPromptAdmin(ctx, tx, false); err != nil {
		return PromptState{}, PromptVersion{}, err
	}
	if team, err = resolvePromptTeam(ctx, tx, id, team, ""); err != nil {
		return PromptState{}, PromptVersion{}, err
	}
	state, err := readPromptState(ctx, tx, id, team, false)
	if err != nil {
		return state, PromptVersion{}, err
	}
	if revision == 0 {
		revision = state.CurrentRevision
		if len(profile) > 0 && profile[0].Published && state.PublishedRevision != nil {
			revision = *state.PublishedRevision
		}
	}
	version, err := promptVersion(ctx, tx, id, team, revision)
	if err != nil {
		return state, version, err
	}
	if state.Team != version.Prompt.Team {
		return state, version, ErrConflict
	}
	if len(profile) > 0 {
		if err = checkPromptProfileAccess(ctx, tx, version.Prompt, profile[0]); err != nil {
			return state, version, err
		}
	}
	return state, version, tx.Commit(ctx)
}

// PromptVersions lists the revisions of the team's prompt; an empty team
// means the only stored prompt of the ID.
func (s *Store) PromptVersions(ctx context.Context, id, team string) ([]PromptRevision, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err = lockPromptAdmin(ctx, tx, false); err != nil {
		return nil, err
	}
	if team, err = resolvePromptTeam(ctx, tx, id, team, ""); err != nil {
		return nil, err
	}
	if _, err = readPromptState(ctx, tx, id, team, false); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT revision,content_hash,base_fingerprint,source,created_at,actor,request_id FROM gateway_prompt_revisions WHERE team=$1 AND prompt_id=$2 ORDER BY revision DESC LIMIT 100`, team, id)
	if err != nil {
		return nil, err
	}
	items := []PromptRevision{}
	for rows.Next() {
		var v PromptRevision
		if err = rows.Scan(&v.Revision, &v.ContentHash, &v.BaseFingerprint, &v.Source, &v.CreatedAt, &v.Actor, &v.RequestID); err != nil {
			rows.Close()
			return nil, err
		}
		items = append(items, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	return items, tx.Commit(ctx)
}

func (s *Store) RenderPublishedPrompt(ctx context.Context, id, team string, expected int64, base PromptBase, variables map[string]string) (PromptVersion, []config.PromptMessage, error) {
	raw, err := json.Marshal(variables)
	if err != nil {
		return PromptVersion{}, nil, err
	}
	if variables == nil {
		raw = []byte("{}")
	}
	return s.RenderPublishedPromptJSON(ctx, id, team, expected, base, raw, PromptProfileAccess{})
}

// RenderPublishedPromptJSON renders the publication of the team's prompt;
// an empty team means the only prompt of the ID (resolvePromptTeam).
func (s *Store) RenderPublishedPromptJSON(ctx context.Context, id, team string, expected int64, base PromptBase, variables json.RawMessage, access PromptProfileAccess) (PromptVersion, []config.PromptMessage, error) {
	if err := validatePromptBase(base); err != nil {
		return PromptVersion{}, nil, err
	}
	// Ownership is immutable. Resolve it before acquiring ordered actor/team
	// locks; the state is re-read under the same transaction after those locks.
	team, err := resolvePromptTeam(ctx, s.pool, id, team, declaredTeam(base))
	if err != nil {
		return PromptVersion{}, nil, err
	}
	tx, err := beginScopedPromptRead(ctx, s.pool, access.Entitlements != nil)
	if err != nil {
		return PromptVersion{}, nil, err
	}
	defer tx.Rollback(ctx)
	if err = lockPromptAdmin(ctx, tx, false); err != nil {
		return PromptVersion{}, nil, err
	}
	if err = lockPromptOwner(ctx, tx, team); err != nil {
		return PromptVersion{}, nil, err
	}
	state, err := scanPromptState(tx.QueryRow(ctx, `SELECT `+promptStateColumns+` FROM gateway_prompt_states WHERE team=$1 AND id=$2 FOR SHARE`, team, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return PromptVersion{}, nil, ErrPromptNotFound
	} else if err != nil {
		return PromptVersion{}, nil, err
	}
	if state.Version != expected {
		return PromptVersion{}, nil, ErrConflict
	}
	if state.Team != team || (base.Definition != nil && base.Definition.Team != team) {
		return PromptVersion{}, nil, ErrConflict
	}
	if state.Deleted || state.Disabled || state.PublishedRevision == nil {
		return PromptVersion{}, nil, ErrPromptDisabled
	}
	v, err := promptVersion(ctx, tx, id, team, *state.PublishedRevision)
	if err != nil {
		return v, nil, err
	}
	if state.BaseFingerprint != base.Fingerprint || v.BaseFingerprint != base.Fingerprint {
		return v, nil, ErrPromptBaseChanged
	}
	if v.Prompt.Team != state.Team {
		return v, nil, ErrConflict
	}
	if err = checkPromptProfileAccess(ctx, tx, v.Prompt, access); err != nil {
		return v, nil, err
	}
	messages, err := config.RenderPromptJSON(v.Prompt, variables)
	if errors.Is(err, config.ErrPromptVariableShape) {
		return v, nil, config.ErrPromptVariableShape
	}
	if err != nil {
		return v, nil, ErrPromptVariables
	}
	return v, messages, tx.Commit(ctx)
}

func (s *Store) PromptOwnerActivity(ctx context.Context, teams []string) (map[string]bool, error) {
	if len(teams) > config.MaxPromptEntries {
		return nil, ErrPromptCapacity
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err = lockPromptAdmin(ctx, tx, false); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT id FROM gateway_teams WHERE id=ANY($1::text[]) AND deleted_at IS NULL`, teams)
	if err != nil {
		return nil, err
	}
	result := map[string]bool{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		result[id] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	return result, tx.Commit(ctx)
}
