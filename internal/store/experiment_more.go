package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The follow-up of experiments as traces: remote experiments
// whose items a team's own endpoint executes (remote_experiments), the
// task and judge parts of a run's cost, trials, items grouped by session,
// and the chat alias each team chose for comparison summaries
// (experiment_summaries).

// v287: remote endpoints, the run's trials, sessions and remote endpoint,
// the run item's session, trial and posted-back output, the summary
// settings, and the helper kind experiment_summary.
func migrateExperimentMore(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=287)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_eval_remote_endpoints(
 id TEXT PRIMARY KEY CHECK(char_length(id)<=64),
 team_id TEXT NOT NULL,
 name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 80),
 url TEXT NOT NULL CHECK(char_length(url) BETWEEN 1 AND 2048),
 mode TEXT NOT NULL CHECK(mode IN('sync','callback')),
 batch_size INT NOT NULL CHECK(batch_size BETWEEN 1 AND 100),
 timeout_ms INT NOT NULL CHECK(timeout_ms BETWEEN 1000 AND 600000),
 max_retries INT NOT NULL CHECK(max_retries BETWEEN 0 AND 10),
 concurrency INT NOT NULL CHECK(concurrency BETWEEN 1 AND 64),
 secret_ciphertext BYTEA NOT NULL,
 version BIGINT NOT NULL DEFAULT 1,
 created_by TEXT NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 deleted_at TIMESTAMPTZ);
CREATE UNIQUE INDEX gateway_eval_remote_endpoints_name_idx ON gateway_eval_remote_endpoints(team_id,name) WHERE deleted_at IS NULL;
ALTER TABLE gateway_eval_runs ADD COLUMN trials INT NOT NULL DEFAULT 1 CHECK(trials BETWEEN 1 AND 10),
 ADD COLUMN sessions BOOLEAN NOT NULL DEFAULT false,
 ADD COLUMN remote_endpoint_id TEXT CHECK(char_length(remote_endpoint_id)<=64),
 ADD COLUMN remote_snapshot JSONB,
 ADD COLUMN run_token_hash TEXT CHECK(char_length(run_token_hash)=64);
ALTER TABLE gateway_eval_run_items ADD COLUMN session_id TEXT CHECK(char_length(session_id) BETWEEN 1 AND 128),
 ADD COLUMN trial INT CHECK(trial BETWEEN 1 AND 10),
 ADD COLUMN remote_received_at TIMESTAMPTZ,
 ADD COLUMN remote_sent_at TIMESTAMPTZ;
CREATE TABLE gateway_eval_summary_settings(
 team_id TEXT PRIMARY KEY REFERENCES gateway_teams(id) ON DELETE CASCADE,
 model TEXT NOT NULL CHECK(char_length(model) BETWEEN 1 AND 256),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_by TEXT NOT NULL DEFAULT '' CHECK(char_length(updated_by)<=256));
ALTER TABLE gateway_usage_events DROP CONSTRAINT IF EXISTS gateway_usage_events_helper_kind_check;
ALTER TABLE gateway_usage_events ADD CONSTRAINT gateway_usage_events_helper_kind_check CHECK(helper_kind IS NULL OR (origin='helper' AND helper_kind IN ('guardrail','classifier','summary','ask_ai','cache_embedding','tool_search','vector_store','model_test','topic_summary','topic_embedding','topic_naming','prompt_improve','experiment_summary'))) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(287)`)
	return e
}

// --- remote endpoints ---

// RemoteEndpoint is a team's endpoint that executes the items of remote
// experiments. Its signing secret is stored encrypted and never read back.
type RemoteEndpoint struct {
	ID               string    `json:"id"`
	TeamID           string    `json:"team_id"`
	Name             string    `json:"name"`
	URL              string    `json:"url"`
	Mode             string    `json:"mode"`
	BatchSize        int       `json:"batch_size"`
	TimeoutMS        int       `json:"timeout_ms"`
	MaxRetries       int       `json:"max_retries"`
	Concurrency      int       `json:"concurrency"`
	SecretCiphertext []byte    `json:"-"`
	Version          int64     `json:"version"`
	CreatedBy        string    `json:"created_by"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

const remoteEndpointColumns = `id,team_id,name,url,mode,batch_size,timeout_ms,max_retries,concurrency,secret_ciphertext,version,created_by,created_at,updated_at`

func scanRemoteEndpoint(row pgx.Row) (RemoteEndpoint, error) {
	var v RemoteEndpoint
	err := row.Scan(&v.ID, &v.TeamID, &v.Name, &v.URL, &v.Mode, &v.BatchSize, &v.TimeoutMS, &v.MaxRetries, &v.Concurrency, &v.SecretCiphertext, &v.Version, &v.CreatedBy, &v.CreatedAt, &v.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrIdentityNotFound
	}
	return v, err
}

// CreateRemoteEndpoint stores an endpoint; audited.
func (s *Store) CreateRemoteEndpoint(ctx context.Context, v RemoteEndpoint, actor, requestID string) (RemoteEndpoint, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return v, err
	}
	defer tx.Rollback(ctx)
	out, err := scanRemoteEndpoint(tx.QueryRow(ctx, `INSERT INTO gateway_eval_remote_endpoints(id,team_id,name,url,mode,batch_size,timeout_ms,max_retries,concurrency,secret_ciphertext,created_by) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) RETURNING `+remoteEndpointColumns,
		v.ID, v.TeamID, v.Name, v.URL, v.Mode, v.BatchSize, v.TimeoutMS, v.MaxRetries, v.Concurrency, v.SecretCiphertext, v.CreatedBy))
	if err != nil {
		return v, duplicate(err)
	}
	if err = evalAudit(ctx, tx, "remote_endpoint.create", out.ID, actor, requestID); err != nil {
		return v, err
	}
	return out, tx.Commit(ctx)
}

// UpdateRemoteEndpoint changes an endpoint's settings and, when a new
// ciphertext is given, its secret; audited.
func (s *Store) UpdateRemoteEndpoint(ctx context.Context, v RemoteEndpoint, all bool, teams []string, actor, requestID string) (RemoteEndpoint, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return v, err
	}
	defer tx.Rollback(ctx)
	out, err := scanRemoteEndpoint(tx.QueryRow(ctx, `UPDATE gateway_eval_remote_endpoints SET name=$4,url=$5,mode=$6,batch_size=$7,timeout_ms=$8,max_retries=$9,concurrency=$10,secret_ciphertext=COALESCE($11,secret_ciphertext),version=version+1,updated_at=now()
WHERE id=$1 AND `+evalTeams+` AND deleted_at IS NULL RETURNING `+remoteEndpointColumns, v.ID, all, teamsArg(teams), v.Name, v.URL, v.Mode, v.BatchSize, v.TimeoutMS, v.MaxRetries, v.Concurrency, v.SecretCiphertext))
	if err != nil {
		return v, duplicate(err)
	}
	if err = evalAudit(ctx, tx, "remote_endpoint.update", out.ID, actor, requestID); err != nil {
		return v, err
	}
	return out, tx.Commit(ctx)
}

// ListRemoteEndpoints lists the endpoints of the reader's teams.
func (s *Store) ListRemoteEndpoints(ctx context.Context, all bool, teams []string) ([]RemoteEndpoint, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+remoteEndpointColumns+` FROM gateway_eval_remote_endpoints WHERE $1::bool IS NOT NULL AND `+evalTeams+` AND deleted_at IS NULL ORDER BY lower(name),id LIMIT 200`, true, all, teamsArg(teams))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RemoteEndpoint{}
	for rows.Next() {
		v, err := scanRemoteEndpoint(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// GetRemoteEndpoint reads an endpoint of the reader's teams.
func (s *Store) GetRemoteEndpoint(ctx context.Context, id string, all bool, teams []string) (RemoteEndpoint, error) {
	return scanRemoteEndpoint(s.pool.QueryRow(ctx, `SELECT `+remoteEndpointColumns+` FROM gateway_eval_remote_endpoints WHERE id=$1 AND `+evalTeams+` AND deleted_at IS NULL`, id, all, teamsArg(teams)))
}

// DeleteRemoteEndpoint removes an endpoint; a run still executing on it
// fails, and finished runs keep the snapshot they show.
func (s *Store) DeleteRemoteEndpoint(ctx context.Context, id string, all bool, teams []string, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE gateway_eval_remote_endpoints SET deleted_at=now() WHERE id=$1 AND `+evalTeams+` AND deleted_at IS NULL`, id, all, teamsArg(teams))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIdentityNotFound
	}
	if err = evalAudit(ctx, tx, "remote_endpoint.delete", id, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RemoteRunByToken finds the open remote run a callback token belongs to.
func (s *Store) RemoteRunByToken(ctx context.Context, runID, tokenHash string) (EvalRun, error) {
	return scanRun(s.pool.QueryRow(ctx, `SELECT `+runColumns+` FROM gateway_eval_runs r WHERE r.id=$1 AND r.run_token_hash=$2 AND r.status IN('queued','running')`, runID, tokenHash))
}

// RecordRemoteOutput keeps the output a remote endpoint posted back for a
// pending item of the run, to be judged by the run's worker; false when the
// item is not pending or already has one.
func (s *Store) RecordRemoteOutput(ctx context.Context, runID, itemID, output, errText string, latencyMS int64) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_eval_run_items SET output=NULLIF($3,''),error=NULLIF($4,''),latency_ms=$5,remote_received_at=now() WHERE run_id=$1 AND item_id=$2 AND status='pending' AND remote_received_at IS NULL AND remote_sent_at IS NOT NULL`, runID, itemID, output, errText, latencyMS)
	return err == nil && tag.RowsAffected() == 1, err
}

// MarkRemoteSent records that items were sent to their endpoint, so a
// resumed callback run does not send them again while their outputs may
// still come back.
func (s *Store) MarkRemoteSent(ctx context.Context, runID string, itemIDs []string) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_eval_run_items SET remote_sent_at=now() WHERE run_id=$1 AND item_id=ANY($2::text[]) AND status='pending'`, runID, itemIDs)
	return err
}

// RemoteSentAt reads when each pending item of a run was sent (callback
// runs).
func (s *Store) RemoteSentAt(ctx context.Context, runID string) (map[string]time.Time, error) {
	rows, err := s.pool.Query(ctx, `SELECT item_id,remote_sent_at FROM gateway_eval_run_items WHERE run_id=$1 AND status='pending' AND remote_sent_at IS NOT NULL`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var id string
		var at time.Time
		if err := rows.Scan(&id, &at); err != nil {
			return nil, err
		}
		out[id] = at
	}
	return out, rows.Err()
}

// --- cost split ---

// CostSplit is a run's or an item's cost in its two parts: the item
// calls (task) and the judge calls.
type CostSplit struct {
	Task  LedgerCost
	Judge LedgerCost
}

// EvalLedgerCostSplit reads, from the ledger, the task and judge parts of
// each run's and each item's cost, under the rule of EvalLedgerCosts.
func (s *Store) EvalLedgerCostSplit(ctx context.Context, runIDs []string) (map[string]CostSplit, map[string]map[string]CostSplit, error) {
	runs, items := map[string]CostSplit{}, map[string]map[string]CostSplit{}
	if len(runIDs) == 0 {
		return runs, items, nil
	}
	rows, err := s.pool.Query(ctx, `WITH it AS (
 SELECT i.run_id,i.item_id,i.request_id,r.team_id,(r.origin<>'api' AND COALESCE(r.metadata ? 'simulation',false)) AS simulation FROM gateway_eval_run_items i JOIN gateway_eval_runs r ON r.id=i.run_id
 WHERE i.run_id=ANY($1) AND COALESCE(i.request_id,'')<>''
), ev AS (
 SELECT it.run_id,it.item_id,e.id AS usage_id,false AS judge FROM it JOIN gateway_usage_events e ON e.request_id=it.request_id AND e.team=it.team_id
 UNION
 SELECT it.run_id,it.item_id,e.id,false FROM it JOIN gateway_usage_events e ON e.principal='eval:'||it.run_id AND e.team=it.team_id AND it.simulation AND starts_with(e.request_id,it.request_id||'.') AND substr(e.request_id,char_length(it.request_id)+2) ~ '^[au][0-9]+$'
 UNION
 SELECT it.run_id,it.item_id,e.id,true FROM it JOIN gateway_usage_events e ON e.principal='eval:'||it.run_id AND e.team=it.team_id AND starts_with(e.request_id,it.request_id||'.judge.')
), val AS (
 SELECT ev.run_id,ev.item_id,ev.judge,v.state,
  CASE WHEN v.state IN ('known','estimated') THEN v.amount_usd
   ELSE (SELECT sum(l.amount_usd) FROM gateway_usage_charge_lines l WHERE l.usage_id=ev.usage_id AND l.state IN ('known','estimated')) END AS known
 FROM ev LEFT JOIN gateway_usage_valuations v ON v.usage_id=ev.usage_id
)
SELECT run_id,COALESCE(item_id,''),GROUPING(item_id)=1,judge,count(*),count(*) FILTER (WHERE state IS DISTINCT FROM 'known'),COALESCE(sum(known),0)::text,count(known)
FROM val GROUP BY GROUPING SETS ((run_id,item_id,judge),(run_id,judge))`, runIDs)
	if err != nil {
		return nil, nil, fmt.Errorf("eval ledger cost split: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var runID, itemID, amount string
		var whole, judge bool
		var requests, unvalued, known int
		if err := rows.Scan(&runID, &itemID, &whole, &judge, &requests, &unvalued, &amount, &known); err != nil {
			return nil, nil, fmt.Errorf("eval ledger cost split: %w", err)
		}
		c := LedgerCost{State: ledgerState(requests, unvalued, known), KnownUSD: amount, Requests: requests, UnvaluedRequests: unvalued}
		put := func(sp CostSplit) CostSplit {
			if judge {
				sp.Judge = c
			} else {
				sp.Task = c
			}
			return sp
		}
		if whole {
			runs[runID] = put(runs[runID])
			continue
		}
		if items[runID] == nil {
			items[runID] = map[string]CostSplit{}
		}
		items[runID][itemID] = put(items[runID][itemID])
	}
	return runs, items, rows.Err()
}

// --- sessions ---

// RunSessionResults reads the results a run's session judges wrote
// (target session "exp:<run>:<session>").
func (s *Store) RunSessionResults(ctx context.Context, runID string) ([]EvalScore, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+scoreColumns+` FROM gateway_eval_scores WHERE run_id=$1 AND target_type='session' ORDER BY target_id,name`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvalScore{}
	for rows.Next() {
		sc, err := scanScore(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// SessionTarget is the result target of a run's session.
func SessionTarget(runID, session string) string { return "exp:" + runID + ":" + session }

// --- summary settings ---

// SummarySetting is the chat alias a team chose for comparison summaries.
type SummarySetting struct {
	Team      string    `json:"team"`
	Model     string    `json:"model"`
	UpdatedAt time.Time `json:"updated_at"`
	UpdatedBy string    `json:"updated_by,omitempty"`
}

// SummarySettings lists the choices of the given teams (every team with
// all).
func (s *Store) SummarySettings(ctx context.Context, all bool, teams []string) ([]SummarySetting, error) {
	rows, err := s.pool.Query(ctx, `SELECT team_id,model,updated_at,updated_by FROM gateway_eval_summary_settings WHERE $1 OR team_id=ANY($2::text[]) ORDER BY team_id`, all, teamsArg(teams))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SummarySetting{}
	for rows.Next() {
		var v SummarySetting
		if err := rows.Scan(&v.Team, &v.Model, &v.UpdatedAt, &v.UpdatedBy); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// SummaryModel is the alias a team chose, or ErrIdentityNotFound.
func (s *Store) SummaryModel(ctx context.Context, team string) (string, error) {
	var model string
	err := s.pool.QueryRow(ctx, `SELECT model FROM gateway_eval_summary_settings WHERE team_id=$1`, team).Scan(&model)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrIdentityNotFound
	}
	return model, err
}

// SetSummaryModel records a team's choice (an empty model removes it),
// audited in the same transaction.
func (s *Store) SetSummaryModel(ctx context.Context, team, model, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	action := "summary_settings.set"
	if model == "" {
		action = "summary_settings.delete"
		tag, err := tx.Exec(ctx, `DELETE FROM gateway_eval_summary_settings WHERE team_id=$1`, team)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrIdentityNotFound
		}
	} else {
		var ok bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL)`, team).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return ErrIdentityNotFound
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_eval_summary_settings(team_id,model,updated_by) VALUES($1,$2,$3) ON CONFLICT(team_id) DO UPDATE SET model=EXCLUDED.model,updated_by=EXCLUDED.updated_by,updated_at=clock_timestamp()`, team, model, actor); err != nil {
			return err
		}
	}
	if err = evalAudit(ctx, tx, action, team, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// remoteSnapshotJSON is an endpoint as a run keeps it (no secret).
func RemoteSnapshotJSON(v RemoteEndpoint) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
