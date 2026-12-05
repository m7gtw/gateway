package clickhousestore

import (
	"context"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/m7gtw/gateway/internal/store"
)

// Evaluation results in the analytics store: with spans.engine
// analytics_store the gateway writes its automated results (judges, code
// evaluators, API and feedback results on spans, traces and sessions)
// straight here, as it does spans. Results are edited (PATCH, re-runs), so
// the table is a ReplacingMergeTree versioned by the write instant: every
// edit inserts the whole new row, and reads fold each result to its newest
// row (FINAL). Earlier values go to the revisions table. The team filter
// runs in every query. Encrypted reasoning never comes here: it stays in
// the database (gateway_eval_reasoning), referenced by ID.

// ResultTable and RevisionTable hold the results and their revisions.
const (
	ResultTable   = "gateway_evaluation_results_v1"
	RevisionTable = "gateway_evaluation_revisions_v1"
)

// ResultSink is the analytics store's evaluation result tables.
type ResultSink struct {
	s *Store
	// orgs is the current organization of each of the reader's teams (In).
	orgs store.TeamOrganizations
}

// Results returns the evaluation result tables of this store.
func (s *Store) Results() ResultSink { return ResultSink{s: s} }

func (k ResultSink) results() string   { return "`" + k.s.database + "`.`" + ResultTable + "`" }
func (k ResultSink) revisions() string { return "`" + k.s.database + "`.`" + RevisionTable + "`" }

const resultInsertColumns = `id,team_id,organization_id,key_id,principal,end_user,customer,model,name,data_type,metric_type,value,string_value,value_json,comment,source,scope,target_type,target_id,run_id,config_id,trace_id,span_id,request_id,session_id,assessment,status,status_reason,error,evaluator_id,evaluator_version,judge_trace_id,judge_request_id,judge_cost_usd,judge_cost_state,reasoning_ref,submitter,join_key,origin,metadata,valid,revision,created_by,created_at,updated_at,updated_by,assessment_backfilled,version`

const resultReadColumns = `id,team_id,organization_id,key_id,principal,end_user,customer,model,name,data_type,metric_type,value,string_value,value_json,comment,source,scope,target_type,target_id,run_id,config_id,trace_id,span_id,request_id,session_id,assessment,status,status_reason,error,evaluator_id,evaluator_version,judge_trace_id,judge_request_id,judge_cost_usd,judge_cost_state,reasoning_ref,submitter,join_key,origin,metadata,valid,revision,created_by,created_at,updated_at,updated_by,assessment_backfilled`

// EnsureSchema creates the result and revision tables.
func (k ResultSink) EnsureSchema(ctx context.Context) error {
	if err := k.s.conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+k.results()+` (
 id String,
 team_id LowCardinality(String),
 organization_id LowCardinality(String),
 key_id String,
 principal String,
 end_user String,
 customer String,
 model LowCardinality(String),
 name String,
 data_type LowCardinality(String),
 metric_type LowCardinality(String),
 value Nullable(Float64),
 string_value String,
 value_json String,
 comment String,
 source LowCardinality(String),
 scope LowCardinality(String),
 target_type LowCardinality(String),
 target_id String,
 run_id String,
 config_id String,
 trace_id String,
 span_id String,
 request_id String,
 session_id String,
 assessment LowCardinality(String),
 status LowCardinality(String),
 status_reason LowCardinality(String),
 error String,
 evaluator_id String,
 evaluator_version Nullable(Int64),
 judge_trace_id String,
 judge_request_id String,
 judge_cost_usd Nullable(String),
 judge_cost_state LowCardinality(String),
 reasoning_ref String,
 submitter String,
 join_key String,
 origin LowCardinality(String),
 metadata String,
 valid Bool,
 revision UInt32,
 created_by String,
 created_at DateTime64(6, 'UTC'),
 updated_at Nullable(DateTime64(6, 'UTC')),
 updated_by String,
 assessment_backfilled Bool,
 version UInt64,
 INDEX id_bf id TYPE bloom_filter GRANULARITY 4,
 INDEX trace_bf trace_id TYPE bloom_filter GRANULARITY 4,
 INDEX request_bf request_id TYPE bloom_filter GRANULARITY 4,
 INDEX session_bf session_id TYPE bloom_filter GRANULARITY 4
) ENGINE = ReplacingMergeTree(version) ORDER BY (team_id, id)`); err != nil {
		return err
	}
	return k.s.conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+k.revisions()+` (
 evaluation_id String,
 team_id LowCardinality(String),
 revision UInt32,
 value Nullable(Float64),
 string_value String,
 value_json String,
 assessment LowCardinality(String),
 status LowCardinality(String),
 comment String,
 valid Bool,
 edited_by String,
 edited_at DateTime64(6, 'UTC'),
 reason String
) ENGINE = ReplacingMergeTree ORDER BY (team_id, evaluation_id, revision, edited_at)`)
}

// Exists reports whether the result table was ever created (no CREATE).
func (k ResultSink) Exists(ctx context.Context) (bool, error) {
	var n uint64
	err := k.s.conn.QueryRow(ctx, `SELECT count() FROM system.tables WHERE database = ? AND name = ?`, k.s.database, ResultTable).Scan(&n)
	return n > 0, err
}

// Insert writes results (whole rows; the newest version of an ID wins).
func (k ResultSink) Insert(ctx context.Context, rows []store.EvalScore) error {
	if len(rows) == 0 {
		return nil
	}
	batch, err := k.s.conn.PrepareBatch(ctx, `INSERT INTO `+k.results()+` (`+resultInsertColumns+`)`)
	if err != nil {
		return err
	}
	defer batch.Abort()
	base := uint64(time.Now().UnixNano()) // #nosec G115 -- the clock is after 1970
	for i, r := range rows {
		var updated *time.Time
		if r.Updated != nil {
			t := r.Updated.UTC()
			updated = &t
		}
		if err := batch.Append(r.ID, r.TeamID, r.OrganizationID, r.KeyID, r.Principal, r.EndUser, r.Customer, r.Model, r.Name, r.DataType, r.MetricType, r.Value, r.StringVal, string(r.ValueJSON), r.Comment, r.Source, r.Scope, r.TargetType, r.TargetID, r.RunID, r.ConfigID,
			r.TraceID, r.SpanID, r.RequestID, r.SessionID, r.Assessment, r.Status, r.StatusReason, string(r.Error), r.EvaluatorID, r.EvaluatorVersion, r.JudgeTraceID, r.JudgeRequestID, r.JudgeCostUSD, r.JudgeCostState, r.ReasoningRef, r.Submitter, r.JoinKey, r.Origin, string(r.Metadata),
			r.Valid, uint32(max(r.Revision, 0)), r.CreatedBy, r.CreatedAt.UTC(), updated, r.UpdatedBy, r.AssessmentBackfilled, base+uint64(i)); err != nil { // #nosec G115 -- revision is never negative
			return err
		}
	}
	return batch.Send()
}

// InsertRevision keeps an earlier value of a result.
func (k ResultSink) InsertRevision(ctx context.Context, rev store.EvaluationRevision) error {
	return k.s.conn.Exec(ctx, `INSERT INTO `+k.revisions()+` (evaluation_id,team_id,revision,value,string_value,value_json,assessment,status,comment,valid,edited_by,edited_at,reason) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		rev.ScoreID, rev.TeamID, uint32(max(rev.Revision, 0)), rev.Value, rev.StringValue, string(rev.ValueJSON), rev.Assessment, rev.Status, rev.Comment, rev.Valid, rev.EditedBy, rev.EditedAt.UTC(), rev.Reason) // #nosec G115 -- never negative
}

// Revisions lists a result's earlier values in teams (nil: every team).
func (k ResultSink) Revisions(ctx context.Context, id string, teams []string) ([]store.EvaluationRevision, error) {
	if teams != nil && len(teams) == 0 {
		return []store.EvaluationRevision{}, nil
	}
	q := `SELECT evaluation_id,team_id,revision,value,string_value,value_json,assessment,status,comment,valid,edited_by,edited_at,reason FROM ` + k.revisions() + ` FINAL WHERE evaluation_id = ?`
	args := []any{id}
	if teams != nil {
		q += ` AND has(?, team_id)`
		args = append(args, teams)
	}
	rows, err := k.s.conn.Query(ctx, q+` ORDER BY revision`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []store.EvaluationRevision{}
	for rows.Next() {
		var v store.EvaluationRevision
		var rev uint32
		var vj string
		if err := rows.Scan(&v.ScoreID, &v.TeamID, &rev, &v.Value, &v.StringValue, &vj, &v.Assessment, &v.Status, &v.Comment, &v.Valid, &v.EditedBy, &v.EditedAt, &v.Reason); err != nil {
			return nil, err
		}
		v.Revision, v.ValueJSON = int(rev), rawJSON(vj)
		out = append(out, v)
	}
	return out, rows.Err()
}

// ByID reads a result by ID in any team (the write path's ownership check:
// an ID of another team, target or name is never overwritten).
func (k ResultSink) ByID(ctx context.Context, id string) (store.EvalScore, bool, error) {
	rows, err := k.query(ctx, `SELECT `+resultReadColumns+` FROM `+k.results()+` FINAL WHERE id = ? LIMIT 1`, id)
	if err != nil || len(rows) == 0 {
		return store.EvalScore{}, false, err
	}
	return rows[0], true, nil
}

// List pages through results of the filter, newest first (FINAL: each
// result's newest row).
func (k ResultSink) List(ctx context.Context, f store.EvaluationFilter) ([]store.EvalScore, error) {
	if !f.All && len(f.Teams) == 0 {
		return []store.EvalScore{}, nil
	}
	where, args := k.resultWhere(f)
	limit := f.Limit
	if limit <= 0 || limit > 1001 {
		limit = 50
	}
	args = append(args, limit)
	return k.query(ctx, `SELECT `+resultReadColumns+` FROM `+k.results()+` FINAL WHERE `+where+` ORDER BY created_at DESC, id DESC LIMIT ?`, args...)
}

// Count counts the results of a filter (its cursor ignored).
func (k ResultSink) Count(ctx context.Context, f store.EvaluationFilter) (int, error) {
	if !f.All && len(f.Teams) == 0 {
		return 0, nil
	}
	f.AfterID = ""
	where, args := k.resultWhere(f)
	var n uint64
	if err := k.s.conn.QueryRow(ctx, `SELECT count() FROM `+k.results()+` FINAL WHERE `+where, args...).Scan(&n); err != nil {
		return 0, err
	}
	return int(min(n, 1<<31)), nil // #nosec G115 -- bounded
}

func (k ResultSink) resultWhere(f store.EvaluationFilter) (string, []any) {
	parts, args := []string{"1"}, []any{}
	add := func(clause string, v any) { parts = append(parts, clause); args = append(args, v) }
	if !f.All {
		// The reader's teams, and of each only what it recorded in its
		// current organization.
		parts = append(parts, strings.TrimPrefix(teamScope(f.Teams, k.orgs, &args), " AND "))
	}
	eq := map[string]string{"scope": f.Scope, "trace_id": f.TraceID, "span_id": f.SpanID, "session_id": f.SessionID, "name": f.Name, "assessment": f.Assessment, "status": f.Status, "evaluator_id": f.EvaluatorID, "metric_type": f.MetricType, "join_key": f.JoinKey, "run_id": f.RunID, "target_type": f.TargetType, "target_id": f.TargetID}
	for _, col := range []string{"scope", "trace_id", "span_id", "session_id", "name", "assessment", "status", "evaluator_id", "metric_type", "join_key", "run_id", "target_type", "target_id"} {
		if v := eq[col]; v != "" {
			add(col+" = ?", v)
		}
	}
	if f.EvaluatorVersion != nil {
		add("evaluator_version = ?", *f.EvaluatorVersion)
	}
	if len(f.IDs) > 0 {
		add("has(?, id)", f.IDs)
	}
	if len(f.TraceIDs) > 0 {
		add("has(?, trace_id)", f.TraceIDs)
	}
	if len(f.SessionIDs) > 0 {
		add("has(?, session_id)", f.SessionIDs)
	}
	if len(f.EndUsers) > 0 {
		if len(f.EndUserSessions) == 0 {
			add("has(?, end_user)", f.EndUsers)
		} else {
			keys := make([]string, len(f.EndUserSessions))
			for i, p := range f.EndUserSessions {
				keys[i] = p[0] + "\x1f" + p[1]
			}
			parts = append(parts, "(has(?, end_user) OR (scope = 'session' AND has(?, concat(toString(team_id), '\x1f', session_id))))")
			args = append(args, f.EndUsers, keys)
		}
	}
	if !f.CreatedFrom.IsZero() {
		add("created_at >= fromUnixTimestamp64Micro(?, 'UTC')", f.CreatedFrom.UnixMicro())
	}
	if !f.CreatedTo.IsZero() {
		add("created_at < fromUnixTimestamp64Micro(?, 'UTC')", f.CreatedTo.UnixMicro())
	}
	if len(f.RequestIDs) > 0 {
		add("has(?, request_id)", f.RequestIDs)
	}
	if len(f.Source) > 0 {
		add("has(?, source)", f.Source)
	}
	if f.CreatedBy != "" {
		add("created_by = ?", f.CreatedBy)
	}
	if len(f.JudgeTraceIDs) > 0 {
		add("has(?, judge_trace_id)", f.JudgeTraceIDs)
	}
	if !f.IncludeInvalid {
		parts = append(parts, "valid")
	}
	if f.AfterID != "" {
		at := chTime(f.AfterAt)
		parts = append(parts, "(created_at < toDateTime64(?, 6, 'UTC') OR (created_at = toDateTime64(?, 6, 'UTC') AND id < ?))")
		args = append(args, at, at, f.AfterID)
	}
	return strings.Join(parts, " AND "), args
}

func (k ResultSink) query(ctx context.Context, q string, args ...any) ([]store.EvalScore, error) {
	rows, err := k.s.conn.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []store.EvalScore{}
	for rows.Next() {
		var r store.EvalScore
		var valueJSON, errJSON, meta string
		var rev uint32
		if err := rows.Scan(&r.ID, &r.TeamID, &r.OrganizationID, &r.KeyID, &r.Principal, &r.EndUser, &r.Customer, &r.Model, &r.Name, &r.DataType, &r.MetricType, &r.Value, &r.StringVal, &valueJSON, &r.Comment, &r.Source, &r.Scope, &r.TargetType, &r.TargetID, &r.RunID, &r.ConfigID,
			&r.TraceID, &r.SpanID, &r.RequestID, &r.SessionID, &r.Assessment, &r.Status, &r.StatusReason, &errJSON, &r.EvaluatorID, &r.EvaluatorVersion, &r.JudgeTraceID, &r.JudgeRequestID, &r.JudgeCostUSD, &r.JudgeCostState, &r.ReasoningRef, &r.Submitter, &r.JoinKey, &r.Origin, &meta,
			&r.Valid, &rev, &r.CreatedBy, &r.CreatedAt, &r.Updated, &r.UpdatedBy, &r.AssessmentBackfilled); err != nil {
			return nil, err
		}
		r.Revision = int(rev)
		r.ValueJSON, r.Error, r.Metadata = rawJSON(valueJSON), rawJSON(errJSON), rawJSON(meta)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ExternalStats counts results by team and name of API and feedback
// results with no evaluator (external evaluators), for teams (nil: all).
func (k ResultSink) ExternalStats(ctx context.Context, teams []string) ([]store.ExternalEvaluator, error) {
	if teams != nil && len(teams) == 0 {
		return nil, nil
	}
	q := `SELECT team_id, name, min(created_at), any(metric_type), groupUniqArray(scope), groupUniqArray(source), countIf(status = 'ok'), countIf(status = 'ok' AND assessment = 'pass'), countIf(status = 'ok' AND assessment = 'fail'), countIf(status = 'error') FROM ` + k.results() + ` FINAL WHERE valid AND evaluator_id = '' AND has(['api','feedback'], source)`
	args := []any{}
	q += teamScope(teams, k.orgs, &args)
	rows, err := k.s.conn.Query(ctx, q+` GROUP BY team_id, name ORDER BY name LIMIT 500`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.ExternalEvaluator
	for rows.Next() {
		var e store.ExternalEvaluator
		var ok, pass, fail, errs uint64
		if err := rows.Scan(&e.TeamID, &e.Name, &e.FirstSeen, &e.MetricType, &e.Scopes, &e.Sources, &ok, &pass, &fail, &errs); err != nil {
			return nil, err
		}
		e.Results, e.Pass, e.Fail, e.Errors = int64(ok), int64(pass), int64(fail), int64(errs) // #nosec G115 -- counts
		out = append(out, e)
	}
	return out, rows.Err()
}

// ValueRows reads the value rows score analytics and agreement read, for
// one team and name in [from, to) (zero times: unbounded), at most limit.
func (k ResultSink) ValueRows(ctx context.Context, team, organization, name string, from, to time.Time, limit int) ([]store.EvalScore, error) {
	q := `SELECT ` + resultReadColumns + ` FROM ` + k.results() + ` FINAL WHERE team_id = ? AND name = ? AND valid AND status = 'ok'`
	args := []any{team, name}
	// One team's results of its current organization, or with one named
	// (an organization administrator reading a team that left), what the
	// team recorded in that organization and no other.
	if organization != "" {
		q += ` AND organization_id = ?`
		args = append(args, organization)
	} else {
		q += currentOrganization(k.orgs, &args)
	}
	if !from.IsZero() {
		q += ` AND created_at >= toDateTime64(?, 6, 'UTC')`
		args = append(args, chTime(from))
	}
	if !to.IsZero() {
		q += ` AND created_at < toDateTime64(?, 6, 'UTC')`
		args = append(args, chTime(to))
	}
	args = append(args, limit)
	return k.query(ctx, q+` ORDER BY created_at LIMIT ?`, args...)
}

// Erase removes the results of an erased end user (or customer member,
// "org/member") of team, synchronously.
func (k ResultSink) Erase(ctx context.Context, team, kind, subject string) error {
	match := "end_user = ?"
	if kind == "customer_member" {
		match = "customer = ?"
	}
	del := clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"lightweight_deletes_sync": 2}))
	// Revisions first: they are found through the results' rows.
	if err := k.s.conn.Exec(del, `DELETE FROM `+k.revisions()+` WHERE team_id = ? AND evaluation_id IN (SELECT id FROM `+k.results()+` WHERE team_id = ? AND `+match+`)`, team, team, subject); err != nil {
		return err
	}
	return k.s.conn.Exec(del, `DELETE FROM `+k.results()+` WHERE team_id = ? AND `+match, team, subject)
}

// chTime is a bound instant at the column's microsecond precision: a bare
// time.Time parameter is sent with whole seconds.
func chTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05.000000") }

// EvaluatorCounts counts the valid results of the given evaluators
// written since `since` (and, within them, since `window`), for teams
// (nil: all), as the PostgreSQL store does.
func (k ResultSink) EvaluatorCounts(ctx context.Context, teams, ids []string, since, window time.Time) (map[string]store.EvaluatorResultCounts, error) {
	out := map[string]store.EvaluatorResultCounts{}
	if len(ids) == 0 || teams != nil && len(teams) == 0 {
		return out, nil
	}
	q := `SELECT evaluator_id, countIf(status = 'ok'), countIf(status = 'error'), countIf(status = 'skipped'), countIf(status = 'ok' AND at >= fromUnixTimestamp64Micro(?, 'UTC')), countIf(status = 'error' AND at >= fromUnixTimestamp64Micro(?, 'UTC')), countIf(status = 'skipped' AND at >= fromUnixTimestamp64Micro(?, 'UTC')), max(at)
 FROM (SELECT evaluator_id, status, greatest(created_at, ifNull(updated_at, created_at)) AS at FROM ` + k.results() + ` FINAL WHERE valid AND scope != '' AND has(?, evaluator_id)`
	args := []any{window.UnixMicro(), window.UnixMicro(), window.UnixMicro(), ids}
	q += teamScope(teams, k.orgs, &args)
	rows, err := k.s.conn.Query(ctx, q+`) WHERE at >= fromUnixTimestamp64Micro(?, 'UTC') GROUP BY evaluator_id`, append(args, since.UnixMicro())...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var ok, errs, skipped, wok, werrs, wskipped uint64
		var last time.Time
		if err := rows.Scan(&id, &ok, &errs, &skipped, &wok, &werrs, &wskipped, &last); err != nil {
			return nil, err
		}
		last = last.UTC()
		out[id] = store.EvaluatorResultCounts{OK: int64(ok), Errors: int64(errs), Skipped: int64(skipped), WindowOK: int64(wok), WindowErrors: int64(werrs), WindowSkipped: int64(wskipped), LastAt: &last} // #nosec G115 -- counts
	}
	return out, rows.Err()
}

// EvaluatorGroups counts the valid results of one evaluator written in
// [from, to), for teams (nil: all), by version, bucket (step hour or day),
// status, reason, assessment and categorical label, leaving experiments
// out, as the PostgreSQL store does.
func (k ResultSink) EvaluatorGroups(ctx context.Context, teams []string, evaluatorID string, from, to time.Time, step string) ([]store.EvaluatorResultGroup, error) {
	out := []store.EvaluatorResultGroup{}
	if teams != nil && len(teams) == 0 {
		return out, nil
	}
	bucket := "toStartOfDay(created_at, 'UTC')"
	if step == "hour" {
		bucket = "toStartOfHour(created_at, 'UTC')"
	}
	q := `SELECT ifNull(evaluator_version, 0), ` + bucket + ` AS b, status, status_reason, assessment, if(metric_type = 'categorical', string_value, '') AS label, count(), sumIf(ifNull(value, 0), status = 'ok')
 FROM ` + k.results() + ` FINAL WHERE valid AND scope != '' AND origin != 'experiment' AND evaluator_id = ? AND created_at >= fromUnixTimestamp64Micro(?, 'UTC') AND created_at < fromUnixTimestamp64Micro(?, 'UTC')`
	args := []any{evaluatorID, from.UnixMicro(), to.UnixMicro()}
	q += teamScope(teams, k.orgs, &args)
	rows, err := k.s.conn.Query(ctx, q+` GROUP BY 1, b, status, status_reason, assessment, label ORDER BY b, 1`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var g store.EvaluatorResultGroup
		var n uint64
		if err := rows.Scan(&g.Version, &g.Bucket, &g.Status, &g.StatusReason, &g.Assessment, &g.Label, &n, &g.ValueSum); err != nil {
			return nil, err
		}
		g.Bucket, g.Count = g.Bucket.UTC(), int64(n) // #nosec G115 -- a count
		out = append(out, g)
	}
	return out, rows.Err()
}

// PurgeBefore removes the results created before cutoff that are not a
// person's (annotation, human) and whose trace is not in keep: the
// evaluation result retention (evaluation_result_retention). It
// returns how many results it removed. A lightweight delete, bounded by
// the caller's context.
func (k ResultSink) PurgeBefore(ctx context.Context, cutoff time.Time, keepTraces, keepTargets []string) (int64, error) {
	if err := k.EnsureSchema(ctx); err != nil {
		return 0, err
	}
	if keepTraces == nil {
		keepTraces = []string{}
	}
	if keepTargets == nil {
		keepTargets = []string{}
	}
	where := `created_at < ? AND source NOT IN ('annotation', 'human') AND target_type <> 'run_item' AND NOT has(?, trace_id) AND NOT has(?, concat(target_type, ':', target_id))`
	var n uint64
	if err := k.s.conn.QueryRow(ctx, `SELECT count() FROM `+k.results()+` FINAL WHERE `+where, cutoff, keepTraces, keepTargets).Scan(&n); err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, nil
	}
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"lightweight_deletes_sync": 2}))
	if err := k.s.conn.Exec(ctx, `DELETE FROM `+k.results()+` WHERE `+where, cutoff, keepTraces, keepTargets); err != nil {
		return 0, err
	}
	return int64(n), nil
}

// FailedResults lists the failing evaluations of requests in a window
// (the wasted spend of answers that failed an evaluation): team,
// request and name, at most limit, the reader's teams only, experiment
// results left out.
func (k ResultSink) FailedResults(ctx context.Context, teams []string, from, to time.Time, limit int) ([]store.FailedResult, error) {
	args := []any{from.UnixMicro(), to.Add(24 * time.Hour).UnixMicro()}
	where := `valid AND status = 'ok' AND assessment = 'fail' AND request_id != '' AND origin != 'experiment' AND run_id = '' AND created_at >= fromUnixTimestamp64Micro(?, 'UTC') AND created_at < fromUnixTimestamp64Micro(?, 'UTC')` + teamScope(teams, k.orgs, &args)
	args = append(args, limit)
	rows, err := k.s.conn.Query(ctx, `SELECT team_id, request_id, min(name) FROM `+k.results()+` FINAL WHERE `+where+` GROUP BY team_id, request_id LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []store.FailedResult{}
	for rows.Next() {
		var f store.FailedResult
		if err := rows.Scan(&f.Team, &f.RequestID, &f.Name); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}
