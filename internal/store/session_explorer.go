package store

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/querylang"
)

// The session and end user pages (session_explorer and
// end_user_pages). A session is the stored summary of the traces that
// share a session ID in one team (gateway_session_summaries, written by the
// span writer); an end user is summed on read from the trace summaries of
// the time range, so erasing an end user (which clears end_user on every
// summary) removes the user from every list and page at once. Both reads
// apply the reader's teams and the current-organization rule in SQL before
// any bound, count or page, as the trace list does.

// migrateSessionExplorer (280) records the organization of a session
// summary (from its first trace), so the readers' organization rule applies
// to sessions as to traces and a team that moves never shows the new
// organization what it recorded under the former one, and adds the indexes
// the pages read: a session by its ID across teams, by its parent, by its
// end user and by its last activity, and a trace summary by its end user.
// The primary key is unchanged, so a replica of the previous release keeps
// writing session summaries during a rolling upgrade.
func migrateSessionExplorer(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=280)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_session_summaries ADD COLUMN IF NOT EXISTS organization_id TEXT NOT NULL DEFAULT '';
ALTER TABLE gateway_session_summaries ADD CONSTRAINT gateway_session_summaries_organization_id_len CHECK(char_length(organization_id)<=256) NOT VALID;
UPDATE gateway_session_summaries s SET organization_id=t.organization_id FROM gateway_trace_summaries t
 WHERE t.team_id=s.team_id AND t.trace_id=s.first_trace_id AND coalesce(t.organization_id,'')<>'';
CREATE INDEX gateway_session_summaries_session_idx ON gateway_session_summaries(session_id);
CREATE INDEX gateway_session_summaries_last_idx ON gateway_session_summaries USING brin(last_at);
CREATE INDEX gateway_session_summaries_parent_idx ON gateway_session_summaries(parent_session_id) WHERE parent_session_id IS NOT NULL;
CREATE INDEX gateway_session_summaries_end_user_idx ON gateway_session_summaries(end_user,team_id) WHERE end_user IS NOT NULL;
CREATE INDEX gateway_trace_summaries_end_user_idx ON gateway_trace_summaries(end_user,team_id,first_at) WHERE end_user IS NOT NULL;
INSERT INTO gateway_schema_migrations(version) VALUES(280)`)
	return e
}

// SessionSummaryTable holds the session summaries the gateway writes and
// reads since migration 281: one row per team, organization and session.
const SessionSummaryTable = "gateway_session_org_summaries"

// migrateSessionOrgSummaries (281) keys session summaries by team,
// organization and session, so a team that moves keeps each
// organization's part of a session apart, as the analytics store engine
// groups them. The summaries move to a new table with that key, filled from
// the old one; the old table, keyed by team and session, is no longer
// written by this release. During a rolling upgrade a replica of the
// previous release still writes the old table: a trigger on it mirrors each
// change into the new table (the difference between the old and the new
// row, for the organization the row names; a row the previous release
// restarted because the team moved goes whole to the new organization), so
// the new table stays exact whichever replica wrote the batch. Deletes are
// not mirrored: each table keeps its own retention, and the summary rebuild
// of the new table is this release's (a rebuild run on a replica of the
// previous release during the upgrade would be counted twice: run it after). Once every replica runs this release
// nothing writes the old table and the trigger does nothing; a later
// release drops both.
func migrateSessionOrgSummaries(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=281)`).Scan(&exists); e != nil || exists {
		return e
	}
	// The old table does not change while it is copied and its trigger
	// installed: a replica of the previous release waits for the migration.
	_, e := tx.Exec(ctx, `LOCK TABLE gateway_session_summaries IN SHARE ROW EXCLUSIVE MODE;
CREATE TABLE gateway_session_org_summaries(
 team_id TEXT NOT NULL,
 session_id TEXT NOT NULL,
 organization_id TEXT NOT NULL DEFAULT '' CHECK(char_length(organization_id)<=256),
 first_at TIMESTAMPTZ NOT NULL,
 last_at TIMESTAMPTZ NOT NULL,
 traces INT NOT NULL DEFAULT 0 CHECK(traces>=0),
 requests INT NOT NULL DEFAULT 0 CHECK(requests>=0),
 cost_state TEXT NOT NULL CHECK(cost_state IN('known','partial','unknown','none')),
 cost_usd NUMERIC CHECK(cost_usd>=0),
 tokens BIGINT,
 end_user TEXT, parent_session_id TEXT, first_trace_id TEXT,
 agents TEXT[] NOT NULL DEFAULT '{}',
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(session_id,team_id,organization_id));
CREATE INDEX gateway_session_org_summaries_first_idx ON gateway_session_org_summaries USING brin(first_at);
CREATE INDEX gateway_session_org_summaries_last_idx ON gateway_session_org_summaries USING brin(last_at);
CREATE INDEX gateway_session_org_summaries_parent_idx ON gateway_session_org_summaries(parent_session_id) WHERE parent_session_id IS NOT NULL;
CREATE INDEX gateway_session_org_summaries_end_user_idx ON gateway_session_org_summaries(end_user,team_id) WHERE end_user IS NOT NULL;
INSERT INTO gateway_session_org_summaries(team_id,session_id,organization_id,first_at,last_at,traces,requests,cost_state,cost_usd,tokens,end_user,parent_session_id,first_trace_id,agents)
 SELECT team_id,session_id,organization_id,first_at,last_at,traces,requests,cost_state,cost_usd,tokens,end_user,parent_session_id,first_trace_id,agents FROM gateway_session_summaries;
CREATE FUNCTION gateway_session_summaries_mirror() RETURNS trigger LANGUAGE plpgsql AS $f$
DECLARE dt INT; dr INT; dc NUMERIC; dk BIGINT;
BEGIN
 -- An erasure run by the previous release clears the label in both tables.
 IF TG_OP='UPDATE' AND OLD.end_user IS NOT NULL AND NEW.end_user IS NULL THEN
  UPDATE gateway_session_org_summaries SET end_user='' WHERE team_id=OLD.team_id AND end_user=OLD.end_user;
 END IF;
 IF TG_OP='UPDATE' AND NOT (OLD.organization_id<>'' AND NEW.organization_id<>'' AND OLD.organization_id<>NEW.organization_id) THEN
  dt:=NEW.traces-OLD.traces; dr:=NEW.requests-OLD.requests;
  dc:=CASE WHEN NEW.cost_usd IS NULL THEN NULL ELSE NEW.cost_usd-coalesce(OLD.cost_usd,0) END;
  dk:=CASE WHEN NEW.tokens IS NULL THEN NULL ELSE NEW.tokens-coalesce(OLD.tokens,0) END;
  IF dt=0 AND dr=0 AND coalesce(dc,0)=0 AND coalesce(dk,0)=0 THEN
   RETURN NULL;
  END IF;
 ELSE
  dt:=NEW.traces; dr:=NEW.requests; dc:=NEW.cost_usd; dk:=NEW.tokens;
 END IF;
 INSERT INTO gateway_session_org_summaries AS t(team_id,session_id,organization_id,first_at,last_at,traces,requests,cost_state,cost_usd,tokens,end_user,parent_session_id,first_trace_id,agents)
 VALUES(NEW.team_id,NEW.session_id,NEW.organization_id,NEW.first_at,NEW.last_at,greatest(dt,0),greatest(dr,0),NEW.cost_state,CASE WHEN dc IS NULL THEN NULL ELSE greatest(dc,0) END,dk,NEW.end_user,NEW.parent_session_id,NEW.first_trace_id,NEW.agents)
 ON CONFLICT(session_id,team_id,organization_id) DO UPDATE SET
  first_trace_id=CASE WHEN EXCLUDED.first_at<t.first_at THEN EXCLUDED.first_trace_id ELSE t.first_trace_id END,
  first_at=least(t.first_at,EXCLUDED.first_at),last_at=greatest(t.last_at,EXCLUDED.last_at),
  traces=greatest(t.traces+dt,0),requests=greatest(t.requests+dr,0),
  cost_state=CASE WHEN t.cost_state='none' THEN EXCLUDED.cost_state WHEN EXCLUDED.cost_state='none' THEN t.cost_state WHEN t.cost_state=EXCLUDED.cost_state AND t.cost_state IN('known','unknown') THEN t.cost_state ELSE 'partial' END,
  cost_usd=CASE WHEN dc IS NULL THEN t.cost_usd WHEN t.cost_usd IS NULL THEN greatest(dc,0) ELSE greatest(t.cost_usd+dc,0) END,
  tokens=CASE WHEN dk IS NULL THEN t.tokens WHEN t.tokens IS NULL THEN dk ELSE t.tokens+dk END,
  end_user=coalesce(t.end_user,EXCLUDED.end_user),parent_session_id=coalesce(t.parent_session_id,EXCLUDED.parent_session_id),
  agents=(SELECT coalesce(array_agg(a ORDER BY a),'{}') FROM (SELECT DISTINCT a FROM unnest(t.agents||EXCLUDED.agents) a ORDER BY a LIMIT 16) x),
  updated_at=clock_timestamp();
 RETURN NULL;
END $f$;
CREATE TRIGGER gateway_session_summaries_mirror AFTER INSERT OR UPDATE ON gateway_session_summaries FOR EACH ROW EXECUTE FUNCTION gateway_session_summaries_mirror();
INSERT INTO gateway_schema_migrations(version) VALUES(281)`)
	return e
}

// Scopes of the two pages.
const (
	TraceScopeSessions = querylang.ScopeSessions
	TraceScopeUsers    = querylang.ScopeUsers
)

// SessionRow is one team's summary of a session.
type SessionRow struct {
	TeamID          string    `json:"team_id"`
	SessionID       string    `json:"session_id"`
	FirstAt         time.Time `json:"first_at"`
	LastAt          time.Time `json:"last_at"`
	Traces          int       `json:"traces"`
	Requests        int       `json:"requests"`
	CostState       string    `json:"cost_state,omitempty"`
	CostUSD         *string   `json:"cost_usd,omitempty"`
	Tokens          *int64    `json:"tokens,omitempty"`
	EndUser         string    `json:"end_user,omitempty"`
	ParentSessionID string    `json:"parent_session_id,omitempty"`
	FirstTraceID    string    `json:"first_trace_id,omitempty"`
	Agents          []string  `json:"agents"`
	// OrganizationID is the organization the session's spans recorded:
	// a team that moved has one row per organization.
	OrganizationID string `json:"organization_id,omitempty"`
}

// EndUserRow is one team's end user over a time range.
type EndUserRow struct {
	TeamID    string    `json:"team_id"`
	EndUser   string    `json:"end_user"`
	FirstAt   time.Time `json:"first_at"`
	LastAt    time.Time `json:"last_at"`
	Traces    int64     `json:"traces"`
	Sessions  int64     `json:"sessions"`
	Requests  int64     `json:"requests"`
	Errors    int64     `json:"errors"`
	CostState string    `json:"cost_state,omitempty"`
	CostUSD   *string   `json:"cost_usd,omitempty"`
	Tokens    *int64    `json:"tokens,omitempty"`
}

// ListTotals counts every row of a query, for the footer of a list.
type ListTotals struct {
	Rows      int64   `json:"rows"`
	Traces    int64   `json:"traces"`
	CostState string  `json:"cost_state,omitempty"`
	CostUSD   *string `json:"cost_usd,omitempty"`
	Tokens    *int64  `json:"tokens,omitempty"`
}

// pgSessionColumns reads a session summary.
var pgSessionColumns = map[string]TraceColumn{
	"session":          {Expr: "session_id"},
	"end_user":         {Expr: "coalesce(end_user,'')"},
	"team":             {Expr: "team_id"},
	"agent":            {Expr: "agents", Array: true},
	"parent_session":   {Expr: "coalesce(parent_session_id,'')"},
	"duration":         {Expr: "(extract(epoch FROM last_at - first_at) * 1000000)"},
	"cost":             {Expr: "cost_usd"},
	"valuation":        {Expr: "cost_state"},
	"tokens.total":     {Expr: "tokens"},
	"session.traces":   {Expr: "traces"},
	"session.requests": {Expr: "requests"},
}

// pgCostStateOf folds the cost states of the rows of a group as the
// summaries merge them: rows with nothing priced say nothing, all known is
// known, all unknown is unknown, a mix is partial.
const pgCostStateOf = `(CASE WHEN count(*) FILTER (WHERE cost_state<>'none')=0 THEN 'none' WHEN count(*) FILTER (WHERE cost_state<>'none')=count(*) FILTER (WHERE cost_state='known') THEN 'known' WHEN count(*) FILTER (WHERE cost_state<>'none')=count(*) FILTER (WHERE cost_state IN('known','estimated')) THEN 'estimated' WHEN count(*) FILTER (WHERE cost_state<>'none')=count(*) FILTER (WHERE cost_state='unknown') THEN 'unknown' ELSE 'partial' END)`

// pgUserColumns reads an end user: the columns of the grouped rollup (g)
// and of the end user's sessions (s) in userGroups.
var pgUserColumns = map[string]TraceColumn{
	"end_user":      {Expr: "g.end_user"},
	"team":          {Expr: "g.team_id"},
	"cost":          {Expr: "g.cost_usd"},
	"valuation":     {Expr: "g.cost_state"},
	"tokens.total":  {Expr: "g.tokens"},
	"user.traces":   {Expr: "g.traces"},
	"user.sessions": {Expr: "coalesce(s.sessions,0)"},
	"user.requests": {Expr: "g.requests"},
	"user.errors":   {Expr: "g.errors"},
}

// pgSessionSetColumn and pgEndUserSetColumn are what a resolved evaluation
// term of the sessions and users scopes compares its per-team set with: the
// gateway resolves such a term to the (team, session) or (team, end user)
// pairs whose results match, and the set compiles against this column and
// team_id as a set of requests does.
const (
	pgSessionSetColumn = "session_id"
	pgEndUserSetColumn = "end_user"
)

// sessionDialect compiles a sessions query for this engine.
func sessionDialect(args *[]any) TraceDialect {
	d := pgDialect(pgSessionColumns, args)
	d.TraceID, d.RequestID, d.Team, d.TagNames = "", pgSessionSetColumn, "team_id", ""
	return d
}

func userDialect(args *[]any) TraceDialect {
	d := pgDialect(pgUserColumns, args)
	d.TraceID, d.RequestID, d.Team, d.TagNames = "", "g."+pgEndUserSetColumn, "g.team_id", ""
	return d
}

// sessionWhere is the window (a session active in it: its last activity at
// or after from, its start before to), the team scope and the terms.
func sessionWhere(q TraceQuery, args *[]any) (string, error) {
	d := sessionDialect(args)
	where := "last_at >= " + d.Arg(q.From) + " AND first_at < " + d.Arg(q.To)
	if q.Teams != nil {
		where += " AND " + teamRows("team_id", "organization_id", d.Arg(q.Teams))
	}
	q.Scope = TraceScopeSessions
	terms, err := CompileTraceQuery(q, d)
	if err != nil {
		return "", err
	}
	if terms != "" {
		where += " AND " + terms
	}
	return where, nil
}

const sessionColumns = `team_id,session_id,first_at,last_at,traces,requests,cost_state,cost_usd::text,tokens,coalesce(end_user,''),coalesce(parent_session_id,''),coalesce(first_trace_id,''),agents,organization_id`

func scanSessions(rows pgx.Rows) ([]SessionRow, error) {
	defer rows.Close()
	out := []SessionRow{}
	for rows.Next() {
		var r SessionRow
		if err := rows.Scan(&r.TeamID, &r.SessionID, &r.FirstAt, &r.LastAt, &r.Traces, &r.Requests, &r.CostState, &r.CostUSD, &r.Tokens, &r.EndUser, &r.ParentSessionID, &r.FirstTraceID, &r.Agents, &r.OrganizationID); err != nil {
			return nil, err
		}
		if r.Agents == nil {
			r.Agents = []string{}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListSessions pages through the sessions of a query, the most recently
// active first. It returns at most Limit rows; the caller asks for one more
// to know whether a page follows.
func (s *Store) ListSessions(ctx context.Context, q TraceQuery) ([]SessionRow, error) {
	if q.Teams != nil && len(q.Teams) == 0 {
		return []SessionRow{}, nil
	}
	args := []any{}
	where, err := sessionWhere(q, &args)
	if err != nil {
		return nil, err
	}
	if c := q.After; c != nil {
		session, org := SplitSessionCursor(c.ID)
		args = append(args, c.At, session, c.Team, org)
		where += fmt.Sprintf(" AND (last_at,session_id,team_id,organization_id) < ($%d::timestamptz,$%d,$%d,$%d)", len(args)-3, len(args)-2, len(args)-1, len(args))
	}
	rows, err := s.pool.Query(ctx, `SELECT `+sessionColumns+` FROM gateway_session_org_summaries WHERE `+where+fmt.Sprintf(` ORDER BY last_at DESC,session_id DESC,team_id DESC,organization_id DESC LIMIT %d`, ExplorerLimit(q.Limit)), args...)
	if err != nil {
		return nil, err
	}
	return scanSessions(rows)
}

// SessionTotals counts the sessions of a query and sums their traces, cost
// and tokens.
func (s *Store) SessionTotals(ctx context.Context, q TraceQuery) (ListTotals, error) {
	var out ListTotals
	if q.Teams != nil && len(q.Teams) == 0 {
		return out, nil
	}
	args := []any{}
	where, err := sessionWhere(q, &args)
	if err != nil {
		return out, err
	}
	err = s.pool.QueryRow(ctx, `SELECT count(*),coalesce(sum(traces),0),`+pgCostStateOf+`,sum(cost_usd)::text,sum(tokens)::bigint FROM gateway_session_org_summaries WHERE `+where, args...).
		Scan(&out.Rows, &out.Traces, &out.CostState, &out.CostUSD, &out.Tokens)
	return out, err
}

// MaxSessionChildren bounds the child sessions a session page lists.
const MaxSessionChildren = 200

// SessionsByID reads the summaries of one session in the reader's teams
// (one per team that holds the ID) or, with children, the sessions started
// from it (parent_session_id), the most recent first.
func (s *Store) SessionsByID(ctx context.Context, teams []string, sessionID string, children bool) ([]SessionRow, error) {
	if teams != nil && len(teams) == 0 {
		return []SessionRow{}, nil
	}
	args := []any{sessionID}
	where := "session_id=$1"
	if children {
		where = "parent_session_id=$1 AND session_id<>$1"
	}
	if teams != nil {
		args = append(args, teams)
		where += " AND " + teamRows("team_id", "organization_id", "$2")
	}
	rows, err := s.pool.Query(ctx, `SELECT `+sessionColumns+` FROM gateway_session_org_summaries WHERE `+where+fmt.Sprintf(` ORDER BY last_at DESC,session_id,team_id LIMIT %d`, MaxSessionChildren), args...)
	if err != nil {
		return nil, err
	}
	return scanSessions(rows)
}

// userGroups is the statement of the end users of a query:
// the whole hours of the range from the rollup, the partial hours at its
// two ends from the trace summaries (so the figures are the trace
// summaries' own), grouped by team and end user, with the end user's
// sessions active in the range, the terms applied; every part in the
// reader's teams.
func userGroups(q TraceQuery, args *[]any) (string, error) {
	d := userDialect(args)
	from, to := q.From.UTC(), q.To.UTC()
	whole := from.Truncate(time.Hour)
	if !whole.Equal(from) {
		whole = whole.Add(time.Hour)
	}
	end := to.Truncate(time.Hour)
	scope := func() string {
		if q.Teams == nil {
			return ""
		}
		return " AND " + teamRows("team_id", "organization_id", d.Arg(q.Teams))
	}
	var edges string
	rollup := ""
	if !whole.Before(end) {
		edges = "first_at >= " + d.Arg(from) + " AND first_at < " + d.Arg(to)
	} else {
		edges = "((first_at >= " + d.Arg(from) + " AND first_at < " + d.Arg(whole) + ") OR (first_at >= " + d.Arg(end) + " AND first_at < " + d.Arg(to) + "))"
		rollup = `SELECT team_id,end_user,traces,requests,errors,n_known,n_partial,n_unknown,priced,cost_usd,tokened,tokens,first_at,last_at FROM gateway_end_user_hours WHERE hour >= ` + d.Arg(whole) + ` AND hour < ` + d.Arg(end) + scope() + `
 UNION ALL `
	}
	edge := `SELECT team_id,end_user,1,requests,(errors>0)::int,(cost_state='known')::int,(cost_state='partial')::int,(cost_state='unknown')::int,(cost_usd IS NOT NULL)::int,coalesce(cost_usd,0),
 (input_tokens IS NOT NULL OR output_tokens IS NOT NULL)::int,coalesce(input_tokens,0)+coalesce(output_tokens,0),first_at,last_at
 FROM gateway_trace_summaries WHERE ` + edges + ` AND end_user IS NOT NULL AND end_user<>''` + scope()
	sessions := `SELECT team_id,end_user,count(*) AS sessions FROM gateway_session_org_summaries WHERE end_user IS NOT NULL AND last_at >= ` + d.Arg(from) + ` AND first_at < ` + d.Arg(to) + scope() + ` GROUP BY team_id,end_user`
	q.Scope = TraceScopeUsers
	terms, err := CompileTraceQuery(q, d)
	if err != nil {
		return "", err
	}
	if terms == "" {
		terms = sqlTrue
	}
	return `SELECT g.team_id,g.end_user,g.first_at,g.last_at,g.traces,coalesce(s.sessions,0)::bigint AS sessions,g.requests,g.errors,g.cost_state,g.cost_usd,g.tokens FROM (
 SELECT team_id,end_user,min(first_at) AS first_at,max(last_at) AS last_at,sum(traces)::bigint AS traces,sum(requests)::bigint AS requests,sum(errors)::bigint AS errors,
 (CASE WHEN sum(n_known+n_partial+n_unknown)=0 THEN 'none' WHEN sum(n_known)=sum(n_known+n_partial+n_unknown) THEN 'known' WHEN sum(n_unknown)=sum(n_known+n_partial+n_unknown) THEN 'unknown' ELSE 'partial' END) AS cost_state,
 (CASE WHEN sum(priced)=0 THEN NULL ELSE sum(cost_usd) END) AS cost_usd,(CASE WHEN sum(tokened)=0 THEN NULL ELSE sum(tokens) END)::bigint AS tokens
 FROM (` + rollup + edge + `) p(team_id,end_user,traces,requests,errors,n_known,n_partial,n_unknown,priced,cost_usd,tokened,tokens,first_at,last_at) GROUP BY team_id,end_user) g
 LEFT JOIN (` + sessions + `) s ON s.team_id=g.team_id AND s.end_user=g.end_user
 WHERE ` + terms, nil
}

// ListEndUsers pages through the end users of a query, the most recently
// seen first.
func (s *Store) ListEndUsers(ctx context.Context, q TraceQuery) ([]EndUserRow, error) {
	if q.Teams != nil && len(q.Teams) == 0 {
		return []EndUserRow{}, nil
	}
	args := []any{}
	groups, err := userGroups(q, &args)
	if err != nil {
		return nil, err
	}
	where := ""
	if c := q.After; c != nil {
		args = append(args, c.At, c.ID, c.Team)
		where = fmt.Sprintf(" WHERE (last_at,end_user,team_id) < ($%d::timestamptz,$%d,$%d)", len(args)-2, len(args)-1, len(args))
	}
	rows, err := s.pool.Query(ctx, `SELECT team_id,end_user,first_at,last_at,traces,sessions,requests,errors,cost_state,cost_usd::text,tokens FROM (`+groups+`) u`+where+fmt.Sprintf(` ORDER BY last_at DESC,end_user DESC,team_id DESC LIMIT %d`, ExplorerLimit(q.Limit)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EndUserRow{}
	for rows.Next() {
		var r EndUserRow
		if err := rows.Scan(&r.TeamID, &r.EndUser, &r.FirstAt, &r.LastAt, &r.Traces, &r.Sessions, &r.Requests, &r.Errors, &r.CostState, &r.CostUSD, &r.Tokens); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// EndUserTotals counts the end users of a query and sums their traces, cost
// and tokens.
func (s *Store) EndUserTotals(ctx context.Context, q TraceQuery) (ListTotals, error) {
	var out ListTotals
	if q.Teams != nil && len(q.Teams) == 0 {
		return out, nil
	}
	args := []any{}
	groups, err := userGroups(q, &args)
	if err != nil {
		return out, err
	}
	err = s.pool.QueryRow(ctx, `SELECT count(*),coalesce(sum(traces),0)::bigint,`+pgCostStateOf+`,sum(cost_usd)::text,sum(tokens)::bigint FROM (`+groups+`) u`, args...).
		Scan(&out.Rows, &out.Traces, &out.CostState, &out.CostUSD, &out.Tokens)
	return out, err
}

// CloseSession makes the waiting session-scope evaluator runs of a session
// due now: a client that knows the conversation ended need not
// wait for evaluation.session_idle. Only live runs still pending move, in
// the team's current organization; a later span of the session pushes them
// back by the idle window as before.
func (s *Store) CloseSession(ctx context.Context, team, sessionID string) (int64, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_eval_jobs SET next_at=now() WHERE evaluator_id IS NOT NULL AND team_id=$1 AND scope='session' AND session_id=$2 AND target=$2 AND status='pending' AND kind='live' AND next_at>now()`+inCurrentOrganization("organization_id"), team, sessionID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// FoldSessionRows folds the summary rows of one session in one team (the
// analytics store engine's batch rows, oldest write first) with the rules
// of the database's session upsert (sessionSummaryUpsert): only rows that
// carry a request count; traces count once; costs add exactly; the first
// end user, parent and earliest trace stay (a row an erasure rewrote keeps
// the session with no end user); at most 16 agents, sorted.
func FoldSessionRows(rows []TraceSummaryDelta) (SessionRow, bool) {
	var out SessionRow
	endUserSet := false
	seen := map[string]bool{}
	costs := []string{}
	out.CostState, out.Agents = "none", []string{}
	for _, r := range rows {
		if r.Requests == 0 || r.SessionID == "" {
			continue
		}
		if out.SessionID == "" {
			out.TeamID, out.SessionID, out.OrganizationID, out.FirstAt, out.LastAt, out.FirstTraceID = r.TeamID, r.SessionID, r.OrganizationID, r.FirstAt, r.LastAt, r.TraceID
		}
		if r.FirstAt.Before(out.FirstAt) {
			out.FirstAt, out.FirstTraceID = r.FirstAt, r.TraceID
		}
		if r.LastAt.After(out.LastAt) {
			out.LastAt = r.LastAt
		}
		if !seen[r.TraceID] {
			seen[r.TraceID] = true
			out.Traces++
		}
		out.Requests += r.Requests
		out.CostState = mergeCostState(out.CostState, r.CostState)
		if r.CostUSD != nil {
			costs = append(costs, *r.CostUSD)
		}
		out.Tokens = addInt(addInt(out.Tokens, r.InputTokens), r.OutputTokens)
		if !endUserSet && (r.EndUser != "" || r.EndUserErased) {
			out.EndUser, endUserSet = r.EndUser, true
		}
		if out.ParentSessionID == "" {
			out.ParentSessionID = r.ParentSessionID
		}
		if r.Agent != "" && !containsText(out.Agents, r.Agent) && len(out.Agents) < 16 {
			out.Agents = append(out.Agents, r.Agent)
		}
	}
	if out.SessionID == "" {
		return out, false
	}
	if len(costs) > 0 {
		v := addDecimals(costs)
		out.CostUSD = &v
	}
	sort.Strings(out.Agents)
	return out, true
}

// SessionCursorID is the ID part of a sessions list cursor: the session and
// its organization, as a page is ordered by both.
func SessionCursorID(session, organization string) string {
	return session + "\x1f" + organization
}

// SplitSessionCursor reads SessionCursorID's output.
func SplitSessionCursor(id string) (session, organization string) {
	session, organization, _ = strings.Cut(id, "\x1f")
	return session, organization
}

// EndUserSession is a session and the end user it belongs to (its
// first-written end user, as its row shows).
type EndUserSession struct {
	TeamID, EndUser, SessionID string
}

// MaxEndUserSessions bounds the sessions of end users a read resolves.
const MaxEndUserSessions = 2000

// SessionsOfEndUsers lists the sessions of the given end users in the
// reader's teams (their session results belong to them).
func (s *Store) SessionsOfEndUsers(ctx context.Context, teams, users []string) ([]EndUserSession, error) {
	out := []EndUserSession{}
	if len(users) == 0 || teams != nil && len(teams) == 0 {
		return out, nil
	}
	args := []any{users}
	where := "end_user=ANY($1::text[])"
	if teams != nil {
		args = append(args, teams)
		where += " AND " + teamRows("team_id", "organization_id", "$2")
	}
	rows, err := s.pool.Query(ctx, `SELECT team_id,end_user,session_id FROM gateway_session_org_summaries WHERE `+where+fmt.Sprintf(` ORDER BY last_at DESC LIMIT %d`, MaxEndUserSessions), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var e EndUserSession
		if err := rows.Scan(&e.TeamID, &e.EndUser, &e.SessionID); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
