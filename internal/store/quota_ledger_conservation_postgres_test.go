package store

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// The quota ledger is conserved. Every counter holds exactly what its
// reservations account for: the reserved amount while a reservation is open
// or unknown (unknown is held, never zero), the measured amount once it is
// settled (tokens for a token dimension, money for a budget, parts
// included), the provider's attested charge when one was reconciled, and
// nothing once it is released. Before this test each test checked the counters
// of its own scenario; nothing recomputed them from the ledger.

// quotaLedgerDriftSQL lists every counter whose used amount differs from
// what the reservations charging it account for, and every amount the
// reservations account for with no counter.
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
)
SELECT coalesce(c.subject,o.subject),coalesce(c.subject_id,o.subject_id),coalesce(c.dimension,o.dimension),coalesce(c.used,0),coalesce(o.owed,0)
FROM gateway_quota_counters c FULL JOIN owed o ON o.subject=c.subject AND o.subject_id=c.subject_id AND o.dimension=c.dimension AND o.window_start=c.window_start
WHERE coalesce(c.used,0)<>coalesce(o.owed,0)`

// quotaLedgerDrift is every counter the ledger does not account for.
func quotaLedgerDrift(t *testing.T, s *Store) []string {
	t.Helper()
	rows, err := s.pool.Query(t.Context(), quotaLedgerDriftSQL)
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

func assertQuotaLedgerConserved(t *testing.T, s *Store, step string) {
	t.Helper()
	if drift := quotaLedgerDrift(t, s); len(drift) > 0 {
		t.Fatalf("after %s the counters drifted from the ledger:\n%s", step, strings.Join(drift, "\n"))
	}
}

// conservationQuota charges every admission to a team day budget, a team
// token ceiling and a key month budget, at $1 input and $2 output per
// million tokens.
func conservationQuota() config.QuotaConfig {
	return config.QuotaConfig{
		Policies: []config.QuotaPolicy{
			{ID: "team_day", Subject: "team", SubjectID: "acme", BudgetUSD: "1000", BudgetPeriod: "day", TPM: 100_000_000},
			{ID: "key_month", Subject: "key", SubjectID: "k_one", BudgetUSD: "1000", BudgetPeriod: "month"},
		},
		Rates: []config.QuotaRate{{ProviderID: "provider", Model: "upstream", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "2", Revision: "conservation"}},
	}
}

// TestQuotaLedgerConservedUnderRandomOperationsPostgres runs seeded random
// sequences of what the gateway does to reservations (admit, measure and
// settle, settle unknown, release unsent, repeat a settlement, repeat it
// with other counts, settle one reservation from several goroutines at
// once, reconcile an unknown one from its measurement) and checks after
// every step that the counters are what the ledger accounts for, and that a
// settled reservation is charged its measured cost.
func TestQuotaLedgerConservedUnderRandomOperationsPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	q := conservationQuota()
	if err := config.ValidateQuotaConfig(q); err != nil {
		t.Fatal(err)
	}
	type open struct {
		id       string
		measured *config.QuotaTokens
	}
	var reserved, unknown []open
	var settled []struct {
		id     string
		tokens config.QuotaTokens
	}
	reconciles := 0
	pick := func(r *rand.Rand, list *[]open) open {
		i := r.IntN(len(*list))
		o := (*list)[i]
		*list = append((*list)[:i], (*list)[i+1:]...)
		return o
	}
	measure := func(r *rand.Rand) config.QuotaTokens {
		return config.QuotaTokens{Input: r.Int64N(60_000) + 1, Output: r.Int64N(6_000)}
	}
	cost := func(tokens config.QuotaTokens) int64 {
		units, err := config.QuotaMeasuredCost(q.Rates[0], tokens, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		return units
	}
	stateOf := func(id string) (string, *int64) {
		var state string
		var actual *int64
		if err := s.pool.QueryRow(ctx, `SELECT state,actual_units FROM gateway_quota_reservations WHERE id=$1`, id).Scan(&state, &actual); err != nil {
			t.Fatal(err)
		}
		return state, actual
	}
	for seed := uint64(1); seed <= 3; seed++ {
		r := rand.New(rand.NewPCG(seed, 276))
		for step := 0; step < 60; step++ {
			op := r.IntN(8)
			if len(reserved) == 0 || op == 0 {
				a := hierarchyAdmission("k_one", "acme")
				a.HierarchicalQuotasEnabled = false
				a.InputTokens, a.OutputTokens = r.Int64N(80_000)+1, r.Int64N(8_000)+1
				res, err := s.ReserveQuota(ctx, q, a)
				if err != nil {
					t.Fatal(err)
				}
				reserved = append(reserved, open{id: res.ID})
				assertQuotaLedgerConserved(t, s, fmt.Sprintf("seed %d step %d: admit", seed, step))
				continue
			}
			name := ""
			switch op {
			case 1, 2: // measured and settled
				o := pick(r, &reserved)
				tokens := measure(r)
				if err := s.RecordQuotaTokenMeasurement(ctx, o.id, tokens, "", nil); err != nil {
					t.Fatal(err)
				}
				if err := s.SettleQuotaTokens(ctx, o.id, &tokens, true, false); err != nil {
					t.Fatal(err)
				}
				settled = append(settled, struct {
					id     string
					tokens config.QuotaTokens
				}{o.id, tokens})
				name = "settle"
			case 3: // unknown, with or without a measurement
				o := pick(r, &reserved)
				tokens := measure(r)
				if r.IntN(2) == 0 {
					if err := s.RecordQuotaTokenMeasurement(ctx, o.id, tokens, "", nil); err != nil {
						t.Fatal(err)
					}
					o.measured = &tokens
				}
				if err := s.SettleQuotaTokens(ctx, o.id, &tokens, false, false); err != nil {
					t.Fatal(err)
				}
				if state, actual := stateOf(o.id); state != "unknown" || actual != nil {
					t.Fatalf("unknown settlement: %s %v", state, actual)
				}
				unknown = append(unknown, o)
				name = "settle unknown"
			case 4: // never sent: released
				o := pick(r, &reserved)
				if err := s.SettleQuotaTokens(ctx, o.id, nil, false, true); err != nil {
					t.Fatal(err)
				}
				name = "release"
			case 5: // a retry repeats the settlement: recorded once; other counts are refused
				if len(settled) == 0 {
					continue
				}
				p := settled[r.IntN(len(settled))]
				if err := s.SettleQuotaTokens(ctx, p.id, &p.tokens, true, false); err != nil {
					t.Fatal("identical repeat refused:", err)
				}
				other := p.tokens
				other.Output++
				if err := s.SettleQuotaTokens(ctx, p.id, &other, true, false); !errors.Is(err, ErrConflict) {
					t.Fatal("a repeat with other counts:", err)
				}
				name = "repeat"
			case 6: // replicas settle the same reservation at once
				o := pick(r, &reserved)
				tokens := measure(r)
				if err := s.RecordQuotaTokenMeasurement(ctx, o.id, tokens, "", nil); err != nil {
					t.Fatal(err)
				}
				var wg sync.WaitGroup
				errs := make(chan error, 4)
				for range 4 {
					wg.Go(func() { errs <- s.SettleQuotaTokens(ctx, o.id, &tokens, true, false) })
				}
				wg.Wait()
				close(errs)
				for err := range errs {
					if err != nil {
						t.Fatal("concurrent identical settlement:", err)
					}
				}
				settled = append(settled, struct {
					id     string
					tokens config.QuotaTokens
				}{o.id, tokens})
				name = "concurrent settle"
			case 7: // an operator reconciles an unknown reservation from its measurement
				i := -1
				for j, o := range unknown {
					if o.measured != nil {
						i = j
					}
				}
				if i < 0 {
					continue
				}
				o := unknown[i]
				unknown = append(unknown[:i], unknown[i+1:]...)
				var fingerprint string
				var version int64
				if err := s.pool.QueryRow(ctx, `SELECT m.fingerprint,f.version FROM gateway_quota_measurements m,gateway_quota_finance_state f WHERE m.id=$1 AND f.id=1`, o.id).Scan(&fingerprint, &version); err != nil {
					t.Fatal(err)
				}
				reconciles++
				if _, err := s.ReconcileQuotaReservation(ctx, QuotaReconcileInput{ID: fmt.Sprintf("conservation-%d", reconciles), ReservationID: o.id, MeasurementFingerprint: fingerprint, Version: version}, "money-test"); err != nil {
					t.Fatal(err)
				}
				settled = append(settled, struct {
					id     string
					tokens config.QuotaTokens
				}{o.id, *o.measured})
				name = "reconcile"
			}
			assertQuotaLedgerConserved(t, s, fmt.Sprintf("seed %d step %d: %s", seed, step, name))
		}
	}
	for _, p := range settled {
		state, actual := stateOf(p.id)
		if want := cost(p.tokens); state != "settled" || actual == nil || *actual != want {
			t.Fatalf("reservation %s: %s %v, measured cost %d", p.id, state, actual, want)
		}
	}
	if len(settled) == 0 || len(unknown) == 0 || reconciles == 0 {
		t.Fatalf("the sequences missed an operation: %d settled, %d unknown, %d reconciled", len(settled), len(unknown), reconciles)
	}
}

// The drift check itself: a counter moved without a ledger change, and a
// ledger amount changed without its counter, are both reported.
func TestQuotaLedgerDriftIsDetectedPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	q := conservationQuota()
	a := hierarchyAdmission("k_one", "acme")
	a.HierarchicalQuotasEnabled = false
	res, err := s.ReserveQuota(ctx, q, a)
	if err != nil {
		t.Fatal(err)
	}
	tokens := config.QuotaTokens{Input: 1000, Output: 10}
	if err = s.RecordQuotaTokenMeasurement(ctx, res.ID, tokens, "", nil); err != nil {
		t.Fatal(err)
	}
	if err = s.SettleQuotaTokens(ctx, res.ID, &tokens, true, false); err != nil {
		t.Fatal(err)
	}
	assertQuotaLedgerConserved(t, s, "a settled reservation")
	if _, err = s.pool.Exec(ctx, `UPDATE gateway_quota_counters SET used=used+1 WHERE subject='team' AND dimension='day'`); err != nil {
		t.Fatal(err)
	}
	if drift := quotaLedgerDrift(t, s); len(drift) != 1 || !strings.Contains(drift[0], "team/acme/day") {
		t.Fatalf("a counter moved by hand: %v", drift)
	}
	if _, err = s.pool.Exec(ctx, `UPDATE gateway_quota_counters SET used=used-1 WHERE subject='team' AND dimension='day'`); err != nil {
		t.Fatal(err)
	}
	assertQuotaLedgerConserved(t, s, "the counter restored")
	if _, err = s.pool.Exec(ctx, `UPDATE gateway_quota_reservations SET actual_units=actual_units+1 WHERE id=$1`, res.ID); err != nil {
		t.Fatal(err)
	}
	// Every money counter the reservation charged drifts; its token
	// counters do not.
	drift := quotaLedgerDrift(t, s)
	if !slices.ContainsFunc(drift, func(d string) bool { return strings.HasPrefix(d, "team/acme/day ") }) || !slices.ContainsFunc(drift, func(d string) bool { return strings.HasPrefix(d, "key/k_one/month ") }) || slices.ContainsFunc(drift, func(d string) bool { return strings.Contains(d, "/tokens") }) {
		t.Fatalf("a ledger amount changed by hand: %v", drift)
	}
}
