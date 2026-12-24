package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Evaluators (flag evaluators): the evaluator owns its live
// configuration (scope, filter, sampling, status), every save is a version
// with a readable spec, and the evaluation jobs name an evaluator version
// and a span, trace or session instead of a rule and a request.

// Evaluator types, scopes and statuses.
const (
	EvaluatorTypeLLM      = "llm_judge"
	EvaluatorTypeDecision = "decision"
	EvaluatorTypeRule     = "rule"
	// EvaluatorTypeCode is a JavaScript code evaluator.
	EvaluatorTypeCode = "code"

	EvaluatorScopeSpan    = "span"
	EvaluatorScopeTrace   = "trace"
	EvaluatorScopeSession = "session"

	EvaluatorDraft    = "draft"
	EvaluatorActive   = "active"
	EvaluatorPaused   = "paused"
	EvaluatorDisabled = "disabled"
)

// ErrEvaluatorManaged refuses a write to an evaluator the configuration
// file declares.
var ErrEvaluatorManaged = errors.New("the evaluator is managed by the configuration file")

// ErrEvaluatorNotPublished refuses to activate an evaluator that has no
// published version.
var ErrEvaluatorNotPublished = errors.New("the evaluator has no published version")

// EvaluatorLive is what migration 240 adds to an evaluator. The fields up
// to SessionIdleSeconds are part of its definition, so of every version's
// spec; the rest is its state, which no version records.
type EvaluatorLive struct {
	// Type is llm_judge, decision or rule.
	Type        string `json:"type,omitempty"`
	Description string `json:"description,omitempty"`
	// Scope is what one run judges: span, trace or session.
	Scope string `json:"scope,omitempty"`
	// Filter is a query of the query language: of spans for the span
	// scope, of traces for the trace and session scopes.
	Filter     string  `json:"filter,omitempty"`
	SampleRate float64 `json:"sample_rate,omitempty"`
	// RunsOn is live (client traffic), experiments or both.
	RunsOn string `json:"runs_on,omitempty"`
	// Tracing stores a judge span for each run; nil reads as true.
	Tracing     *bool    `json:"tracing,omitempty"`
	Temperature *float64 `json:"temperature,omitempty"`
	MaxTokens   *int     `json:"max_tokens,omitempty"`
	// MaxDailyCostUSD is the evaluator's judge spend ceiling per UTC day.
	MaxDailyCostUSD *string `json:"max_daily_cost_usd,omitempty"`
	// TraceIdleSeconds and SessionIdleSeconds override the evaluation
	// block's idle windows for this evaluator.
	TraceIdleSeconds   *int `json:"trace_idle_seconds,omitempty"`
	SessionIdleSeconds *int `json:"session_idle_seconds,omitempty"`

	// Status is draft, active, paused or disabled.
	Status       string `json:"status,omitempty"`
	PausedReason string `json:"paused_reason,omitempty"`
	// PublishedVersion is the version live traffic runs.
	PublishedVersion *int64     `json:"published_version,omitempty"`
	ManagedBy        string     `json:"managed_by,omitempty"`
	UpdatedAt        *time.Time `json:"updated_at,omitempty"`
	UpdatedBy        string     `json:"updated_by,omitempty"`
}

// TracingOn reports whether the evaluator's runs store a judge span.
func (e EvaluatorLive) TracingOn() bool { return e.Tracing == nil || *e.Tracing }

// Spec is the evaluator's definition as a version records it: everything
// but its identity and its state.
func (e EvalEvaluator) Spec() json.RawMessage {
	e.ID, e.TeamID, e.Version, e.CreatedAt = "", "", 0, time.Time{}
	e.Status, e.PausedReason, e.PublishedVersion, e.ManagedBy, e.UpdatedAt, e.UpdatedBy = "", "", nil, "", nil, ""
	raw, _ := json.Marshal(e)
	var spec map[string]json.RawMessage
	if json.Unmarshal(raw, &spec) != nil {
		return raw
	}
	for _, k := range []string{"id", "team_id", "version", "created_at"} {
		delete(spec, k)
	}
	raw, _ = json.Marshal(spec)
	return raw
}

// EvaluatorVersion is one saved definition of an evaluator.
type EvaluatorVersion struct {
	EvaluatorID string          `json:"evaluator_id"`
	Version     int64           `json:"version"`
	TeamID      string          `json:"team_id"`
	Spec        json.RawMessage `json:"spec,omitempty"`
	SpecText    string          `json:"spec_text,omitempty"`
	Note        string          `json:"note,omitempty"`
	// Source is save, restore, migration, recovered_from_run or rule_fold.
	Source       string     `json:"source"`
	RestoredFrom *int64     `json:"restored_from,omitempty"`
	CreatedBy    string     `json:"created_by"`
	CreatedAt    time.Time  `json:"created_at"`
	PublishedAt  *time.Time `json:"published_at,omitempty"`
	PublishedBy  string     `json:"published_by,omitempty"`
}

// Evaluator is the version's definition as an evaluator of id and team.
func (v EvaluatorVersion) Evaluator() (EvalEvaluator, error) {
	var e EvalEvaluator
	if err := json.Unmarshal(v.Spec, &e); err != nil {
		return e, err
	}
	e.ID, e.TeamID, e.Version, e.CreatedAt = v.EvaluatorID, v.TeamID, v.Version, v.CreatedAt
	return e, nil
}

// EvaluatorEvent is one change of an evaluator's state or definition.
type EvaluatorEvent struct {
	ID          int64     `json:"id"`
	At          time.Time `json:"at"`
	Action      string    `json:"action"`
	Actor       string    `json:"actor"`
	RequestID   string    `json:"request_id,omitempty"`
	FromStatus  string    `json:"from_status,omitempty"`
	ToStatus    string    `json:"to_status,omitempty"`
	FromVersion *int64    `json:"from_version,omitempty"`
	ToVersion   *int64    `json:"to_version,omitempty"`
	Reason      string    `json:"reason,omitempty"`
}

// migrateEvaluators (v240) extends evaluators, adds their
// versions and events, and lets a job name an evaluator version and a
// target. Every existing definition becomes a version; definitions an
// experiment run snapshotted earlier are recovered as older versions.
// Nothing runs differently until evaluators folds the rules in.
func migrateEvaluators(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=240)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_eval_evaluators
 ADD COLUMN type TEXT NOT NULL DEFAULT 'llm_judge' CHECK(type IN('llm_judge','decision','rule','code')),
 ADD COLUMN description TEXT NOT NULL DEFAULT '' CHECK(char_length(description)<=500),
 ADD COLUMN scope TEXT NOT NULL DEFAULT 'span' CHECK(scope IN('span','trace','session')),
 ADD COLUMN filter TEXT NOT NULL DEFAULT '' CHECK(octet_length(filter)<=4096),
 ADD COLUMN sample_rate DOUBLE PRECISION NOT NULL DEFAULT 1 CHECK(sample_rate>0 AND sample_rate<=1),
 ADD COLUMN runs_on TEXT NOT NULL DEFAULT 'live' CHECK(runs_on IN('live','experiments','both')),
 ADD COLUMN tracing BOOLEAN NOT NULL DEFAULT true,
 ADD COLUMN temperature DOUBLE PRECISION CHECK(temperature IS NULL OR (temperature>=0 AND temperature<=2)),
 ADD COLUMN max_tokens INT CHECK(max_tokens IS NULL OR max_tokens BETWEEN 16 AND 8192),
 ADD COLUMN max_daily_cost_usd NUMERIC(18,6) CHECK(max_daily_cost_usd IS NULL OR max_daily_cost_usd>0),
 ADD COLUMN trace_idle_seconds INT CHECK(trace_idle_seconds IS NULL OR trace_idle_seconds BETWEEN 5 AND 86400),
 ADD COLUMN session_idle_seconds INT CHECK(session_idle_seconds IS NULL OR session_idle_seconds BETWEEN 5 AND 86400),
 ADD COLUMN status TEXT NOT NULL DEFAULT 'draft' CHECK(status IN('draft','active','paused','disabled')),
 ADD COLUMN paused_reason TEXT CHECK(paused_reason IS NULL OR char_length(paused_reason)<=500),
 ADD COLUMN published_version BIGINT,
 ADD COLUMN managed_by TEXT NOT NULL DEFAULT 'console' CHECK(managed_by IN('console','yaml')),
 ADD COLUMN updated_at TIMESTAMPTZ,
 ADD COLUMN updated_by TEXT;
UPDATE gateway_eval_evaluators SET type='rule' WHERE rule IS NOT NULL AND rule::text<>'null';
CREATE INDEX gateway_eval_evaluators_live_idx ON gateway_eval_evaluators(team_id) WHERE status='active' AND deleted_at IS NULL;
CREATE TABLE gateway_eval_evaluator_versions(
 evaluator_id TEXT NOT NULL REFERENCES gateway_eval_evaluators(id),
 version BIGINT NOT NULL CHECK(version>0),
 team_id TEXT NOT NULL,
 spec JSONB NOT NULL CHECK(jsonb_typeof(spec)='object' AND octet_length(spec::text)<=262144),
 spec_text TEXT NOT NULL DEFAULT '' CHECK(octet_length(spec_text)<=262144),
 note TEXT NOT NULL DEFAULT '' CHECK(char_length(note)<=300),
 source TEXT NOT NULL DEFAULT 'save' CHECK(source IN('save','restore','migration','recovered_from_run','rule_fold')),
 restored_from BIGINT,
 created_by TEXT NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 published_at TIMESTAMPTZ,
 published_by TEXT,
 PRIMARY KEY(evaluator_id,version));
`+evaluatorVersionBackfill+`
CREATE TABLE gateway_eval_evaluator_events(
 id BIGSERIAL PRIMARY KEY,
 evaluator_id TEXT NOT NULL,
 team_id TEXT NOT NULL,
 organization_id TEXT,
 at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 action TEXT NOT NULL CHECK(char_length(action) BETWEEN 1 AND 40),
 actor TEXT NOT NULL,
 request_id TEXT NOT NULL DEFAULT '',
 from_status TEXT,
 to_status TEXT,
 from_version BIGINT,
 to_version BIGINT,
 reason TEXT CHECK(reason IS NULL OR char_length(reason)<=500));
CREATE INDEX gateway_eval_evaluator_events_idx ON gateway_eval_evaluator_events(evaluator_id,id DESC);
ALTER TABLE gateway_eval_rules ADD COLUMN migrated_to TEXT, ADD COLUMN migrated_at TIMESTAMPTZ;
ALTER TABLE gateway_eval_jobs ALTER COLUMN rule_id DROP NOT NULL,
 ADD COLUMN evaluator_id TEXT,
 ADD COLUMN evaluator_version BIGINT,
 ADD COLUMN team_id TEXT,
 ADD COLUMN organization_id TEXT,
 ADD COLUMN scope TEXT CHECK(scope IS NULL OR scope IN('span','trace','session')),
 ADD COLUMN target TEXT CHECK(target IS NULL OR char_length(target) BETWEEN 1 AND 512),
 ADD COLUMN trace_id TEXT,
 ADD COLUMN span_id TEXT,
 ADD COLUMN session_id TEXT,
 ADD COLUMN kind TEXT NOT NULL DEFAULT 'live' CHECK(kind IN('live','on_demand','backfill','experiment')),
 ADD COLUMN idle_seconds INT,
 ADD COLUMN result_id TEXT,
 ADD COLUMN outcome TEXT CHECK(outcome IS NULL OR char_length(outcome)<=64),
 ADD COLUMN finished_at TIMESTAMPTZ,
 ADD CONSTRAINT gateway_eval_jobs_owner_check CHECK(rule_id IS NOT NULL OR (evaluator_id IS NOT NULL AND evaluator_version IS NOT NULL AND team_id IS NOT NULL AND scope IS NOT NULL AND target IS NOT NULL)) NOT VALID;
CREATE UNIQUE INDEX gateway_eval_jobs_target_idx ON gateway_eval_jobs(evaluator_id,evaluator_version,scope,target) WHERE evaluator_id IS NOT NULL;
CREATE INDEX gateway_eval_jobs_trace_idx ON gateway_eval_jobs(team_id,trace_id) WHERE evaluator_id IS NOT NULL AND trace_id IS NOT NULL AND status IN('pending','running');
CREATE INDEX gateway_eval_jobs_session_idx ON gateway_eval_jobs(team_id,session_id) WHERE evaluator_id IS NOT NULL AND scope='session' AND status IN('pending','running');
CREATE INDEX gateway_eval_jobs_evaluator_idx ON gateway_eval_jobs(evaluator_id,id DESC) WHERE evaluator_id IS NOT NULL;
INSERT INTO gateway_schema_migrations(version) VALUES(240)`)
	return err
}

// evaluatorVersionBackfill gives every evaluator a version row for its
// current definition, then recovers the earlier definitions that
// experiment runs snapshotted (gateway_eval_runs.evaluators) as older
// versions. The current definition wins where both name a version.
const evaluatorVersionBackfill = `INSERT INTO gateway_eval_evaluator_versions(evaluator_id,version,team_id,spec,created_by,created_at,source)
 SELECT id,version,team_id,jsonb_strip_nulls(jsonb_build_object('name',name,'judge_model',judge_model,'prompt',prompt,'output',output,'variables',variables,'rule',rule,'messages',messages,
  'multimodal',NULLIF(multimodal,false),'include_reasoning',NULLIF(include_reasoning,false),'type',type,'scope','span','sample_rate',1,'runs_on','live')),'migration',created_at,'migration'
 FROM gateway_eval_evaluators
 ON CONFLICT DO NOTHING;
INSERT INTO gateway_eval_evaluator_versions(evaluator_id,version,team_id,spec,created_by,created_at,source)
 SELECT DISTINCT ON (e->>'id',(e->>'version')::bigint) e->>'id',(e->>'version')::bigint,r.team_id,(e - 'output_definition' - 'id' - 'team_id' - 'version' - 'created_at'),'migration',r.created_at,'recovered_from_run'
 FROM gateway_eval_runs r CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(r.evaluators)='array' THEN r.evaluators ELSE '[]'::jsonb END) e
 WHERE jsonb_typeof(e)='object' AND (e->>'version') ~ '^[1-9][0-9]{0,15}$' AND octet_length(e::text)<=262144
  AND EXISTS(SELECT 1 FROM gateway_eval_evaluators ev WHERE ev.id=e->>'id' AND ev.team_id=r.team_id)
 ORDER BY e->>'id',(e->>'version')::bigint,r.created_at
 ON CONFLICT DO NOTHING;`

const evaluatorColumns = `id,team_id,name,judge_model,prompt,output,variables,rule,version,created_at,messages,multimodal,include_reasoning,
type,description,scope,filter,sample_rate,runs_on,tracing,temperature,max_tokens,max_daily_cost_usd::text,trace_idle_seconds,session_idle_seconds,status,COALESCE(paused_reason,''),published_version,managed_by,updated_at,COALESCE(updated_by,''),COALESCE(code,'')`

func scanEvaluator(row pgx.Row) (EvalEvaluator, error) {
	var e EvalEvaluator
	var out, vars, rule, messages []byte
	var tracing bool
	err := row.Scan(&e.ID, &e.TeamID, &e.Name, &e.JudgeModel, &e.Prompt, &out, &vars, &rule, &e.Version, &e.CreatedAt, &messages, &e.Multimodal, &e.IncludeReasoning,
		&e.Type, &e.Description, &e.Scope, &e.Filter, &e.SampleRate, &e.RunsOn, &tracing, &e.Temperature, &e.MaxTokens, &e.MaxDailyCostUSD, &e.TraceIdleSeconds, &e.SessionIdleSeconds, &e.Status, &e.PausedReason, &e.PublishedVersion, &e.ManagedBy, &e.UpdatedAt, &e.UpdatedBy, &e.Code)
	if len(rule) > 0 {
		e.Rule = rule
	}
	if len(messages) > 0 {
		e.Messages = messages
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return e, ErrIdentityNotFound
	}
	e.Output, e.Variables, e.Tracing = out, vars, &tracing
	return e, err
}

// EvaluatorSave says how a definition is saved.
type EvaluatorSave struct {
	// UniqueName refuses a name another evaluator of the team holds.
	UniqueName bool
	// SpecText is the version's readable spec.
	SpecText string
	Note     string
	// Source is save (default), restore or rule_fold.
	Source       string
	RestoredFrom *int64
}

// PutEvaluator saves a definition as before evaluators: no name check
// and no readable spec.
func (s *Store) PutEvaluator(ctx context.Context, e EvalEvaluator, actor, requestID string) (EvalEvaluator, error) {
	return s.SaveEvaluator(ctx, e, EvaluatorSave{}, actor, requestID)
}

func liveDefaults(e *EvalEvaluator) {
	if e.Type == "" {
		e.Type = EvaluatorTypeLLM
		if len(e.Rule) > 0 && string(e.Rule) != "null" {
			e.Type = EvaluatorTypeRule
		}
		if e.Code != "" {
			e.Type = EvaluatorTypeCode
		}
	}
	if e.Scope == "" {
		e.Scope = EvaluatorScopeSpan
	}
	if e.SampleRate == 0 {
		e.SampleRate = 1
	}
	if e.RunsOn == "" {
		e.RunsOn = "live"
	}
}

// SaveEvaluator stores a definition. A changed definition is a new
// version: the evaluator's version counter advances and the definition is
// recorded in gateway_eval_evaluator_versions, in one transaction. The
// status and the published version are untouched: a save never changes
// what live traffic runs.
func (s *Store) SaveEvaluator(ctx context.Context, e EvalEvaluator, o EvaluatorSave, actor, requestID string) (EvalEvaluator, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return e, err
	}
	defer tx.Rollback(ctx)
	out, err := saveEvaluatorTx(ctx, tx, e, o, actor, requestID)
	if err != nil {
		return e, err
	}
	return out, tx.Commit(ctx)
}

func saveEvaluatorTx(ctx context.Context, tx pgx.Tx, e EvalEvaluator, o EvaluatorSave, actor, requestID string) (EvalEvaluator, error) {
	liveDefaults(&e)
	if o.Source == "" {
		o.Source = "save"
	}
	if o.UniqueName {
		// One writer per team at a time, so two saves cannot both find
		// the name free.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('gateway_eval_evaluator_name:'||$1,0))`, e.TeamID); err != nil {
			return e, err
		}
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_eval_evaluators WHERE team_id=$1 AND name=$2 AND id<>$3 AND deleted_at IS NULL)`, e.TeamID, e.Name, e.ID).Scan(&taken); err != nil {
			return e, err
		}
		if taken {
			return e, ErrIdentityExists
		}
	}
	var managed string
	switch err := tx.QueryRow(ctx, `SELECT managed_by FROM gateway_eval_evaluators WHERE id=$1 FOR UPDATE`, e.ID).Scan(&managed); {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return e, err
	case managed == "yaml" && o.Source != "yaml":
		return e, ErrEvaluatorManaged
	}
	created := false
	err := tx.QueryRow(ctx, `INSERT INTO gateway_eval_evaluators(id,team_id,name,judge_model,prompt,output,variables,rule,messages,multimodal,include_reasoning,
 type,description,scope,filter,sample_rate,runs_on,tracing,temperature,max_tokens,max_daily_cost_usd,trace_idle_seconds,session_idle_seconds,updated_at,updated_by,code)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21::numeric,$22,$23,now(),$24,NULLIF($25,''))
ON CONFLICT(id) DO UPDATE SET name=EXCLUDED.name,judge_model=EXCLUDED.judge_model,prompt=EXCLUDED.prompt,output=EXCLUDED.output,variables=EXCLUDED.variables,rule=EXCLUDED.rule,code=EXCLUDED.code,messages=EXCLUDED.messages,multimodal=EXCLUDED.multimodal,include_reasoning=EXCLUDED.include_reasoning,
 type=EXCLUDED.type,description=EXCLUDED.description,scope=EXCLUDED.scope,filter=EXCLUDED.filter,sample_rate=EXCLUDED.sample_rate,runs_on=EXCLUDED.runs_on,tracing=EXCLUDED.tracing,temperature=EXCLUDED.temperature,max_tokens=EXCLUDED.max_tokens,
 max_daily_cost_usd=EXCLUDED.max_daily_cost_usd,trace_idle_seconds=EXCLUDED.trace_idle_seconds,session_idle_seconds=EXCLUDED.session_idle_seconds,updated_at=now(),
 updated_by=CASE WHEN gateway_eval_evaluators.status='paused' AND gateway_eval_evaluators.updated_by='worker' THEN 'worker' ELSE EXCLUDED.updated_by END,
 version=gateway_eval_evaluators.version+1 WHERE gateway_eval_evaluators.team_id=EXCLUDED.team_id AND gateway_eval_evaluators.deleted_at IS NULL
RETURNING version,created_at,(xmax=0),status,COALESCE(paused_reason,''),published_version,managed_by,updated_at,COALESCE(updated_by,'')`,
		e.ID, e.TeamID, e.Name, e.JudgeModel, e.Prompt, []byte(e.Output), nullJSON(e.Variables), nullJSON(e.Rule), nullJSON(e.Messages), e.Multimodal, e.IncludeReasoning,
		e.Type, e.Description, e.Scope, e.Filter, e.SampleRate, e.RunsOn, e.TracingOn(), e.Temperature, e.MaxTokens, e.MaxDailyCostUSD, e.TraceIdleSeconds, e.SessionIdleSeconds, actor, e.Code).
		Scan(&e.Version, &e.CreatedAt, &created, &e.Status, &e.PausedReason, &e.PublishedVersion, &e.ManagedBy, &e.UpdatedAt, &e.UpdatedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return e, ErrIdentityNotFound
	}
	if err != nil {
		return e, duplicate(err)
	}
	on := e.TracingOn()
	e.Tracing = &on
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_eval_evaluator_versions(evaluator_id,version,team_id,spec,spec_text,note,source,restored_from,created_by) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		e.ID, e.Version, e.TeamID, []byte(e.Spec()), o.SpecText, o.Note, o.Source, o.RestoredFrom, actor); err != nil {
		return e, err
	}
	action := "save"
	if created {
		action = "create"
	}
	if o.Source == "restore" {
		action = "restore"
	}
	var from *int64
	if e.Version > 1 {
		prev := e.Version - 1
		from = &prev
	}
	if err = evaluatorEvent(ctx, tx, e, action, actor, requestID, e.Status, e.Status, from, &e.Version, o.Note); err != nil {
		return e, err
	}
	return e, evalAudit(ctx, tx, "evaluator.put", e.ID, actor, requestID)
}

func evaluatorEvent(ctx context.Context, tx pgx.Tx, e EvalEvaluator, action, actor, requestID, fromStatus, toStatus string, fromVersion, toVersion *int64, reason string) error {
	// The event belongs to the organization the team is in when it
	// happens: a team that moves leaves its history with the one it left.
	_, err := tx.Exec(ctx, `INSERT INTO gateway_eval_evaluator_events(evaluator_id,team_id,organization_id,action,actor,request_id,from_status,to_status,from_version,to_version,reason) VALUES($1,$2,(SELECT NULLIF(organization_id,'') FROM gateway_teams WHERE id=$2),$3,$4,$5,NULLIF($6,''),NULLIF($7,''),$8,$9,NULLIF($10,''))`,
		e.ID, e.TeamID, action, actor, requestID, fromStatus, toStatus, fromVersion, toVersion, truncateText(reason, 500))
	return err
}

func (s *Store) ListEvaluators(ctx context.Context, all bool, teams []string) ([]EvalEvaluator, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+evaluatorColumns+` FROM gateway_eval_evaluators WHERE $1::bool IS NOT NULL AND `+evalTeams+` AND deleted_at IS NULL ORDER BY name`, true, all, teamsArg(teams))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvalEvaluator{}
	for rows.Next() {
		e, err := scanEvaluator(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) GetEvaluator(ctx context.Context, id string, all bool, teams []string) (EvalEvaluator, error) {
	return scanEvaluator(s.pool.QueryRow(ctx, `SELECT `+evaluatorColumns+` FROM gateway_eval_evaluators WHERE id=$1 AND `+evalTeams+` AND deleted_at IS NULL`, id, all, teamsArg(teams)))
}

// DeleteEvaluator removes an evaluator from every list; its results and
// versions stay. Its pending jobs end without a result.
func (s *Store) DeleteEvaluator(ctx context.Context, id string, all bool, teams []string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_eval_evaluators SET deleted_at=now(),status=CASE WHEN status='active' THEN 'disabled' ELSE status END WHERE id=$1 AND `+evalTeams+` AND deleted_at IS NULL AND managed_by<>'yaml'`, id, all, teamsArg(teams))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIdentityNotFound
	}
	return nil
}

// DeleteEvaluatorAudited is DeleteEvaluator with its audit line and event.
func (s *Store) DeleteEvaluatorAudited(ctx context.Context, id string, all bool, teams []string, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	e, err := scanEvaluator(tx.QueryRow(ctx, `SELECT `+evaluatorColumns+` FROM gateway_eval_evaluators WHERE id=$1 AND `+evalTeams+` AND deleted_at IS NULL FOR UPDATE`, id, all, teamsArg(teams)))
	if err != nil {
		return err
	}
	if e.ManagedBy == "yaml" {
		return ErrEvaluatorManaged
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_eval_evaluators SET deleted_at=now(),status=CASE WHEN status='active' THEN 'disabled' ELSE status END WHERE id=$1`, id); err != nil {
		return err
	}
	if err = evaluatorEvent(ctx, tx, e, "delete", actor, requestID, e.Status, "", e.PublishedVersion, nil, ""); err != nil {
		return err
	}
	if err = evalAudit(ctx, tx, "evaluator.delete", id, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// PublishEvaluator makes a version the one live traffic runs and activates
// the evaluator. version 0 is the latest.
func (s *Store) PublishEvaluator(ctx context.Context, id string, all bool, teams []string, version int64, actor, requestID string) (EvalEvaluator, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return EvalEvaluator{}, err
	}
	defer tx.Rollback(ctx)
	e, err := scanEvaluator(tx.QueryRow(ctx, `SELECT `+evaluatorColumns+` FROM gateway_eval_evaluators WHERE id=$1 AND `+evalTeams+` AND deleted_at IS NULL FOR UPDATE`, id, all, teamsArg(teams)))
	if err != nil {
		return e, err
	}
	if e.ManagedBy == "yaml" {
		return e, ErrEvaluatorManaged
	}
	if version == 0 {
		version = e.Version
	}
	tag, err := tx.Exec(ctx, `UPDATE gateway_eval_evaluator_versions SET published_at=now(),published_by=$3 WHERE evaluator_id=$1 AND version=$2`, id, version, actor)
	if err != nil {
		return e, err
	}
	if tag.RowsAffected() == 0 {
		return e, ErrIdentityNotFound
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_eval_evaluators SET published_version=$2,status='active',paused_reason=NULL,updated_at=now(),updated_by=$3 WHERE id=$1`, id, version, actor); err != nil {
		return e, err
	}
	// The runs still waiting (a trace or a session inside its idle window)
	// are the new version's to make, when it judges the same kind of
	// target: one run per target, never one of each version. A waiting run
	// of another scope was matched for a definition that is gone: it goes
	// away, and the new version matches the traffic that arrives.
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_eval_jobs j USING gateway_eval_evaluator_versions v WHERE v.evaluator_id=$1 AND v.version=$2 AND j.evaluator_id=$1 AND j.status='pending' AND j.kind='live' AND j.evaluator_version<>$2
 AND (j.scope<>COALESCE(v.spec->>'scope','span')
  OR EXISTS(SELECT 1 FROM gateway_eval_jobs o WHERE o.evaluator_id=$1 AND o.scope=j.scope AND o.target=j.target AND (o.evaluator_version=$2 OR (o.status='pending' AND o.kind='live' AND o.evaluator_version<>$2 AND o.id<j.id))))`, id, version); err != nil {
		return e, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_eval_jobs SET evaluator_version=$2 WHERE evaluator_id=$1 AND status='pending' AND kind='live' AND evaluator_version<>$2`, id, version); err != nil {
		return e, err
	}
	if err = evaluatorEvent(ctx, tx, e, "publish", actor, requestID, e.Status, EvaluatorActive, e.PublishedVersion, &version, ""); err != nil {
		return e, err
	}
	if err = evalAudit(ctx, tx, "evaluator.publish", id, actor, requestID); err != nil {
		return e, err
	}
	now := time.Now().UTC()
	e.PublishedVersion, e.Status, e.PausedReason, e.UpdatedAt, e.UpdatedBy = &version, EvaluatorActive, "", &now, actor
	return e, tx.Commit(ctx)
}

// SetEvaluatorStatus pauses, resumes or disables an evaluator. Resuming
// needs a published version. actor "worker" with a reason is an automatic
// pause. A status the evaluator already has changes nothing and records
// nothing.
func (s *Store) SetEvaluatorStatus(ctx context.Context, id string, all bool, teams []string, status, reason, actor, requestID string) (EvalEvaluator, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return EvalEvaluator{}, err
	}
	defer tx.Rollback(ctx)
	e, err := scanEvaluator(tx.QueryRow(ctx, `SELECT `+evaluatorColumns+` FROM gateway_eval_evaluators WHERE id=$1 AND `+evalTeams+` AND deleted_at IS NULL FOR UPDATE`, id, all, teamsArg(teams)))
	if err != nil {
		return e, err
	}
	if e.ManagedBy == "yaml" && actor != "worker" {
		return e, ErrEvaluatorManaged
	}
	if status == EvaluatorActive && e.PublishedVersion == nil {
		return e, ErrEvaluatorNotPublished
	}
	if e.Status == status {
		return e, tx.Commit(ctx)
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_eval_evaluators SET status=$2,paused_reason=NULLIF($3,''),updated_at=now(),updated_by=$4 WHERE id=$1`, id, status, truncateText(reason, 500), actor); err != nil {
		return e, err
	}
	action := map[string]string{EvaluatorActive: "resume", EvaluatorPaused: "pause", EvaluatorDisabled: "disable", EvaluatorDraft: "unpublish"}[status]
	if actor == "worker" {
		action = "auto_pause"
	}
	if err = evaluatorEvent(ctx, tx, e, action, actor, requestID, e.Status, status, e.PublishedVersion, e.PublishedVersion, reason); err != nil {
		return e, err
	}
	if err = evalAudit(ctx, tx, "evaluator."+action, id, actor, requestID); err != nil {
		return e, err
	}
	e.Status, e.PausedReason = status, reason
	return e, tx.Commit(ctx)
}

// AuditEvaluatorAction records an action on an evaluator that changes
// neither its definition nor its status (a backfill): an event of the
// evaluator and a line of the audit log.
func (s *Store) AuditEvaluatorAction(ctx context.Context, e EvalEvaluator, action, actor, requestID, detail string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = evaluatorEvent(ctx, tx, e, action, actor, requestID, e.Status, e.Status, e.PublishedVersion, e.PublishedVersion, detail); err != nil {
		return err
	}
	if err = evalAudit(ctx, tx, "evaluator."+action, e.ID, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const evaluatorVersionColumns = `evaluator_id,version,team_id,spec,spec_text,note,source,restored_from,created_by,created_at,published_at,COALESCE(published_by,'')`

func scanEvaluatorVersion(row pgx.Row, withSpec bool) (EvaluatorVersion, error) {
	var v EvaluatorVersion
	var spec []byte
	err := row.Scan(&v.EvaluatorID, &v.Version, &v.TeamID, &spec, &v.SpecText, &v.Note, &v.Source, &v.RestoredFrom, &v.CreatedBy, &v.CreatedAt, &v.PublishedAt, &v.PublishedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrIdentityNotFound
	}
	if withSpec {
		v.Spec = spec
	}
	return v, err
}

// EvaluatorVersions lists an evaluator's versions, newest first, with
// their specs. The caller has already read the evaluator in its scope.
func (s *Store) EvaluatorVersions(ctx context.Context, id string, limit int) ([]EvaluatorVersion, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+evaluatorVersionColumns+` FROM gateway_eval_evaluator_versions WHERE evaluator_id=$1 ORDER BY version DESC LIMIT $2`, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvaluatorVersion{}
	for rows.Next() {
		v, err := scanEvaluatorVersion(rows, true)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// EvaluatorVersionOf reads one version.
func (s *Store) EvaluatorVersionOf(ctx context.Context, id string, version int64) (EvaluatorVersion, error) {
	return scanEvaluatorVersion(s.pool.QueryRow(ctx, `SELECT `+evaluatorVersionColumns+` FROM gateway_eval_evaluator_versions WHERE evaluator_id=$1 AND version=$2`, id, version), true)
}

// SetVersionSpecText fills the readable spec of a version written without
// one (a migrated or recovered definition), once.
func (s *Store) SetVersionSpecText(ctx context.Context, id string, version int64, text string) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_eval_evaluator_versions SET spec_text=$3 WHERE evaluator_id=$1 AND version=$2 AND spec_text=''`, id, version, text)
	return err
}

// EvaluatorEvents lists an evaluator's changes, newest first.
func (s *Store) EvaluatorEvents(ctx context.Context, all bool, teams []string, id string, limit int) ([]EvaluatorEvent, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,at,action,actor,request_id,COALESCE(from_status,''),COALESCE(to_status,''),from_version,to_version,COALESCE(reason,'') FROM gateway_eval_evaluator_events WHERE evaluator_id=$1 AND `+evalTeamRows("")+` ORDER BY id DESC LIMIT $4`, id, all, teamsArg(teams), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvaluatorEvent{}
	for rows.Next() {
		var e EvaluatorEvent
		if err := rows.Scan(&e.ID, &e.At, &e.Action, &e.Actor, &e.RequestID, &e.FromStatus, &e.ToStatus, &e.FromVersion, &e.ToVersion, &e.Reason); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// LiveEvaluator is an active evaluator with the definition of its
// published version, as the span writer matches it and the worker runs it.
type LiveEvaluator struct {
	EvalEvaluator
	// Published is the definition live traffic runs.
	Published EvalEvaluator
}

// LiveEvaluators lists every active evaluator with its published version.
func (s *Store) LiveEvaluators(ctx context.Context) ([]LiveEvaluator, error) {
	rows, err := s.pool.Query(ctx, `SELECT e.id,e.team_id,e.name,e.status,e.published_version,v.spec,v.created_at FROM gateway_eval_evaluators e
 JOIN gateway_eval_evaluator_versions v ON v.evaluator_id=e.id AND v.version=e.published_version
 WHERE e.status='active' AND e.deleted_at IS NULL ORDER BY e.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LiveEvaluator{}
	for rows.Next() {
		var l LiveEvaluator
		var v EvaluatorVersion
		if err := rows.Scan(&l.ID, &l.TeamID, &l.Name, &l.Status, &l.PublishedVersion, &v.Spec, &v.CreatedAt); err != nil {
			return nil, err
		}
		v.EvaluatorID, v.TeamID, v.Version = l.ID, l.TeamID, *l.PublishedVersion
		pub, err := v.Evaluator()
		if err != nil {
			// A spec that does not parse never runs.
			continue
		}
		liveDefaults(&pub)
		l.Published = pub
		out = append(out, l)
	}
	return out, rows.Err()
}

// PublishedConfiguration is what the published version of an evaluator
// runs on live traffic: the list shows it beside the latest draft.
type PublishedConfiguration struct {
	Version    int64   `json:"version"`
	Scope      string  `json:"scope"`
	Filter     string  `json:"filter"`
	SampleRate float64 `json:"sample_rate"`
	RunsOn     string  `json:"runs_on"`
}

// PublishedConfigurations reads the live configuration of the published
// version of each listed evaluator; one with no published version is
// absent.
func (s *Store) PublishedConfigurations(ctx context.Context, ids []string) (map[string]PublishedConfiguration, error) {
	out := map[string]PublishedConfiguration{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT e.id,v.version,COALESCE(v.spec->>'scope','span'),COALESCE(v.spec->>'filter',''),COALESCE((v.spec->>'sample_rate')::float8,1),COALESCE(v.spec->>'runs_on','live')
 FROM gateway_eval_evaluators e JOIN gateway_eval_evaluator_versions v ON v.evaluator_id=e.id AND v.version=e.published_version WHERE e.id=ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var c PublishedConfiguration
		if err := rows.Scan(&id, &c.Version, &c.Scope, &c.Filter, &c.SampleRate, &c.RunsOn); err != nil {
			return nil, err
		}
		out[id] = c
	}
	return out, rows.Err()
}

// --- jobs ---

// Evaluation job kinds.
const (
	EvaluatorJobLive     = "live"
	EvaluatorJobOnDemand = "on_demand"
	EvaluatorJobBackfill = "backfill"
)

// EvaluatorJob is one run of an evaluator version on a span, a trace or a
// session.
type EvaluatorJob struct {
	ID               int64  `json:"id"`
	EvaluatorID      string `json:"evaluator_id"`
	EvaluatorVersion int64  `json:"evaluator_version"`
	TeamID           string `json:"team_id"`
	// OrganizationID is the organization the judged traffic was recorded
	// in.
	OrganizationID string `json:"-"`
	Scope          string `json:"scope"`
	// Target is what the run judges: SpanTarget for a span, the trace ID
	// for a trace, the session ID for a session.
	Target    string    `json:"target"`
	TraceID   string    `json:"trace_id,omitempty"`
	SpanID    string    `json:"span_id,omitempty"`
	SessionID string    `json:"session_id,omitempty"`
	RequestID string    `json:"request_id,omitempty"`
	Kind      string    `json:"kind"`
	Status    string    `json:"status"`
	Outcome   string    `json:"outcome,omitempty"`
	Attempts  int       `json:"attempts"`
	DueAt     time.Time `json:"due_at"`
	CreatedAt time.Time `json:"created_at"`
	// IdleSeconds is the window a new span of the trace or session pushes
	// the run by.
	IdleSeconds int        `json:"idle_seconds,omitempty"`
	Error       string     `json:"error,omitempty"`
	ResultID    string     `json:"result_id,omitempty"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
	// RunID is the on-demand run the job belongs to.
	RunID string `json:"run_id,omitempty"`
}

// SpanTarget is the target of a run on one span: its trace and its span.
// A span ID is unique only within its trace (an application that sends its
// own spans may repeat one), so the span ID alone would give two traces
// one run and one result. It is the form a span's result already
// names its target by.
func SpanTarget(traceID, spanID string) string { return traceID + "/" + spanID }

// migrateEvaluatorSpanTargets (400) names the queued span runs by trace
// and span. Until then the target of a span run was the span ID, and the
// two unique indexes of the queue (one run per evaluator version and
// target, one per on-demand run and target) made two traces that share a
// span ID share one run.
//
// A span run recorded without its trace takes it from the span store when
// exactly one trace of its team holds the span; one that cannot be told
// keeps its old target, and ends as target_gone like any run whose span
// is not in the store. That lookup has no index (spans are indexed by
// trace) and runs once per such row: every caller has always recorded the
// trace, so none is expected. Both statements select only rows still in
// the old form, so running them again changes nothing; the indexes keep
// their columns.
func migrateEvaluatorSpanTargets(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `UPDATE gateway_eval_jobs j SET trace_id=(SELECT min(s.trace_id) FROM gateway_spans s WHERE s.team_id=j.team_id AND s.span_id=COALESCE(j.span_id,j.target) HAVING count(DISTINCT s.trace_id)=1)
 WHERE j.evaluator_id IS NOT NULL AND j.scope='span' AND j.trace_id IS NULL AND position('/' in j.target)=0;
UPDATE gateway_eval_jobs SET target=trace_id||'/'||target,span_id=COALESCE(span_id,target)
 WHERE evaluator_id IS NOT NULL AND scope='span' AND trace_id IS NOT NULL AND position('/' in target)=0;
INSERT INTO gateway_schema_migrations(version) VALUES(400)`)
	return err
}

// QueueEvaluatorJobs queues runs; one a version already has for the
// target is skipped. DueAt is when the run may start. It returns how many
// were queued.
func (s *Store) QueueEvaluatorJobs(ctx context.Context, jobs []EvaluatorJob) (int64, error) {
	return queueEvaluatorJobsTx(ctx, s.pool, jobs)
}

// jobExecer is a pool or a transaction.
type jobExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func queueEvaluatorJobsTx(ctx context.Context, db jobExecer, jobs []EvaluatorJob) (int64, error) {
	if len(jobs) == 0 {
		return 0, nil
	}
	n := len(jobs)
	ids, teams, scopes, targets, traces, spans, sessions, requests, kinds, orgs, runs := make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	versions, idles := make([]int64, n), make([]int32, n)
	dues := make([]time.Time, n)
	for i, j := range jobs {
		ids[i], versions[i], teams[i], scopes[i], targets[i], traces[i], spans[i], sessions[i], requests[i], kinds[i], dues[i], orgs[i] = j.EvaluatorID, j.EvaluatorVersion, j.TeamID, j.Scope, j.Target, j.TraceID, j.SpanID, j.SessionID, j.RequestID, j.Kind, j.DueAt, j.OrganizationID
		runs[i] = j.RunID
		idles[i] = int32(min(max(j.IdleSeconds, 0), 86400)) // #nosec G115 -- bounded
		if kinds[i] == "" {
			kinds[i] = EvaluatorJobLive
		}
	}
	// One live run per evaluator and target, whatever the version: a run a
	// newer version already has, or an older one still waiting, is not
	// queued again.
	tag, err := db.Exec(ctx, `INSERT INTO gateway_eval_jobs(evaluator_id,evaluator_version,team_id,scope,target,trace_id,span_id,session_id,request_id,kind,next_at,idle_seconds,organization_id,run_id,status)
 SELECT a,b,c,d,e,NULLIF(f,''),NULLIF(g,''),NULLIF(h,''),i,j,k,NULLIF(l,0),NULLIF(m,''),NULLIF(n,''),'pending' FROM unnest($1::text[],$2::bigint[],$3::text[],$4::text[],$5::text[],$6::text[],$7::text[],$8::text[],$9::text[],$10::text[],$11::timestamptz[],$12::int[],$13::text[],$14::text[]) AS t(a,b,c,d,e,f,g,h,i,j,k,l,m,n)
 WHERE t.j<>'live' OR NOT EXISTS(SELECT 1 FROM gateway_eval_jobs o WHERE o.evaluator_id=t.a AND o.scope=t.d AND o.target=t.e AND o.kind='live' AND o.status IN('pending','running'))
 ON CONFLICT DO NOTHING`, ids, versions, teams, scopes, targets, traces, spans, sessions, requests, kinds, dues, idles, orgs, runs)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// PushEvaluatorJobs moves the pending runs of traces (scope trace) or
// sessions (scope session) that just received a span: each waits its idle
// window again from last. A run already started is not moved.
func (s *Store) PushEvaluatorJobs(ctx context.Context, team, scope string, targets []string, last time.Time) (int64, error) {
	if len(targets) == 0 {
		return 0, nil
	}
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_eval_jobs SET next_at=$4::timestamptz+make_interval(secs=>idle_seconds) WHERE evaluator_id IS NOT NULL AND team_id=$1 AND scope=$2 AND target=ANY($3::text[]) AND status='pending' AND kind='live' AND idle_seconds IS NOT NULL AND next_at<$4::timestamptz+make_interval(secs=>idle_seconds)`, team, scope, targets, last)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

const evaluatorJobColumns = `id,evaluator_id,evaluator_version,team_id,scope,target,COALESCE(trace_id,''),COALESCE(span_id,''),COALESCE(session_id,''),request_id,kind,status,COALESCE(outcome,''),attempts,next_at,created_at,COALESCE(idle_seconds,0),COALESCE(error,''),COALESCE(result_id,''),finished_at,COALESCE(run_id,'')`

func scanEvaluatorJob(row pgx.Row) (EvaluatorJob, error) {
	var j EvaluatorJob
	err := row.Scan(&j.ID, &j.EvaluatorID, &j.EvaluatorVersion, &j.TeamID, &j.Scope, &j.Target, &j.TraceID, &j.SpanID, &j.SessionID, &j.RequestID, &j.Kind, &j.Status, &j.Outcome, &j.Attempts, &j.DueAt, &j.CreatedAt, &j.IdleSeconds, &j.Error, &j.ResultID, &j.FinishedAt, &j.RunID)
	return j, err
}

// ClaimEvaluatorJobs takes due evaluator runs with SKIP LOCKED, under the
// same lease as the rule jobs of before.
func (s *Store) ClaimEvaluatorJobs(ctx context.Context, owner string, limit int) ([]EvaluatorJob, error) {
	// A job of a cancelled on-demand run that came back to the queue after
	// the cancel (a retry, a released or recovered lease) ends cancelled
	// instead of running.
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_eval_jobs j SET status='done',outcome='cancelled',finished_at=now(),lease_owner=NULL,lease_until=NULL FROM gateway_eval_on_demand_runs r WHERE j.run_id=r.id AND r.status='cancelled' AND j.status='pending'`); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `UPDATE gateway_eval_jobs SET status='running',attempts=attempts+1,lease_owner=$2,lease_until=now()+make_interval(secs=>$3) WHERE id IN (SELECT id FROM gateway_eval_jobs WHERE status='pending' AND next_at<=now() AND evaluator_id IS NOT NULL ORDER BY (kind<>'live'),next_at,id FOR UPDATE SKIP LOCKED LIMIT $1) RETURNING `+evaluatorJobColumns, limit, owner, seconds(EvalJobLease))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvaluatorJob{}
	for rows.Next() {
		j, err := scanEvaluatorJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// FinishEvaluatorJob ends a run (done or failed) with its outcome and the
// result it wrote, or returns it to the queue after retryAfter (pending).
func (s *Store) FinishEvaluatorJob(ctx context.Context, id int64, status, outcome, errText, resultID string, retryAfter time.Duration) error {
	if status == "pending" {
		_, err := s.pool.Exec(ctx, `UPDATE gateway_eval_jobs SET status='pending',error=NULLIF($2,''),next_at=now()+make_interval(secs=>$3),lease_owner=NULL,lease_until=NULL WHERE id=$1`, id, truncateText(errText, 500), retryAfter.Seconds())
		return err
	}
	_, err := s.pool.Exec(ctx, `UPDATE gateway_eval_jobs SET status=$2,outcome=NULLIF($3,''),error=NULLIF($4,''),result_id=NULLIF($5,''),finished_at=now(),lease_owner=NULL,lease_until=NULL WHERE id=$1`, id, status, outcome, truncateText(errText, 500), resultID)
	return err
}

// DeferEvaluatorJob returns a running job to the queue without spending
// its attempt: its target is not ready yet.
func (s *Store) DeferEvaluatorJob(ctx context.Context, id int64, wait time.Duration) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_eval_jobs SET status='pending',attempts=GREATEST(attempts-1,0),next_at=now()+make_interval(secs=>$2),lease_owner=NULL,lease_until=NULL WHERE id=$1 AND status='running'`, id, wait.Seconds())
	return err
}

// DropEvaluatorJob removes a run that ended before anything was decided
// about its target (its evaluator was paused, or its team lost the
// feature): a later span of the target queues it again.
func (s *Store) DropEvaluatorJob(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM gateway_eval_jobs WHERE id=$1 AND evaluator_id IS NOT NULL`, id)
	return err
}

// EvaluatorJobs lists an evaluator's runs, newest first, optionally of one
// status.
func (s *Store) EvaluatorJobs(ctx context.Context, all bool, teams []string, evaluatorID, status string, limit int) ([]EvaluatorJob, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+evaluatorJobColumns+` FROM gateway_eval_jobs WHERE evaluator_id=$1 AND `+evalTeamRows("")+` AND ($4='' OR status=$4) ORDER BY id DESC LIMIT $5`, evaluatorID, all, teamsArg(teams), status, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvaluatorJob{}
	for rows.Next() {
		j, err := scanEvaluatorJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// EvaluatorJobCounts counts an evaluator's runs by status and outcome
// since a time.
func (s *Store) EvaluatorJobCounts(ctx context.Context, all bool, teams []string, evaluatorID string, since time.Time) (map[string]int64, error) {
	rows, err := s.pool.Query(ctx, `SELECT status||CASE WHEN outcome IS NULL THEN '' ELSE ':'||outcome END,count(*) FROM gateway_eval_jobs WHERE evaluator_id=$1 AND `+evalTeamRows("")+` AND created_at>=$4 GROUP BY 1`, evaluatorID, all, teamsArg(teams), since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var k string
		var n int64
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}

// PendingEvaluation is a run a trace or a session is still waiting for.
type PendingEvaluation struct {
	EvaluatorID      string    `json:"evaluator_id"`
	EvaluatorVersion int64     `json:"evaluator_version"`
	Name             string    `json:"name"`
	Scope            string    `json:"scope"`
	SpanID           string    `json:"span_id,omitempty"`
	Status           string    `json:"status"`
	DueAt            time.Time `json:"due_at"`
}

// PendingEvaluations lists the runs not finished yet of a trace (its
// span and trace evaluators) or of a session, for the reader's teams
// (nil: every team).
func (s *Store) PendingEvaluations(ctx context.Context, teams []string, traceID, sessionID string, limit int) ([]PendingEvaluation, error) {
	if teams != nil && len(teams) == 0 || traceID == "" && sessionID == "" {
		return []PendingEvaluation{}, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT j.evaluator_id,j.evaluator_version,e.name,j.scope,COALESCE(j.span_id,''),j.status,j.next_at FROM gateway_eval_jobs j JOIN gateway_eval_evaluators e ON e.id=j.evaluator_id AND e.deleted_at IS NULL AND e.status='active'
 WHERE j.evaluator_id IS NOT NULL AND j.status IN('pending','running') AND `+teamScopeRows("j.team_id", "j.organization_id", "$1")+`
  AND (($2<>'' AND j.trace_id=$2 AND j.scope IN('span','trace')) OR ($3<>'' AND j.scope='session' AND j.session_id=$3))
 ORDER BY j.next_at,j.id LIMIT $4`, teams, traceID, sessionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PendingEvaluation{}
	for rows.Next() {
		var p PendingEvaluation
		if err := rows.Scan(&p.EvaluatorID, &p.EvaluatorVersion, &p.Name, &p.Scope, &p.SpanID, &p.Status, &p.DueAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PurgeEvaluatorJobs removes finished evaluator runs older than before, a
// bounded batch at a time.
func (s *Store) PurgeEvaluatorJobs(ctx context.Context, before time.Time, limit int) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_eval_jobs WHERE id IN (SELECT id FROM gateway_eval_jobs WHERE evaluator_id IS NOT NULL AND status IN('done','failed') AND COALESCE(finished_at,created_at)<$1 ORDER BY id LIMIT $2)`, before, limit)
	return tag.RowsAffected(), err
}

// --- rules folded into evaluators ---

// RuleCursor is where a fold pass stopped: the creation time and ID of the
// last rule it read. The zero cursor is the oldest rule.
type RuleCursor struct {
	CreatedAt time.Time
	ID        string
}

// UnfoldedRules lists up to limit live rules not yet folded into an
// evaluator, oldest first after the cursor, with the evaluator each one
// names. The job counters are left at zero: the fold reads none of them.
func (s *Store) UnfoldedRules(ctx context.Context, after RuleCursor, limit int) ([]EvalRule, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+ruleFields+`,0,0,0 FROM gateway_eval_rules r WHERE r.deleted_at IS NULL AND r.migrated_to IS NULL AND ($2::text='' OR (r.created_at,r.id)>($1,$2)) ORDER BY r.created_at,r.id LIMIT $3`, after.CreatedAt, after.ID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvalRule{}
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RuleFold is how one rule becomes an evaluator's live configuration.
type RuleFold struct {
	RuleID string
	// Evaluator is the definition with the rule's filter and sampling: the
	// rule's own evaluator, or a clone of it (Clone) with a new ID.
	Evaluator EvalEvaluator
	Clone     bool
	SpecText  string
	// Status is active or paused, from the rule, with its reason.
	Status, PausedReason string
}

// FoldRule moves a rule's live configuration into an evaluator, in one
// transaction: the definition is saved as a new version (a clone starts
// at version 1), published, given the rule's status, and the rule is
// marked migrated. A rule another replica already folded changes nothing
// (ErrIdentityNotFound).
func (s *Store) FoldRule(ctx context.Context, f RuleFold, requestID string) (EvalEvaluator, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return EvalEvaluator{}, err
	}
	defer tx.Rollback(ctx)
	var name string
	if err = tx.QueryRow(ctx, `SELECT name FROM gateway_eval_rules WHERE id=$1 AND migrated_to IS NULL AND deleted_at IS NULL FOR UPDATE`, f.RuleID).Scan(&name); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return EvalEvaluator{}, ErrIdentityNotFound
		}
		return EvalEvaluator{}, err
	}
	const actor = "migration"
	e, err := saveEvaluatorTx(ctx, tx, f.Evaluator, EvaluatorSave{UniqueName: f.Clone, SpecText: f.SpecText, Source: "rule_fold", Note: truncateText("live rule "+name+" folded in", 300)}, actor, requestID)
	if err != nil {
		return e, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_eval_evaluator_versions SET published_at=now(),published_by=$3 WHERE evaluator_id=$1 AND version=$2`, e.ID, e.Version, actor); err != nil {
		return e, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_eval_evaluators SET published_version=$2,status=$3,paused_reason=NULLIF($4,'') WHERE id=$1`, e.ID, e.Version, f.Status, truncateText(f.PausedReason, 500)); err != nil {
		return e, err
	}
	if err = evaluatorEvent(ctx, tx, e, "rule_fold", actor, requestID, e.Status, f.Status, e.PublishedVersion, &e.Version, "rule "+f.RuleID); err != nil {
		return e, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_eval_rules SET migrated_to=$2,migrated_at=now() WHERE id=$1`, f.RuleID, e.ID); err != nil {
		return e, err
	}
	version := e.Version
	e.PublishedVersion, e.Status, e.PausedReason = &version, f.Status, f.PausedReason
	return e, tx.Commit(ctx)
}

// MarkRuleFolded marks a rule migrated without an evaluator taking it:
// its evaluator is gone, so it could not run anyway.
func (s *Store) MarkRuleFolded(ctx context.Context, ruleID, evaluatorID string) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_eval_rules SET migrated_to=$2,migrated_at=now() WHERE id=$1 AND migrated_to IS NULL`, ruleID, evaluatorID)
	return err
}

// --- figures ---

// EvaluatorResultGroup counts an evaluator's valid results of one version,
// time bucket, status, reason, assessment and label.
type EvaluatorResultGroup struct {
	Version      int64     `json:"version"`
	Bucket       time.Time `json:"bucket"`
	Status       string    `json:"status"`
	StatusReason string    `json:"status_reason,omitempty"`
	Assessment   string    `json:"assessment"`
	Label        string    `json:"label,omitempty"`
	Count        int64     `json:"count"`
	// ValueSum is the sum of the numeric values, for a mean.
	ValueSum float64 `json:"value_sum"`
}

// EvaluatorResultGroups counts the valid results of one evaluator written
// in [from, to), in the reader's teams, by version, bucket (step is hour
// or day), status, reason, assessment and categorical label. Results of
// experiments are left out, as in every production figure.
func (s *Store) EvaluatorResultGroups(ctx context.Context, all bool, teams []string, evaluatorID string, from, to time.Time, step string) ([]EvaluatorResultGroup, error) {
	if step != "hour" {
		step = "day"
	}
	rows, err := s.pool.Query(ctx, `SELECT COALESCE(evaluator_version,0),date_trunc($7::text,created_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',status,COALESCE(status_reason,''),assessment,CASE WHEN metric_type='categorical' THEN COALESCE(string_value,'') ELSE '' END,count(*),COALESCE(sum(value) FILTER (WHERE status='ok'),0)
 FROM gateway_eval_scores WHERE $1::bool IS NOT NULL AND evaluator_id=$4 AND valid AND scope IS NOT NULL AND COALESCE(origin,'app')<>'experiment' AND created_at>=$5 AND created_at<$6 AND `+evalTeamRows("")+`
 GROUP BY 1,2,3,4,5,6 ORDER BY 2,1`, true, all, teamsArg(teams), evaluatorID, from, to, step)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvaluatorResultGroup{}
	for rows.Next() {
		var g EvaluatorResultGroup
		if err := rows.Scan(&g.Version, &g.Bucket, &g.Status, &g.StatusReason, &g.Assessment, &g.Label, &g.Count, &g.ValueSum); err != nil {
			return nil, err
		}
		g.Bucket = g.Bucket.UTC()
		out = append(out, g)
	}
	return out, rows.Err()
}

// EvaluatorVersionCost is what the judge calls of one evaluator version
// cost, from the ledger.
type EvaluatorVersionCost struct {
	JudgeRunCost
	// AvgDurationMS is the mean duration of the version's judge requests.
	AvgDurationMS float64 `json:"avg_duration_ms"`
}

// EvaluatorVersionLedger sums, per version, the request log rows of an
// evaluator's own judge calls since a time: the calls of its live,
// backfill and on-demand runs, whose request IDs the gateway mints as
// evaluator.<id>.v<version>.<target>.<attempt> under the principal
// eval:evaluator:<id>, in the evaluator's team. Runs made before
// evaluators (through a rule) carry no version in their request ID and
// are not here.
//
// currentOrganization keeps only the calls recorded in the team's current
// organization (a scoped reader); the worker's own ceiling counts them
// all.
func (s *Store) EvaluatorVersionLedger(ctx context.Context, team, evaluatorID string, since time.Time, currentOrganization bool) (map[int64]EvaluatorVersionCost, error) {
	scope := ""
	if currentOrganization {
		scope = inCurrentOrganization("e.organization_id")
	}
	rows, err := s.pool.Query(ctx, `WITH src AS (
 SELECT e.id,substring(e.request_id from '^evaluator\.[^.]+\.v([0-9]+)\.')::bigint AS version,e.input_tokens,e.output_tokens,e.duration_ms FROM gateway_usage_events e
  WHERE e.principal='eval:evaluator:'||$2 AND e.team=$1 AND e.occurred_at>=$3 AND starts_with(e.request_id,'evaluator.'||$2||'.v')`+scope+`
), val AS (
 SELECT src.version,src.input_tokens,src.output_tokens,src.duration_ms,v.state,
  CASE WHEN v.state IN ('known','estimated') THEN v.amount_usd
   ELSE (SELECT sum(l.amount_usd) FROM gateway_usage_charge_lines l WHERE l.usage_id=src.id AND l.state IN ('known','estimated')) END AS known
 FROM src LEFT JOIN gateway_usage_valuations v ON v.usage_id=src.id WHERE src.version IS NOT NULL
)
SELECT version,count(*),count(*) FILTER (WHERE state IS DISTINCT FROM 'known'),COALESCE(sum(known),0)::text,count(known),sum(input_tokens)::bigint,sum(output_tokens)::bigint,COALESCE(avg(duration_ms),0)::float8 FROM val GROUP BY version`, team, evaluatorID, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]EvaluatorVersionCost{}
	for rows.Next() {
		var v int64
		var c EvaluatorVersionCost
		var known int
		if err := rows.Scan(&v, &c.Requests, &c.UnvaluedRequests, &c.KnownUSD, &known, &c.InputTokens, &c.OutputTokens, &c.AvgDurationMS); err != nil {
			return nil, err
		}
		c.State = ledgerState(c.Requests, c.UnvaluedRequests, known)
		out[v] = c
	}
	return out, rows.Err()
}

// EvaluatorSpendSince is the known judge spend of an evaluator's own runs
// since a time, in US dollars as a decimal string, and whether any of its
// judge requests is not valued yet.
func (s *Store) EvaluatorSpendSince(ctx context.Context, team, evaluatorID string, since time.Time) (usd string, unvalued bool, err error) {
	costs, err := s.EvaluatorVersionLedger(ctx, team, evaluatorID, since, false)
	if err != nil {
		return "0", false, err
	}
	parts := make([]string, 0, len(costs))
	for _, c := range costs {
		parts = append(parts, c.KnownUSD)
		unvalued = unvalued || c.UnvaluedRequests > 0
	}
	return addDecimals(parts), unvalued, nil
}

// EvaluatorJudge is an evaluator that uses a model alias as its judge
// route (alias_evaluator_usage).
type EvaluatorJudge struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	TeamID           string `json:"team_id"`
	Type             string `json:"type"`
	Status           string `json:"status"`
	PausedReason     string `json:"paused_reason,omitempty"`
	Scope            string `json:"scope"`
	PublishedVersion *int64 `json:"published_version,omitempty"`
}

// EvaluatorsByJudge lists the evaluators of the reader's teams (all: every
// team) whose judge route is the alias, by name; at most limit+1, so the
// caller can tell a truncated list.
func (s *Store) EvaluatorsByJudge(ctx context.Context, all bool, teams []string, alias string, limit int) ([]EvaluatorJudge, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,name,team_id,type,status,COALESCE(paused_reason,''),scope,published_version FROM gateway_eval_evaluators WHERE $1::bool IS NOT NULL AND `+evalTeams+` AND deleted_at IS NULL AND judge_model=$4 ORDER BY name,id LIMIT $5`, true, all, teamsArg(teams), alias, limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvaluatorJudge{}
	for rows.Next() {
		var e EvaluatorJudge
		if err := rows.Scan(&e.ID, &e.Name, &e.TeamID, &e.Type, &e.Status, &e.PausedReason, &e.Scope, &e.PublishedVersion); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
