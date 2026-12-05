package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Improve a prompt revision (prompt_improve): the chat alias
// each team chose for the suggestions of its prompts. There is no default:
// a team without a row has no Improve. The calls themselves are helper
// calls (helper_kind prompt_improve) recorded like every other.

// PromptImproveSetting is one team's choice.
type PromptImproveSetting struct {
	Team      string    `json:"team"`
	Model     string    `json:"model"`
	UpdatedAt time.Time `json:"updated_at"`
	UpdatedBy string    `json:"updated_by,omitempty"`
}

// migratePromptImprove (v276) adds the settings table and admits the
// helper kind. The CHECK is replaced NOT VALID, as before: existing rows
// satisfy the wider list and the table is not scanned under the lock.
func migratePromptImprove(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=276)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_prompt_improve_settings(
 team_id TEXT PRIMARY KEY REFERENCES gateway_teams(id) ON DELETE CASCADE,
 model TEXT NOT NULL CHECK(char_length(model) BETWEEN 1 AND 256),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_by TEXT NOT NULL DEFAULT '' CHECK(char_length(updated_by)<=256));
ALTER TABLE gateway_usage_events DROP CONSTRAINT IF EXISTS gateway_usage_events_helper_kind_check;
ALTER TABLE gateway_usage_events ADD CONSTRAINT gateway_usage_events_helper_kind_check CHECK(helper_kind IS NULL OR (origin='helper' AND helper_kind IN ('guardrail','classifier','summary','ask_ai','cache_embedding','tool_search','vector_store','model_test','topic_summary','topic_embedding','topic_naming','prompt_improve'))) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(276)`)
	return e
}

// PromptImproveSettings lists the choices of the given teams (every team
// with all).
func (s *Store) PromptImproveSettings(ctx context.Context, all bool, teams []string) ([]PromptImproveSetting, error) {
	rows, err := s.pool.Query(ctx, `SELECT team_id,model,updated_at,updated_by FROM gateway_prompt_improve_settings WHERE $1 OR team_id=ANY($2::text[]) ORDER BY team_id`, all, teamsArg(teams))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PromptImproveSetting{}
	for rows.Next() {
		var v PromptImproveSetting
		if err := rows.Scan(&v.Team, &v.Model, &v.UpdatedAt, &v.UpdatedBy); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// PromptImproveModel is the alias a team chose, or ErrIdentityNotFound.
func (s *Store) PromptImproveModel(ctx context.Context, team string) (string, error) {
	var model string
	err := s.pool.QueryRow(ctx, `SELECT model FROM gateway_prompt_improve_settings WHERE team_id=$1`, team).Scan(&model)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrIdentityNotFound
	}
	return model, err
}

// SetPromptImproveModel records a team's choice (an empty model removes
// it), audited in the same transaction.
func (s *Store) SetPromptImproveModel(ctx context.Context, team, model, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	action := "prompt_improve.set"
	if model == "" {
		action = "prompt_improve.delete"
		tag, err := tx.Exec(ctx, `DELETE FROM gateway_prompt_improve_settings WHERE team_id=$1`, team)
		if err != nil {
			return err
		}
		// Nothing to remove is not a removal: no audit row, and the
		// caller says so.
		if tag.RowsAffected() == 0 {
			return ErrIdentityNotFound
		}
	} else {
		var exists bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_teams WHERE id=$1)`, team).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrIdentityNotFound
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_prompt_improve_settings(team_id,model,updated_by) VALUES($1,$2,$3) ON CONFLICT(team_id) DO UPDATE SET model=EXCLUDED.model,updated_by=EXCLUDED.updated_by,updated_at=clock_timestamp()`, team, model, auditActor(ctx)); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES($1,$2,$3,$4)`, action, "team:"+team+" model:"+model, auditActor(ctx), requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
