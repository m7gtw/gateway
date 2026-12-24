package store

import (
	"context"
	"time"
)

// Evaluator health and cost (evaluation_tracing). Nothing is
// stored for either: the counts come from the evaluation results, the
// blocked state from the evaluator's auto-paused rules, and the cost from
// the ledger rows of its judge requests.

// EvaluatorResultCounts counts an evaluator's results by status in the
// recent window (the health window) and in the cost window.
type EvaluatorResultCounts struct {
	OK, Errors, Skipped                   int64
	WindowOK, WindowErrors, WindowSkipped int64
	LastAt                                *time.Time
}

// Add sums the counts of the other engine.
func (c EvaluatorResultCounts) Add(o EvaluatorResultCounts) EvaluatorResultCounts {
	c.OK, c.Errors, c.Skipped = c.OK+o.OK, c.Errors+o.Errors, c.Skipped+o.Skipped
	c.WindowOK, c.WindowErrors, c.WindowSkipped = c.WindowOK+o.WindowOK, c.WindowErrors+o.WindowErrors, c.WindowSkipped+o.WindowSkipped
	if o.LastAt != nil && (c.LastAt == nil || o.LastAt.After(*c.LastAt)) {
		c.LastAt = o.LastAt
	}
	return c
}

// EvaluatorResultCounts counts the valid results of the given evaluators
// written since `since` (and, within them, since `window`), in the
// reader's teams. A result is dated by its last write, so a retried
// judgement counts once, as what it ended as.
func (s *Store) EvaluatorResultCounts(ctx context.Context, all bool, teams, ids []string, since, window time.Time) (map[string]EvaluatorResultCounts, error) {
	out := map[string]EvaluatorResultCounts{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT evaluator_id,
 count(*) FILTER (WHERE status='ok'),count(*) FILTER (WHERE status='error'),count(*) FILTER (WHERE status='skipped'),
 count(*) FILTER (WHERE status='ok' AND at>=$5),count(*) FILTER (WHERE status='error' AND at>=$5),count(*) FILTER (WHERE status='skipped' AND at>=$5),max(at)
 FROM (SELECT evaluator_id,status,COALESCE(updated_at,created_at) AS at FROM gateway_eval_scores WHERE $1::bool IS NOT NULL AND evaluator_id=ANY($4) AND valid AND scope IS NOT NULL AND `+evalTeamRows("")+`) r
 WHERE at>=$6 GROUP BY evaluator_id`, true, all, teamsArg(teams), ids, window, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var c EvaluatorResultCounts
		if err := rows.Scan(&id, &c.OK, &c.Errors, &c.Skipped, &c.WindowOK, &c.WindowErrors, &c.WindowSkipped, &c.LastAt); err != nil {
			return nil, err
		}
		out[id] = c
	}
	return out, rows.Err()
}

// EvaluatorLedgerCosts reads what each evaluator's judge requests cost
// since `since`, from the ledger: the usage events of its live runs
// (principal eval:evaluator:<id>) and of its experiment judges (principal eval:<run>, request ID
// ….judge.<evaluator>.<attempt>, the request ID's end, and not an item's
// own call: a dataset item ID may contain ".judge.", so a row stamped
// experiment, or whose request ID is an item's own call, is never a
// judge's), always within the evaluator's own team.
// Only identifiers the gateway minted for its own calls are matched. An
// evaluator with no judge request in the window is absent.
func (s *Store) EvaluatorLedgerCosts(ctx context.Context, ids []string, since time.Time) (map[string]JudgeRunCost, error) {
	out := map[string]JudgeRunCost{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `WITH evs AS (
 SELECT id,team_id FROM gateway_eval_evaluators WHERE id=ANY($1)
), src AS (
 SELECT evs.id AS evaluator_id,e.id AS usage_id,e.input_tokens,e.output_tokens FROM evs
  JOIN gateway_usage_events e ON e.principal='eval:evaluator:'||evs.id AND e.occurred_at>=$2 AND e.team=evs.team_id AND starts_with(e.request_id,'evaluator.'||evs.id||'.v')
 UNION
 SELECT evs.id,e.id,e.input_tokens,e.output_tokens FROM evs
  JOIN gateway_eval_runs r ON r.team_id=evs.team_id AND r.created_at>=$2-interval '30 days'
  JOIN gateway_usage_events e ON e.principal='eval:'||r.id AND e.occurred_at>=$2 AND e.team=evs.team_id AND starts_with(e.request_id,'eval.'||r.id||'.') AND e.request_id ~ ('\.judge\.'||evs.id||'(\.r[0-9a-f]{12})?\.[0-9]+$') AND e.origin IS DISTINCT FROM 'experiment'
   AND NOT EXISTS (SELECT 1 FROM gateway_eval_run_items i WHERE i.run_id=r.id AND i.item_id=substr(e.request_id,length('eval.'||r.id||'.')+1))
), val AS (
 SELECT src.evaluator_id,src.input_tokens,src.output_tokens,v.state,
  CASE WHEN v.state IN ('known','estimated') THEN v.amount_usd
   ELSE (SELECT sum(l.amount_usd) FROM gateway_usage_charge_lines l WHERE l.usage_id=src.usage_id AND l.state IN ('known','estimated')) END AS known
 FROM src LEFT JOIN gateway_usage_valuations v ON v.usage_id=src.usage_id
)
SELECT evaluator_id,count(*),count(*) FILTER (WHERE state IS DISTINCT FROM 'known'),COALESCE(sum(known),0)::text,count(known),sum(input_tokens)::bigint,sum(output_tokens)::bigint FROM val GROUP BY evaluator_id`, ids, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var c JudgeRunCost
		var known int
		if err := rows.Scan(&id, &c.Requests, &c.UnvaluedRequests, &c.KnownUSD, &known, &c.InputTokens, &c.OutputTokens); err != nil {
			return nil, err
		}
		c.State = ledgerState(c.Requests, c.UnvaluedRequests, known)
		out[id] = c
	}
	return out, rows.Err()
}
