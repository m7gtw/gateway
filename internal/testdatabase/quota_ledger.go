package testdatabase

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
)

// The quota ledger is conserved. Every counter holds exactly what its
// reservations account for: the reserved amount while a reservation is open
// or unknown (unknown is held, never zero), the measured amount once it is
// settled (tokens for a token dimension, money for a budget, parts
// included), the provider's attested charge when one was reconciled, and
// nothing once it is released. The store's tests and the gateway's both
// check it, from the same query.

// quotaLedgerDriftSQL lists every counter whose used amount differs from
// what the reservations charging it account for, and every amount the
// reservations account for with no counter. A reservation released by hand
// accounts for nothing, but a provider charge that arrives for it later
// goes back into the windows the release gave back
// (gateway_quota_release_charges): those amounts count too.
const quotaLedgerDriftSQL = `WITH parts AS (
  SELECT id,coalesce((SELECT sum((p->>'input_tokens')::bigint+(p->>'output_tokens')::bigint) FROM jsonb_array_elements(body->'model_parts') p),0) AS tokens
  FROM gateway_quota_measurements
), owed AS (
  SELECT ch->>'subject' AS subject,ch->>'subject_id' AS subject_id,ch->>'dimension' AS dimension,(ch->>'window')::timestamptz AS window_start,
    sum(CASE
      WHEN r.state IN('reserved','unknown') AND ch->>'dimension' NOT IN('tokens','tokens_day') AND cr.amount_units IS NOT NULL THEN cr.amount_units
      WHEN r.state IN('reserved','unknown') THEN (ch->>'reserved')::bigint
      WHEN r.state='settled' AND ch->>'dimension' IN('tokens','tokens_day') THEN r.input_tokens+r.output_tokens+coalesce(p.tokens,0)
      WHEN r.state='settled' THEN r.actual_units
      ELSE 0 END)::bigint AS owed
  FROM gateway_quota_reservations r CROSS JOIN LATERAL jsonb_array_elements(r.charges) ch
  LEFT JOIN gateway_quota_charge_reconciliation cr ON cr.reservation_id=r.id
  LEFT JOIN parts p ON p.id=r.id
  GROUP BY 1,2,3,4
), reapplied AS (
  SELECT w->>'subject' AS subject,w->>'subject_id' AS subject_id,w->>'dimension' AS dimension,(w->>'window_start')::timestamptz AS window_start,sum((w->>'applied')::bigint)::bigint AS owed
  FROM gateway_quota_release_charges rc CROSS JOIN LATERAL jsonb_array_elements(rc.windows) w
  GROUP BY 1,2,3,4
), ledger AS (
  SELECT subject,subject_id,dimension,window_start,sum(owed)::bigint AS owed FROM (SELECT * FROM owed UNION ALL SELECT * FROM reapplied) a GROUP BY 1,2,3,4
)
SELECT coalesce(c.subject,o.subject),coalesce(c.subject_id,o.subject_id),coalesce(c.dimension,o.dimension),coalesce(c.used,0),coalesce(o.owed,0)
FROM gateway_quota_counters c FULL JOIN ledger o ON o.subject=c.subject AND o.subject_id=c.subject_id AND o.dimension=c.dimension AND o.window_start=c.window_start
WHERE coalesce(c.used,0)<>coalesce(o.owed,0)`

// Querier is a pool or a connection of a test's own database.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// QuotaLedgerDrift is every counter the ledger does not account for.
func QuotaLedgerDrift(t testing.TB, q Querier) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), quotaLedgerDriftSQL)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var subject, id, dimension string
		var used, owed int64
		if err = rows.Scan(&subject, &id, &dimension, &used, &owed); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s/%s/%s used %d, ledger %d", subject, id, dimension, used, owed))
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
