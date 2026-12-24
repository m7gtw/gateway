package clickhousestore

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The usage analytics reads. Each statement returns the same
// rows as its PostgreSQL counterpart in internal/store/analytics.go for the
// same filter: identical counts, sums, names and order; averages and p95
// (quantileExactInclusive, PostgreSQL's percentile_cont) as doubles.
// Authorization is the Team filter, resolved before the store and applied
// in WHERE, so it precedes every aggregation. Ties in a ranking are ordered
// by bytes here; PostgreSQL orders them by the database collation, which is
// the same for ASCII lower case and may differ for mixed case or accents.

// ScopeResolver resolves a Team filter against the team catalogue
// (store.ResolveTeamFilter): the copied table has no catalogue to join.
type ScopeResolver func(ctx context.Context, teamFilter string) (store.TeamScope, error)

// Analytics answers the analytics view from the copy.
type Analytics struct {
	Store *Store
	Scope ScopeResolver
}

// teamScopeClause is PostgreSQL's teamPredicate over a resolved scope: a
// request belongs to the organization it ran in, and a row that records
// none stays with its team. Its values are appended in the order they
// appear in the text.
func teamScopeClause(scope store.TeamScope, args *[]any) string {
	if scope.All {
		return ""
	}
	clause := ""
	if scope.Team != "" {
		clause = "team = ? AND "
		*args = append(*args, scope.Team)
	}
	clause += "(organization_id = ?"
	*args = append(*args, scope.Organization)
	if len(scope.Current) > 0 {
		clause += " OR (organization_id = '' AND has(?, team))"
		*args = append(*args, scope.Current)
	}
	return clause + ")"
}

// counted is PostgreSQL's countedRequest: every row but a
// helper call or a fallback attempt. A row copied without the columns has
// them empty and is counted.
const counted = `(origin != 'helper' AND parent_request_id = '')`

// aggregates count requests, success, errors and latency over client
// requests only, token sums, token reports and calls over every row, as
// in PostgreSQL. The first
// column is named so a ranking orders by it.
// An answer cut after it started keeps the status the client received and
// one of store.CutAnswerCodes: counts read the code with the status,
// as PostgreSQL does.
const (
	cutAnswerList = `'stream_interrupted','stream_aborted','client_closed_stream'`
	failedRow     = `(status >= 400 OR error_code IN (` + cutAnswerList + `))`
	succeededRow  = `(status BETWEEN 200 AND 399 AND error_code NOT IN (` + cutAnswerList + `))`
)

const aggregates = `toInt64(countIf(` + counted + `)) AS ranked, toInt64(countIf(` + counted + ` AND ` + succeededRow + `)), toInt64(countIf(` + counted + ` AND ` + failedRow + `)), sum(ifNull(input_tokens,0)), sum(ifNull(output_tokens,0)), toInt64(countIf(input_tokens IS NOT NULL OR output_tokens IS NOT NULL)), ifNotFinite(avgIf(duration_ms, ` + counted + `),0), ifNotFinite(quantileExactInclusiveIf(0.95)(duration_ms, ` + counted + `),0), toInt64(count())`

// callAggregates are the same over every row, for by_origin and
// by_helper_kind (calls of each origin).
const callAggregates = `toInt64(count()) AS ranked, toInt64(countIf(` + succeededRow + `)), toInt64(countIf(` + failedRow + `)), sum(ifNull(input_tokens,0)), sum(ifNull(output_tokens,0)), toInt64(countIf(input_tokens IS NOT NULL OR output_tokens IS NOT NULL)), ifNotFinite(avg(duration_ms),0), ifNotFinite(quantileExactInclusive(0.95)(duration_ms),0), toInt64(count())`

func micros(t time.Time) int64 { return t.UnixMicro() }

// where builds the shared predicate of every analytics statement.
func (a Analytics) where(ctx context.Context, f store.Filter) (string, []any, error) {
	parts := []string{"occurred_at >= fromUnixTimestamp64Micro(?, 'UTC')", "occurred_at < fromUnixTimestamp64Micro(?, 'UTC')"}
	args := []any{micros(f.From), micros(f.To)}
	add := func(column, value string) {
		if value != "" {
			parts = append(parts, column+" = ?")
			args = append(args, value)
		}
	}
	add("principal", f.Principal)
	add("model", f.Model)
	add("provider", f.Provider)
	add("key_id", f.KeyID)
	add("operation", f.Operation)
	add("end_user", f.EndUser)
	if f.Origin != "" {
		// A row copied without an origin is app, as in PostgreSQL.
		parts = append(parts, "if(origin = '', 'app', origin) = ?")
		args = append(args, f.Origin)
	}
	add("helper_kind", f.HelperKind)
	if f.Team != "" {
		scope, err := a.Scope(ctx, f.Team)
		if err != nil {
			return "", nil, err
		}
		if clause := teamScopeClause(scope, &args); clause != "" {
			parts = append(parts, clause)
		}
	}
	keys := make([]string, 0, len(f.Tags))
	for k := range f.Tags {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		parts = append(parts, "mapContains(tags, ?) AND tags[?] = ?")
		args = append(args, k, k, f.Tags[k])
	}
	return strings.Join(parts, " AND "), args, nil
}

func (a Analytics) table() string { return a.Store.qualified() }

// Summary is the aggregate of the whole filter.
func (a Analytics) Summary(ctx context.Context, f store.Filter) (store.Summary, error) {
	var v store.Summary
	if config.ValidateUsageTags(f.Tags, config.MaxUsageTagFilters) != nil {
		return v, store.ErrConflict
	}
	w, args, err := a.where(ctx, f)
	if err != nil {
		return v, err
	}
	err = a.Store.conn.QueryRow(ctx, `SELECT `+aggregates+` FROM `+a.table()+` WHERE `+w, args...).Scan(&v.Requests, &v.Success, &v.Errors, &v.InputTokens, &v.OutputTokens, &v.TokenReports, &v.AverageLatencyMS, &v.P95LatencyMS, &v.Calls)
	return v, err
}

// breakdown groups by one fixed expression, never one from input.
func (a Analytics) breakdown(ctx context.Context, f store.Filter, expression, extra string, extraArgs ...any) ([]store.Breakdown, error) {
	return a.breakdownOf(ctx, f, expression, aggregates, extra, extraArgs...)
}

// breakdownOf is breakdown with the given aggregates, a fixed list.
func (a Analytics) breakdownOf(ctx context.Context, f store.Filter, expression, aggs, extra string, extraArgs ...any) ([]store.Breakdown, error) {
	w, args, err := a.where(ctx, f)
	if err != nil {
		return nil, err
	}
	out := []store.Breakdown{}
	rows, err := a.Store.conn.Query(ctx, `SELECT `+expression+` AS name, `+aggs+` FROM `+a.table()+` WHERE `+w+extra+` GROUP BY name ORDER BY ranked DESC, count() DESC, name ASC LIMIT 21`, append(extraArgs, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v store.Breakdown
		if err := rows.Scan(&v.Name, &v.Requests, &v.Success, &v.Errors, &v.InputTokens, &v.OutputTokens, &v.TokenReports, &v.AverageLatencyMS, &v.P95LatencyMS, &v.Calls); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// AttachStatusBreakdown adds by_status, as the PostgreSQL store does.
func (a Analytics) AttachStatusBreakdown(ctx context.Context, f store.Filter, r *store.Report) error {
	items, err := a.breakdown(ctx, f, "toString(status)", "")
	if len(items) > 20 {
		items = items[:20]
		r.TruncatedDimensions = append(r.TruncatedDimensions, "by_status")
	}
	r.ByStatus = items
	return err
}

// AttachOriginBreakdown adds by_origin, as the PostgreSQL store does.
func (a Analytics) AttachOriginBreakdown(ctx context.Context, f store.Filter, r *store.Report) error {
	items, err := a.breakdownOf(ctx, f, "if(origin = '', 'app', origin)", callAggregates, "")
	if err != nil {
		return err
	}
	if len(items) > 20 {
		items = items[:20]
	}
	r.ByOrigin = items
	r.ByHelperKind, err = a.breakdownOf(ctx, f, "if(helper_kind = '', 'unspecified', helper_kind)", callAggregates, " AND origin = 'helper'")
	return err
}

// Analytics is the whole view: summary, timeline, six rankings, the
// optional end-user and tag rankings and the 50 most recent events.
func (a Analytics) Analytics(ctx context.Context, f store.Filter) (store.Report, error) {
	r := store.Report{BucketSeconds: 3600, DimensionLimit: 20, TruncatedDimensions: []string{}, From: f.From, To: f.To, Timeline: []store.Point{}, ByModel: []store.Breakdown{}, ByProvider: []store.Breakdown{}, ByPrincipal: []store.Breakdown{}, ByTeam: []store.Breakdown{}, ByKey: []store.Breakdown{}, ByOperation: []store.Breakdown{}, Recent: []store.UsageEvent{}}
	bucket := "toStartOfHour(occurred_at)"
	if f.To.Sub(f.From) > 7*24*time.Hour {
		r.BucketSeconds, bucket = 86400, "toStartOfDay(occurred_at)"
	}
	if config.ValidateUsageTags(f.Tags, config.MaxUsageTagFilters) != nil || f.TagDimension != "" && !config.ValidUsageTagToken(f.TagDimension) {
		return r, store.ErrConflict
	}
	var err error
	if r.Summary, err = a.Summary(ctx, f); err != nil {
		return r, err
	}
	w, args, err := a.where(ctx, f)
	if err != nil {
		return r, err
	}
	rows, err := a.Store.conn.Query(ctx, `SELECT toDateTime(`+bucket+`, 'UTC') AS bucket, `+aggregates+` FROM `+a.table()+` WHERE `+w+` GROUP BY bucket ORDER BY bucket`, args...)
	if err != nil {
		return r, err
	}
	for rows.Next() {
		var v store.Point
		if err := rows.Scan(&v.Time, &v.Requests, &v.Success, &v.Errors, &v.InputTokens, &v.OutputTokens, &v.TokenReports, &v.AverageLatencyMS, &v.P95LatencyMS, &v.Calls); err != nil {
			rows.Close()
			return r, err
		}
		v.Time = v.Time.UTC()
		r.Timeline = append(r.Timeline, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return r, err
	}
	for _, g := range []struct {
		column string
		name   string
		out    *[]store.Breakdown
	}{{"model", "by_model", &r.ByModel}, {"provider", "by_provider", &r.ByProvider}, {"principal", "by_principal", &r.ByPrincipal}, {"team", "by_team", &r.ByTeam}, {"key_id", "by_key", &r.ByKey}, {"operation", "by_operation", &r.ByOperation}} {
		if *g.out, err = a.breakdown(ctx, f, "toString("+g.column+")", ""); err != nil {
			return r, err
		}
		if len(*g.out) > 20 {
			*g.out = (*g.out)[:20]
			r.TruncatedDimensions = append(r.TruncatedDimensions, g.name)
		}
	}
	if f.EndUserBreakdown {
		// Events without a declared end user are left out, as in PostgreSQL.
		if r.ByEndUser, err = a.breakdown(ctx, f, "end_user", " AND end_user != ''"); err != nil {
			return r, err
		}
		if len(r.ByEndUser) > 20 {
			r.ByEndUser = r.ByEndUser[:20]
			r.TruncatedDimensions = append(r.TruncatedDimensions, "by_end_user")
		}
	}
	if f.TagDimension != "" {
		r.TagDimension = f.TagDimension
		if r.ByTag, err = a.breakdown(ctx, f, "tags[?]", "", f.TagDimension); err != nil {
			return r, err
		}
		if len(r.ByTag) > 20 {
			r.ByTag = r.ByTag[:20]
			r.TruncatedDimensions = append(r.TruncatedDimensions, "by_tag")
		}
	}
	r.Recent, err = a.recent(ctx, w, args)
	return r, err
}

const eventColumns = `id,occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens,tags,owner_kind,owner_id,project_id,key_created_by,end_user,ttfb_ms,session_id,attempts,timeout_kind,requested_model,service_tier,error_code,guardrail_blocked,origin,helper_kind,parent_request_id,batch_id,organization_id,prompt_id,prompt_revision,prompt_source,prompt_label,stream_settle`

func (a Analytics) recent(ctx context.Context, w string, args []any) ([]store.UsageEvent, error) {
	events, _, err := scanEvents(a.Store, ctx, `SELECT `+eventColumns+` FROM `+a.table()+` WHERE `+w+` ORDER BY occurred_at DESC, id DESC LIMIT 50`, args...)
	for i := range events {
		// The recent list carries the analytics columns only, as in PostgreSQL.
		e := &events[i]
		e.SessionID, e.Attempts, e.TimeoutKind, e.RequestedModel, e.ServiceTier, e.ErrorCode, e.GuardrailBlocked, e.Origin = "", nil, "", "", "", "", "", ""
		e.HelperKind, e.ParentRequestID, e.BatchID, e.Organization = "", "", "", ""
		e.PromptID, e.PromptRevision, e.PromptSource, e.PromptLabel, e.StreamSettle = "", 0, "", "", ""
	}
	return events, err
}

func scanEvents(s *Store, ctx context.Context, sql string, args ...any) ([]store.UsageEvent, []int64, error) {
	out := []store.UsageEvent{}
	var ids []int64
	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var e store.UsageEvent
		var id int64
		var status int32
		var attempts *int64
		var revision int32
		if err := rows.Scan(&id, &e.At, &e.RequestID, &e.TraceID, &e.Principal, &e.KeyID, &e.Team, &e.Operation, &e.Model, &e.Provider, &status, &e.DurationMS, &e.InputTokens, &e.OutputTokens, &e.Tags, &e.OwnerKind, &e.OwnerID, &e.ProjectID, &e.KeyCreatedBy, &e.EndUser, &e.TTFBMS, &e.SessionID, &attempts, &e.TimeoutKind, &e.RequestedModel, &e.ServiceTier, &e.ErrorCode, &e.GuardrailBlocked, &e.Origin, &e.HelperKind, &e.ParentRequestID, &e.BatchID, &e.Organization, &e.PromptID, &revision, &e.PromptSource, &e.PromptLabel, &e.StreamSettle); err != nil {
			return nil, nil, err
		}
		e.At, e.Status, e.PromptRevision = e.At.UTC(), int(status), int(revision)
		if attempts != nil {
			n := int(*attempts)
			e.Attempts = &n
		}
		out = append(out, e)
		ids = append(ids, id)
	}
	return out, ids, rows.Err()
}
