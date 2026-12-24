package store

import (
	"context"
	"fmt"
)

// LedgerCost is the cost of an experiment run or of one of its items, read
// from the ledger the gateway already writes: the usage events
// of the item's model call (its request_id) and of its judge calls
// (<request_id>.judge.<evaluator>.<attempt>, principal eval:<run>), with
// their valuations and charge lines. Nothing is stored for it.
//
// KnownUSD is the exact sum of the known amounts: the whole valuation of a
// known event, and the known charge lines of a partial or unknown one (an
// answered fallback whose earlier send has no price). State is "known"
// when every event is valued, "partial" when some amount is known and some
// is not, "unknown" when no amount is known. Unknown is never zero.
type LedgerCost struct {
	State            string `json:"state"`
	KnownUSD         string `json:"known_usd"`
	Requests         int    `json:"requests"`
	UnvaluedRequests int    `json:"unvalued_requests"`
}

func ledgerState(requests, unvalued, known int) string {
	switch {
	case unvalued == 0:
		return "known"
	case known > 0:
		return "partial"
	default:
		return "unknown"
	}
}

// Item calls are matched by exact request ID and team, and in a
// simulation run a conversation's calls by exactly <id>.a<turn> and
// <id>.u<turn> (only there, so an ordinary run's item "x.a1" never counts
// under item "x"); judge calls by the
// run's principal (indexed) and the item's request ID as an exact prefix
// (starts_with, independent of the database collation). An API run's
// items link the client's own requests, which have no gateway judges.
const evalLedgerCostQuery = `WITH it AS (
 SELECT i.run_id,i.item_id,i.request_id,r.team_id,(r.origin<>'api' AND COALESCE(r.metadata ? 'simulation',false)) AS simulation FROM gateway_eval_run_items i JOIN gateway_eval_runs r ON r.id=i.run_id
 WHERE i.run_id=ANY($1) AND COALESCE(i.request_id,'')<>''
), ev AS (
 SELECT it.run_id,it.item_id,e.id AS usage_id FROM it JOIN gateway_usage_events e ON e.request_id=it.request_id AND e.team=it.team_id
 UNION
 SELECT it.run_id,it.item_id,e.id FROM it JOIN gateway_usage_events e ON e.principal='eval:'||it.run_id AND e.team=it.team_id AND it.simulation AND starts_with(e.request_id,it.request_id||'.') AND substr(e.request_id,char_length(it.request_id)+2) ~ '^[au][0-9]+$'
 UNION
 SELECT it.run_id,it.item_id,e.id FROM it JOIN gateway_usage_events e ON e.principal='eval:'||it.run_id AND e.team=it.team_id AND starts_with(e.request_id,it.request_id||'.judge.')
), val AS (
 SELECT ev.run_id,ev.item_id,v.state,
  CASE WHEN v.state IN ('known','estimated') THEN v.amount_usd
   ELSE (SELECT sum(l.amount_usd) FROM gateway_usage_charge_lines l WHERE l.usage_id=ev.usage_id AND l.state IN ('known','estimated')) END AS known
 FROM ev LEFT JOIN gateway_usage_valuations v ON v.usage_id=ev.usage_id
)
SELECT run_id,COALESCE(item_id,''),GROUPING(item_id)=1,count(*),count(*) FILTER (WHERE state IS DISTINCT FROM 'known'),COALESCE(sum(known),0)::text,count(known)
FROM val GROUP BY GROUPING SETS ((run_id,item_id),(run_id))`

// EvalLedgerCosts returns the ledger cost of each run and of each of its
// items. A run or item with no request in the ledger is absent. The caller
// has already authorized the runs; only usage events of each run's own
// team are read.
func (s *Store) EvalLedgerCosts(ctx context.Context, runIDs []string) (map[string]LedgerCost, map[string]map[string]LedgerCost, error) {
	runs, items := map[string]LedgerCost{}, map[string]map[string]LedgerCost{}
	if len(runIDs) == 0 {
		return runs, items, nil
	}
	rows, err := s.pool.Query(ctx, evalLedgerCostQuery, runIDs)
	if err != nil {
		return nil, nil, fmt.Errorf("eval ledger costs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var runID, itemID, amount string
		var whole bool
		var requests, unvalued, known int
		if err := rows.Scan(&runID, &itemID, &whole, &requests, &unvalued, &amount, &known); err != nil {
			return nil, nil, fmt.Errorf("eval ledger costs: %w", err)
		}
		c := LedgerCost{State: ledgerState(requests, unvalued, known), KnownUSD: amount, Requests: requests, UnvaluedRequests: unvalued}
		if whole {
			runs[runID] = c
			continue
		}
		if items[runID] == nil {
			items[runID] = map[string]LedgerCost{}
		}
		items[runID][itemID] = c
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("eval ledger costs: %w", err)
	}
	return runs, items, nil
}
