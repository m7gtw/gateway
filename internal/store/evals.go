package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Evals: score configs, scores, versioned datasets, evaluators and
// experiment runs, all owned by a team.

var (
	ErrEvalInvalid = errors.New("evaluation object is invalid")
	ErrEvalState   = errors.New("evaluation object state does not allow this action")
)

type EvalScoreConfig struct {
	ID         string   `json:"id"`
	TeamID     string   `json:"team_id"`
	Name       string   `json:"name"`
	DataType   string   `json:"data_type"`
	Min        *float64 `json:"min,omitempty"`
	Max        *float64 `json:"max,omitempty"`
	Categories []string `json:"categories,omitempty"`
	// CategoryValues give each category a number: a score with that label is recorded with that value too.
	CategoryValues []float64       `json:"category_values,omitempty"`
	Description    string          `json:"description,omitempty"`
	Archived       bool            `json:"archived"`
	CreatedAt      time.Time       `json:"created_at"`
	Extra          json.RawMessage `json:"-"`
}

type EvalScore struct {
	ID         string          `json:"id"`
	TeamID     string          `json:"team_id"`
	Name       string          `json:"name"`
	DataType   string          `json:"data_type"`
	Value      *float64        `json:"value,omitempty"`
	StringVal  string          `json:"string_value,omitempty"`
	Comment    string          `json:"comment,omitempty"`
	Source     string          `json:"source"`
	TargetType string          `json:"target_type"`
	TargetID   string          `json:"target_id"`
	RunID      string          `json:"run_id,omitempty"`
	ConfigID   string          `json:"config_id,omitempty"`
	Metadata   json.RawMessage `json:"metadata,omitempty"`
	CreatedBy  string          `json:"created_by"`
	CreatedAt  time.Time       `json:"created_at"`
	// RedactedReason says why Comment was replaced by a fixed marker
	// (migration 199: judged_another_team_capture); the value stays.
	RedactedReason string `json:"redacted_reason,omitempty"`
	// Inserted is set by a write that created the result, or that gave a
	// failed or skipped result of the same ID its first success (not any
	// other replay, nor an edit): the write the evaluation metrics count.
	Inserted bool `json:"-"`
	// Revised is set by a write of an existing result that changed it (a
	// new revision kept the earlier values).
	Revised bool `json:"-"`
	EvaluationResult
}

// EvaluationResult is what migration 201 adds to a score so it becomes the
// evaluation result (evaluation_results): what it judged
// (scope and the request, trace, span and session IDs), the normalized
// verdict, the typed value, the run status, who or what produced it, and
// the identity of the judged traffic. Rows written with the flag off, and
// older rows until the backfill reaches them, have an empty Scope.
type EvaluationResult struct {
	// Scope is span, trace, session, run_item or run. A request target is
	// the request's own span.
	Scope     string `json:"scope,omitempty"`
	TraceID   string `json:"trace_id,omitempty"`
	SpanID    string `json:"span_id,omitempty"`
	RequestID string `json:"request_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	// Assessment is pass, fail or none: the evaluator's pass criteria, or
	// what the API or a reviewer said.
	Assessment string `json:"assessment,omitempty"`
	// MetricType is boolean, score, categorical, json or text.
	MetricType string          `json:"metric_type,omitempty"`
	ValueJSON  json.RawMessage `json:"value_json,omitempty"`
	// Status is ok, error, skipped or pending; only ok results count.
	Status       string          `json:"status,omitempty"`
	StatusReason string          `json:"status_reason,omitempty"`
	Error        json.RawMessage `json:"error,omitempty"`
	EvaluatorID  string          `json:"evaluator_id,omitempty"`
	// EvaluatorVersion is the evaluator version that produced the result.
	EvaluatorVersion *int64 `json:"evaluator_version,omitempty"`
	// The judge run of this result: filled when a judge produced it.
	JudgeTraceID   string  `json:"judge_trace_id,omitempty"`
	JudgeRequestID string  `json:"judge_request_id,omitempty"`
	JudgeCostUSD   *string `json:"judge_cost_usd,omitempty"`
	JudgeCostState string  `json:"judge_cost_state,omitempty"`
	// ReasoningRef names the encrypted reasoning (gateway_eval_reasoning),
	// readable only with a content reader grant over the team.
	ReasoningRef string `json:"-"`
	Submitter    string `json:"submitter,omitempty"`
	JoinKey      string `json:"join_key,omitempty"`
	// Origin is app or experiment (experiment results are left out of
	// production figures).
	Origin string `json:"origin,omitempty"`
	// The judged traffic's identity (AGENTS.md: every signal carries the
	// hierarchy), copied from its request log row when there is one.
	Model          string `json:"model,omitempty"`
	KeyID          string `json:"key_id,omitempty"`
	Principal      string `json:"principal,omitempty"`
	OrganizationID string `json:"organization_id,omitempty"`
	EndUser        string `json:"-"`
	// Customer is the request's customer member ("org/member"), or its
	// customer organization alone when it named no member, kept only by
	// the analytics store engine, for its erasures and its customer
	// dimensions.
	Customer string `json:"-"`
	// Valid is false once a result was withdrawn (PATCH valid:false).
	Valid    bool       `json:"valid"`
	Revision int        `json:"revision"`
	Updated  *time.Time `json:"updated_at,omitempty"`
	// UpdatedBy is who edited the result last.
	UpdatedBy string `json:"updated_by,omitempty"`
	// AssessmentBackfilled marks an assessment the backfill derived from
	// the evaluator's current pass criteria (or none) for an older score.
	AssessmentBackfilled bool `json:"assessment_backfilled,omitempty"`
}

type EvalDataset struct {
	ID             string          `json:"id"`
	TeamID         string          `json:"team_id"`
	Name           string          `json:"name"`
	Description    string          `json:"description,omitempty"`
	InputSchema    json.RawMessage `json:"input_schema,omitempty"`
	ExpectedSchema json.RawMessage `json:"expected_schema,omitempty"`
	Items          int             `json:"item_count"`
	CreatedAt      time.Time       `json:"created_at"`
}

type EvalDatasetItem struct {
	ID             string          `json:"id"`
	DatasetID      string          `json:"dataset_id"`
	Input          json.RawMessage `json:"input"`
	ExpectedOutput json.RawMessage `json:"expected_output,omitempty"`
	Metadata       json.RawMessage `json:"metadata,omitempty"`
	ValidFrom      time.Time       `json:"valid_from"`
	// ValidTo closes the version (an item history read; empty for the
	// version valid now and in an as-of read).
	ValidTo *time.Time `json:"valid_to,omitempty"`
	// Where the version came from and who wrote it
	// (experiment_traces): manual, csv, capture, span or restore, and
	// for an item added from a span its trace and span. Empty for versions
	// written with the flag off.
	Source        string `json:"source,omitempty"`
	SourceTraceID string `json:"source_trace_id,omitempty"`
	SourceSpanID  string `json:"source_span_id,omitempty"`
	CreatedBy     string `json:"created_by,omitempty"`
	// RunSession and RunTrial are set when a run expands the item;
	// never stored on the dataset.
	RunSession string `json:"-"`
	RunTrial   int    `json:"-"`
}

type EvalEvaluator struct {
	ID         string          `json:"id"`
	TeamID     string          `json:"team_id"`
	Name       string          `json:"name"`
	JudgeModel string          `json:"judge_model"`
	Prompt     string          `json:"prompt"`
	Output     json.RawMessage `json:"output"`
	// Variables maps prompt variables to their source.
	Variables json.RawMessage `json:"variables,omitempty"`
	// Rule makes a code evaluator: a deterministic check that
	// never calls a model; JudgeModel and Prompt are then empty.
	Rule json.RawMessage `json:"rule,omitempty"`
	// Code makes a JavaScript code evaluator: the source of
	// function evaluate(data), run in the extension sandbox; JudgeModel,
	// Prompt and Rule are then empty.
	Code string `json:"code,omitempty"`
	// Messages are a system prompt and few-shot turns before the prompt
	//.
	Messages json.RawMessage `json:"messages,omitempty"`
	// Multimodal sends the images of the input to the judge.
	Multimodal bool `json:"multimodal,omitempty"`
	// IncludeReasoning lets the judge read the model's reasoning, captured
	// apart from the answer; off unless the evaluator asks.
	IncludeReasoning bool      `json:"include_reasoning,omitempty"`
	Version          int64     `json:"version"`
	CreatedAt        time.Time `json:"created_at"`
	EvaluatorLive
}

type EvalRun struct {
	ID     string `json:"id"`
	TeamID string `json:"team_id"`
	// OrganizationID is the organization the run is recorded in: its
	// team's when it was created, with organizations on, and none with
	// organizations off, exactly as a request log row records it. The
	// caller decides (the gateway knows the flag); the store only writes.
	OrganizationID  string          `json:"-"`
	Name            string          `json:"name"`
	DatasetID       string          `json:"dataset_id"`
	DatasetAsOf     time.Time       `json:"dataset_as_of"`
	Model           string          `json:"model"`
	PromptID        string          `json:"prompt_id,omitempty"`
	PromptRevision  int             `json:"prompt_revision,omitempty"`
	Evaluators      json.RawMessage `json:"evaluators"`
	Status          string          `json:"status"`
	Total           int             `json:"total"`
	Done            int             `json:"done"`
	Failed          int             `json:"failed"`
	Error           string          `json:"error,omitempty"`
	CreatedBy       string          `json:"created_by"`
	CreatedAt       time.Time       `json:"created_at"`
	FinishedAt      *time.Time      `json:"finished_at,omitempty"`
	InputTokens     int64           `json:"input_tokens"`
	OutputTokens    int64           `json:"output_tokens"`
	AverageLatency  *float64        `json:"average_latency_ms,omitempty"`
	ScoreAggregates json.RawMessage `json:"score_aggregates,omitempty"`
	// Origin is "gateway" (the runner calls the model) or "api" (a client
	// runs the application and links each item).
	Origin      string          `json:"origin"`
	Description string          `json:"description,omitempty"`
	Metadata    json.RawMessage `json:"metadata,omitempty"`
	// RunScores are the scores of the experiment as a whole (target "run"),
	// as run-level scores; item aggregates leave them out.
	RunScores json.RawMessage `json:"run_scores,omitempty"`
	// The customer the run's model calls are charged to; empty
	// when none. Judge calls are the operator's and name no customer.
	CustomerOrg    string `json:"customer_org,omitempty"`
	CustomerTeam   string `json:"customer_team,omitempty"`
	CustomerMember string `json:"customer_member,omitempty"`
	// DatasetItems is, for a run opened through the API (origin "api"), the
	// number of items of the dataset version the run pinned. Total counts
	// only the items the client linked, so "1/1 done" on a dataset of four
	// read as a finished run; zero for gateway runs, whose Total is
	// the dataset's size.
	DatasetItems int `json:"dataset_items,omitempty"`
	// Cost is the ledger cost of the run's model and judge calls,
	// set by the handler for readers allowed to see valuations.
	Cost *LedgerCost `json:"cost,omitempty"`
	// Traced marks a run created with experiment_traces: each
	// item is one trace, its judges nested in it, and the run items record
	// their trace and the dataset item version they ran.
	Traced bool `json:"traced,omitempty"`
	// SuiteID names the regression suite the run executed
	// (regression_suites); its verdict is read from the suite.
	SuiteID string `json:"suite_id,omitempty"`
	// CallerTraceparent is the traceparent of the CI request that started
	// a suite run through the public API: the items' calls continue it.
	CallerTraceparent string `json:"-"`
	// SuiteSnapshot is the suite as a suite run executes it, written with
	// the run.
	SuiteSnapshot json.RawMessage `json:"-"`
	// Trials is how many times each item runs; an item's
	// metadata may say otherwise. Sessions marks a run whose items carry a
	// session: they run in order as one conversation and are judged per
	// session too.
	Trials   int  `json:"trials,omitempty"`
	Sessions bool `json:"sessions,omitempty"`
	// RemoteEndpointID names the team's endpoint that executes the items
	// of a remote run (remote_experiments); RemoteSnapshot is
	// that endpoint as the run started (never its secret) and
	// RunTokenHash the hash of the token its callbacks present.
	RemoteEndpointID string          `json:"remote_endpoint_id,omitempty"`
	RemoteSnapshot   json.RawMessage `json:"-"`
	RunTokenHash     string          `json:"-"`
	// TaskCost and JudgeCost split Cost into the item calls and the judge
	// calls, under the same visibility.
	TaskCost  *LedgerCost `json:"task_cost,omitempty"`
	JudgeCost *LedgerCost `json:"judge_cost,omitempty"`
}

type EvalRunItem struct {
	RunID        string          `json:"run_id"`
	ItemID       string          `json:"item_id"`
	Status       string          `json:"status"`
	Input        json.RawMessage `json:"input"`
	Expected     json.RawMessage `json:"expected_output,omitempty"`
	Metadata     json.RawMessage `json:"metadata,omitempty"`
	Output       string          `json:"output,omitempty"`
	Error        string          `json:"error,omitempty"`
	LatencyMS    int64           `json:"latency_ms"`
	InputTokens  int64           `json:"input_tokens"`
	OutputTokens int64           `json:"output_tokens"`
	RequestID    string          `json:"request_id,omitempty"`
	// TraceID and SpanID are the item's trace and its request span, and
	// ItemVersion the version of the dataset item it ran (a
	// traced run).
	TraceID     string     `json:"trace_id,omitempty"`
	SpanID      string     `json:"span_id,omitempty"`
	ItemVersion *time.Time `json:"item_version,omitempty"`
	// SessionID groups the items of one conversation, Trial numbers a
	// trial; RemoteReceived marks the output a remote
	// endpoint posted back, still to be judged.
	SessionID      string `json:"session_id,omitempty"`
	Trial          int    `json:"trial,omitempty"`
	RemoteReceived bool   `json:"-"`
	// TaskCost and JudgeCost split Cost.
	TaskCost  *LedgerCost `json:"task_cost,omitempty"`
	JudgeCost *LedgerCost `json:"judge_cost,omitempty"`
	Scores    []EvalScore `json:"scores"`
	// Cost is the ledger cost of the item's model call and its judge calls,
	// set like EvalRun.Cost.
	Cost *LedgerCost `json:"cost,omitempty"`
}

// v57. Dataset items keep every version as a validity interval: an update
// closes the current row, so a run reads exactly the items of its instant.
func migrateEvals(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=57)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_eval_score_configs(id TEXT PRIMARY KEY,team_id TEXT NOT NULL,name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 80),data_type TEXT NOT NULL CHECK(data_type IN('numeric','boolean','categorical','text')),min DOUBLE PRECISION,max DOUBLE PRECISION,categories TEXT[],description TEXT,archived BOOLEAN NOT NULL DEFAULT false,created_at TIMESTAMPTZ NOT NULL DEFAULT now(),UNIQUE(team_id,name));
CREATE TABLE gateway_eval_scores(id TEXT PRIMARY KEY,team_id TEXT NOT NULL,name TEXT NOT NULL,data_type TEXT NOT NULL,value DOUBLE PRECISION,string_value TEXT,comment TEXT,source TEXT NOT NULL CHECK(source IN('api','eval','annotation')),target_type TEXT NOT NULL CHECK(target_type IN('request','session','run_item')),target_id TEXT NOT NULL,run_id TEXT,config_id TEXT,metadata JSONB,created_by TEXT NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE INDEX gateway_eval_scores_target_idx ON gateway_eval_scores(team_id,target_type,target_id);
CREATE INDEX gateway_eval_scores_run_idx ON gateway_eval_scores(run_id) WHERE run_id IS NOT NULL;
CREATE TABLE gateway_eval_datasets(id TEXT PRIMARY KEY,team_id TEXT NOT NULL,name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 120),description TEXT,input_schema JSONB,expected_schema JSONB,deleted_at TIMESTAMPTZ,created_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE UNIQUE INDEX gateway_eval_datasets_name_idx ON gateway_eval_datasets(team_id,name) WHERE deleted_at IS NULL;
CREATE TABLE gateway_eval_dataset_items(id TEXT NOT NULL,dataset_id TEXT NOT NULL REFERENCES gateway_eval_datasets(id) ON DELETE CASCADE,input JSONB NOT NULL,expected_output JSONB,metadata JSONB,valid_from TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),valid_to TIMESTAMPTZ,PRIMARY KEY(id,valid_from));
CREATE INDEX gateway_eval_items_current_idx ON gateway_eval_dataset_items(dataset_id) WHERE valid_to IS NULL;
CREATE TABLE gateway_eval_evaluators(id TEXT PRIMARY KEY,team_id TEXT NOT NULL,name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 80),judge_model TEXT NOT NULL,prompt TEXT NOT NULL,output JSONB NOT NULL,version BIGINT NOT NULL DEFAULT 1,deleted_at TIMESTAMPTZ,created_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE UNIQUE INDEX gateway_eval_evaluators_name_idx ON gateway_eval_evaluators(team_id,name) WHERE deleted_at IS NULL;
CREATE TABLE gateway_eval_runs(id TEXT PRIMARY KEY,team_id TEXT NOT NULL,name TEXT NOT NULL,dataset_id TEXT NOT NULL REFERENCES gateway_eval_datasets(id),dataset_as_of TIMESTAMPTZ NOT NULL,model TEXT NOT NULL,prompt_id TEXT,prompt_revision INT,evaluators JSONB NOT NULL,status TEXT NOT NULL CHECK(status IN('queued','running','completed','failed','canceled')),total INT NOT NULL DEFAULT 0,done INT NOT NULL DEFAULT 0,failed INT NOT NULL DEFAULT 0,error TEXT,created_by TEXT NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT now(),finished_at TIMESTAMPTZ);
CREATE INDEX gateway_eval_runs_team_idx ON gateway_eval_runs(team_id,created_at DESC);
CREATE TABLE gateway_eval_run_items(run_id TEXT NOT NULL REFERENCES gateway_eval_runs(id) ON DELETE CASCADE,item_id TEXT NOT NULL,status TEXT NOT NULL CHECK(status IN('pending','completed','failed')),input JSONB NOT NULL,expected_output JSONB,output TEXT,error TEXT,latency_ms BIGINT NOT NULL DEFAULT 0,input_tokens BIGINT NOT NULL DEFAULT 0,output_tokens BIGINT NOT NULL DEFAULT 0,request_id TEXT,PRIMARY KEY(run_id,item_id));
INSERT INTO gateway_schema_migrations(version) VALUES(57)`)
	return e
}

func evalAudit(ctx context.Context, tx pgx.Tx, action, id, actor, requestID string) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ($1,$2,$3,$4)`, "eval."+action, id, actor, requestID)
	return err
}

// teams predicate shared by every read: all=true for global admins.
const evalTeams = `($2 OR team_id = ANY($3))`

// evalTeamRows is evalTeams for recorded rows (scores, runs): a scoped
// reader's rows are also those of each team's current organization. column
// is the row's organization_id; prefix qualifies the columns ("r.").
func evalTeamRows(prefix string) string {
	return `($2 OR ` + teamRows(prefix+"team_id", prefix+"organization_id", "$3") + `)`
}

func teamsArg(teams []string) []string {
	if teams == nil {
		return []string{}
	}
	return teams
}

// --- score configs ---

func (s *Store) CreateScoreConfig(ctx context.Context, c EvalScoreConfig, actor, requestID string) (EvalScoreConfig, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return c, err
	}
	defer tx.Rollback(ctx)
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_eval_score_configs(id,team_id,name,data_type,min,max,categories,description,category_values) VALUES($1,$2,$3,$4,$5,$6,$7,NULLIF($8,''),$9) RETURNING created_at`, c.ID, c.TeamID, c.Name, c.DataType, c.Min, c.Max, c.Categories, c.Description, c.CategoryValues).Scan(&c.CreatedAt); err != nil {
		return c, duplicate(err)
	}
	if err = evalAudit(ctx, tx, "score_config.create", c.ID, actor, requestID); err != nil {
		return c, err
	}
	return c, tx.Commit(ctx)
}

const scoreConfigColumns = `id,team_id,name,data_type,min,max,COALESCE(categories,'{}'),COALESCE(description,''),archived,created_at,category_values`

func scanScoreConfig(row pgx.Row) (EvalScoreConfig, error) {
	var c EvalScoreConfig
	err := row.Scan(&c.ID, &c.TeamID, &c.Name, &c.DataType, &c.Min, &c.Max, &c.Categories, &c.Description, &c.Archived, &c.CreatedAt, &c.CategoryValues)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrIdentityNotFound
	}
	return c, err
}

func (s *Store) ListScoreConfigs(ctx context.Context, all bool, teams []string) ([]EvalScoreConfig, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+scoreConfigColumns+` FROM gateway_eval_score_configs WHERE $1::bool IS NOT NULL AND `+evalTeams+` ORDER BY team_id,name`, true, all, teamsArg(teams))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvalScoreConfig{}
	for rows.Next() {
		c, err := scanScoreConfig(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) ScoreConfigByName(ctx context.Context, team, name string) (EvalScoreConfig, error) {
	return scanScoreConfig(s.pool.QueryRow(ctx, `SELECT `+scoreConfigColumns+` FROM gateway_eval_score_configs WHERE team_id=$1 AND name=$2 AND NOT archived`, team, name))
}

func (s *Store) ArchiveScoreConfig(ctx context.Context, id string, all bool, teams []string, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE gateway_eval_score_configs SET archived=true WHERE id=$1 AND `+evalTeams, id, all, teamsArg(teams))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIdentityNotFound
	}
	if err = evalAudit(ctx, tx, "score_config.archive", id, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// UpdateScoreConfig changes what a config may change after it is used: its
// description and whether it is archived. Name, type
// and range stay, because scores already recorded were checked against them.
func (s *Store) UpdateScoreConfig(ctx context.Context, id string, all bool, teams []string, description *string, archived *bool, actor, requestID string) (EvalScoreConfig, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return EvalScoreConfig{}, err
	}
	defer tx.Rollback(ctx)
	c, err := scanScoreConfig(tx.QueryRow(ctx, `UPDATE gateway_eval_score_configs SET description=CASE WHEN $4 THEN NULLIF($5,'') ELSE description END, archived=CASE WHEN $6 THEN $7 ELSE archived END WHERE id=$1 AND `+evalTeams+` RETURNING `+scoreConfigColumns, id, all, teamsArg(teams), description != nil, deref(description), archived != nil, archived != nil && *archived))
	if err != nil {
		return c, err
	}
	if err = evalAudit(ctx, tx, "score_config.update", id, actor, requestID); err != nil {
		return c, err
	}
	return c, tx.Commit(ctx)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// --- scores ---

// v81: a number per category of a categorical config (a categorical
// value), copied onto each score with that label.
func migrateScoreCategoryValues(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=81)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_eval_score_configs ADD COLUMN category_values DOUBLE PRECISION[];
INSERT INTO gateway_schema_migrations(version) VALUES(81)`)
	return e
}

func nullJSON(raw json.RawMessage) any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return []byte(raw)
}

const scoreColumns = `id,team_id,name,data_type,value,COALESCE(string_value,''),COALESCE(comment,''),source,target_type,target_id,COALESCE(run_id,''),COALESCE(config_id,''),metadata,created_by,created_at,COALESCE(redacted_reason,''),` + resultColumns

func scanScore(row pgx.Row) (EvalScore, error) {
	var sc EvalScore
	var meta []byte
	targets := append([]any{&sc.ID, &sc.TeamID, &sc.Name, &sc.DataType, &sc.Value, &sc.StringVal, &sc.Comment, &sc.Source, &sc.TargetType, &sc.TargetID, &sc.RunID, &sc.ConfigID, &meta, &sc.CreatedBy, &sc.CreatedAt, &sc.RedactedReason}, resultTargets(&sc.EvaluationResult)...)
	err := row.Scan(targets...)
	if len(meta) > 0 {
		sc.Metadata = meta
	}
	return sc, err
}

type ScoreFilter struct {
	All        bool
	Teams      []string
	Name       string
	TargetType string
	TargetID   string
	RunID      string
	Source     string
	// Sources, when set, replaces Source with any of several names (the
	// old and new names of a source).
	Sources []string
	Limit   int
	// Offset skips that many rows of the filtered, ordered list.
	Offset int
}

// scoreFilterWhere is the one WHERE of the score list and its count, so the
// count can never cover rows the page would not show: the team filter of
// the reader comes first (AGENTS.md: authorized rows before count and
// pagination).
var scoreFilterWhere = ` WHERE $1::bool IS NOT NULL AND ` + evalTeamRows("") + ` AND ($4='' OR name=$4) AND ($5='' OR target_type=$5) AND ($6='' OR target_id=$6) AND ($7='' OR run_id=$7) AND ($8='' OR source=$8 OR source=ANY($11::text[]))`

// CountScores counts the scores ListScores pages through.
func (s *Store) CountScores(ctx context.Context, f ScoreFilter) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_eval_scores`+scoreFilterWhere+` AND $9::int IS NOT NULL AND $10::int IS NOT NULL`, true, f.All, teamsArg(f.Teams), f.Name, f.TargetType, f.TargetID, f.RunID, f.Source, 0, 0, f.Sources).Scan(&n)
	return n, err
}

func (s *Store) ListScores(ctx context.Context, f ScoreFilter) ([]EvalScore, error) {
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 100
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	rows, err := s.pool.Query(ctx, `SELECT `+scoreColumns+` FROM gateway_eval_scores`+scoreFilterWhere+` ORDER BY created_at DESC,id LIMIT $9 OFFSET $10`, true, f.All, teamsArg(f.Teams), f.Name, f.TargetType, f.TargetID, f.RunID, f.Source, f.Limit, f.Offset, f.Sources)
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

func (s *Store) DeleteScore(ctx context.Context, id string, all bool, teams []string) error {
	var team, ref string
	err := s.pool.QueryRow(ctx, `DELETE FROM gateway_eval_scores WHERE id=$1 AND `+evalTeamRows("")+` RETURNING team_id,COALESCE(reasoning_ref,'')`, id, all, teamsArg(teams)).Scan(&team, &ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrIdentityNotFound
	}
	if err != nil || ref == "" {
		return err
	}
	// Its encrypted reasoning goes with it.
	_, err = s.pool.Exec(ctx, `DELETE FROM gateway_eval_reasoning WHERE team_id=$1 AND id=$2`, team, ref)
	return err
}

// RequestBelongsTo reports whether the team made the request, from the usage
// ledger, so a score or a comment can only target a request of its team. A
// request ID is the caller's (X-Request-Id) and may repeat across teams and
// organizations, so the question is asked of the team: the ID alone names
// no single owner.
func (s *Store) RequestBelongsTo(ctx context.Context, team, requestID string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_usage_events WHERE team=$1 AND request_id=$2`+inCurrentOrganization("organization_id")+`)`, team, requestID).Scan(&ok)
	return ok, err
}

// SessionBelongsTo reports whether the team has requests in the session.
func (s *Store) SessionBelongsTo(ctx context.Context, team, session string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_usage_events WHERE team=$1 AND session_id=$2`+inCurrentOrganization("organization_id")+`)`, team, session).Scan(&ok)
	return ok, err
}

// RunBelongsTo reports whether the experiment run is the team's.
func (s *Store) RunBelongsTo(ctx context.Context, team, runID string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_eval_runs r WHERE r.team_id=$1 AND r.id=$2`+inCurrentOrganization("r.organization_id")+`)`, team, runID).Scan(&ok)
	return ok, err
}

// RunOrganization is the organization a run of the team is recorded in ("" for
// none); found is false when the team has no such run. A result of the run
// is recorded with it, whenever the result is written.
func (s *Store) RunOrganization(ctx context.Context, team, runID string) (organization string, found bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT COALESCE(organization_id,'') FROM gateway_eval_runs WHERE team_id=$1 AND id=$2`, team, runID).Scan(&organization)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return organization, err == nil, err
}

// RunItemBelongsTo reports whether "<run>/<item>" is an item of a run of
// the team.
func (s *Store) RunItemBelongsTo(ctx context.Context, team, runID, itemID string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_eval_runs r JOIN gateway_eval_run_items i ON i.run_id=r.id WHERE r.team_id=$1 AND r.id=$2 AND i.item_id=$3`+inCurrentOrganization("r.organization_id")+`)`, team, runID, itemID).Scan(&ok)
	return ok, err
}

// --- datasets ---

func (s *Store) CreateDataset(ctx context.Context, d EvalDataset, actor, requestID string) (EvalDataset, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return d, err
	}
	defer tx.Rollback(ctx)
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_eval_datasets(id,team_id,name,description,input_schema,expected_schema) VALUES($1,$2,$3,NULLIF($4,''),$5,$6) RETURNING created_at`, d.ID, d.TeamID, d.Name, d.Description, nullJSON(d.InputSchema), nullJSON(d.ExpectedSchema)).Scan(&d.CreatedAt); err != nil {
		return d, duplicate(err)
	}
	if err = evalAudit(ctx, tx, "dataset.create", d.ID, actor, requestID); err != nil {
		return d, err
	}
	return d, tx.Commit(ctx)
}

const datasetColumns = `d.id,d.team_id,d.name,COALESCE(d.description,''),d.input_schema,d.expected_schema,(SELECT count(*) FROM gateway_eval_dataset_items i WHERE i.dataset_id=d.id AND i.valid_to IS NULL),d.created_at`

func scanDataset(row pgx.Row) (EvalDataset, error) {
	var d EvalDataset
	var in, exp []byte
	err := row.Scan(&d.ID, &d.TeamID, &d.Name, &d.Description, &in, &exp, &d.Items, &d.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrIdentityNotFound
	}
	d.InputSchema, d.ExpectedSchema = in, exp
	return d, err
}

func (s *Store) ListDatasets(ctx context.Context, all bool, teams []string) ([]EvalDataset, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+datasetColumns+` FROM gateway_eval_datasets d WHERE $1::bool IS NOT NULL AND ($2 OR d.team_id = ANY($3)) AND d.deleted_at IS NULL ORDER BY lower(d.name),d.id`, true, all, teamsArg(teams))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvalDataset{}
	for rows.Next() {
		d, err := scanDataset(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) GetDataset(ctx context.Context, id string, all bool, teams []string) (EvalDataset, error) {
	return scanDataset(s.pool.QueryRow(ctx, `SELECT `+datasetColumns+` FROM gateway_eval_datasets d WHERE d.id=$1 AND ($2 OR d.team_id = ANY($3)) AND d.deleted_at IS NULL`, id, all, teamsArg(teams)))
}

// PutDatasetItem creates or replaces an item: the current version is closed
// and a new one opened in the same transaction.
func (s *Store) PutDatasetItem(ctx context.Context, item EvalDatasetItem) (EvalDatasetItem, error) {
	out, err := s.WriteDatasetItems(ctx, item.DatasetID, []EvalDatasetItem{item}, nil, DatasetWrite{})
	if err != nil || len(out) == 0 {
		return item, err
	}
	return out[0], nil
}

// PutDatasetItems writes a batch (CSV import, items from captures) in one
// transaction: either every item gets its new version or none does.
func (s *Store) PutDatasetItems(ctx context.Context, datasetID string, items []EvalDatasetItem) ([]EvalDatasetItem, error) {
	return s.WriteDatasetItems(ctx, datasetID, items, nil, DatasetWrite{})
}

func (s *Store) ArchiveDatasetItem(ctx context.Context, datasetID, itemID string) error {
	_, err := s.WriteDatasetItems(ctx, datasetID, nil, []string{itemID}, DatasetWrite{})
	return err
}

// DatasetWrite describes one write of a dataset: who made it,
// through what and an optional note. With Record set (experiment_traces
// on for the dataset's team) the write is a version of the dataset's
// history: one row of gateway_eval_dataset_versions at its instant.
type DatasetWrite struct {
	Record bool
	Actor  string
	Source string
	Note   string
}

// WriteDatasetItems writes new versions of items and removes others in one
// transaction, at one instant of the database clock read after the
// dataset's lock: every version a write creates or closes carries the same
// instant, so the write is one version of the dataset and an as-of read
// sees all of it or none of it. An item repeated in the batch keeps its
// last occurrence. Removing an item that is not current is
// ErrIdentityNotFound.
func (s *Store) WriteDatasetItems(ctx context.Context, datasetID string, items []EvalDatasetItem, remove []string, w DatasetWrite) ([]EvalDatasetItem, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT 1 FROM gateway_eval_datasets WHERE id=$1 FOR UPDATE`, datasetID); err != nil {
		return nil, err
	}
	var at time.Time
	if err = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&at); err != nil {
		return nil, err
	}
	last := map[string]int{}
	for i, item := range items {
		last[item.ID] = i
	}
	out := make([]EvalDatasetItem, 0, len(items))
	for i, item := range items {
		if last[item.ID] != i {
			continue
		}
		item.DatasetID = datasetID
		if _, err = tx.Exec(ctx, `UPDATE gateway_eval_dataset_items SET valid_to=$3 WHERE id=$1 AND dataset_id=$2 AND valid_to IS NULL`, item.ID, datasetID, at); err != nil {
			return nil, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_eval_dataset_items(id,dataset_id,input,expected_output,metadata,valid_from,source,source_trace_id,source_span_id,created_by) VALUES($1,$2,$3,$4,$5,$6,NULLIF($7,''),NULLIF($8,''),NULLIF($9,''),NULLIF($10,''))`, item.ID, datasetID, []byte(item.Input), nullJSON(item.ExpectedOutput), nullJSON(item.Metadata), at, item.Source, item.SourceTraceID, item.SourceSpanID, item.CreatedBy); err != nil {
			return nil, err
		}
		item.ValidFrom = at
		out = append(out, item)
	}
	for _, id := range remove {
		tag, err := tx.Exec(ctx, `UPDATE gateway_eval_dataset_items SET valid_to=$3 WHERE id=$1 AND dataset_id=$2 AND valid_to IS NULL`, id, datasetID, at)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() == 0 {
			return nil, ErrIdentityNotFound
		}
	}
	if w.Record && (len(out) > 0 || len(remove) > 0) {
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_eval_dataset_versions(dataset_id,version_at,actor,source,note) VALUES($1,$2,NULLIF($3,''),NULLIF($4,''),NULLIF($5,''))`, datasetID, at, w.Actor, w.Source, w.Note); err != nil {
			return nil, err
		}
	}
	return out, tx.Commit(ctx)
}

// DatasetSnapshot reads the items valid now by the database clock and
// returns that instant, so a run records a time the same clock produced: a
// gateway clock ahead of or behind the database would miss fresh edits.
func (s *Store) DatasetSnapshot(ctx context.Context, datasetID string) ([]EvalDatasetItem, time.Time, error) {
	var now time.Time
	if err := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return nil, now, err
	}
	items, err := s.DatasetItems(ctx, datasetID, now)
	return items, now, err
}

// DatasetItems reads the items valid at asOf (the database's now when zero).
func (s *Store) DatasetItems(ctx context.Context, datasetID string, asOf time.Time) ([]EvalDatasetItem, error) {
	if asOf.IsZero() {
		items, _, err := s.DatasetSnapshot(ctx, datasetID)
		return items, err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+datasetItemColumns+` FROM gateway_eval_dataset_items WHERE dataset_id=$1 AND valid_from<=$2 AND (valid_to IS NULL OR valid_to>$2) ORDER BY id LIMIT 10000`, datasetID, asOf)
	if err != nil {
		return nil, err
	}
	return scanDatasetItems(rows, false)
}

const datasetItemColumns = `id,dataset_id,input,expected_output,metadata,valid_from,valid_to,COALESCE(source,''),COALESCE(source_trace_id,''),COALESCE(source_span_id,''),COALESCE(created_by,'')`

// scanDatasetItems reads rows of datasetItemColumns; withEnd keeps each
// version's end (a history read).
func scanDatasetItems(rows pgx.Rows, withEnd bool) ([]EvalDatasetItem, error) {
	defer rows.Close()
	out := []EvalDatasetItem{}
	for rows.Next() {
		var it EvalDatasetItem
		var in, exp, meta []byte
		var end *time.Time
		if err := rows.Scan(&it.ID, &it.DatasetID, &in, &exp, &meta, &it.ValidFrom, &end, &it.Source, &it.SourceTraceID, &it.SourceSpanID, &it.CreatedBy); err != nil {
			return nil, err
		}
		it.Input, it.ExpectedOutput, it.Metadata = in, exp, meta
		if withEnd {
			it.ValidTo = end
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// --- evaluators ---

// --- runs ---

func (s *Store) CreateRun(ctx context.Context, r EvalRun, items []EvalDatasetItem, actor, requestID string) (EvalRun, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return r, err
	}
	defer tx.Rollback(ctx)
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_eval_runs(id,team_id,name,dataset_id,dataset_as_of,model,prompt_id,prompt_revision,evaluators,status,total,created_by,customer_org,customer_team,customer_member,organization_id,traced,suite_id,caller_traceparent,suite_snapshot,trials,sessions,remote_endpoint_id,remote_snapshot,run_token_hash,metadata) VALUES($1,$2,$3,$4,$5,$6,NULLIF($7,''),NULLIF($8,0),$9,'queued',$10,$11,NULLIF($12,''),NULLIF($13,''),NULLIF($14,''),NULLIF($15,''),$16,NULLIF($17,''),NULLIF($18,''),$19,$20,$21,NULLIF($22,''),$23,NULLIF($24,''),$25) RETURNING created_at`, r.ID, r.TeamID, r.Name, r.DatasetID, r.DatasetAsOf, r.Model, r.PromptID, r.PromptRevision, []byte(r.Evaluators), len(items), r.CreatedBy, r.CustomerOrg, r.CustomerTeam, r.CustomerMember, r.OrganizationID, r.Traced, r.SuiteID, r.CallerTraceparent, nullJSON(r.SuiteSnapshot), max(r.Trials, 1), r.Sessions, r.RemoteEndpointID, nullJSON(r.RemoteSnapshot), r.RunTokenHash, nullJSON(r.Metadata)).Scan(&r.CreatedAt); err != nil {
		return r, duplicate(err)
	}
	rows := make([][]any, len(items))
	for i, it := range items {
		// A traced run records the version of each item it runs; an
		// untraced one stores exactly what it stored before.
		var version any
		if r.Traced {
			version = it.ValidFrom
		}
		// A trial and a session only exist on a traced run.
		var session, trial any
		if r.Traced {
			if it.RunSession != "" {
				session = it.RunSession
			}
			if it.RunTrial > 0 {
				trial = it.RunTrial
			}
		}
		rows[i] = []any{r.ID, it.ID, "pending", []byte(it.Input), nullJSON(it.ExpectedOutput), nullJSON(it.Metadata), version, session, trial}
	}
	if _, err = tx.CopyFrom(ctx, pgx.Identifier{"gateway_eval_run_items"}, []string{"run_id", "item_id", "status", "input", "expected_output", "metadata", "item_version", "session_id", "trial"}, pgx.CopyFromRows(rows)); err != nil {
		return r, err
	}
	if err = evalAudit(ctx, tx, "run.create", r.ID, actor, requestID); err != nil {
		return r, err
	}
	r.Status, r.Total = "queued", len(items)
	return r, tx.Commit(ctx)
}

const runColumns = `r.id,r.team_id,r.name,r.dataset_id,r.dataset_as_of,r.model,COALESCE(r.prompt_id,''),COALESCE(r.prompt_revision,0),r.evaluators,r.status,r.total,r.done,r.failed,COALESCE(r.error,''),r.created_by,r.created_at,r.finished_at,
(SELECT COALESCE(sum(input_tokens),0) FROM gateway_eval_run_items i WHERE i.run_id=r.id),(SELECT COALESCE(sum(output_tokens),0) FROM gateway_eval_run_items i WHERE i.run_id=r.id),
(SELECT avg(latency_ms)::float8 FROM gateway_eval_run_items i WHERE i.run_id=r.id AND i.status='completed'),
(SELECT jsonb_object_agg(name,jsonb_build_object('avg',avg_value,'count',n)||CASE WHEN labels IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('labels',labels) END||CASE WHEN assessed>0 THEN jsonb_build_object('passed',passed,'assessed',assessed) ELSE '{}'::jsonb END) FROM (SELECT name,avg(value) AS avg_value,count(*) AS n,count(*) FILTER (WHERE assessment='pass') AS passed,count(*) FILTER (WHERE assessment IN('pass','fail')) AS assessed,
 (SELECT jsonb_object_agg(l.string_value,l.c) FROM (SELECT s2.string_value,count(*) AS c FROM gateway_eval_scores s2 WHERE s2.run_id=r.id AND s2.target_type<>'run' AND s2.name=sc.name AND s2.data_type='categorical' AND s2.string_value IS NOT NULL AND s2.status='ok' AND s2.valid GROUP BY s2.string_value) l) AS labels
 FROM gateway_eval_scores sc WHERE sc.run_id=r.id AND sc.target_type<>'run' AND sc.status='ok' AND sc.valid GROUP BY name) agg),
r.origin,COALESCE(r.description,''),r.metadata,
(SELECT jsonb_agg(jsonb_build_object('id',id,'name',name,'data_type',data_type,'value',value,'string_value',string_value,'comment',comment,'source',source) ORDER BY name,id) FROM gateway_eval_scores sc WHERE sc.run_id=r.id AND sc.target_type='run'),
COALESCE(r.customer_org,''),COALESCE(r.customer_team,''),COALESCE(r.customer_member,''),
(CASE WHEN r.origin='api' THEN (SELECT count(*) FROM gateway_eval_dataset_items di WHERE di.dataset_id=r.dataset_id AND di.valid_from<=r.dataset_as_of AND (di.valid_to IS NULL OR di.valid_to>r.dataset_as_of)) ELSE 0 END),
r.traced,COALESCE(r.suite_id,''),COALESCE(r.caller_traceparent,''),r.trials,r.sessions,COALESCE(r.remote_endpoint_id,''),r.remote_snapshot,COALESCE(r.run_token_hash,'')`

func scanRun(row pgx.Row) (EvalRun, error) {
	var r EvalRun
	var evaluators, aggregates, meta, runScores []byte
	err := row.Scan(&r.ID, &r.TeamID, &r.Name, &r.DatasetID, &r.DatasetAsOf, &r.Model, &r.PromptID, &r.PromptRevision, &evaluators, &r.Status, &r.Total, &r.Done, &r.Failed, &r.Error, &r.CreatedBy, &r.CreatedAt, &r.FinishedAt, &r.InputTokens, &r.OutputTokens, &r.AverageLatency, &aggregates, &r.Origin, &r.Description, &meta, &runScores, &r.CustomerOrg, &r.CustomerTeam, &r.CustomerMember, &r.DatasetItems, &r.Traced, &r.SuiteID, &r.CallerTraceparent, &r.Trials, &r.Sessions, &r.RemoteEndpointID, &r.RemoteSnapshot, &r.RunTokenHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrIdentityNotFound
	}
	r.Evaluators, r.ScoreAggregates = evaluators, aggregates
	if len(meta) > 0 {
		r.Metadata = meta
	}
	if len(runScores) > 0 {
		r.RunScores = runScores
	}
	return r, err
}

// v84: judges that see the images of the input.
func migrateMultimodalJudges(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=84)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_eval_evaluators ADD COLUMN multimodal BOOLEAN NOT NULL DEFAULT false;
INSERT INTO gateway_schema_migrations(version) VALUES(84)`)
	return e
}

// v83: a system prompt and few-shot turns for judges.
func migrateJudgeMessages(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=83)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_eval_evaluators ADD COLUMN messages JSONB;
INSERT INTO gateway_schema_migrations(version) VALUES(83)`)
	return e
}

// v82: a score may target the experiment run itself.
func migrateRunScores(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=82)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_eval_scores DROP CONSTRAINT gateway_eval_scores_target_type_check;
ALTER TABLE gateway_eval_scores ADD CONSTRAINT gateway_eval_scores_target_type_check CHECK(target_type IN('request','session','run_item','run'));
INSERT INTO gateway_schema_migrations(version) VALUES(82)`)
	return e
}

func (s *Store) ListRuns(ctx context.Context, all bool, teams []string, datasetID string) ([]EvalRun, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+runColumns+` FROM gateway_eval_runs r WHERE $1::bool IS NOT NULL AND `+evalTeamRows("r.")+` AND ($4='' OR r.dataset_id=$4) ORDER BY r.created_at DESC LIMIT 200`, true, all, teamsArg(teams), datasetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvalRun{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) GetRun(ctx context.Context, id string, all bool, teams []string) (EvalRun, error) {
	return scanRun(s.pool.QueryRow(ctx, `SELECT `+runColumns+` FROM gateway_eval_runs r WHERE r.id=$1 AND `+evalTeamRows("r."), id, all, teamsArg(teams)))
}

func (s *Store) RunItems(ctx context.Context, runID string) ([]EvalRunItem, error) {
	rows, err := s.pool.Query(ctx, `SELECT run_id,item_id,status,input,expected_output,metadata,COALESCE(output,''),COALESCE(error,''),latency_ms,input_tokens,output_tokens,COALESCE(request_id,''),COALESCE(trace_id,''),COALESCE(span_id,''),item_version,COALESCE(session_id,''),COALESCE(trial,0),remote_received_at IS NOT NULL FROM gateway_eval_run_items WHERE run_id=$1 ORDER BY item_id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvalRunItem{}
	for rows.Next() {
		var it EvalRunItem
		var in, exp, meta []byte
		if err := rows.Scan(&it.RunID, &it.ItemID, &it.Status, &in, &exp, &meta, &it.Output, &it.Error, &it.LatencyMS, &it.InputTokens, &it.OutputTokens, &it.RequestID, &it.TraceID, &it.SpanID, &it.ItemVersion, &it.SessionID, &it.Trial, &it.RemoteReceived); err != nil {
			return nil, err
		}
		it.Input, it.Expected, it.Metadata, it.Scores = in, exp, meta, []EvalScore{}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	scores, err := s.pool.Query(ctx, `SELECT `+scoreColumns+` FROM gateway_eval_scores WHERE run_id=$1`, runID)
	if err != nil {
		return nil, err
	}
	defer scores.Close()
	index := map[string]int{}
	for i, it := range out {
		index[it.ItemID] = i
	}
	for scores.Next() {
		sc, err := scanScore(scores)
		if err != nil {
			return nil, err
		}
		// Run-item targets are "<run>/<item>".
		if !strings.HasPrefix(sc.TargetID, runID+"/") {
			continue
		}
		if i, ok := index[strings.TrimPrefix(sc.TargetID, runID+"/")]; ok {
			out[i].Scores = append(out[i].Scores, sc)
		}
	}
	return out, scores.Err()
}

func (s *Store) SetRunStatus(ctx context.Context, id, status, errText string) error {
	_, err := s.SetRunStatusChanged(ctx, id, status, errText)
	return err
}

// SetRunStatusChanged is SetRunStatus that reports whether this call moved
// the run: one caller sees a run reach its final state.
func (s *Store) SetRunStatusChanged(ctx context.Context, id, status, errText string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_eval_runs SET status=$2,error=NULLIF($3,''),finished_at=CASE WHEN $2 IN('completed','failed','canceled') THEN now() ELSE finished_at END WHERE id=$1 AND status NOT IN('completed','failed','canceled') AND status IS DISTINCT FROM $2`, id, status, errText)
	return err == nil && tag.RowsAffected() == 1, err
}

func (s *Store) FinishRunItem(ctx context.Context, it EvalRunItem) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE gateway_eval_run_items SET status=$3,output=NULLIF($4,''),error=NULLIF($5,''),latency_ms=$6,input_tokens=$7,output_tokens=$8,request_id=NULLIF($9,''),trace_id=NULLIF($10,''),span_id=NULLIF($11,'') WHERE run_id=$1 AND item_id=$2 AND status='pending'`, it.RunID, it.ItemID, it.Status, it.Output, it.Error, it.LatencyMS, it.InputTokens, it.OutputTokens, it.RequestID, it.TraceID, it.SpanID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		column := "done"
		if it.Status == "failed" {
			column = "failed"
		}
		if _, err = tx.Exec(ctx, `UPDATE gateway_eval_runs SET `+column+`=`+column+`+1 WHERE id=$1`, it.RunID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) PendingRunItems(ctx context.Context, runID string) ([]EvalRunItem, error) {
	items, err := s.RunItems(ctx, runID)
	if err != nil {
		return nil, err
	}
	pending := []EvalRunItem{}
	for _, it := range items {
		if it.Status == "pending" {
			pending = append(pending, it)
		}
	}
	return pending, nil
}

// TeamActive reports whether a team exists and is not deleted.
func (s *Store) TeamActive(ctx context.Context, team string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL)`, team).Scan(&ok)
	return ok, err
}

// v76: code evaluators keep their rule beside the judge fields.
func migrateEvalCodeEvaluators(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=76)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_eval_evaluators ADD COLUMN rule JSONB CHECK(rule IS NULL OR (jsonb_typeof(rule)='object' AND octet_length(rule::text)<=4096));
INSERT INTO gateway_schema_migrations(version) VALUES(76)`)
	return e
}

// v77: an evaluation rule may filter captured traffic by usage
// tags, keys, end users or the presence of a session.
func migrateEvalRuleFilters(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=77)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_eval_rules ADD COLUMN filter JSONB NOT NULL DEFAULT '{}' CHECK(jsonb_typeof(filter)='object' AND octet_length(filter::text)<=16384);
INSERT INTO gateway_schema_migrations(version) VALUES(77)`)
	return e
}
