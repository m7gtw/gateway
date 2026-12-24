package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Agent evaluations (flag agent_evaluations). A client-side runner
// runs tasks (the items of a team dataset) against targets for a number of
// trials and checks each outcome itself; the gateway keeps the plan (one
// agent evaluation, one API run per target), the outcomes (run items
// <task>:t<n>) and reads the scorecard from what it already records: each
// trial's model calls are the usage events of the trial's own trace, and a
// judge check's calls those of its judge trace. No agent code runs in the
// gateway.

// ErrTraceClaimed means a trace is already the trace of another trial of
// the same agent evaluation: one trace is one trial, so its cost is
// counted once.
var ErrTraceClaimed = errors.New("trace already recorded for another trial")

// ErrTrialRecorded means a trial already recorded with a trace is sent
// again with another one: the earlier attempt's calls would no longer be
// counted, and a client could keep the best of several attempts.
var ErrTrialRecorded = errors.New("trial already recorded with another trace")

// ErrTasksChanged means the runner's dataset changed between the write of
// its tasks and the plan (another runner of the same dataset name): the
// plan would pin tasks this runner did not run.
var ErrTasksChanged = errors.New("tasks changed before the plan")

// v310: the agent evaluation, its runs and the outcome columns of their
// items, and the mark of a dataset the runner keeps. The columns of the
// existing tables come without inline checks and their checks NOT VALID,
// so the migration does not scan run items under an exclusive lock.
func migrateAgentEvaluations(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=310)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_agent_evals(
 id TEXT PRIMARY KEY CHECK(char_length(id)<=64),
 team_id TEXT NOT NULL,
 organization_id TEXT CHECK(char_length(organization_id)<=256),
 name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 120),
 description TEXT CHECK(char_length(description)<=1000),
 dataset_id TEXT NOT NULL,
 trials INT NOT NULL CHECK(trials BETWEEN 1 AND 10),
 task_ids JSONB NOT NULL CHECK(jsonb_typeof(task_ids)='array' AND jsonb_array_length(task_ids) BETWEEN 1 AND 500),
 runner JSONB CHECK(runner IS NULL OR octet_length(runner::text)<=1024),
 created_by TEXT NOT NULL CHECK(char_length(created_by)<=256),
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
CREATE UNIQUE INDEX gateway_agent_evals_name_idx ON gateway_agent_evals(team_id,name);
CREATE INDEX gateway_agent_evals_team_idx ON gateway_agent_evals(team_id,created_at DESC);
ALTER TABLE gateway_eval_runs ADD COLUMN agent_eval_id TEXT, ADD COLUMN agent_target JSONB;
ALTER TABLE gateway_eval_runs ADD CONSTRAINT gateway_eval_runs_agent_eval_check CHECK(char_length(agent_eval_id)<=64 AND (agent_target IS NULL OR octet_length(agent_target::text)<=4096)) NOT VALID;
CREATE INDEX gateway_eval_runs_agent_eval_idx ON gateway_eval_runs(agent_eval_id) WHERE agent_eval_id IS NOT NULL;
ALTER TABLE gateway_eval_run_items ADD COLUMN outcome TEXT, ADD COLUMN failure_class TEXT, ADD COLUMN judge_trace_id TEXT, ADD COLUMN tool_calls INT, ADD COLUMN checks JSONB;
ALTER TABLE gateway_eval_run_items ADD CONSTRAINT gateway_eval_run_items_agent_check CHECK((outcome IS NULL OR outcome IN('pass','fail','error')) AND (failure_class IS NULL OR char_length(failure_class) BETWEEN 1 AND 40) AND (judge_trace_id IS NULL OR char_length(judge_trace_id)=32) AND (tool_calls IS NULL OR tool_calls BETWEEN 0 AND 100000) AND (checks IS NULL OR octet_length(checks::text)<=16384)) NOT VALID;
CREATE INDEX gateway_eval_run_items_judge_trace_idx ON gateway_eval_run_items(judge_trace_id) WHERE judge_trace_id IS NOT NULL;
ALTER TABLE gateway_eval_datasets ADD COLUMN managed_by TEXT;
ALTER TABLE gateway_eval_datasets ADD CONSTRAINT gateway_eval_datasets_managed_by_check CHECK(managed_by IN('agent_eval')) NOT VALID;
ALTER TABLE gateway_eval_dataset_items DROP CONSTRAINT IF EXISTS gateway_eval_dataset_items_source_check;
ALTER TABLE gateway_eval_dataset_items ADD CONSTRAINT gateway_eval_dataset_items_source_check CHECK(source IN('manual','csv','capture','span','restore','agent_eval')) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(310)`)
	return e
}

// AgentTarget is one target of an agent evaluation as the runner declared
// it: a label, the kind of harness (model, claude_agent_sdk,
// openai_agents_sdk or custom), the gateway model alias it calls and the
// harness settings, kept as data for the comparison.
type AgentTarget struct {
	Label    string          `json:"label"`
	Kind     string          `json:"kind"`
	Model    string          `json:"model,omitempty"`
	Settings json.RawMessage `json:"settings,omitempty"`
	RunID    string          `json:"run_id,omitempty"`
}

// AgentEval is the plan of one agent evaluation.
type AgentEval struct {
	ID             string          `json:"id"`
	TeamID         string          `json:"team_id"`
	OrganizationID string          `json:"-"`
	Name           string          `json:"name"`
	Description    string          `json:"description,omitempty"`
	DatasetID      string          `json:"dataset_id"`
	DatasetName    string          `json:"dataset_name"`
	DatasetAsOf    time.Time       `json:"dataset_as_of"`
	Trials         int             `json:"trials"`
	TaskIDs        []string        `json:"task_ids"`
	Runner         json.RawMessage `json:"runner,omitempty"`
	Targets        []AgentTarget   `json:"targets"`
	// Tasks are the contents the runner sent, checked at the plan's
	// instant (empty for a plan over task_ids).
	Tasks     []EvalDatasetItem `json:"-"`
	CreatedBy string            `json:"-"`
	CreatedAt time.Time         `json:"created_at"`
}

// AgentCheck is one check of a trial as the runner reported it.
type AgentCheck struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Passed *bool  `json:"passed"`
	Detail string `json:"detail,omitempty"`
}

// AgentResult is one trial's outcome.
type AgentResult struct {
	Target       string       `json:"target"`
	TaskID       string       `json:"task_id"`
	Trial        int          `json:"trial"`
	Outcome      string       `json:"outcome"`
	FailureClass string       `json:"failure_class,omitempty"`
	Output       string       `json:"output,omitempty"`
	Error        string       `json:"error,omitempty"`
	LatencyMS    int64        `json:"latency_ms"`
	ToolCalls    *int         `json:"tool_calls,omitempty"`
	TraceID      string       `json:"trace_id,omitempty"`
	JudgeTraceID string       `json:"judge_trace_id,omitempty"`
	Checks       []AgentCheck `json:"checks,omitempty"`
}

// AgentTrialItemID is the run item of one trial: the task and the trial.
func AgentTrialItemID(task string, trial int) string {
	return fmt.Sprintf("%s:t%d", task, trial)
}

// SyncAgentDataset writes the runner's tasks into the team's dataset of
// that name: created (marked managed_by agent_eval) when the team has
// none, refused with ErrIdentityExists when the name is a dataset the
// runner does not keep, so a key never rewrites a console dataset. Only
// tasks whose input, expected output or metadata changed get a new
// version, in one write recorded as a dataset version by the key.
func (s *Store) SyncAgentDataset(ctx context.Context, team, newID, name string, tasks []EvalDatasetItem, actor, requestID string) (EvalDataset, error) {
	var managed *string
	var id string
	err := s.pool.QueryRow(ctx, `SELECT id,managed_by FROM gateway_eval_datasets WHERE team_id=$1 AND name=$2 AND deleted_at IS NULL`, team, name).Scan(&id, &managed)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return EvalDataset{}, err
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_eval_datasets(id,team_id,name,description,managed_by) VALUES($1,$2,$3,'Tasks of agent evaluations','agent_eval')`, newID, team, name); err != nil {
			return EvalDataset{}, duplicate(err)
		}
		if err = evalAudit(ctx, tx, "dataset.create", newID, actor, requestID); err != nil {
			return EvalDataset{}, err
		}
		if err = tx.Commit(ctx); err != nil {
			return EvalDataset{}, err
		}
		id = newID
	case err != nil:
		return EvalDataset{}, err
	case managed == nil || *managed != "agent_eval":
		return EvalDataset{}, ErrIdentityExists
	}
	ids := make([]string, 0, len(tasks))
	for _, t := range tasks {
		ids = append(ids, t.ID)
	}
	// Unchanged tasks are left alone: comparing as jsonb ignores key order
	// and spacing, so a rerun of the same file writes no version.
	rows, err := s.pool.Query(ctx, `SELECT id,input,expected_output,metadata FROM gateway_eval_dataset_items WHERE dataset_id=$1 AND valid_to IS NULL AND id=ANY($2)`, id, ids)
	if err != nil {
		return EvalDataset{}, err
	}
	current := map[string][3][]byte{}
	for rows.Next() {
		var itemID string
		var in, exp, meta []byte
		if err := rows.Scan(&itemID, &in, &exp, &meta); err != nil {
			rows.Close()
			return EvalDataset{}, err
		}
		current[itemID] = [3][]byte{in, exp, meta}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return EvalDataset{}, err
	}
	changed := []EvalDatasetItem{}
	for _, t := range tasks {
		c, ok := current[t.ID]
		if ok {
			var same bool
			if err := s.pool.QueryRow(ctx, `SELECT $1::jsonb IS NOT DISTINCT FROM $2::jsonb AND $3::jsonb IS NOT DISTINCT FROM $4::jsonb AND $5::jsonb IS NOT DISTINCT FROM $6::jsonb`, nullBytes(c[0]), []byte(t.Input), nullBytes(c[1]), nullJSON(t.ExpectedOutput), nullBytes(c[2]), nullJSON(t.Metadata)).Scan(&same); err != nil {
				return EvalDataset{}, err
			}
			if same {
				continue
			}
		}
		t.Source, t.CreatedBy = "agent_eval", actor
		changed = append(changed, t)
	}
	if len(changed) > 0 {
		if _, err := s.WriteDatasetItems(ctx, id, changed, nil, DatasetWrite{Record: true, Actor: actor, Source: "agent_eval", Note: "agent evaluation tasks"}); err != nil {
			return EvalDataset{}, err
		}
	}
	return scanDataset(s.pool.QueryRow(ctx, `SELECT `+datasetColumns+` FROM gateway_eval_datasets d WHERE d.id=$1`, id))
}

// CreateAgentEval records the plan and opens one API run per target, all
// at one dataset instant of the database clock. Every task must be an item
// of the dataset at that instant (ErrIdentityNotFound names none of them,
// so the caller says which by checking first). A name the team already
// used, or a run name the dataset already holds, is ErrIdentityExists.
func (s *Store) CreateAgentEval(ctx context.Context, ev AgentEval, requestID string) (AgentEval, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ev, err
	}
	defer tx.Rollback(ctx)
	tasks, _ := json.Marshal(ev.TaskIDs)
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_agent_evals(id,team_id,organization_id,name,description,dataset_id,trials,task_ids,runner,created_by) VALUES($1,$2,NULLIF($3,''),$4,NULLIF($5,''),$6,$7,$8,$9,$10) RETURNING created_at`,
		ev.ID, ev.TeamID, ev.OrganizationID, ev.Name, ev.Description, ev.DatasetID, ev.Trials, tasks, nullJSON(ev.Runner), ev.CreatedBy).Scan(&ev.CreatedAt); err != nil {
		return ev, duplicate(err)
	}
	if err = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&ev.DatasetAsOf); err != nil {
		return ev, err
	}
	var present int
	if err = tx.QueryRow(ctx, `SELECT count(DISTINCT id) FROM gateway_eval_dataset_items WHERE `+itemAt+` AND id=ANY($3)`, ev.DatasetID, ev.DatasetAsOf, ev.TaskIDs).Scan(&present); err != nil {
		return ev, err
	}
	if present != len(ev.TaskIDs) {
		return ev, ErrIdentityNotFound
	}
	// The tasks the runner wrote must be the dataset's at the plan's
	// instant: another runner of the same dataset may have written its own
	// in between, and the runs would pin tasks this one did not run.
	for _, t := range ev.Tasks {
		var same bool
		if err = tx.QueryRow(ctx, `SELECT input=$4::jsonb AND expected_output IS NOT DISTINCT FROM $5::jsonb AND metadata IS NOT DISTINCT FROM $6::jsonb FROM gateway_eval_dataset_items WHERE `+itemAt+` AND id=$3`, ev.DatasetID, ev.DatasetAsOf, t.ID, []byte(t.Input), nullJSON(t.ExpectedOutput), nullJSON(t.Metadata)).Scan(&same); err != nil {
			return ev, err
		}
		if !same {
			return ev, ErrTasksChanged
		}
	}
	for i, t := range ev.Targets {
		// position keeps the plan's order of targets for every read.
		target, _ := json.Marshal(map[string]any{"label": t.Label, "kind": t.Kind, "model": t.Model, "settings": t.Settings, "position": i})
		meta, _ := json.Marshal(map[string]any{"agent_eval_id": ev.ID, "agent_target": t.Label})
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_eval_runs(id,team_id,name,dataset_id,dataset_as_of,model,evaluators,status,total,created_by,origin,description,metadata,organization_id,trials,agent_eval_id,agent_target) VALUES($1,$2,$3,$4,$5,$6,'[]','completed',0,$7,'api',NULLIF($8,''),$9,NULLIF($10,''),$11,$12,$13)`,
			t.RunID, ev.TeamID, ev.Name+" · "+t.Label, ev.DatasetID, ev.DatasetAsOf, t.Model, ev.CreatedBy, ev.Description, meta, ev.OrganizationID, ev.Trials, ev.ID, target); err != nil {
			return ev, duplicate(err)
		}
		if err = evalAudit(ctx, tx, "run.create", t.RunID, ev.CreatedBy, requestID); err != nil {
			return ev, err
		}
		ev.Targets[i].RunID = t.RunID
	}
	if err = evalAudit(ctx, tx, "agent_eval.create", ev.ID, ev.CreatedBy, requestID); err != nil {
		return ev, err
	}
	return ev, tx.Commit(ctx)
}

// GetAgentEval reads an agent evaluation of the readers' teams (every
// team with all) with its targets.
func (s *Store) GetAgentEval(ctx context.Context, id string, all bool, teams []string) (AgentEval, error) {
	var ev AgentEval
	var tasks, runner []byte
	err := s.pool.QueryRow(ctx, `SELECT a.id,a.team_id,COALESCE(a.organization_id,''),a.name,COALESCE(a.description,''),a.dataset_id,d.name,a.trials,a.task_ids,a.runner,a.created_by,a.created_at,
 COALESCE((SELECT min(r.dataset_as_of) FROM gateway_eval_runs r WHERE r.agent_eval_id=a.id),a.created_at)
FROM gateway_agent_evals a JOIN gateway_eval_datasets d ON d.id=a.dataset_id
WHERE a.id=$1 AND `+evalTeamRows("a."), id, all, teamsArg(teams)).Scan(&ev.ID, &ev.TeamID, &ev.OrganizationID, &ev.Name, &ev.Description, &ev.DatasetID, &ev.DatasetName, &ev.Trials, &tasks, &runner, &ev.CreatedBy, &ev.CreatedAt, &ev.DatasetAsOf)
	if errors.Is(err, pgx.ErrNoRows) {
		return ev, ErrIdentityNotFound
	}
	if err != nil {
		return ev, err
	}
	if err = json.Unmarshal(tasks, &ev.TaskIDs); err != nil {
		return ev, err
	}
	ev.Runner = runner
	rows, err := s.pool.Query(ctx, `SELECT id,agent_target FROM gateway_eval_runs WHERE agent_eval_id=$1 AND team_id=$2 ORDER BY (agent_target->>'position')::int,id`, ev.ID, ev.TeamID)
	if err != nil {
		return ev, err
	}
	defer rows.Close()
	for rows.Next() {
		var runID string
		var raw []byte
		if err := rows.Scan(&runID, &raw); err != nil {
			return ev, err
		}
		var t AgentTarget
		if err := json.Unmarshal(raw, &t); err != nil {
			return ev, err
		}
		t.RunID = runID
		ev.Targets = append(ev.Targets, t)
	}
	return ev, rows.Err()
}

// RecordAgentResults writes trial outcomes as the run items of their
// targets' runs, in one transaction. Recording a trial again with the same
// traces replaces its outcome (a retried post); with other traces it is
// ErrTrialRecorded. A trace (or judge trace) any other run item of the
// team holds is ErrTraceClaimed. The caller has validated each result against
// the plan (target, task, trial).
func (s *Store) RecordAgentResults(ctx context.Context, ev AgentEval, results []AgentResult) (int, error) {
	runs := map[string]string{}
	for _, t := range ev.Targets {
		runs[t.Label] = t.RunID
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	// One transaction-scoped lock per team serializes posts of all its
	// evaluations, so the trace checks below hold: a trace is one trial
	// of one run item of the team, and its calls are counted once.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('agent_eval_traces:'||$1,0))`, ev.TeamID); err != nil {
		return 0, err
	}
	created := 0
	touched := map[string]bool{}
	for _, res := range results {
		runID := runs[res.Target]
		itemID := AgentTrialItemID(res.TaskID, res.Trial)
		var oldTrace, oldJudge *string
		err = tx.QueryRow(ctx, `SELECT trace_id,judge_trace_id FROM gateway_eval_run_items WHERE run_id=$1 AND item_id=$2`, runID, itemID).Scan(&oldTrace, &oldJudge)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return 0, err
		}
		if (oldTrace != nil && *oldTrace != res.TraceID) || (oldJudge != nil && *oldJudge != res.JudgeTraceID) {
			return 0, ErrTrialRecorded
		}
		for _, trace := range []string{res.TraceID, res.JudgeTraceID} {
			if trace == "" {
				continue
			}
			var taken bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_eval_run_items i JOIN gateway_eval_runs r ON r.id=i.run_id WHERE r.team_id=$1 AND (i.trace_id=$2 OR i.judge_trace_id=$2) AND NOT (i.run_id=$3 AND i.item_id=$4))`, ev.TeamID, trace, runID, itemID).Scan(&taken); err != nil {
				return 0, err
			}
			if taken {
				return 0, ErrTraceClaimed
			}
		}
		var in, exp []byte
		var version time.Time
		if err = tx.QueryRow(ctx, `SELECT input,expected_output,valid_from FROM gateway_eval_dataset_items WHERE `+itemAt+` AND id=$3`, ev.DatasetID, ev.DatasetAsOf, res.TaskID).Scan(&in, &exp, &version); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return 0, ErrIdentityNotFound
			}
			return 0, err
		}
		status := "completed"
		if res.Outcome == "error" {
			status = "failed"
		}
		var checks any
		if len(res.Checks) > 0 {
			raw, _ := json.Marshal(res.Checks)
			checks = raw
		}
		var inserted bool
		if err = tx.QueryRow(ctx, `INSERT INTO gateway_eval_run_items(run_id,item_id,status,input,expected_output,output,error,latency_ms,input_tokens,output_tokens,trace_id,item_version,trial,outcome,failure_class,judge_trace_id,tool_calls,checks)
VALUES($1,$2,$3,$4,$5,NULLIF($6,''),NULLIF($7,''),$8,0,0,NULLIF($9,''),$10,$11,$12,NULLIF($13,''),NULLIF($14,''),$15,$16)
ON CONFLICT(run_id,item_id) DO UPDATE SET status=EXCLUDED.status,output=EXCLUDED.output,error=EXCLUDED.error,latency_ms=EXCLUDED.latency_ms,trace_id=EXCLUDED.trace_id,item_version=EXCLUDED.item_version,trial=EXCLUDED.trial,outcome=EXCLUDED.outcome,failure_class=EXCLUDED.failure_class,judge_trace_id=EXCLUDED.judge_trace_id,tool_calls=EXCLUDED.tool_calls,checks=EXCLUDED.checks
RETURNING (xmax=0)`, runID, itemID, status, in, nullBytes(exp), res.Output, res.Error, res.LatencyMS, res.TraceID, version, res.Trial, res.Outcome, res.FailureClass, res.JudgeTraceID, res.ToolCalls, checks).Scan(&inserted); err != nil {
			return 0, err
		}
		if inserted {
			created++
		}
		touched[runID] = true
	}
	for runID := range touched {
		if _, err = tx.Exec(ctx, `UPDATE gateway_eval_runs r SET total=c.total,done=c.done,failed=c.failed FROM (SELECT count(*) AS total,count(*) FILTER (WHERE status='completed') AS done,count(*) FILTER (WHERE status='failed') AS failed FROM gateway_eval_run_items WHERE run_id=$1) c WHERE r.id=$1`, runID); err != nil {
			return 0, err
		}
	}
	return created, tx.Commit(ctx)
}

// AgentTrial is one recorded trial with what the ledger holds for its
// traces.
type AgentTrial struct {
	RunID        string       `json:"-"`
	TaskID       string       `json:"task_id"`
	Trial        int          `json:"trial"`
	Outcome      string       `json:"outcome"`
	FailureClass string       `json:"failure_class,omitempty"`
	Error        string       `json:"error,omitempty"`
	LatencyMS    int64        `json:"latency_ms"`
	ToolCalls    *int         `json:"tool_calls,omitempty"`
	TraceID      string       `json:"trace_id,omitempty"`
	JudgeTraceID string       `json:"judge_trace_id,omitempty"`
	Checks       []AgentCheck `json:"checks,omitempty"`
	// Agent and Judge are the ledger of the trial's trace and of its judge
	// trace: the team's usage events of each since the evaluation started.
	Agent TraceLedger `json:"agent"`
	Judge TraceLedger `json:"judge"`
}

// TraceLedger sums the usage events of one trace.
type TraceLedger struct {
	LedgerCost
	ModelCalls      int   `json:"model_calls"`
	InputTokens     int64 `json:"input_tokens"`
	OutputTokens    int64 `json:"output_tokens"`
	ModelDurationMS int64 `json:"model_duration_ms"`
	// PendingCalls counts the calls of the trace the gateway accepted
	// (a durable receipt, written before the provider is called) whose
	// usage event is not written yet: the sums above do not hold them.
	PendingCalls int `json:"pending_calls"`
}

// The usage events of each trial's traces: the run's team only, written
// since the evaluation was planned (a second before, for clock skew
// between the gateway and the database), so neither another team's calls
// nor an old trace's are ever counted.
//
// The same statement, so the same snapshot, counts the durable receipts of
// those traces that are still pending: a call the gateway accepted whose
// usage event is not written yet. A receipt is committed before the
// provider is called and finalized in the transaction that writes its
// usage event, so in one snapshot a call is either pending or in the
// sums, never neither: a trace with no pending receipt has every accepted
// call in its ledger. Two statements would let a call be finalized
// between them and be counted by neither.
const agentTrialsQuery = `WITH it AS (
 SELECT r.id AS run_id,i.item_id,i.trace_id,i.judge_trace_id,r.team_id FROM gateway_eval_runs r JOIN gateway_eval_run_items i ON i.run_id=r.id
 WHERE r.agent_eval_id=$1 AND r.team_id=$2 AND i.outcome IS NOT NULL
), ev AS (
 SELECT it.run_id,it.item_id,false AS judge,e.id,e.request_id,e.input_tokens,e.output_tokens,e.duration_ms FROM it JOIN gateway_usage_events e ON e.trace_id=it.trace_id AND e.team=it.team_id AND e.occurred_at>=$3::timestamptz-interval '1 second'
 UNION ALL
 SELECT it.run_id,it.item_id,true,e.id,e.request_id,e.input_tokens,e.output_tokens,e.duration_ms FROM it JOIN gateway_usage_events e ON e.trace_id=it.judge_trace_id AND e.team=it.team_id AND e.occurred_at>=$3::timestamptz-interval '1 second'
), val AS (
 SELECT ev.run_id,ev.item_id,ev.judge,ev.request_id,ev.input_tokens,ev.output_tokens,ev.duration_ms,v.state,
  CASE WHEN v.state IN ('known','estimated') THEN v.amount_usd
   ELSE (SELECT sum(l.amount_usd) FROM gateway_usage_charge_lines l WHERE l.usage_id=ev.id AND l.state IN ('known','estimated')) END AS known
 FROM ev LEFT JOIN gateway_usage_valuations v ON v.usage_id=ev.id
), led AS (
 SELECT run_id,item_id,judge,count(*) AS requests,count(*) FILTER (WHERE state IS DISTINCT FROM 'known') AS unvalued,COALESCE(sum(known),0)::text AS amount,count(known) AS valued,count(DISTINCT request_id) AS calls,COALESCE(sum(input_tokens),0)::bigint AS input_tokens,COALESCE(sum(output_tokens),0)::bigint AS output_tokens,COALESCE(sum(duration_ms),0)::bigint AS duration_ms
 FROM val GROUP BY run_id,item_id,judge
), pend AS (
 SELECT it.run_id,it.item_id,false AS judge,count(*) AS pending FROM it JOIN gateway_durable_usage d ON d.state='pending' AND d.trace_id=it.trace_id AND d.team=it.team_id AND d.accepted_at>=$3::timestamptz-interval '1 second' GROUP BY it.run_id,it.item_id
 UNION ALL
 SELECT it.run_id,it.item_id,true,count(*) FROM it JOIN gateway_durable_usage d ON d.state='pending' AND d.trace_id=it.judge_trace_id AND d.team=it.team_id AND d.accepted_at>=$3::timestamptz-interval '1 second' GROUP BY it.run_id,it.item_id
)
SELECT run_id,item_id,judge,COALESCE(l.requests,0),COALESCE(l.unvalued,0),COALESCE(l.amount,'0'),COALESCE(l.valued,0),COALESCE(l.calls,0),COALESCE(l.input_tokens,0),COALESCE(l.output_tokens,0),COALESCE(l.duration_ms,0),COALESCE(p.pending,0)
FROM led l FULL JOIN pend p USING (run_id,item_id,judge)`

// AgentTrials reads every recorded trial of an evaluation with its
// ledger. The caller has authorized the evaluation.
func (s *Store) AgentTrials(ctx context.Context, ev AgentEval) ([]AgentTrial, error) {
	rows, err := s.pool.Query(ctx, `SELECT i.run_id,i.item_id,COALESCE(i.trial,0),i.outcome,COALESCE(i.failure_class,''),COALESCE(i.error,''),i.latency_ms,i.tool_calls,COALESCE(i.trace_id,''),COALESCE(i.judge_trace_id,''),i.checks
FROM gateway_eval_run_items i JOIN gateway_eval_runs r ON r.id=i.run_id WHERE r.agent_eval_id=$1 AND r.team_id=$2 AND i.outcome IS NOT NULL ORDER BY i.run_id,i.item_id`, ev.ID, ev.TeamID)
	if err != nil {
		return nil, err
	}
	out := []AgentTrial{}
	index := map[[2]string]int{}
	for rows.Next() {
		var t AgentTrial
		var itemID string
		var checks []byte
		if err := rows.Scan(&t.RunID, &itemID, &t.Trial, &t.Outcome, &t.FailureClass, &t.Error, &t.LatencyMS, &t.ToolCalls, &t.TraceID, &t.JudgeTraceID, &checks); err != nil {
			rows.Close()
			return nil, err
		}
		t.TaskID = datasetItemOfTrial(itemID)
		if len(checks) > 0 {
			_ = json.Unmarshal(checks, &t.Checks)
		}
		index[[2]string{t.RunID, itemID}] = len(out)
		out = append(out, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = s.pool.Query(ctx, agentTrialsQuery, ev.ID, ev.TeamID, ev.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("agent trial ledger: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var runID, itemID, amount string
		var judge bool
		var requests, unvalued, known int
		var l TraceLedger
		if err := rows.Scan(&runID, &itemID, &judge, &requests, &unvalued, &amount, &known, &l.ModelCalls, &l.InputTokens, &l.OutputTokens, &l.ModelDurationMS, &l.PendingCalls); err != nil {
			return nil, fmt.Errorf("agent trial ledger: %w", err)
		}
		if requests > 0 {
			// A trace with pending calls only has no cost yet: it stays
			// without a state, as a trace with no call, never "known".
			l.LedgerCost = LedgerCost{State: ledgerState(requests, unvalued, known), KnownUSD: amount, Requests: requests, UnvaluedRequests: unvalued}
		}
		i, ok := index[[2]string{runID, itemID}]
		if !ok {
			continue
		}
		if judge {
			out[i].Judge = l
		} else {
			out[i].Agent = l
		}
	}
	return out, rows.Err()
}

// datasetItemOfTrial strips the trial suffix :t<n> of a run item.
func datasetItemOfTrial(itemID string) string {
	for i := len(itemID) - 1; i > 0; i-- {
		if itemID[i] == 't' && i > 0 && itemID[i-1] == ':' {
			return itemID[:i-1]
		}
		if itemID[i] < '0' || itemID[i] > '9' {
			break
		}
	}
	return itemID
}
