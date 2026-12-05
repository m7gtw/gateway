package clickhousestore

import (
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

// With budget_charge_reports the copy carries each event's
// estimate and the state of its budget charge; without it the money
// columns stay empty, and a table from before them gains them.
func TestCopyCarriesTheChargeColumns(t *testing.T) {
	f := newFixture(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	amount := "0.000015000000000000000000"
	if err := f.pg.RecordValuedUsage(f.ctx, "0123456789abcdef0123456789abcdef", event(1, "alpha", now), store.UsageValuation{State: "known", Reason: "text_token_estimate", AmountUSD: &amount}); err != nil {
		t.Fatal(err)
	}
	if err := f.pg.Record(f.ctx, event(2, "alpha", now)); err != nil {
		t.Fatal(err)
	}
	// An older table, without the money columns, is altered in place.
	if err := f.ch.conn.Exec(f.ctx, `ALTER TABLE `+f.ch.qualified()+` DROP COLUMN quota_reservation_id, DROP COLUMN valuation_state, DROP COLUMN estimated_usd, DROP COLUMN budget_charge_state, DROP COLUMN budget_charge_units`); err != nil {
		t.Fatal(err)
	}
	if err := f.ch.EnsureChargeColumns(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.pass(t, f.ch, store.AnalyticsCopyOptions{BatchSize: 100, GapGrace: time.Minute, GapSettle: time.Millisecond, Charges: true})
	rows, err := f.ch.conn.Query(f.ctx, `SELECT request_id,valuation_state,estimated_usd,budget_charge_state,budget_charge_units FROM `+f.ch.qualified()+` ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type row struct {
		request, valuation string
		estimate           *string
		budget             string
		units              *int64
	}
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.request, &r.valuation, &r.estimate, &r.budget, &r.units); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if len(got) != 2 || got[0].valuation != "known" || got[0].estimate == nil || *got[0].estimate != amount || got[0].budget != "unlinked" || got[0].units != nil {
		t.Fatalf("valued event %+v", got)
	}
	if got[1].valuation != "unvalued" || got[1].estimate != nil || got[1].budget != "unlinked" {
		t.Fatalf("unvalued event %+v", got[1])
	}
	// Without the flag a table without the money columns keeps copying,
	// with no ALTER.
	if err := f.ch.conn.Exec(f.ctx, `ALTER TABLE `+f.ch.qualified()+` DROP COLUMN quota_reservation_id, DROP COLUMN valuation_state, DROP COLUMN estimated_usd, DROP COLUMN budget_charge_state, DROP COLUMN budget_charge_units`); err != nil {
		t.Fatal(err)
	}
	if err := f.pg.Record(f.ctx, event(4, "alpha", now)); err != nil {
		t.Fatal(err)
	}
	if p := f.pass(t, f.ch, store.AnalyticsCopyOptions{BatchSize: 100, GapGrace: time.Minute, GapSettle: time.Millisecond}); p.Copied != 1 {
		t.Fatalf("flag off copy into an older table %+v", p)
	}
	if err := f.ch.EnsureChargeColumns(f.ctx); err != nil {
		t.Fatal(err)
	}
	// Without the flag the columns stay empty.
	if err := f.pg.Record(f.ctx, event(3, "alpha", now)); err != nil {
		t.Fatal(err)
	}
	f.pass(t, f.ch, store.AnalyticsCopyOptions{BatchSize: 100, GapGrace: time.Minute, GapSettle: time.Millisecond})
	var valuation, budget string
	if err := f.ch.conn.QueryRow(f.ctx, `SELECT valuation_state,budget_charge_state FROM `+f.ch.qualified()+` WHERE request_id='req-alpha-3'`).Scan(&valuation, &budget); err != nil || valuation != "" || budget != "" {
		t.Fatalf("flag off copied %q %q %v", valuation, budget, err)
	}
}
