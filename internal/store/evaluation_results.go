package store

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Evaluation results (evaluation_results): migration 201 extends
// gateway_eval_scores in place into the evaluation result, keeps every
// earlier value of an edited result in gateway_eval_score_revisions, holds
// judge reasoning encrypted in gateway_eval_reasoning (content: shown only
// to content readers) and records the backfill of older scores in
// gateway_eval_backfill_state. Migrations are additive: new nullable
// columns, defaults that need no rewrite, CHECKs added NOT VALID, so the
// ALTER never scans the table under its exclusive lock; the indexes on the
// score table are built CONCURRENTLY by EnsureEvaluationIndexes when the
// flag is first on, outside any migration transaction.

// ErrEvalStale is a PATCH whose expected revision is no longer current.
var ErrEvalStale = errors.New("evaluation result changed since it was read")

func migrateEvaluationResults(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=201)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_eval_scores
 ADD COLUMN IF NOT EXISTS scope TEXT,
 ADD COLUMN IF NOT EXISTS trace_id TEXT,
 ADD COLUMN IF NOT EXISTS span_id TEXT,
 ADD COLUMN IF NOT EXISTS request_id TEXT,
 ADD COLUMN IF NOT EXISTS session_id TEXT,
 ADD COLUMN IF NOT EXISTS assessment TEXT NOT NULL DEFAULT 'none',
 ADD COLUMN IF NOT EXISTS metric_type TEXT,
 ADD COLUMN IF NOT EXISTS value_json JSONB,
 ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'ok',
 ADD COLUMN IF NOT EXISTS status_reason TEXT,
 ADD COLUMN IF NOT EXISTS error JSONB,
 ADD COLUMN IF NOT EXISTS evaluator_id TEXT,
 ADD COLUMN IF NOT EXISTS evaluator_version BIGINT,
 ADD COLUMN IF NOT EXISTS judge_trace_id TEXT,
 ADD COLUMN IF NOT EXISTS judge_request_id TEXT,
 ADD COLUMN IF NOT EXISTS judge_cost_usd NUMERIC,
 ADD COLUMN IF NOT EXISTS judge_cost_state TEXT,
 ADD COLUMN IF NOT EXISTS reasoning_ref TEXT,
 ADD COLUMN IF NOT EXISTS submitter TEXT,
 ADD COLUMN IF NOT EXISTS join_key TEXT,
 ADD COLUMN IF NOT EXISTS origin TEXT,
 ADD COLUMN IF NOT EXISTS model TEXT,
 ADD COLUMN IF NOT EXISTS key_id TEXT,
 ADD COLUMN IF NOT EXISTS principal TEXT,
 ADD COLUMN IF NOT EXISTS organization_id TEXT,
 ADD COLUMN IF NOT EXISTS end_user TEXT,
 ADD COLUMN IF NOT EXISTS valid BOOLEAN NOT NULL DEFAULT true,
 ADD COLUMN IF NOT EXISTS revision INTEGER NOT NULL DEFAULT 0,
 ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ,
 ADD COLUMN IF NOT EXISTS updated_by TEXT,
 ADD COLUMN IF NOT EXISTS assessment_backfilled BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE gateway_eval_scores DROP CONSTRAINT IF EXISTS gateway_eval_scores_target_type_check;
ALTER TABLE gateway_eval_scores ADD CONSTRAINT gateway_eval_scores_target_type_check CHECK(target_type IN('request','session','run_item','run','span','trace')) NOT VALID;
ALTER TABLE gateway_eval_scores DROP CONSTRAINT IF EXISTS gateway_eval_scores_source_check;
ALTER TABLE gateway_eval_scores ADD CONSTRAINT gateway_eval_scores_source_check CHECK(source IN('api','eval','annotation','llm','code','human','feedback')) NOT VALID;
ALTER TABLE gateway_eval_scores ADD CONSTRAINT gateway_eval_scores_result_check CHECK(
 (scope IS NULL OR scope IN('span','trace','session','run_item','run'))
 AND assessment IN('pass','fail','none')
 AND (metric_type IS NULL OR metric_type IN('boolean','score','categorical','json','text'))
 AND status IN('ok','error','skipped','pending')
 AND (status_reason IS NULL OR status_reason ~ '^[a-z][a-z0-9_]{0,63}$')
 AND (value_json IS NULL OR octet_length(value_json::text) <= 9000)
 AND (error IS NULL OR octet_length(error::text) <= 2200)
 AND (origin IS NULL OR origin IN('app','experiment'))
 AND (judge_cost_state IS NULL OR judge_cost_state IN('known','partial','unknown'))
 AND (submitter IS NULL OR char_length(submitter) <= 200)
 AND (join_key IS NULL OR char_length(join_key) <= 200)) NOT VALID;
CREATE TABLE gateway_eval_score_revisions(
 score_id TEXT NOT NULL REFERENCES gateway_eval_scores(id) ON DELETE CASCADE,
 team_id TEXT NOT NULL,
 revision INTEGER NOT NULL CHECK(revision >= 0),
 value DOUBLE PRECISION,
 string_value TEXT,
 value_json JSONB,
 assessment TEXT NOT NULL,
 status TEXT NOT NULL,
 comment TEXT,
 valid BOOLEAN NOT NULL,
 edited_by TEXT NOT NULL,
 edited_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 reason TEXT CHECK(reason IS NULL OR char_length(reason) <= 500),
 PRIMARY KEY(score_id,revision));
CREATE TABLE gateway_eval_reasoning(
 id TEXT PRIMARY KEY CHECK(char_length(id) BETWEEN 1 AND 160),
 team_id TEXT NOT NULL,
 request_id TEXT,
 ciphertext BYTEA NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 expires_at TIMESTAMPTZ);
CREATE INDEX gateway_eval_reasoning_expiry_idx ON gateway_eval_reasoning(expires_at) WHERE expires_at IS NOT NULL;
CREATE INDEX gateway_eval_reasoning_request_idx ON gateway_eval_reasoning(team_id,request_id) WHERE request_id IS NOT NULL;
CREATE TABLE gateway_eval_backfill_state(
 id SMALLINT PRIMARY KEY CHECK(id = 1),
 started_at TIMESTAMPTZ,
 finished_at TIMESTAMPTZ,
 migrated BIGINT NOT NULL DEFAULT 0,
 batches BIGINT NOT NULL DEFAULT 0,
 last_error TEXT,
 updated_at TIMESTAMPTZ);
INSERT INTO gateway_eval_backfill_state(id) VALUES(1);
INSERT INTO gateway_schema_migrations(version) VALUES(201)`)
	return e
}

// evaluationIndexLock is the advisory lock of the result index builds.
const evaluationIndexLock int64 = 714662301

// evaluationIndexes are the score table's indexes for results, built
// without blocking writes.
var evaluationIndexes = []struct{ name, def string }{
	{"gateway_eval_scores_trace_idx", "ON gateway_eval_scores(team_id,trace_id) WHERE trace_id IS NOT NULL"},
	{"gateway_eval_scores_request_idx", "ON gateway_eval_scores(team_id,request_id) WHERE request_id IS NOT NULL"},
	{"gateway_eval_scores_session_idx", "ON gateway_eval_scores(team_id,session_id) WHERE session_id IS NOT NULL"},
	{"gateway_eval_scores_list_idx", "ON gateway_eval_scores(created_at DESC,id DESC)"},
	{"gateway_eval_scores_backfill_idx", "ON gateway_eval_scores(id) WHERE scope IS NULL"},
	{"gateway_usage_events_feedback_key_idx", "ON gateway_usage_events(team,feedback_key,occurred_at DESC) WHERE feedback_key IS NOT NULL"},
	// The results of a judge run, from the judge's own trace.
	// An evaluator's results, for its health counts.
	{"gateway_eval_scores_evaluator_idx", "ON gateway_eval_scores(evaluator_id,created_at DESC) WHERE evaluator_id IS NOT NULL"},
	// judge_trace_id leads: a global reader's lookup has no team to lead with.
	{"gateway_eval_scores_judge_trace_id_idx", "ON gateway_eval_scores(judge_trace_id) WHERE judge_trace_id IS NOT NULL"},
}

// EnsureEvaluationIndexes builds the result indexes CONCURRENTLY (reads
// and writes go on), dropping first an invalid index a failed build left.
func (s *Store) EnsureEvaluationIndexes(ctx context.Context) error {
	// One replica builds at a time: an index another replica is building is
	// invalid too, and must not be dropped as a failed build.
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, evaluationIndexLock).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		return ErrEvalState
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, evaluationIndexLock)
	}()
	// A build CONCURRENTLY waits for every older transaction: the pool's
	// lock_timeout would end it half built.
	if _, err := conn.Exec(ctx, `SET lock_timeout=0`); err != nil {
		return err
	}
	defer func() { _, _ = conn.Exec(context.WithoutCancel(ctx), `RESET lock_timeout`) }()
	for _, ix := range evaluationIndexes {
		var valid *bool
		if err := conn.QueryRow(ctx, `SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid WHERE c.relname=$1 AND pg_table_is_visible(c.oid)`, ix.name).Scan(&valid); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if valid != nil && *valid {
			continue
		}
		if valid != nil {
			if _, err := conn.Exec(ctx, `DROP INDEX CONCURRENTLY IF EXISTS `+ix.name); err != nil {
				return err
			}
		}
		if _, err := conn.Exec(ctx, `CREATE INDEX CONCURRENTLY IF NOT EXISTS `+ix.name+` `+ix.def); err != nil {
			return err
		}
	}
	return nil
}

// resultColumns are the columns migration 201 added, in scanResult's order.
const resultColumns = `COALESCE(scope,''),COALESCE(trace_id,''),COALESCE(span_id,''),COALESCE(request_id,''),COALESCE(session_id,''),assessment,COALESCE(metric_type,''),value_json,status,COALESCE(status_reason,''),error,COALESCE(evaluator_id,''),evaluator_version,COALESCE(judge_trace_id,''),COALESCE(judge_request_id,''),judge_cost_usd::text,COALESCE(judge_cost_state,''),COALESCE(reasoning_ref,''),COALESCE(submitter,''),COALESCE(join_key,''),COALESCE(origin,''),COALESCE(model,''),COALESCE(key_id,''),COALESCE(principal,''),COALESCE(organization_id,''),COALESCE(end_user,''),valid,revision,updated_at,COALESCE(updated_by,''),assessment_backfilled`

func resultTargets(r *EvaluationResult) []any {
	return []any{&r.Scope, &r.TraceID, &r.SpanID, &r.RequestID, &r.SessionID, &r.Assessment, &r.MetricType, &r.ValueJSON, &r.Status, &r.StatusReason, &r.Error, &r.EvaluatorID, &r.EvaluatorVersion, &r.JudgeTraceID, &r.JudgeRequestID, &r.JudgeCostUSD, &r.JudgeCostState, &r.ReasoningRef, &r.Submitter, &r.JoinKey, &r.Origin, &r.Model, &r.KeyID, &r.Principal, &r.OrganizationID, &r.EndUser, &r.Valid, &r.Revision, &r.Updated, &r.UpdatedBy, &r.AssessmentBackfilled}
}

// UpsertScore writes a score by ID. A replay with the same ID updates it in
// place, so client retries and repeated evaluations never duplicate; when
// the replay changes the value, the earlier one is kept as a revision.
func (s *Store) UpsertScore(ctx context.Context, sc EvalScore) (EvalScore, error) {
	out, err := s.upsertScore(ctx, sc)
	if uniqueViolation(err) {
		// Two writes of a new ID raced and the other inserted it first:
		// this one now finds the row and updates it as a second write.
		return s.upsertScore(ctx, sc)
	}
	return out, err
}

func (s *Store) upsertScore(ctx context.Context, sc EvalScore) (EvalScore, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return sc, err
	}
	defer tx.Rollback(ctx)
	if sc.Assessment == "" {
		sc.Assessment = "none"
	}
	if sc.Status == "" {
		sc.Status = "ok"
	}
	var prev EvalScore
	row := tx.QueryRow(ctx, `SELECT `+scoreColumns+` FROM gateway_eval_scores WHERE id=$1 FOR UPDATE`, sc.ID)
	prev, err = scanScore(row)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		sc.Valid, sc.Revision = true, 0
		err = tx.QueryRow(ctx, `INSERT INTO gateway_eval_scores(id,team_id,name,data_type,value,string_value,comment,source,target_type,target_id,run_id,config_id,metadata,created_by,
 scope,trace_id,span_id,request_id,session_id,assessment,metric_type,value_json,status,status_reason,error,evaluator_id,evaluator_version,judge_trace_id,judge_request_id,judge_cost_usd,judge_cost_state,reasoning_ref,submitter,join_key,origin,model,key_id,principal,organization_id,end_user)
 VALUES($1,$2,$3,$4,COALESCE($5,(SELECT c.category_values[array_position(c.categories,$6::text)] FROM gateway_eval_score_configs c WHERE c.team_id=$2 AND c.name=$3 AND c.data_type='categorical' AND $4='categorical' AND NOT c.archived)),NULLIF($6,''),NULLIF($7,''),$8,$9,$10,NULLIF($11,''),NULLIF($12,''),$13,$14,
 $15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29,$30::numeric,$31,$32,$33,$34,$35,$36,$37,$38,$39,$40)
 RETURNING created_at,value`, sc.ID, sc.TeamID, sc.Name, sc.DataType, sc.Value, sc.StringVal, sc.Comment, sc.Source, sc.TargetType, sc.TargetID, sc.RunID, sc.ConfigID, nullJSON(sc.Metadata), sc.CreatedBy,
			nullText(sc.Scope), nullText(sc.TraceID), nullText(sc.SpanID), nullText(sc.RequestID), nullText(sc.SessionID), sc.Assessment, nullText(sc.MetricType), nullJSON(sc.ValueJSON), sc.Status, nullText(sc.StatusReason), nullJSON(sc.Error), nullText(sc.EvaluatorID), sc.EvaluatorVersion, nullText(sc.JudgeTraceID), nullText(sc.JudgeRequestID), sc.JudgeCostUSD, nullText(sc.JudgeCostState), nullText(sc.ReasoningRef), nullText(sc.Submitter), nullText(sc.JoinKey), nullText(sc.Origin), nullText(sc.Model), nullText(sc.KeyID), nullText(sc.Principal), nullText(sc.OrganizationID), nullText(sc.EndUser)).Scan(&sc.CreatedAt, &sc.Value)
		if err != nil {
			return sc, err
		}
		if err = tx.Commit(ctx); err != nil {
			return sc, err
		}
		sc.Inserted = true
		return sc, nil
	case err != nil:
		return sc, err
	}
	if prev.TeamID != sc.TeamID || prev.TargetID != sc.TargetID || prev.Name != sc.Name {
		// The ID exists for another team, target or name: never overwrite it.
		return sc, ErrIdentityExists
	}
	sc.Revision = prev.Revision
	if ResultChanged(prev, sc) {
		if err := writeRevision(ctx, tx, prev, sc.CreatedBy, "replaced by a new write of the same result"); err != nil {
			return sc, err
		}
		sc.Revision = prev.Revision + 1
		sc.Revised = true
	}
	err = tx.QueryRow(ctx, `UPDATE gateway_eval_scores SET value=COALESCE($2,(SELECT c.category_values[array_position(c.categories,$3::text)] FROM gateway_eval_score_configs c WHERE c.team_id=gateway_eval_scores.team_id AND c.name=gateway_eval_scores.name AND c.data_type='categorical' AND gateway_eval_scores.data_type='categorical' AND NOT c.archived)),string_value=NULLIF($3,''),comment=NULLIF($4,''),metadata=$5,redacted_reason=NULL,
 assessment=$6,value_json=$7,status=$8,status_reason=$9,error=$10,evaluator_version=COALESCE($11,evaluator_version),judge_request_id=COALESCE($12,judge_request_id),judge_trace_id=COALESCE($32,judge_trace_id),judge_cost_usd=CASE WHEN $32::text IS NOT NULL THEN $33::numeric ELSE judge_cost_usd END,judge_cost_state=CASE WHEN $32::text IS NOT NULL THEN $34 ELSE judge_cost_state END,reasoning_ref=COALESCE($13,reasoning_ref),revision=$14,
 evaluator_id=COALESCE($23,evaluator_id),origin=COALESCE($24,origin),key_id=COALESCE($25,key_id),principal=COALESCE($26,principal),organization_id=COALESCE($27,organization_id),end_user=COALESCE($28,end_user),model=COALESCE($29,model),submitter=COALESCE($30,submitter),join_key=COALESCE($31,join_key),
 scope=COALESCE($15,scope),trace_id=COALESCE($16,trace_id),span_id=COALESCE($17,span_id),request_id=COALESCE($18,request_id),session_id=COALESCE($19,session_id),metric_type=COALESCE($20,metric_type),source=$21,
 updated_at=CASE WHEN $14<>revision THEN clock_timestamp() ELSE updated_at END,updated_by=CASE WHEN $14<>revision THEN $22 ELSE updated_by END
 WHERE id=$1 RETURNING created_at,value`, sc.ID, sc.Value, sc.StringVal, sc.Comment, nullJSON(sc.Metadata), sc.Assessment, nullJSON(sc.ValueJSON), sc.Status, nullText(sc.StatusReason), nullJSON(sc.Error), sc.EvaluatorVersion, nullText(sc.JudgeRequestID), nullText(sc.ReasoningRef), sc.Revision,
		nullText(sc.Scope), nullText(sc.TraceID), nullText(sc.SpanID), nullText(sc.RequestID), nullText(sc.SessionID), nullText(sc.MetricType), sc.Source, sc.CreatedBy,
		nullText(sc.EvaluatorID), nullText(sc.Origin), nullText(sc.KeyID), nullText(sc.Principal), nullText(sc.OrganizationID), nullText(sc.EndUser), nullText(sc.Model), nullText(sc.Submitter), nullText(sc.JoinKey), nullText(sc.JudgeTraceID), sc.JudgeCostUSD, nullText(sc.JudgeCostState)).Scan(&sc.CreatedAt, &sc.Value)
	if err != nil {
		return sc, err
	}
	// A replay never brings back a result a reviewer withdrew.
	sc.Valid = prev.Valid
	// The first success of a result that replaced a failed or skipped run
	// of the same ID is a new run for the metrics.
	sc.Inserted = prev.Status != "ok" && sc.Status == "ok"
	if sc.Revision == prev.Revision {
		sc.Updated, sc.UpdatedBy = prev.Updated, prev.UpdatedBy
	}
	return sc, tx.Commit(ctx)
}

// ResultChanged reports whether a write changes what a reader sees of the
// verdict: value, label, JSON, assessment, status or comment.
func ResultChanged(prev, next EvalScore) bool {
	eqf := func(a, b *float64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }
	nextAssessment := next.Assessment
	if nextAssessment == "" {
		nextAssessment = "none"
	}
	nextStatus := next.Status
	if nextStatus == "" {
		nextStatus = "ok"
	}
	return !eqf(prev.Value, next.Value) && next.Value != nil || prev.StringVal != next.StringVal || !resultJSONEqual(prev.ValueJSON, next.ValueJSON) ||
		prev.Assessment != nextAssessment || prev.Status != nextStatus || prev.Comment != next.Comment
}

// resultJSONEqual compares two JSON values by meaning; both empty is equal.
func resultJSONEqual(a, b json.RawMessage) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	return jsonEqual(a, b)
}

func writeRevision(ctx context.Context, tx pgx.Tx, prev EvalScore, editor, reason string) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_eval_score_revisions(score_id,team_id,revision,value,string_value,value_json,assessment,status,comment,valid,edited_by,reason) VALUES($1,$2,$3,$4,NULLIF($5,''),$6,$7,$8,NULLIF($9,''),$10,$11,NULLIF($12,''))
ON CONFLICT(score_id,revision) DO NOTHING`, prev.ID, prev.TeamID, prev.Revision, prev.Value, prev.StringVal, nullJSON(prev.ValueJSON), prev.Assessment, prev.Status, prev.Comment, prev.Valid, editor, reason)
	return err
}

// EvaluationPatch is an edit of one result (PATCH /evaluations/{id}). Nil
// fields keep their value. Revision, when set, must be the current one.
type EvaluationPatch struct {
	Value       *float64
	StringValue *string
	ValueJSON   json.RawMessage
	Assessment  *string
	Comment     *string
	Valid       *bool
	Reason      string
	Revision    *int
	// Check validates the edited result (labels, ranges) before it is
	// stored; nil accepts it.
	Check func(EvalScore) error
}

// ApplyEvaluationPatch applies a patch to a result read from either
// engine, without storing it: the caller stores the result and the
// revision the edit produced.
func ApplyEvaluationPatch(cur EvalScore, p EvaluationPatch, editor string) (EvalScore, error) {
	if p.Revision != nil && *p.Revision != cur.Revision {
		return cur, ErrEvalStale
	}
	next := cur
	if p.Value != nil {
		next.Value = p.Value
	}
	if p.StringValue != nil {
		next.StringVal = *p.StringValue
	}
	if p.ValueJSON != nil {
		next.ValueJSON = p.ValueJSON
	}
	if p.Assessment != nil {
		next.Assessment = *p.Assessment
	}
	if p.Comment != nil {
		next.Comment = *p.Comment
	}
	if p.Valid != nil {
		next.Valid = *p.Valid
	}
	if p.Check != nil {
		if err := p.Check(next); err != nil {
			return cur, err
		}
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	next.Revision, next.Updated, next.UpdatedBy = cur.Revision+1, &now, editor
	return next, nil
}

// PatchScore edits one result of the reader's teams and keeps the earlier
// values as a revision, in one transaction, audited.
func (s *Store) PatchScore(ctx context.Context, id string, all bool, teams []string, p EvaluationPatch, editor, requestID string) (EvalScore, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return EvalScore{}, err
	}
	defer tx.Rollback(ctx)
	cur, err := scanScore(tx.QueryRow(ctx, `SELECT `+scoreColumns+` FROM gateway_eval_scores WHERE id=$1 AND `+evalTeamRows("")+` FOR UPDATE`, id, all, teamsArg(teams)))
	if errors.Is(err, pgx.ErrNoRows) {
		return EvalScore{}, ErrIdentityNotFound
	}
	if err != nil {
		return EvalScore{}, err
	}
	next, err := ApplyEvaluationPatch(cur, p, editor)
	if err != nil {
		return cur, err
	}
	if err := writeRevision(ctx, tx, cur, editor, p.Reason); err != nil {
		return cur, err
	}
	if _, err := tx.Exec(ctx, `UPDATE gateway_eval_scores SET value=$2,string_value=NULLIF($3,''),value_json=$4,assessment=$5,comment=NULLIF($6,''),valid=$7,revision=$8,updated_at=$9,updated_by=$10 WHERE id=$1`,
		id, next.Value, next.StringVal, nullJSON(next.ValueJSON), next.Assessment, next.Comment, next.Valid, next.Revision, next.Updated, editor); err != nil {
		return cur, err
	}
	if err := evalAudit(ctx, tx, "result_edit", fmt.Sprintf("%s@%d", id, next.Revision), editor, requestID); err != nil {
		return cur, err
	}
	return next, tx.Commit(ctx)
}

// EvaluationRevision is an earlier value of a result: what it was before
// the edit that produced the next revision.
type EvaluationRevision struct {
	ScoreID     string          `json:"evaluation_id"`
	TeamID      string          `json:"team_id"`
	Revision    int             `json:"revision"`
	Value       *float64        `json:"value,omitempty"`
	StringValue string          `json:"string_value,omitempty"`
	ValueJSON   json.RawMessage `json:"value_json,omitempty"`
	Assessment  string          `json:"assessment"`
	Status      string          `json:"status"`
	Comment     string          `json:"comment,omitempty"`
	Valid       bool            `json:"valid"`
	EditedBy    string          `json:"edited_by"`
	EditedAt    time.Time       `json:"edited_at"`
	Reason      string          `json:"reason,omitempty"`
}

// RevisionOf is the revision row that keeps cur before an edit by editor.
func RevisionOf(cur EvalScore, editor, reason string) EvaluationRevision {
	return EvaluationRevision{ScoreID: cur.ID, TeamID: cur.TeamID, Revision: cur.Revision, Value: cur.Value, StringValue: cur.StringVal, ValueJSON: cur.ValueJSON, Assessment: cur.Assessment, Status: cur.Status, Comment: cur.Comment, Valid: cur.Valid, EditedBy: editor, EditedAt: time.Now().UTC(), Reason: reason}
}

// ScoreRevisions lists a result's earlier values, oldest first; the result
// must be in the reader's teams.
func (s *Store) ScoreRevisions(ctx context.Context, id string, all bool, teams []string) ([]EvaluationRevision, error) {
	rows, err := s.pool.Query(ctx, `SELECT r.score_id,r.team_id,r.revision,r.value,COALESCE(r.string_value,''),r.value_json,r.assessment,r.status,COALESCE(r.comment,''),r.valid,r.edited_by,r.edited_at,COALESCE(r.reason,'')
 FROM gateway_eval_score_revisions r WHERE r.score_id=$1 AND ($2 OR r.team_id=ANY($3)) ORDER BY r.revision`, id, all, teamsArg(teams))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvaluationRevision{}
	for rows.Next() {
		var v EvaluationRevision
		if err := rows.Scan(&v.ScoreID, &v.TeamID, &v.Revision, &v.Value, &v.StringValue, &v.ValueJSON, &v.Assessment, &v.Status, &v.Comment, &v.Valid, &v.EditedBy, &v.EditedAt, &v.Reason); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// GetScore reads one result of the reader's teams.
func (s *Store) GetScore(ctx context.Context, id string, all bool, teams []string) (EvalScore, error) {
	sc, err := scanScore(s.pool.QueryRow(ctx, `SELECT `+scoreColumns+` FROM gateway_eval_scores WHERE id=$1 AND `+evalTeamRows(""), id, all, teamsArg(teams)))
	if errors.Is(err, pgx.ErrNoRows) {
		return sc, ErrIdentityNotFound
	}
	return sc, err
}

// EvaluationFilter selects results for GET /evaluations. Teams (or All)
// bound the rows first; the cursor pages by (created_at, id) descending.
type EvaluationFilter struct {
	All     bool
	Teams   []string
	IDs     []string
	Scope   string
	TraceID string
	// TraceIDs keeps the results of these traces (the trace explorer's
	// page; at most 2,000).
	TraceIDs []string
	// CreatedFrom keeps the results written at or after it.
	CreatedFrom time.Time
	// CreatedTo keeps the results written before it.
	CreatedTo  time.Time
	SpanID     string
	RequestIDs []string
	SessionID  string
	// SessionIDs and EndUsers keep the results of these sessions or end
	// users (a page of the session or end user list; at most
	// 2,000): any result naming them, on a span, a trace or the session.
	SessionIDs []string
	EndUsers   []string
	// EndUserSessions widens EndUsers to the results recorded on these
	// sessions (team, session), the end users' own: a session
	// result carries no end user of its own.
	EndUserSessions [][2]string
	Name            string
	Source          []string
	// CreatedBy keeps the results one console actor recorded (mine=true).
	CreatedBy   string
	Assessment  string
	Status      string
	EvaluatorID string
	// EvaluatorVersion keeps the results of one version of the evaluator.
	EvaluatorVersion *int64
	// JudgeTraceIDs keeps the results the judge runs of these traces
	// produced (at most 200).
	JudgeTraceIDs  []string
	MetricType     string
	JoinKey        string
	RunID          string
	TargetType     string
	TargetID       string
	IncludeInvalid bool
	// AfterAt and AfterID are the last row of the previous page.
	AfterAt time.Time
	AfterID string
	Limit   int
}

// EvaluationCursor encodes a page position as an opaque string.
func EvaluationCursor(at time.Time, id string) string {
	b, _ := json.Marshal(map[string]any{"v": 1, "t": at.UTC().Format(time.RFC3339Nano), "id": id})
	return base64.RawURLEncoding.EncodeToString(b)
}

// ParseEvaluationCursor reads EvaluationCursor's output.
func ParseEvaluationCursor(raw string) (time.Time, string, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(b) > 512 {
		return time.Time{}, "", ErrEvalInvalid
	}
	var c struct {
		V  int    `json:"v"`
		T  string `json:"t"`
		ID string `json:"id"`
	}
	if json.Unmarshal(b, &c) != nil || c.V != 1 || c.ID == "" {
		return time.Time{}, "", ErrEvalInvalid
	}
	at, err := time.Parse(time.RFC3339Nano, c.T)
	if err != nil {
		return time.Time{}, "", ErrEvalInvalid
	}
	return at, c.ID, nil
}

// ListEvaluations pages through results, newest first. It returns at most
// Limit rows; the caller asks for one more to know whether a page follows.
func (s *Store) ListEvaluations(ctx context.Context, f EvaluationFilter) ([]EvalScore, error) {
	if f.Limit <= 0 || f.Limit > 1001 {
		f.Limit = 50
	}
	where, args := evaluationWhere(f)
	rows, err := s.pool.Query(ctx, `SELECT `+scoreColumns+` FROM gateway_eval_scores WHERE `+where+fmt.Sprintf(` ORDER BY created_at DESC,id DESC LIMIT %d`, f.Limit), args...)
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

// CountEvaluations counts the results of a filter (its cursor ignored).
func (s *Store) CountEvaluations(ctx context.Context, f EvaluationFilter) (int, error) {
	f.AfterID = ""
	where, args := evaluationWhere(f)
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_eval_scores WHERE `+where, args...).Scan(&n)
	return n, err
}

func evaluationWhere(f EvaluationFilter) (string, []any) {
	args := []any{}
	arg := func(v any) string { args = append(args, v); return fmt.Sprintf("$%d", len(args)) }
	parts := []string{}
	if !f.All {
		// The reader's teams, and of each only what it recorded in its
		// current organization.
		teams := arg(teamsArg(f.Teams))
		parts = append(parts, teamRows("team_id", "organization_id", teams))
	}
	eq := func(col, v string) {
		if v != "" {
			parts = append(parts, col+"="+arg(v))
		}
	}
	if len(f.IDs) > 0 {
		parts = append(parts, "id=ANY("+arg(f.IDs)+"::text[])")
	}
	eq("scope", f.Scope)
	eq("trace_id", f.TraceID)
	if len(f.TraceIDs) > 0 {
		parts = append(parts, "trace_id=ANY("+arg(f.TraceIDs)+"::text[])")
	}
	if !f.CreatedFrom.IsZero() {
		parts = append(parts, "created_at>="+arg(f.CreatedFrom)+"::timestamptz")
	}
	if !f.CreatedTo.IsZero() {
		parts = append(parts, "created_at<"+arg(f.CreatedTo)+"::timestamptz")
	}
	eq("span_id", f.SpanID)
	if len(f.RequestIDs) > 0 {
		parts = append(parts, "request_id=ANY("+arg(f.RequestIDs)+"::text[])")
	}
	eq("session_id", f.SessionID)
	if len(f.SessionIDs) > 0 {
		parts = append(parts, "session_id=ANY("+arg(f.SessionIDs)+"::text[])")
	}
	if len(f.EndUsers) > 0 {
		clause := "end_user=ANY(" + arg(f.EndUsers) + "::text[])"
		if len(f.EndUserSessions) > 0 {
			teams, sessions := splitPairs(f.EndUserSessions)
			clause = "(" + clause + " OR (scope='session' AND (team_id,session_id) IN (SELECT * FROM unnest(" + arg(teams) + "::text[]," + arg(sessions) + "::text[]))))"
		}
		parts = append(parts, clause)
	}
	eq("name", f.Name)
	if len(f.Source) > 0 {
		parts = append(parts, "source=ANY("+arg(f.Source)+"::text[])")
	}
	eq("created_by", f.CreatedBy)
	eq("assessment", f.Assessment)
	eq("status", f.Status)
	eq("evaluator_id", f.EvaluatorID)
	if f.EvaluatorVersion != nil {
		parts = append(parts, "evaluator_version="+arg(*f.EvaluatorVersion)+"::bigint")
	}
	if len(f.JudgeTraceIDs) > 0 {
		parts = append(parts, "judge_trace_id=ANY("+arg(f.JudgeTraceIDs)+"::text[])")
	}
	eq("metric_type", f.MetricType)
	eq("join_key", f.JoinKey)
	eq("run_id", f.RunID)
	eq("target_type", f.TargetType)
	eq("target_id", f.TargetID)
	if !f.IncludeInvalid {
		parts = append(parts, "valid")
	}
	if f.AfterID != "" {
		parts = append(parts, "(created_at,id)<("+arg(f.AfterAt)+"::timestamptz,"+arg(f.AfterID)+")")
	}
	if len(parts) == 0 {
		return "true", args
	}
	return strings.Join(parts, " AND "), args
}

// --- encrypted reasoning ---

// ReasoningAAD is the encryption context of a result's reasoning.
func ReasoningAAD(team, id string) string { return "eval-reasoning:v1:" + team + ":" + id }

// PutReasoning stores a result's encrypted reasoning under id.
func (s *Store) PutReasoning(ctx context.Context, id, team, requestID string, ciphertext []byte, expires *time.Time) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_eval_reasoning(id,team_id,request_id,ciphertext,expires_at) VALUES($1,$2,NULLIF($3,''),$4,$5)
ON CONFLICT(id) DO UPDATE SET ciphertext=EXCLUDED.ciphertext,expires_at=EXCLUDED.expires_at,created_at=clock_timestamp() WHERE gateway_eval_reasoning.team_id=EXCLUDED.team_id`, id, team, requestID, ciphertext, expires)
	return err
}

// Reasoning reads the ciphertexts of refs in team (expired rows are gone).
func (s *Store) Reasoning(ctx context.Context, team string, refs []string) (map[string][]byte, error) {
	out := map[string][]byte{}
	if len(refs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT id,ciphertext FROM gateway_eval_reasoning WHERE team_id=$1 AND id=ANY($2::text[]) AND (expires_at IS NULL OR expires_at>clock_timestamp())`, team, refs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var ct []byte
		if err := rows.Scan(&id, &ct); err != nil {
			return nil, err
		}
		out[id] = ct
	}
	return out, rows.Err()
}

// PurgeExpiredReasoning removes up to limit expired reasoning rows.
func (s *Store) PurgeExpiredReasoning(ctx context.Context, limit int) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_eval_reasoning WHERE id IN (SELECT id FROM gateway_eval_reasoning WHERE expires_at<clock_timestamp() ORDER BY expires_at LIMIT $1)`, limit)
	return tag.RowsAffected(), err
}

// --- facts of the judged traffic ---

// RequestFacts is what a result copies from its request's log row.
type RequestFacts struct {
	TraceID, SessionID, KeyID, Principal, OrganizationID, EndUser, Model, Customer string
}

// RequestFactsOf reads a request's latest log row in team (a reused request
// ID names its latest event, as the journey does), among the rows recorded
// in the team's current organization: a result written after the team moved
// never copies the identity of a request of its former organization.
func (s *Store) RequestFactsOf(ctx context.Context, team, requestID string) (RequestFacts, error) {
	var f RequestFacts
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(trace_id,''),COALESCE(session_id,''),COALESCE(key_id,''),COALESCE(principal,''),COALESCE(organization_id,''),COALESCE(end_user,''),COALESCE(model,''),COALESCE(customer_org||'/'||customer_member,customer_org,'') FROM gateway_usage_events WHERE team=$1 AND request_id=$2`+inCurrentOrganization("organization_id")+` ORDER BY occurred_at DESC,id DESC LIMIT 1`, team, requestID).
		Scan(&f.TraceID, &f.SessionID, &f.KeyID, &f.Principal, &f.OrganizationID, &f.EndUser, &f.Model, &f.Customer)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, ErrIdentityNotFound
	}
	return f, err
}

// TraceRequestOf is the first request of team in trace, from the request
// log: a trace target must contain a request of the writing team, made in
// the team's current organization.
func (s *Store) TraceRequestOf(ctx context.Context, team, traceID string) (string, error) {
	var id string
	err := s.pool.QueryRow(ctx, `SELECT request_id FROM gateway_usage_events WHERE team=$1 AND trace_id=$2`+inCurrentOrganization("organization_id")+` ORDER BY occurred_at,id LIMIT 1`, team, traceID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrIdentityNotFound
	}
	return id, err
}

// MaxJoinedRequests bounds how many requests one join key attaches a
// result to (the newest).
const MaxJoinedRequests = 100

// JoinKeyRequests lists up to limit requests of team that carried the
// feedback key (X-Gateway-Feedback-Key), newest first. Only when none
// did, the requests tagged with the usage tag feedback_key (the closed
// taxonomy of usage_tags.allowed_values), kept for compatibility.
// Only rows of the team's current organization (or with none recorded)
// count: a team that moved never joins its former organization's data.
// viaHeader says the requests carried the header.
func (s *Store) JoinKeyRequests(ctx context.Context, team, key string, limit int) ([]string, bool, error) {
	org, err := s.TeamOrganization(ctx, team)
	if err != nil {
		return nil, false, err
	}
	out, err := s.joinKeyQuery(ctx, `SELECT request_id FROM gateway_usage_events WHERE team=$1 AND feedback_key=$2 AND (organization_id IS NULL OR organization_id=$4) GROUP BY request_id ORDER BY max(occurred_at) DESC LIMIT $3`, team, key, limit, org)
	if err != nil || len(out) > 0 {
		return out, true, err
	}
	tag, _ := json.Marshal(map[string]string{"feedback_key": key})
	out, err = s.joinKeyQuery(ctx, `SELECT request_id FROM gateway_usage_events WHERE team=$1 AND tags @> $2::jsonb AND (organization_id IS NULL OR organization_id=$4) GROUP BY request_id ORDER BY max(occurred_at) DESC LIMIT $3`, team, string(tag), limit, org)
	return out, false, err
}

func (s *Store) joinKeyQuery(ctx context.Context, q string, args ...any) ([]string, error) {
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// migrateFeedbackKey (v202) adds the request log's feedback key column;
// its index is built CONCURRENTLY with the result indexes.
func migrateFeedbackKey(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=202)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_usage_events ADD COLUMN IF NOT EXISTS feedback_key TEXT;
ALTER TABLE gateway_usage_events ADD CONSTRAINT gateway_usage_events_feedback_key_check CHECK(feedback_key IS NULL OR char_length(feedback_key) BETWEEN 1 AND 200) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(202)`)
	return e
}

// TeamOrganization is a team's organization ("" when it has none).
func (s *Store) TeamOrganization(ctx context.Context, team string) (string, error) {
	var org string
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(organization_id,'') FROM gateway_teams WHERE id=$1`, team).Scan(&org)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return org, err
}

// --- backfill of older scores ---

// EvaluationBackfillState is the backfill's progress (GET
// /evaluations/backfill).
type EvaluationBackfillState struct {
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Migrated   int64      `json:"migrated"`
	Batches    int64      `json:"batches"`
	Remaining  int64      `json:"remaining"`
	LastError  string     `json:"last_error,omitempty"`
	UpdatedAt  *time.Time `json:"updated_at,omitempty"`
}

// BackfillState reads the progress and counts the rows still to migrate.
func (s *Store) BackfillState(ctx context.Context) (EvaluationBackfillState, error) {
	var st EvaluationBackfillState
	err := s.pool.QueryRow(ctx, `SELECT b.started_at,b.finished_at,b.migrated,b.batches,COALESCE(b.last_error,''),b.updated_at,(SELECT count(*) FROM gateway_eval_scores WHERE scope IS NULL) FROM gateway_eval_backfill_state b WHERE b.id=1`).
		Scan(&st.StartedAt, &st.FinishedAt, &st.Migrated, &st.Batches, &st.LastError, &st.UpdatedAt, &st.Remaining)
	return st, err
}

// ScoresToBackfill reads up to n scores the backfill has not reached
// (scope still NULL), in ID order.
// teams, when not nil, limits them to those teams (the teams whose plan
// includes evaluation results).
func (s *Store) ScoresToBackfill(ctx context.Context, n int, teams []string) ([]EvalScore, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+scoreColumns+` FROM gateway_eval_scores WHERE scope IS NULL AND ($2::text[] IS NULL OR team_id=ANY($2)) ORDER BY id LIMIT $1`, n, teams)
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

// BackfilledScore is one row's migrated fields; Reasoning, when set, is the
// encrypted former comment of a judge result, which then leaves the
// clear-text comment column.
type BackfilledScore struct {
	EvalScore
	Reasoning []byte
}

// ApplyBackfill writes migrated rows that are still unmigrated (a row a new
// write already stamped is left as written) and records the progress.
func (s *Store) ApplyBackfill(ctx context.Context, rows []BackfilledScore) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var n int64
	for _, r := range rows {
		comment := any(nullText(r.Comment))
		if r.Reasoning != nil {
			if _, err := tx.Exec(ctx, `INSERT INTO gateway_eval_reasoning(id,team_id,request_id,ciphertext,expires_at) VALUES($1,$2,NULLIF($3,''),$4,clock_timestamp()+interval '90 days') ON CONFLICT(id) DO NOTHING`, r.ReasoningRef, r.TeamID, r.RequestID, r.Reasoning); err != nil {
				return 0, err
			}
			comment = nil
		}
		tag, err := tx.Exec(ctx, `UPDATE gateway_eval_scores SET scope=$2,trace_id=$3,span_id=$4,request_id=$5,session_id=$6,assessment=$7,metric_type=$8,source=$9,evaluator_id=$10,evaluator_version=$11,judge_request_id=$12,origin=$13,model=$14,key_id=$15,principal=$16,organization_id=$17,end_user=$18,reasoning_ref=$19,comment=$20,assessment_backfilled=true
 WHERE id=$1 AND scope IS NULL`, r.ID, r.Scope, nullText(r.TraceID), nullText(r.SpanID), nullText(r.RequestID), nullText(r.SessionID), r.Assessment, nullText(r.MetricType), r.Source, nullText(r.EvaluatorID), r.EvaluatorVersion, nullText(r.JudgeRequestID), nullText(r.Origin), nullText(r.Model), nullText(r.KeyID), nullText(r.Principal), nullText(r.OrganizationID), nullText(r.EndUser), nullText(r.ReasoningRef), comment)
		if err != nil {
			return 0, err
		}
		n += tag.RowsAffected()
	}
	if _, err := tx.Exec(ctx, `UPDATE gateway_eval_backfill_state SET started_at=COALESCE(started_at,clock_timestamp()),migrated=migrated+$1,batches=batches+1,last_error=NULL,updated_at=clock_timestamp(),
 finished_at=CASE WHEN EXISTS(SELECT 1 FROM gateway_eval_scores WHERE scope IS NULL) THEN NULL ELSE clock_timestamp() END WHERE id=1`, n); err != nil {
		return 0, err
	}
	return n, tx.Commit(ctx)
}

// BackfillFailed records the last failure of a backfill batch.
func (s *Store) BackfillFailed(ctx context.Context, msg string) error {
	if len(msg) > 300 {
		msg = msg[:300]
	}
	_, err := s.pool.Exec(ctx, `UPDATE gateway_eval_backfill_state SET last_error=$1,updated_at=clock_timestamp() WHERE id=1`, msg)
	return err
}

// EvaluatorsByID reads evaluators by ID (any team), for the backfill's pass
// criteria and code/LLM split.
func (s *Store) EvaluatorsByID(ctx context.Context, ids []string) (map[string]EvalEvaluator, error) {
	out := map[string]EvalEvaluator{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT `+evaluatorColumns+` FROM gateway_eval_evaluators WHERE id=ANY($1::text[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		e, err := scanEvaluator(rows)
		if err != nil {
			return nil, err
		}
		out[e.ID] = e
	}
	return out, rows.Err()
}

// ExternalEvaluator is a result name written by the API or feedback with no
// evaluator behind it: listed with the evaluators, with its pass rate from
// the results' assessments.
type ExternalEvaluator struct {
	TeamID     string    `json:"team_id"`
	Name       string    `json:"name"`
	FirstSeen  time.Time `json:"first_seen"`
	MetricType string    `json:"metric_type"`
	Scopes     []string  `json:"scopes"`
	Sources    []string  `json:"sources"`
	Results    int64     `json:"results"`
	Pass       int64     `json:"pass"`
	Fail       int64     `json:"fail"`
	Errors     int64     `json:"errors"`
	// PassRate is pass/(pass+fail) over ok results; nil with neither.
	PassRate *float64 `json:"pass_rate,omitempty"`
}

// ExternalEvaluators lists the external evaluators of the reader's teams.
func (s *Store) ExternalEvaluators(ctx context.Context, all bool, teams []string) ([]ExternalEvaluator, error) {
	rows, err := s.pool.Query(ctx, `SELECT team_id,name,min(created_at),COALESCE(max(metric_type),''),COALESCE(array_agg(DISTINCT scope) FILTER (WHERE scope IS NOT NULL),'{}'),array_agg(DISTINCT source),
 count(*) FILTER (WHERE status='ok'),count(*) FILTER (WHERE status='ok' AND assessment='pass'),count(*) FILTER (WHERE status='ok' AND assessment='fail'),count(*) FILTER (WHERE status='error')
 FROM gateway_eval_scores WHERE $1::bool IS NOT NULL AND valid AND evaluator_id IS NULL AND source IN('api','feedback') AND `+evalTeamRows("")+` GROUP BY team_id,name ORDER BY name LIMIT 500`, true, all, teamsArg(teams))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExternalEvaluator{}
	for rows.Next() {
		var e ExternalEvaluator
		if err := rows.Scan(&e.TeamID, &e.Name, &e.FirstSeen, &e.MetricType, &e.Scopes, &e.Sources, &e.Results, &e.Pass, &e.Fail, &e.Errors); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ReviewerTraceResult is the result a reviewer already keeps on a trace
// under a name in a team (the oldest, so a vote recorded before results
// were kept one per reviewer stays the one that is updated), or
// ErrIdentityNotFound.
func (s *Store) ReviewerTraceResult(ctx context.Context, team, actor, trace, name string) (EvalScore, error) {
	sc, err := scanScore(s.pool.QueryRow(ctx, `SELECT `+scoreColumns+` FROM gateway_eval_scores WHERE team_id=$1 AND created_by=$2 AND trace_id=$3 AND name=$4 AND source='human' AND scope='trace' ORDER BY created_at, id LIMIT 1`, team, actor, trace, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return sc, ErrIdentityNotFound
	}
	return sc, err
}

// AuditEvaluationCreate audits a result a console user recorded (a
// reviewer's result, thumbs on a session turn), whichever engine holds it.
// The row names the result's organization, so that organization's
// administrators read it in their audit log.
func (s *Store) AuditEvaluationCreate(ctx context.Context, id, actor, requestID, organization string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id,organization_id) VALUES('eval.result_create',$1,$2,$3,$4)`, id, actor, requestID, organization)
	return err
}

// AuditEvaluationEdit audits an edit of a result the analytics store holds.
func (s *Store) AuditEvaluationEdit(ctx context.Context, id string, revision int, actor, requestID string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES('eval.result_edit',$1,$2,$3)`, fmt.Sprintf("%s@%d", id, revision), actor, requestID)
	return err
}

// ScoreValueRows reads the counted rows (status ok, valid) of one team's
// score name, for figures computed over both engines (score analytics and
// agreement with the analytics store engine). Zero times leave the period
// open; at most limit rows, oldest first.
func (s *Store) ScoreValueRows(ctx context.Context, team, organization, name string, from, to time.Time, limit int) ([]EvalScore, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+scoreColumns+` FROM gateway_eval_scores WHERE team_id=$1 AND `+recordedIn("organization_id", "$1", "$6")+` AND name=$2 AND status='ok' AND valid AND ($3::timestamptz IS NULL OR created_at>=$3) AND ($4::timestamptz IS NULL OR created_at<$4) ORDER BY created_at LIMIT $5`, team, name, nullTime(from), nullTime(to), limit, organization)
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

// TeamsToBackfill lists the teams that still have unmigrated scores.
func (s *Store) TeamsToBackfill(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT team_id FROM gateway_eval_scores WHERE scope IS NULL LIMIT 10000`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// UpsertScoreV1 is the score write of before this change, used while
// evaluation_results is off for the score's team: a replay with the same
// ID updates value, label, comment and metadata in place, nothing else.
func (s *Store) UpsertScoreV1(ctx context.Context, sc EvalScore) (EvalScore, error) {
	err := s.pool.QueryRow(ctx, `INSERT INTO gateway_eval_scores(id,team_id,name,data_type,value,string_value,comment,source,target_type,target_id,run_id,config_id,metadata,created_by) VALUES($1,$2,$3,$4,COALESCE($5,(SELECT c.category_values[array_position(c.categories,$6::text)] FROM gateway_eval_score_configs c WHERE c.team_id=$2 AND c.name=$3 AND c.data_type='categorical' AND $4='categorical' AND NOT c.archived)),NULLIF($6,''),NULLIF($7,''),$8,$9,$10,NULLIF($11,''),NULLIF($12,''),$13,$14)
ON CONFLICT(id) DO UPDATE SET value=EXCLUDED.value,string_value=EXCLUDED.string_value,comment=EXCLUDED.comment,metadata=EXCLUDED.metadata,redacted_reason=NULL WHERE gateway_eval_scores.team_id=EXCLUDED.team_id AND gateway_eval_scores.target_id=EXCLUDED.target_id AND gateway_eval_scores.name=EXCLUDED.name AND gateway_eval_scores.scope IS NULL
RETURNING created_at`, sc.ID, sc.TeamID, sc.Name, sc.DataType, sc.Value, sc.StringVal, sc.Comment, sc.Source, sc.TargetType, sc.TargetID, sc.RunID, sc.ConfigID, nullJSON(sc.Metadata), sc.CreatedBy).Scan(&sc.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		// The ID exists for another team, target or name, or is already an
		// evaluation result (whose reasoning is encrypted): never overwrite
		// it the old way.
		return sc, ErrIdentityExists
	}
	return sc, err
}

// AuditEvaluationDelete audits the deletion of a score.
func (s *Store) AuditEvaluationDelete(ctx context.Context, id, actor, requestID string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES('eval.score_delete',$1,$2,$3)`, id, actor, requestID)
	return err
}

func splitPairs(pairs [][2]string) (first, second []string) {
	first, second = make([]string, len(pairs)), make([]string, len(pairs))
	for i, p := range pairs {
		first[i], second[i] = p[0], p[1]
	}
	return first, second
}
