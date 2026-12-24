package store

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

// TestQuotaBackfillOffPeriodPostgres: requests served while budgets
// were off are charged to the budget when it comes back, at the windows of
// their own instant, settled at their measured tokens, and a second pass or
// a second opening records nothing twice.
func TestQuotaBackfillOffPeriodPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	team, err := s.CreateTeam(ctx, "Backfill team", "backfill-team")
	if err != nil {
		t.Fatal(err)
	}
	conn := strings.Repeat("a", 64)
	q := config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "backfill_budget", Subject: "team", SubjectID: team.ID, BudgetUSD: "1", BudgetPeriod: "day"}},
		Rates: []config.QuotaRate{{ProviderID: "test", Model: "upstream", Connection: conn, InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "backfill_approved"}}}
	if err := config.ValidateQuotaConfig(q); err != nil {
		t.Fatal(err)
	}
	admission := func(id, request string, in, out int64) QuotaAdmission {
		return QuotaAdmission{ID: id, RequestID: request, TraceID: strings.Repeat("e", 32), KeyID: "k", TeamID: team.ID, Model: "public", ProviderID: "test", UpstreamModel: "upstream", Connection: conn, InputTokens: in, OutputTokens: out, EnforceBudget: true}
	}
	// Budgets in use: one live request, reserved and settled.
	if _, err := s.ReserveQuota(ctx, q, admission(strings.Repeat("1", 32), "live-1", 3, 2)); err != nil {
		t.Fatal(err)
	}
	if err := s.SettleQuotaTokens(ctx, strings.Repeat("1", 32), &config.QuotaTokens{Input: 3, Output: 2}, true, false); err != nil {
		t.Fatal(err)
	}
	// Budgets off: the period opens once, however many starts record it.
	for i := 0; i < 2; i++ {
		opened, err := s.OpenQuotaOffPeriod(ctx)
		if err != nil || opened != (i == 0) {
			t.Fatalf("open %d: opened %v %v, want only the first", i, opened, err)
		}
	}
	var open int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_off_periods WHERE ended_at IS NULL`).Scan(&open); err != nil || open != 1 {
		t.Fatalf("open periods %d %v, want 1", open, err)
	}
	time.Sleep(20 * time.Millisecond)
	for _, id := range []string{"off-1", "off-2"} {
		in, out := int64(1000), int64(1000)
		if err := s.Record(ctx, UsageEvent{At: time.Now().UTC(), RequestID: id, TraceID: strings.Repeat("f", 32), Principal: "p", KeyID: "k", Team: team.ID, Operation: "chat", Model: "public", Provider: "test", Status: 200, InputTokens: &in, OutputTokens: &out}); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(20 * time.Millisecond)
	// Budgets back on.
	periods, err := s.CloseQuotaOffPeriods(ctx)
	if err != nil || len(periods) != 1 {
		t.Fatalf("periods %v %v", periods, err)
	}
	build := func(l QuotaBackfillLine) (QuotaAdmission, bool) {
		a := admission("", l.RequestID, l.Input, l.Output)
		a.TraceID = l.TraceID
		return a, true
	}
	counter := func() int64 {
		var used int64
		if err := s.pool.QueryRow(ctx, `SELECT used FROM gateway_quota_counters WHERE subject='team' AND subject_id=$1 AND dimension='day'`, team.ID).Scan(&used); err != nil {
			t.Fatal(err)
		}
		return used
	}
	charged, unpriced, err := s.BackfillQuotaPeriod(ctx, q, periods[0], build)
	if err != nil || charged != 2 || unpriced != 0 {
		t.Fatalf("charged %d unpriced %d err %v, want 2 and 0", charged, unpriced, err)
	}
	// 5 live tokens and 2 x 2,000 at US$1 per million: 4,005 x 1e-6 USD.
	want := int64(4005) * 1_000_000
	if got := counter(); got != want {
		t.Fatalf("team day counter %d, want %d (the live request and both off-period ones)", got, want)
	}
	// Again: the same period, then a fresh close with nothing open.
	if charged, _, err = s.BackfillQuotaPeriod(ctx, q, periods[0], build); err != nil || charged != 0 {
		t.Fatalf("second pass charged %d %v, want 0", charged, err)
	}
	if again, err := s.CloseQuotaOffPeriods(ctx); err != nil || len(again) != 0 {
		t.Fatalf("periods after backfill %v %v, want none", again, err)
	}
	if got := counter(); got != want {
		t.Fatalf("counter moved on a repeat: %d, want %d", got, want)
	}
	var backfills int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_reservations WHERE backfill AND state='settled'`).Scan(&backfills); err != nil || backfills != 2 {
		t.Fatalf("%d settled backfill reservations, want 2", backfills)
	}
}

// TestQuotaSettleTwicePostgres: settling a reservation a second time
// (a retried settlement) moves no counter.
func TestQuotaSettleTwicePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	team, err := s.CreateTeam(ctx, "Settle team", "backfill-settle")
	if err != nil {
		t.Fatal(err)
	}
	conn := strings.Repeat("a", 64)
	q := config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "settle_budget", Subject: "team", SubjectID: team.ID, BudgetUSD: "1", BudgetPeriod: "day"}},
		Rates: []config.QuotaRate{{ProviderID: "test", Model: "upstream", Connection: conn, InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "settle_approved"}}}
	id := strings.Repeat("2", 32)
	if _, err := s.ReserveQuota(ctx, q, QuotaAdmission{ID: id, RequestID: "settle-1", KeyID: "k", TeamID: team.ID, Model: "public", ProviderID: "test", UpstreamModel: "upstream", Connection: conn, InputTokens: 100, OutputTokens: 100, EnforceBudget: true}); err != nil {
		t.Fatal(err)
	}
	used := func() int64 {
		var u int64
		if err := s.pool.QueryRow(ctx, `SELECT used FROM gateway_quota_counters WHERE subject='team' AND subject_id=$1 AND dimension='day'`, team.ID).Scan(&u); err != nil {
			t.Fatal(err)
		}
		return u
	}
	in, out := int64(10), int64(5)
	if err := s.SettleQuota(ctx, id, &in, &out, true, false); err != nil {
		t.Fatal(err)
	}
	first := used()
	_ = s.SettleQuota(ctx, id, &in, &out, true, false) // a repeat: refused or a no-op
	in2, out2 := int64(999), int64(999)
	_ = s.SettleQuota(ctx, id, &in2, &out2, true, false) // a different late figure never re-settles
	if got := used(); got != first || first != 15_000_000 {
		t.Fatalf("counter %d after repeats, %d after the first settlement; want 15 tokens x 1e-6 USD = 15000000", got, first)
	}
}

// The response models a target declares travel with a token-only
// reservation: returned on admission and stored on the row, where a
// background response read by a later pass finds them.
func TestQuotaReservationKeepsResponseModelsPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	team, err := s.CreateTeam(ctx, "Snapshot team", "snapshot-snapshot")
	if err != nil {
		t.Fatal(err)
	}
	q := config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "snapshot_tpm", Subject: "team", SubjectID: team.ID, TPM: 100000}}}
	id := strings.Repeat("5", 32)
	declared := []string{"upstream-2024-07-18"}
	r, err := s.ReserveQuota(ctx, q, QuotaAdmission{ID: id, RequestID: "snap-1", KeyID: "k", TeamID: team.ID, Model: "public", ProviderID: "test", UpstreamModel: "upstream", InputTokens: 100, OutputTokens: 100, EnforceTPM: true, ResponseModels: declared})
	if err != nil {
		t.Fatal(err)
	}
	if r.Rate != nil || len(r.ResponseModels) != 1 || r.ResponseModels[0] != declared[0] {
		t.Fatalf("reservation: rate=%v models=%v", r.Rate, r.ResponseModels)
	}
	var stored []string
	if err := s.pool.QueryRow(ctx, `SELECT response_models FROM gateway_quota_reservations WHERE id=$1`, id).Scan(&stored); err != nil || len(stored) != 1 || stored[0] != declared[0] {
		t.Fatalf("stored %v err %v", stored, err)
	}
	b, err := scanBackgroundResponse(s.pool.QueryRow(ctx, `SELECT 'r','k','t','p','c','u',false,'','pending','req','tr',now(),now(),0,'','',r.upstream_model,r.rate,r.reserved_tokens,coalesce(r.response_models,'{}') FROM gateway_quota_reservations r WHERE r.id=$1`, id))
	if err != nil || len(b.ResponseModels) != 1 || b.ResponseModels[0] != declared[0] || b.Rate != nil {
		t.Fatalf("background read: %+v err %v", b.ResponseModels, err)
	}
	// The settlement proof accepts the declared model only.
	if err := s.RecordQuotaTokenMeasurement(ctx, id, config.QuotaTokens{Input: 11, Output: 1}, "", nil, "upstream-2025-01-01"); !errors.Is(err, ErrQuotaProfile) {
		t.Fatalf("undeclared response model: %v", err)
	}
	if err := s.RecordQuotaTokenMeasurement(ctx, id, config.QuotaTokens{Input: 11, Output: 1}, "", nil, declared[0]); err != nil {
		t.Fatalf("declared response model: %v", err)
	}
	if err := s.RecordQuotaTokenMeasurement(ctx, id, config.QuotaTokens{Input: 11, Output: 1}, "", nil, declared[0]); err != nil {
		t.Fatalf("the same measurement twice must be a no-op: %v", err)
	}
	if err := s.SettleQuotaTokens(ctx, id, &config.QuotaTokens{Input: 11, Output: 1}, true, false); err != nil {
		t.Fatal(err)
	}
	var state string
	var in, out int64
	if err := s.pool.QueryRow(ctx, `SELECT state,input_tokens,output_tokens FROM gateway_quota_reservations WHERE id=$1`, id).Scan(&state, &in, &out); err != nil || state != "settled" || in != 11 || out != 1 {
		t.Fatalf("settled as %s %d/%d err %v", state, in, out, err)
	}
}

func TestQuotaReservesAndSettlesEstimatedRatePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	team, err := s.CreateTeam(ctx, "Estimated rate team", "estimated-rate")
	if err != nil {
		t.Fatal(err)
	}
	conn := strings.Repeat("d", 64)
	evidence := usagerepo.EstimateEvidence{ProviderID: "test", ModelID: "unpriced", Provider: []*usagerepo.EstimateScope{{Text: usagerepo.TokenPrices{Input: "1", Output: "2"}}}}
	rate := evidence.BudgetRate(nil, 100, "", "", false)
	rate.Connection = conn
	cfg := config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "estimate_budget", Subject: "team", SubjectID: team.ID, BudgetUSD: "1", BudgetPeriod: "day"}}}
	id := strings.Repeat("e", 32)
	admission := QuotaAdmission{ID: id, KeyID: "estimate-key", TeamID: team.ID, Model: "alias", ProviderID: "test",
		UpstreamModel: "unpriced", Connection: conn, InputTokens: 100, OutputTokens: 100, EnforceBudget: true, EstimatedRate: &rate}
	res, err := s.ReserveQuota(ctx, cfg, admission)
	if err != nil || res == nil || res.ReservedUnits != 300_000_000 || res.Rate == nil || !res.Rate.Estimated {
		t.Fatalf("unpriced model reservation = %+v, %v", res, err)
	}
	in, out := int64(10), int64(5)
	for range 2 {
		if err := s.SettleQuota(ctx, id, &in, &out, true, false); err != nil {
			t.Fatal(err)
		}
	}
	var charged int64
	if err := s.pool.QueryRow(ctx, `SELECT actual_units FROM gateway_quota_reservations WHERE id=$1`, id).Scan(&charged); err != nil || charged != 20_000_000 {
		t.Fatalf("estimated settlement = %d, %v", charged, err)
	}
	t.Run("unproven usage keeps the hold", func(t *testing.T) {
		for _, tc := range []struct {
			id      string
			in, out int64
		}{
			{strings.Repeat("1", 32), 1, 1},
			{strings.Repeat("2", 32), 100, 300},
		} {
			admission.ID = tc.id
			if _, err := s.ReserveQuota(ctx, cfg, admission); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := s.SettleQuota(ctx, tc.id, &tc.in, &tc.out, false, false); err != nil {
					t.Fatal(err)
				}
			}
			var state string
			var actual *int64
			var reserved int64
			var hasProof bool
			if err := s.pool.QueryRow(ctx, `SELECT state,actual_units,reserved_units,input_tokens IS NOT NULL OR output_tokens IS NOT NULL FROM gateway_quota_reservations WHERE id=$1`, tc.id).Scan(&state, &actual, &reserved, &hasProof); err != nil {
				t.Fatal(err)
			}
			if state != "unknown" || actual != nil || reserved != 300_000_000 || hasProof {
				t.Fatalf("state=%s actual=%v held=%d proof=%t", state, actual, reserved, hasProof)
			}
		}
		assertQuotaLedgerConserved(t, s, "repeated finalization without a measurement")
	})
}
