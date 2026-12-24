package store

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// Wasted spend and failure insights (failure_insights). Both are
// queries over what the gateway already records, never an inference: the
// wasted spend reads the valuation ledger and its charge lines, the
// failures read the stored spans. Every read is the reader's: the team
// scope and its current-organization rule apply in the statement.

// WastedSpendGroup is one line of the wasted spend: a kind, its keys, the
// known amount, how many items had no known amount (unknown is never
// zero), and up to five traces as evidence.
type WastedSpendGroup struct {
	Kind     string   `json:"kind"`
	Provider string   `json:"provider,omitempty"`
	Model    string   `json:"model,omitempty"`
	Outcome  string   `json:"outcome,omitempty"`
	Reason   string   `json:"reason,omitempty"`
	Status   *int     `json:"status,omitempty"`
	Items    int64    `json:"items"`
	KnownUSD string   `json:"known_usd"`
	Unknown  int64    `json:"unknown"`
	Traces   []string `json:"evidence_traces"`
}

// Wasted spend kinds.
const (
	// WastedRetries are the earlier sends of a retried or fallen-back
	// request: each non-final charge line.
	WastedRetries = "retried_sends"
	// WastedFailed are the final sends of requests that ended in an error
	// status (an answer blocked after a billed generation included).
	WastedFailed = "failed_requests"
	// WastedLowQuality are the final sends of requests that answered but
	// failed an evaluation.
	WastedLowQuality = "failed_evaluations"
)

// MaxWastedSpendGroups bounds each kind's groups.
const MaxWastedSpendGroups = 200

// insightTx opens a read-only snapshot with a statement timeout.
func (s *Store) insightTx(ctx context.Context, timeout time.Duration) (pgx.Tx, context.CancelFunc, error) {
	timeout = queryTimeout(ctx, timeout, insightQueryFallback)
	ctx, cancel := context.WithTimeout(ctx, timeout+serverCancelGrace)
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		cancel()
		return nil, nil, err
	}
	if _, err = tx.Exec(ctx, "SELECT set_config('statement_timeout', $1, true)", strconv.FormatInt(timeout.Milliseconds(), 10)); err != nil {
		_ = tx.Rollback(ctx)
		cancel()
		return nil, nil, err
	}
	return tx, func() { _ = tx.Rollback(context.WithoutCancel(ctx)); cancel() }, nil
}

// WastedSpend reads the wasted spend of [from, to) for the reader's teams
// (nil: every team), by kind and group. The three kinds never count one
// amount twice: retried sends are non-final lines, the other two final
// sends, of requests that failed and of requests that answered.
// FailedResult is one failing evaluation of a request kept in another
// engine (the analytics store): its team, request and evaluation name.
type FailedResult struct{ Team, RequestID, Name string }

// MaxFailedResults bounds the failing results one wasted-spend read takes
// from another engine.
const MaxFailedResults = 5000

func (s *Store) WastedSpend(ctx context.Context, from, to time.Time, teams []string, timeout time.Duration, elsewhere ...FailedResult) ([]WastedSpendGroup, error) {
	var et, er, en []string
	for _, f := range elsewhere {
		et, er, en = append(et, f.Team), append(er, f.RequestID), append(en, f.Name)
	}
	tx, done, err := s.insightTx(ctx, timeout)
	if err != nil {
		return nil, err
	}
	defer done()
	scope := teamScopeRows("e.team", "e.organization_id", "$3")
	limit := strconv.Itoa(MaxWastedSpendGroups)
	// The final send's own amount: its final charge line when the request
	// had several sends, else the request's valuation.
	final := `CASE WHEN EXISTS(SELECT 1 FROM gateway_usage_charge_lines l WHERE l.usage_id=e.id)
   THEN (SELECT CASE WHEN l.state IN ('known','estimated') THEN l.amount_usd END FROM gateway_usage_charge_lines l WHERE l.usage_id=e.id AND l.final ORDER BY l.attempt DESC LIMIT 1)
   ELSE (SELECT CASE WHEN v.state IN ('known','estimated') THEN v.amount_usd END FROM gateway_usage_valuations v WHERE v.usage_id=e.id) END`
	queries := []struct {
		kind, sql string
	}{
		{WastedRetries, `SELECT l.provider,l.model,l.outcome,coalesce(l.reason,''),l.status,count(*),trim_scale(coalesce(sum(l.amount_usd) FILTER (WHERE l.state IN ('known','estimated')),0))::text,count(*) FILTER (WHERE l.state NOT IN ('known','estimated') OR l.amount_usd IS NULL),
 (array_agg(DISTINCT e.trace_id))[1:5]
 FROM gateway_usage_events e JOIN gateway_usage_charge_lines l ON l.usage_id=e.id
 WHERE e.occurred_at >= $1 AND e.occurred_at < $2 AND NOT l.final AND ` + scope + `
 GROUP BY 1,2,3,4,5 ORDER BY 7::numeric DESC, 6 DESC LIMIT ` + limit},
		{WastedFailed, `SELECT e.provider,e.model,coalesce(e.error_code,''),coalesce(e.guardrail_blocked,''),e.status,count(*),trim_scale(coalesce(sum(f.amount),0))::text,count(*) FILTER (WHERE f.amount IS NULL),
 (array_agg(DISTINCT e.trace_id))[1:5]
 FROM gateway_usage_events e CROSS JOIN LATERAL (SELECT ` + final + ` AS amount) f
 WHERE e.occurred_at >= $1 AND e.occurred_at < $2 AND e.status >= 400 AND ` + scope + `
 GROUP BY 1,2,3,4,5 ORDER BY 7::numeric DESC, 6 DESC LIMIT ` + limit},
		{WastedLowQuality, `SELECT e.provider,e.model,'',x.name,NULL::int,count(*),trim_scale(coalesce(sum(f.amount),0))::text,count(*) FILTER (WHERE f.amount IS NULL),
 (array_agg(DISTINCT e.trace_id))[1:5]
 FROM gateway_usage_events e
 CROSS JOIN LATERAL (SELECT min(z.name) AS name FROM (SELECT r.name FROM gateway_eval_scores r WHERE r.request_id=e.request_id AND r.team_id=e.team AND r.valid AND r.status='ok' AND r.assessment='fail' AND r.origin IS DISTINCT FROM 'experiment' AND r.run_id IS NULL
  UNION ALL SELECT k.name FROM unnest($4::text[],$5::text[],$6::text[]) AS k(team,rid,name) WHERE k.team=e.team AND k.rid=e.request_id) z) x
 CROSS JOIN LATERAL (SELECT ` + final + ` AS amount) f
 WHERE e.occurred_at >= $1 AND e.occurred_at < $2 AND e.status < 400 AND x.name IS NOT NULL AND ` + scope + `
 GROUP BY 1,2,3,4,5 ORDER BY 7::numeric DESC, 6 DESC LIMIT ` + limit},
	}
	out := []WastedSpendGroup{}
	for _, q := range queries {
		args := []any{from, to, readerTeams(teams)}
		if q.kind == WastedLowQuality {
			args = append(args, et, er, en)
		}
		rows, err := tx.Query(ctx, q.sql, args...)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", q.kind, err)
		}
		for rows.Next() {
			g := WastedSpendGroup{Kind: q.kind}
			var a, b string
			if err := rows.Scan(&g.Provider, &g.Model, &a, &b, &g.Status, &g.Items, &g.KnownUSD, &g.Unknown, &g.Traces); err != nil {
				rows.Close()
				return nil, err
			}
			switch q.kind {
			case WastedRetries:
				g.Outcome, g.Reason = a, b
			case WastedFailed:
				// The gateway's problem code, or the guardrail that blocked.
				g.Reason = a
				if b != "" {
					g.Reason = "guardrail_blocked:" + b
				}
			default:
				g.Reason = b
			}
			if g.Traces == nil {
				g.Traces = []string{}
			}
			out = append(out, g)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// FailureCell is one failure group read from the spans: a failed provider
// send (by provider, provider model, alias, outcome and HTTP status), a
// failed tool call (by server and tool) or a request the gateway answered
// with an error of its own (by error code and status), with its count,
// distinct traces, first and last time seen and up to five traces.
type FailureCell struct {
	Kind      string    `json:"kind"`
	Team      string    `json:"team_id"`
	Provider  string    `json:"provider,omitempty"`
	Model     string    `json:"model,omitempty"`
	Target    string    `json:"provider_model,omitempty"`
	Outcome   string    `json:"outcome,omitempty"`
	Status    int       `json:"status,omitempty"`
	ErrorCode string    `json:"error_code,omitempty"`
	Server    string    `json:"server,omitempty"`
	Tool      string    `json:"tool,omitempty"`
	Count     int64     `json:"count"`
	Traces    int64     `json:"traces"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
	Examples  []string  `json:"evidence_traces"`
}

// Failure kinds.
const (
	FailureProviderSend = "provider_send"
	FailureToolCall     = "tool_call"
	FailureRequest      = "gateway_error"
)

// MaxFailureCells bounds one failure read.
const MaxFailureCells = 500

// FailureCells reads the failure groups of a spans query (the reader's
// scope and range are the query's).
func (s *Store) FailureCells(ctx context.Context, q TraceQuery) ([]FailureCell, error) {
	out := []FailureCell{}
	if q.Teams != nil && len(q.Teams) == 0 || q.TraceIDs != nil && len(q.TraceIDs) == 0 {
		return out, nil
	}
	q.Scope = TraceScopeSpans
	args := []any{}
	where, err := pgTraceWhere(q, "started_at", pgSpanColumns, &args)
	if err != nil {
		return nil, err
	}
	// The probe for a failed send under a request reads the same team and
	// trace in the range with a margin (sends start within the request),
	// on either engine, whatever the query says.
	args = append(args, q.From.Add(-time.Hour), q.To.Add(time.Hour))
	lo, hi := "$"+strconv.Itoa(len(args)-1), "$"+strconv.Itoa(len(args))
	// A request span that failed with no failed send under it is the
	// gateway's own refusal or failure (a guardrail, a quota, a timeout);
	// one whose sends failed is counted by its sends.
	sql := `SELECT k,team_id,p,m,t,o,st,ec,srv,tool,count(*),count(DISTINCT trace_id),min(started_at),max(started_at),(array_agg(DISTINCT trace_id))[1:5] FROM (
 SELECT CASE WHEN kind='provider_attempt' THEN 'provider_send' WHEN kind='tool' THEN 'tool_call' ELSE 'gateway_error' END AS k,team_id,trace_id,started_at,
  CASE WHEN kind='provider_attempt' THEN coalesce(provider,'') ELSE '' END AS p,
  CASE WHEN kind IN ('provider_attempt','request') THEN coalesce(model,'') ELSE '' END AS m,
  CASE WHEN kind='provider_attempt' THEN coalesce(provider_model,'') ELSE '' END AS t,
  CASE WHEN kind='provider_attempt' THEN coalesce(attributes->>'outcome','') ELSE '' END AS o,
  CASE WHEN kind IN ('provider_attempt','request') THEN coalesce(http_status,0) ELSE 0 END AS st,
  CASE WHEN kind='request' THEN coalesce(error_code,'') ELSE '' END AS ec,
  CASE WHEN kind='tool' THEN coalesce(attributes->>'server','') ELSE '' END AS srv,
  CASE WHEN kind='tool' THEN name ELSE '' END AS tool
 FROM gateway_spans s0 WHERE status='error' AND (kind IN ('provider_attempt','tool') OR (kind='request' AND NOT EXISTS (SELECT 1 FROM gateway_spans a WHERE a.trace_id=s0.trace_id AND a.team_id=s0.team_id AND a.parent_span_id=s0.span_id AND a.kind='provider_attempt' AND a.status='error' AND a.started_at >= ` + lo + ` AND a.started_at < ` + hi + `))) AND ` + where + `
) f GROUP BY 1,2,3,4,5,6,7,8,9,10 ORDER BY 11 DESC,1,2,3,4,5,6,7,8,9,10 LIMIT ` + strconv.Itoa(MaxFailureCells+1)
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c FailureCell
		if err := rows.Scan(&c.Kind, &c.Team, &c.Provider, &c.Model, &c.Target, &c.Outcome, &c.Status, &c.ErrorCode, &c.Server, &c.Tool, &c.Count, &c.Traces, &c.FirstSeen, &c.LastSeen, &c.Examples); err != nil {
			return nil, err
		}
		c.FirstSeen, c.LastSeen = c.FirstSeen.UTC(), c.LastSeen.UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}
