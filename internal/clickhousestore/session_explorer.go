package clickhousestore

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

// The session and end user pages on the analytics store engine.
// This engine keeps no session table: a session is the summary rows of its
// traces that name it (gateway_trace_summaries_v1 carries session_id,
// parent_session_id and agent), grouped by team, organization and session
// as the database keys its session summaries (a team that moved has one
// session per organization);
// a page is chosen from the grouped figures and its sessions are then folded
// exactly from their own rows (store.FoldSessionRows), so a row shows the
// database engine's figures. An end user is summed from the trace groups of
// the range, as the database sums its trace summaries.

// chSessionColumns read the grouped session statement's aliases.
var chSessionColumns = map[string]store.TraceColumn{
	"session":          {Expr: "session_id"},
	"end_user":         {Expr: "s_end_user"},
	"team":             {Expr: "toString(team_id)"},
	"agent":            {Expr: "s_agents", Array: true},
	"parent_session":   {Expr: "s_parent"},
	"duration":         {Expr: "dateDiff('microsecond', s_first, s_last)"},
	"cost":             {Expr: "s_cost"},
	"valuation":        {Expr: "s_cost_state"},
	"tokens.total":     {Expr: "s_tokens"},
	"session.traces":   {Expr: "s_traces"},
	"session.requests": {Expr: "s_requests"},
}

// chGroupCostState folds the cost states of a group of rows whose state is
// the column named.
func chGroupCostState(column string) string {
	return `multiIf(countIf(` + column + ` NOT IN ('none', '')) = 0, 'none', countIf(` + column + ` NOT IN ('none', '')) = countIf(` + column + ` = 'known'), 'known', countIf(` + column + ` NOT IN ('none', '')) = countIf(` + column + ` = 'unknown'), 'unknown', 'partial')`
}

const chTraceTokens = "if(t_input IS NULL AND t_output IS NULL, NULL, ifNull(t_input, 0) + ifNull(t_output, 0))"

// chUserColumns read the end users: aggregates of the trace groups.
var chUserColumns = map[string]store.TraceColumn{
	"end_user":      {Expr: "t_end_user"},
	"team":          {Expr: "toString(team_id)"},
	"cost":          {Expr: "sum(t_cost)"},
	"valuation":     {Expr: chGroupCostState("t_cost_state")},
	"tokens.total":  {Expr: "sum(" + chTraceTokens + ")"},
	"user.traces":   {Expr: "count()"},
	"user.sessions": {Expr: "any(o_sessions)"},
	"user.requests": {Expr: "sum(t_requests)"},
	"user.errors":   {Expr: "countIf(t_errors > 0)"},
}

// sessionGroups is the first pass: one row per team, organization and
// session active in the window, its figures over all of its rows, the
// terms applied.
func (k SpanSink) sessionGroups(q store.TraceQuery, args *[]any) (string, error) {
	inner := `session_id != '' AND first_at >= ` + chMicros + ` AND first_at < ` + chMicros
	*args = append(*args, q.From.Add(-lateBatchWindow).UnixMicro(), q.To.Add(lateBatchWindow).UnixMicro())
	inner += teamScope(q.Teams, k.orgs, args)
	outer := `session_id != '' AND requests > 0 AND session_id IN (SELECT session_id FROM ` + k.summaries() + ` WHERE ` + inner + `)`
	outer += teamScope(q.Teams, k.orgs, args)
	having := `s_last >= ` + chMicros + ` AND s_first < ` + chMicros
	*args = append(*args, q.From.UnixMicro(), q.To.UnixMicro())
	d := chDialect(chSessionColumns, args)
	d.TraceID, d.RequestID, d.TagNames = "", "session_id", ""
	q.Scope = store.TraceScopeSessions
	terms, err := store.CompileTraceQuery(q, d)
	if err != nil {
		return "", err
	}
	if terms != "" {
		having += ` AND ` + terms
	}
	return `SELECT team_id, organization_id, session_id, min(first_at) AS s_first, max(last_at) AS s_last, uniqExact(trace_id) AS s_traces, sum(requests) AS s_requests,
 ` + chCostState + ` AS s_cost_state, if(countIf(cost_usd IS NOT NULL) > 0, sum(toFloat64OrZero(ifNull(cost_usd, ''))), NULL) AS s_cost,
 if(countIf(cost_usd IS NOT NULL) > 0, sum(toDecimal128OrZero(ifNull(cost_usd, ''), 18)), NULL) AS s_cost_exact,
 if(countIf(input_tokens IS NOT NULL OR output_tokens IS NOT NULL) > 0, sum(ifNull(input_tokens, 0) + ifNull(output_tokens, 0)), NULL) AS s_tokens,
 argMinIf(end_user, (written_at, first_at), end_user != '' OR end_user_erased = 1) AS s_end_user, argMinIf(parent_session_id, (written_at, first_at), parent_session_id != '') AS s_parent, arraySort(groupUniqArrayIf(16)(agent, agent != '')) AS s_agents
 FROM ` + k.summaries() + ` WHERE ` + outer + ` GROUP BY team_id, organization_id, session_id HAVING ` + having, nil
}

// ListSessions pages through the sessions of a query, the most recently
// active first, as the database's ListSessions does.
func (k SpanSink) ListSessions(ctx context.Context, q store.TraceQuery) ([]store.SessionRow, error) {
	out := []store.SessionRow{}
	if q.Teams != nil && len(q.Teams) == 0 {
		return out, nil
	}
	args := []any{}
	groups, err := k.sessionGroups(q, &args)
	if err != nil {
		return nil, err
	}
	where := ""
	if c := q.After; c != nil {
		session, org := store.SplitSessionCursor(c.ID)
		where = ` WHERE (s_last, session_id, toString(team_id), toString(organization_id)) < (` + chMicros + `, ?, ?, ?)`
		args = append(args, c.At.UnixMicro(), session, c.Team, org)
	}
	args = append(args, store.ExplorerLimit(q.Limit))
	rows, err := k.s.conn.Query(ctx, `SELECT toString(team_id), toString(organization_id), session_id FROM (`+groups+`)`+where+` ORDER BY s_last DESC, session_id DESC, team_id DESC, organization_id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	type key struct{ team, org, session string }
	page, ids := []key{}, []string{}
	for rows.Next() {
		var r key
		if err := rows.Scan(&r.team, &r.org, &r.session); err != nil {
			rows.Close()
			return nil, err
		}
		page, ids = append(page, r), append(ids, r.session)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(page) == 0 {
		return out, err
	}
	folded, err := k.sessionRowsOf(ctx, q.Teams, ids, "")
	if err != nil {
		return nil, err
	}
	for _, p := range page {
		if r, ok := folded[[3]string{p.team, p.org, p.session}]; ok {
			out = append(out, r)
		}
	}
	return out, nil
}

// maxChildScan bounds the child sessions the analytics store folds before
// the most recent are kept.
const maxChildScan = 1000

// sessionRowsOf reads the rows of the given sessions (or, with parent, of
// the sessions started from it in the same team) in the authorized teams
// and folds each session exactly, by team, organization and session.
func (k SpanSink) sessionRowsOf(ctx context.Context, teams, sessions []string, parent string) (map[[3]string]store.SessionRow, error) {
	args := []any{}
	where := `session_id != '' AND requests > 0`
	if parent != "" {
		where += ` AND (team_id, session_id) IN (SELECT DISTINCT team_id, session_id FROM ` + k.summaries() + ` WHERE parent_session_id = ? AND session_id != ?` + teamScope(teams, k.orgs, &args) + ` LIMIT ` + strconv.Itoa(maxChildScan) + `)`
		args = append([]any{parent, parent}, args...)
	} else {
		where += ` AND has(?, session_id)`
		args = append(args, sessions)
	}
	where += teamScope(teams, k.orgs, &args)
	rows, err := k.s.conn.Query(ctx, `SELECT toString(team_id), toString(organization_id), trace_id, first_at, last_at, requests, cost_state, cost_usd, input_tokens, output_tokens, session_id, end_user, parent_session_id, agent, end_user_erased
 FROM `+k.summaries()+` WHERE `+where+` ORDER BY written_at, first_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byKey := map[[3]string][]store.TraceSummaryDelta{}
	for rows.Next() {
		var d store.TraceSummaryDelta
		var requests uint32
		var erased uint8
		if err := rows.Scan(&d.TeamID, &d.OrganizationID, &d.TraceID, &d.FirstAt, &d.LastAt, &requests, &d.CostState, &d.CostUSD, &d.InputTokens, &d.OutputTokens, &d.SessionID, &d.EndUser, &d.ParentSessionID, &d.Agent, &erased); err != nil {
			return nil, err
		}
		d.Requests, d.EndUserErased = int(requests), erased == 1
		key := [3]string{d.TeamID, d.OrganizationID, d.SessionID}
		byKey[key] = append(byKey[key], d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := map[[3]string]store.SessionRow{}
	for key, list := range byKey {
		if r, ok := store.FoldSessionRows(list); ok {
			out[key] = r
		}
	}
	return out, nil
}

// SessionsByID reads one session in the reader's teams (one row per team
// and organization that holds the ID) or, with children, the sessions
// started from it, the most recent first.
func (k SpanSink) SessionsByID(ctx context.Context, teams []string, sessionID string, children bool) ([]store.SessionRow, error) {
	out := []store.SessionRow{}
	if teams != nil && len(teams) == 0 {
		return out, nil
	}
	var folded map[[3]string]store.SessionRow
	var err error
	if children {
		folded, err = k.sessionRowsOf(ctx, teams, nil, sessionID)
	} else {
		folded, err = k.sessionRowsOf(ctx, teams, []string{sessionID}, "")
	}
	if err != nil {
		return nil, err
	}
	for _, r := range folded {
		out = append(out, r)
	}
	sortSessions(out)
	if len(out) > store.MaxSessionChildren {
		out = out[:store.MaxSessionChildren]
	}
	return out, nil
}

func sortSessions(rows []store.SessionRow) {
	for i := 1; i < len(rows); i++ {
		for j := i; j > 0 && sessionBefore(rows[j], rows[j-1]); j-- {
			rows[j], rows[j-1] = rows[j-1], rows[j]
		}
	}
}

func sessionBefore(a, b store.SessionRow) bool {
	if !a.LastAt.Equal(b.LastAt) {
		return a.LastAt.After(b.LastAt)
	}
	if a.SessionID != b.SessionID {
		return a.SessionID < b.SessionID
	}
	return a.TeamID < b.TeamID
}

// SessionTotals counts the sessions of a query and sums their figures.
func (k SpanSink) SessionTotals(ctx context.Context, q store.TraceQuery) (store.ListTotals, error) {
	var out store.ListTotals
	if q.Teams != nil && len(q.Teams) == 0 {
		return out, nil
	}
	args := []any{}
	groups, err := k.sessionGroups(q, &args)
	if err != nil {
		return out, err
	}
	var rows, traces uint64
	var cost *string
	var tokens *int64
	if err := k.s.conn.QueryRow(ctx, `SELECT count(), sum(s_traces), `+chGroupCostState("s_cost_state")+`, if(countIf(s_cost_exact IS NOT NULL) > 0, toString(sum(s_cost_exact)), NULL), if(countIf(s_tokens IS NOT NULL) > 0, sum(s_tokens), NULL) FROM (`+groups+`)`, args...).
		Scan(&rows, &traces, &out.CostState, &cost, &tokens); err != nil {
		return out, err
	}
	out.Rows, out.Traces, out.CostUSD, out.Tokens = int64(min(rows, 1<<62)), int64(min(traces, 1<<62)), trimDecimal(cost), tokens // #nosec G115 -- bounded
	return out, nil
}

// userGroups groups the trace groups of the range by team and end user.
func (k SpanSink) userGroups(q store.TraceQuery, args *[]any) (string, error) {
	traces, err := k.traceGroups(store.TraceQuery{Scope: store.TraceScopeTraces, Teams: q.Teams, From: q.From, To: q.To}, args)
	if err != nil {
		return "", err
	}
	// An end user's sessions are the sessions they own (the session's
	// first-written end user) active in the range, per team and
	// organization, as on the database (gateway_session_org_summaries).
	*args = append(*args, q.From.UnixMicro(), q.To.UnixMicro())
	inRange := `(team_id, session_id) IN (SELECT team_id, session_id FROM ` + k.summaries() + ` WHERE session_id != '' AND last_at >= ` + chMicros + ` AND first_at < ` + chMicros + `)`
	scope := teamScope(q.Teams, k.orgs, args)
	*args = append(*args, q.From.UnixMicro(), q.To.UnixMicro())
	owned := `SELECT team_id AS o_team, s_end_user AS o_end_user, count() AS o_sessions FROM (
 SELECT team_id, organization_id, session_id, argMinIf(end_user, (written_at, first_at), end_user != '' OR end_user_erased = 1) AS s_end_user, min(first_at) AS s_f, max(last_at) AS s_l
 FROM ` + k.summaries() + ` WHERE session_id != '' AND requests > 0 AND ` + inRange + scope + ` GROUP BY team_id, organization_id, session_id)
 WHERE s_end_user != '' AND s_l >= ` + chMicros + ` AND s_f < ` + chMicros + ` GROUP BY team_id, s_end_user`
	d := chDialect(chUserColumns, args)
	d.TraceID, d.RequestID, d.TagNames = "", "t_end_user", ""
	q.Scope = store.TraceScopeUsers
	having, err := store.CompileTraceQuery(q, d)
	if err != nil {
		return "", err
	}
	if having == "" {
		having = "1"
	}
	return `SELECT team_id, t_end_user AS end_user, min(t_first) AS u_first, max(t_last) AS u_last, count() AS u_traces, any(o_sessions) AS u_sessions,
 sum(t_requests) AS u_requests, countIf(t_errors > 0) AS u_errors, ` + chGroupCostState("t_cost_state") + ` AS u_cost_state,
 if(countIf(t_cost_exact IS NOT NULL) > 0, sum(t_cost_exact), NULL) AS u_cost, if(countIf(t_input IS NOT NULL OR t_output IS NOT NULL) > 0, sum(ifNull(t_input, 0) + ifNull(t_output, 0)), NULL) AS u_tokens
 FROM (` + traces + `) AS tg LEFT JOIN (` + owned + `) AS os ON os.o_team = tg.team_id AND os.o_end_user = tg.t_end_user
 WHERE t_end_user != '' GROUP BY team_id, t_end_user HAVING ` + having, nil
}

// ListEndUsers pages through the end users of a query, the most recently
// seen first, as the database's ListEndUsers does.
func (k SpanSink) ListEndUsers(ctx context.Context, q store.TraceQuery) ([]store.EndUserRow, error) {
	out := []store.EndUserRow{}
	if q.Teams != nil && len(q.Teams) == 0 {
		return out, nil
	}
	args := []any{}
	groups, err := k.userGroups(q, &args)
	if err != nil {
		return nil, err
	}
	where := ""
	if c := q.After; c != nil {
		where = ` WHERE (u_last < ` + chMicros + ` OR (u_last = ` + chMicros + ` AND (end_user < ? OR (end_user = ? AND toString(team_id) < ?))))`
		args = append(args, c.At.UnixMicro(), c.At.UnixMicro(), c.ID, c.ID, c.Team)
	}
	args = append(args, store.ExplorerLimit(q.Limit))
	rows, err := k.s.conn.Query(ctx, `SELECT toString(team_id), end_user, u_first, u_last, u_traces, u_sessions, u_requests, u_errors, u_cost_state, if(u_cost IS NULL, NULL, toString(u_cost)), u_tokens FROM (`+groups+`)`+where+` ORDER BY u_last DESC, end_user DESC, team_id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r store.EndUserRow
		var traces, sessions, requests, errs uint64
		var first, last time.Time
		if err := rows.Scan(&r.TeamID, &r.EndUser, &first, &last, &traces, &sessions, &requests, &errs, &r.CostState, &r.CostUSD, &r.Tokens); err != nil {
			return nil, err
		}
		r.FirstAt, r.LastAt = first.UTC(), last.UTC()
		r.Traces, r.Sessions, r.Requests, r.Errors = int64(min(traces, 1<<62)), int64(min(sessions, 1<<62)), int64(min(requests, 1<<62)), int64(min(errs, 1<<62)) // #nosec G115 -- bounded
		r.CostUSD = trimDecimal(r.CostUSD)
		out = append(out, r)
	}
	return out, rows.Err()
}

// EndUserTotals counts the end users of a query and sums their figures.
func (k SpanSink) EndUserTotals(ctx context.Context, q store.TraceQuery) (store.ListTotals, error) {
	var out store.ListTotals
	if q.Teams != nil && len(q.Teams) == 0 {
		return out, nil
	}
	args := []any{}
	groups, err := k.userGroups(q, &args)
	if err != nil {
		return out, err
	}
	var rows, traces uint64
	var cost *string
	var tokens *int64
	if err := k.s.conn.QueryRow(ctx, `SELECT count(), sum(u_traces), `+chGroupCostState("u_cost_state")+`, if(countIf(u_cost IS NOT NULL) > 0, toString(sum(u_cost)), NULL), if(countIf(u_tokens IS NOT NULL) > 0, sum(u_tokens), NULL) FROM (`+groups+`)`, args...).
		Scan(&rows, &traces, &out.CostState, &cost, &tokens); err != nil {
		return out, err
	}
	out.Rows, out.Traces, out.CostUSD, out.Tokens = int64(min(rows, 1<<62)), int64(min(traces, 1<<62)), trimDecimal(cost), tokens // #nosec G115 -- bounded
	return out, nil
}

// trimDecimal drops the trailing zeros a Decimal128(18) sum prints, so a
// sum reads as the database's NUMERIC sum of the same values does.
func trimDecimal(v *string) *string {
	if v == nil || !strings.Contains(*v, ".") {
		return v
	}
	t := strings.TrimRight(strings.TrimRight(*v, "0"), ".")
	if t == "" || t == "-" {
		t = "0"
	}
	return &t
}

// SessionsOfEndUsers lists the sessions of the given end users (their
// first-written end user, as a session row shows it) in the reader's teams,
// as the database's SessionsOfEndUsers does.
func (k SpanSink) SessionsOfEndUsers(ctx context.Context, teams, users []string) ([]store.EndUserSession, error) {
	out := []store.EndUserSession{}
	if len(users) == 0 || teams != nil && len(teams) == 0 {
		return out, nil
	}
	args := []any{users}
	inner := `has(?, end_user)` + teamScope(teams, k.orgs, &args)
	outer := teamScope(teams, k.orgs, &args)
	args = append(args, users, store.MaxEndUserSessions)
	rows, err := k.s.conn.Query(ctx, `SELECT toString(team_id), s_end_user, session_id FROM (
 SELECT team_id, session_id, argMinIf(end_user, (written_at, first_at), end_user != '' OR end_user_erased = 1) AS s_end_user, max(last_at) AS s_last FROM `+k.summaries()+`
 WHERE session_id != '' AND requests > 0 AND (team_id, session_id) IN (SELECT team_id, session_id FROM `+k.summaries()+` WHERE `+inner+`)`+outer+`
 GROUP BY team_id, organization_id, session_id) WHERE has(?, s_end_user) ORDER BY s_last DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var e store.EndUserSession
		if err := rows.Scan(&e.TeamID, &e.EndUser, &e.SessionID); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// AgentFigures reads the agents of a range or the versions of one agent
// from the request spans, as the database's AgentFigures does.
func (k SpanSink) AgentFigures(ctx context.Context, q store.TraceQuery, agent string) ([]store.AgentFigure, error) {
	out := []store.AgentFigure{}
	if q.Teams != nil && len(q.Teams) == 0 {
		return out, nil
	}
	args := []any{q.From.UnixMicro(), q.To.UnixMicro()}
	where := `kind = 'request' AND started_at >= ` + chMicros + ` AND started_at < ` + chMicros + ` AND JSONExtractString(attributes, 'agent') != ''` + teamScope(q.Teams, k.orgs, &args)
	version := "''"
	if agent != "" {
		where += ` AND JSONExtractString(attributes, 'agent') = ?`
		args = append(args, agent)
		version = "JSONExtractString(attributes, 'agent_version')"
	}
	inner := `SELECT team_id, trace_id, JSONExtractString(attributes, 'agent') AS agent, ` + version + ` AS version, JSONExtractString(attributes, 'agent_version') AS v,
 status, duration_us, cost_state, cost_usd, input_tokens, output_tokens, started_at FROM ` + k.qualified() + ` WHERE ` + where
	base := slices.Clone(args)
	args = append(append(args, base...), base...)
	rows, err := k.s.conn.Query(ctx, `SELECT toString(r.team_id), r.agent, r.version, count(), countIf(r.status = 'error'), any(sp.spans), uniqExact(r.v), toInt64(quantileExactInclusive(0.95)(r.duration_us)),
 if(countIf(r.input_tokens IS NOT NULL OR r.output_tokens IS NOT NULL) = 0, NULL, toInt64(sum(ifNull(r.input_tokens, 0) + ifNull(r.output_tokens, 0)))),
 `+chGroupCostState("r.cost_state")+`, if(countIf(r.cost_usd IS NOT NULL) = 0, NULL, toString(sum(toDecimal128OrZero(ifNull(r.cost_usd, ''), 18)))), min(r.started_at), max(r.started_at)
 FROM (`+inner+`) r LEFT JOIN (
  SELECT a.team_id AS team_id, a.agent AS agent, a.version AS version, toInt64(sum(t.spans)) AS spans FROM (SELECT DISTINCT team_id, trace_id, agent, version FROM (`+inner+`)) a
  JOIN (SELECT team_id, trace_id, sum(spans) AS spans FROM `+k.summaries()+` WHERE (team_id, trace_id) IN (SELECT team_id, trace_id FROM (`+inner+`)) GROUP BY team_id, trace_id) t ON t.team_id = a.team_id AND t.trace_id = a.trace_id GROUP BY a.team_id, a.agent, a.version
 ) sp ON sp.team_id = r.team_id AND sp.agent = r.agent AND sp.version = r.version
 GROUP BY r.team_id, r.agent, r.version ORDER BY max(r.started_at) DESC LIMIT 500`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var f store.AgentFigure
		var n, errs, versions uint64
		var spans int64
		if err := rows.Scan(&f.TeamID, &f.Agent, &f.Version, &n, &errs, &spans, &versions, &f.P95US, &f.Tokens, &f.CostState, &f.CostUSD, &f.FirstAt, &f.LastAt); err != nil {
			return nil, err
		}
		f.Requests, f.Errors, f.Spans, f.Versions = int64(min(n, 1<<62)), int64(min(errs, 1<<62)), spans, int64(min(versions, 1<<62)) // #nosec G115 -- bounded
		f.CostUSD = trimDecimal(f.CostUSD)
		f.FirstAt, f.LastAt = f.FirstAt.UTC(), f.LastAt.UTC()
		out = append(out, f)
	}
	return out, rows.Err()
}

// AgentSeries counts the agents' requests per step of the range.
func (k SpanSink) AgentSeries(ctx context.Context, q store.TraceQuery, step time.Duration) ([]store.AgentBucket, error) {
	out := []store.AgentBucket{}
	if q.Teams != nil && len(q.Teams) == 0 {
		return out, nil
	}
	// Buckets from the range's start to the microsecond, as date_bin on
	// the database: the console's columns are from + k*step.
	micro := step.Microseconds()
	args := []any{q.From.UnixMicro(), micro, micro, q.From.UnixMicro(), q.From.UnixMicro(), q.To.UnixMicro()}
	where := `kind = 'request' AND started_at >= ` + chMicros + ` AND started_at < ` + chMicros + ` AND JSONExtractString(attributes, 'agent') != ''` + teamScope(q.Teams, k.orgs, &args)
	rows, err := k.s.conn.Query(ctx, `SELECT toString(team_id), JSONExtractString(attributes, 'agent') AS agent, fromUnixTimestamp64Micro(intDiv(toUnixTimestamp64Micro(started_at) - ?, ?) * ? + ?, 'UTC') AS b, count(), countIf(status = 'error')
 FROM `+k.qualified()+` WHERE `+where+` GROUP BY team_id, agent, b ORDER BY b`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b store.AgentBucket
		var n, errs uint64
		if err := rows.Scan(&b.TeamID, &b.Agent, &b.At, &n, &errs); err != nil {
			return nil, err
		}
		b.Requests, b.Errors, b.At = int64(min(n, 1<<62)), int64(min(errs, 1<<62)), b.At.UTC() // #nosec G115 -- bounded
		out = append(out, b)
	}
	return out, rows.Err()
}
