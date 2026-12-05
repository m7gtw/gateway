package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/m7gtw/gateway/internal/config"
)

func lifetimeRestore120(t *testing.T, s *Store, ctx context.Context) {
	t.Helper()
	scopeRestore122(t, s, ctx)
	_, err := s.pool.Exec(ctx, `ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_lifetime_shape;ALTER TABLE gateway_quota_reservations DROP COLUMN lifetime_captured;DROP FUNCTION gateway_lifetime_charge_shape(JSONB);ALTER TABLE gateway_quota_state DROP COLUMN base_lifetime_periods_present;ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_reservations_charges_check;ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_reservations_charges_check CHECK(jsonb_typeof(charges)='array' AND jsonb_array_length(charges)<=49 AND octet_length(charges::text)<=32768);ALTER TABLE gateway_quota_counters DROP CONSTRAINT gateway_quota_counters_dimension_check;ALTER TABLE gateway_quota_counters ADD CONSTRAINT gateway_quota_counters_dimension_check CHECK(dimension IN('tokens','tokens_day','day','week','month','quarter','year'));DELETE FROM gateway_schema_migrations WHERE version=121`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.pool.Exec(ctx, strings.Replace(calendarChargeShapeSQL, "CREATE FUNCTION", "CREATE OR REPLACE FUNCTION", 1)); err != nil {
		t.Fatal(err)
	}
}
func lifetimeLegacyRow(t *testing.T, s *Store, ctx context.Context, id, state string, held int64, actual *int64, at time.Time) config.QuotaRate {
	t.Helper()
	rate := config.QuotaRate{ProviderID: "provider", Model: "upstream", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "approved"}
	rawRate, _ := json.Marshal(rate)
	day, _ := quotaWindow(at, "day")
	month, _ := quotaWindow(at, "month")
	charges, _ := json.Marshal([]quotaCharge{{Subject: "key", SubjectID: "key_id", Dimension: "day", Window: day, Reserved: held}, {Subject: "key", SubjectID: "key_id", Dimension: "month", Window: month, Reserved: held}})
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_reservations(id,key_id,team_id,model,provider_id,upstream_model,state,reserved_tokens,reserved_units,rate,charges,request_id,trace_id,actual_units,created_at,calendar_captured)VALUES($1,'key_id','','public','provider','upstream',$2,$3,$4,$5,$6,'lifetime-request','lifetime-trace',$7,$8,false)`, id, state, held/1000000, held, rawRate, charges, actual, at)
	if err != nil {
		t.Fatal(err)
	}
	return rate
}
func lifetimeAddCalendar(t *testing.T, s *Store, ctx context.Context, id string, at time.Time, held int64, modern bool) {
	t.Helper()
	var raw []byte
	if err := s.pool.QueryRow(ctx, `SELECT charges FROM gateway_quota_reservations WHERE id=$1`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var charges []quotaCharge
	json.Unmarshal(raw, &charges)
	dimensions := []string{"week", "quarter", "year"}
	if !modern {
		dimensions = []string{"year"}
	}
	for _, dim := range dimensions {
		w, _ := quotaWindow(at, dim)
		charges = append(charges, quotaCharge{Subject: "key", SubjectID: "key_id", Dimension: dim, Window: w, Reserved: held})
	}
	raw, _ = json.Marshal(charges)
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_quota_reservations SET charges=$2,calendar_captured=$3 WHERE id=$1`, id, raw, modern); err != nil {
		t.Fatal(err)
	}
}
func lifetimeSeedExistingViews(t *testing.T, s *Store, ctx context.Context) {
	t.Helper()
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_counters(subject,subject_id,dimension,window_start,used)
 SELECT c->>'subject',c->>'subject_id',c->>'dimension',(c->>'window')::timestamptz,sum(COALESCE(b.amount_units,CASE WHEN r.state='settled' THEN r.actual_units WHEN r.state='released' THEN 0 ELSE (c->>'reserved')::bigint END))::bigint
 FROM gateway_quota_reservations r CROSS JOIN LATERAL jsonb_array_elements(r.charges)c LEFT JOIN gateway_quota_charge_reconciliation b ON b.reservation_id=r.id GROUP BY 1,2,3,4`)
	if err != nil {
		t.Fatal(err)
	}
}
func TestQuotaLifetimeMigrationAllHistoryOpenAndArchivePostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	lifetimeRestore120(t, s, ctx)
	old := time.Date(2001, 2, 3, 0, 0, 0, 0, time.UTC)
	modern := time.Date(2025, 5, 6, 0, 0, 0, 0, time.UTC)
	ids := []string{strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32), strings.Repeat("d", 32)}
	actual := int64(30_000_000)
	rate := lifetimeLegacyRow(t, s, ctx, ids[0], "settled", 50_000_000, &actual, old)
	lifetimeLegacyRow(t, s, ctx, ids[1], "unknown", 40_000_000, nil, old)
	actual = 20_000_000
	lifetimeLegacyRow(t, s, ctx, ids[2], "settled", 25_000_000, &actual, modern)
	lifetimeAddCalendar(t, s, ctx, ids[2], modern, 25_000_000, true)
	lifetimeLegacyRow(t, s, ctx, ids[3], "reserved", 10_000_000, nil, old)
	lifetimeAddCalendar(t, s, ctx, ids[3], old, 10_000_000, false)
	lifetimeSeedExistingViews(t, s, ctx)
	var body []byte
	if err := s.pool.QueryRow(ctx, `SELECT to_jsonb(r) FROM gateway_quota_reservations r WHERE id=$1`, ids[0]).Scan(&body); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(body)
	fp := hex.EncodeToString(digest[:])
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_ledger_archive(id,body,fingerprint,actor,request_id)VALUES($1,$2,$3,'bootstrap_admin','archive')`, ids[0], body, fp); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM gateway_quota_reservations WHERE id=$1`, ids[0]); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	used := func() int64 {
		var v int64
		if err := s.pool.QueryRow(ctx, `SELECT used FROM gateway_quota_counters WHERE subject='key' AND subject_id='key_id' AND dimension='lifetime'`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if used() != 100_000_000 {
		t.Fatal("did not deduplicate all retained views", used())
	}
	var kept []byte
	var keptFP string
	if err := s.pool.QueryRow(ctx, `SELECT body,fingerprint FROM gateway_quota_ledger_archive WHERE id=$1`, ids[0]).Scan(&kept, &keptFP); err != nil || string(kept) != string(body) || keptFP != fp {
		t.Fatal("archive/proof changed", err)
	}
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_reservations r,jsonb_array_elements(r.charges)c WHERE r.id=$1 AND c->>'subject'='key'`, ids[1]).Scan(&n); err != nil || n != 3 {
		t.Fatal("ancient unknown did not get lifetime", err, n)
	}
	if err := s.pool.QueryRow(ctx, `SELECT jsonb_array_length(charges) FROM gateway_quota_reservations WHERE id=$1`, ids[2]).Scan(&n); err != nil || n != 5 {
		t.Fatal("terminal modern views mutated", err, n)
	}
	input, output := int64(2), int64(2)
	if err := s.SettleQuota(ctx, ids[3], &input, &output, true, false); err != nil {
		t.Fatal(err)
	}
	if used() != 94_000_000 {
		t.Fatal("old open settlement did not update permanent counter", used())
	}
	if _, err := s.PruneQuotaCounters(ctx); err != nil {
		t.Fatal(err)
	}
	if used() != 94_000_000 {
		t.Fatal("pruned permanent history")
	}
	q := config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "lifetime", Subject: "key", SubjectID: "key_id", TPM: 100, BudgetUSD: "1", BudgetPeriod: "lifetime"}, {ID: "only", Subject: "key", SubjectID: "key_id", BudgetUSD: "1", BudgetPeriod: "lifetime"}}, Rates: []config.QuotaRate{rate}}
	v1, err := s.QuotaStatus(ctx, q, true, true)
	if err != nil || len(v1.Items) != 1 || v1.Items[0].BudgetUSD != "" {
		t.Fatal("V1 lifetime leak", err)
	}
	v2, err := s.QuotaStatusV2(ctx, q, true, true, true)
	if err != nil || len(v2.Items) != 1 || v2.Items[0].BudgetUSD != "" {
		t.Fatal("V2 lifetime leak", err)
	}
	v3, err := s.QuotaStatusV3(ctx, q, true, true, false, true)
	if err != nil || len(v3.Items) != 2 || v3.Items[0].BudgetWindowStart != nil || v3.Items[0].BudgetResetsAt != nil || !v3.LifetimeBudgetLimitsEnabled {
		t.Fatal("lifetime status invented reset", err)
	}
	wire, _ := json.Marshal(v3)
	if !strings.Contains(string(wire), `"budget_resets_at":null`) || !strings.Contains(string(wire), `"budget_window_start":null`) {
		t.Fatal("V3 null dates missing")
	}
	if err = s.migrate(ctx); err != nil {
		t.Fatal("idempotence", err)
	}
}

type lifetimeCancelAfterDDL struct {
	pgx.Tx
	cancel    context.CancelFunc
	witnessed bool
}

func (tx *lifetimeCancelAfterDDL) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tag, err := tx.Tx.Exec(ctx, sql, args...)
	if err == nil && strings.HasPrefix(sql, "CREATE TEMP TABLE gateway_lifetime_seed(") {
		tx.witnessed = true
		tx.cancel()
	}
	return tag, err
}
func TestQuotaLifetimeMigrationFailureAtomicPostgres(t *testing.T) {
	for _, mode := range []string{"corrupt", "overflow", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			s := validatorStore(t)
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			lifetimeRestore120(t, s, ctx)
			at := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
			for _, id := range []string{strings.Repeat("e", 32), strings.Repeat("f", 32)} {
				actual := int64(math.MaxInt64)
				lifetimeLegacyRow(t, s, ctx, id, "settled", actual, &actual, at)
			}
			if mode == "corrupt" {
				if _, err := s.pool.Exec(ctx, `UPDATE gateway_quota_reservations SET charges=charges-'0'::int WHERE id=$1`, strings.Repeat("e", 32)); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "cancel" {
				inner, stop := context.WithCancel(ctx)
				defer stop()
				tx, err := s.pool.Begin(inner)
				if err != nil {
					t.Fatal(err)
				}
				wrapped := &lifetimeCancelAfterDDL{Tx: tx, cancel: stop}
				err = migrateLifetimeBudgets(inner, wrapped)
				if !wrapped.witnessed || inner.Err() != context.Canceled || err == nil {
					_ = tx.Rollback(ctx)
					t.Fatal("no after-DDL cancellation witness", err)
				}
				if err = tx.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			} else if err := s.migrate(ctx); err == nil {
				t.Fatal("invalid history accepted")
			}
			var marker, column bool
			if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=121),EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='gateway_quota_reservations' AND column_name='lifetime_captured')`).Scan(&marker, &column); err != nil || marker || column {
				t.Fatal("partial migration committed", err)
			}
		})
	}
}

func TestQuotaLifetimeConcurrentAdmissionAndNoResetPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	rate := config.QuotaRate{ProviderID: "provider", Model: "upstream", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "lifetime_approved"}
	q := config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "permanent", Subject: "key", SubjectID: "key_id", BudgetUSD: "0.000004", BudgetPeriod: "lifetime"}}, Rates: []config.QuotaRate{rate}}
	makeAdmission := func(id string) QuotaAdmission {
		return QuotaAdmission{ID: id, KeyID: "key_id", Model: "public", ProviderID: "provider", UpstreamModel: "upstream", Connection: strings.Repeat("a", 64), RequestID: "lifetime-concurrent", InputTokens: 1, OutputTokens: 1, EnforceBudget: true, LifetimeBudgetsEnabled: true}
	}
	staged := makeAdmission(strings.Repeat("0", 32))
	staged.LifetimeBudgetsEnabled = false
	if err := s.PrecheckQuota(ctx, q, staged, time.Hour); !errors.Is(err, quotarepo.ErrQuotaLifetimeDisabled) {
		t.Fatal("disabled lifetime did not stop paid precheck", err)
	}
	start := make(chan struct{})
	type result struct {
		id  string
		err error
	}
	results := make(chan result, 8)
	for i := 0; i < 8; i++ {
		id := fmt.Sprintf("%032x", i+1)
		go func() { <-start; _, err := s.ReserveQuota(ctx, q, makeAdmission(id)); results <- result{id, err} }()
	}
	close(start)
	accepted := []string{}
	for range 8 {
		result := <-results
		if result.err == nil {
			accepted = append(accepted, result.id)
		} else {
			var limit *QuotaExceeded
			if !errors.As(result.err, &limit) || limit.Dimension != "lifetime" || limit.RetryAfter != 0 {
				t.Fatal("unexpected permanent refusal", result.err)
			}
		}
	}
	if len(accepted) != 2 {
		t.Fatal("concurrent permanent ceiling overspent or lost headroom", len(accepted))
	}
	var used int64
	if err := s.pool.QueryRow(ctx, `SELECT used FROM gateway_quota_counters WHERE dimension='lifetime'`).Scan(&used); err != nil || used != 4_000_000 {
		t.Fatal("permanent total differs", used, err)
	}
	// Retiring the policy and recreating it with another ID cannot reset spend.
	changed := config.CloneQuotaConfig(q)
	changed.Policies[0].ID = "renamed_policy"
	catalog, err := s.QuotaCatalog(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AdoptQuotaBase(WithAuditActor(ctx, "bootstrap_admin"), changed, catalog.Version, config.QuotaBaseFingerprint(changed), "adopt"); err != nil {
		t.Fatal(err)
	}
	_, err = s.ReserveQuota(ctx, changed, makeAdmission(strings.Repeat("9", 32)))
	var limit *QuotaExceeded
	if !errors.As(err, &limit) || limit.RetryAfter != 0 {
		t.Fatal("policy rename reset permanent spend", err)
	}
	// The new writer's six-view check refuses old five-view inserts/updates.
	if _, err = s.pool.Exec(ctx, `UPDATE gateway_quota_reservations SET charges=(SELECT jsonb_agg(c) FROM jsonb_array_elements(charges)c WHERE c->>'dimension'<>'lifetime') WHERE id=$1`, accepted[0]); err == nil {
		t.Fatal("lost lifetime view accepted")
	}
}

func TestQuotaLifetimePaidReconciliationBaselinesPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	lifetimeRestore120(t, s, ctx)
	old := time.Date(2002, 1, 1, 0, 0, 0, 0, time.UTC)
	id := strings.Repeat("1", 32)
	lifetimeLegacyRow(t, s, ctx, id, "unknown", 70_000_000, nil, old)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_billing_imports(id,fingerprint,body,source,account_id,period_start,period_end,currency,coverage,source_sha256,actor,request_id)VALUES('import','fp','{}','synthetic','account',$1,$2,'USD','exact','source','bootstrap_admin','import-request')`, old, old.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_billing_lines(import_id,id,provider_id,connection,upstream_model,inference_id,kind,amount_units,match_state)VALUES('import','line','provider','connection','upstream',$1,'charge',35000000,'matched')`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_charge_reconciliation(id,reservation_id,import_id,line_id,amount_units,evidence_fingerprint,body,actor,request_id)VALUES('paid',$1,'import','line',35000000,'fp','{}','bootstrap_admin','paid-request')`, id); err != nil {
		t.Fatal(err)
	}
	lifetimeSeedExistingViews(t, s, ctx)
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	input, output := int64(20), int64(20)
	if err := s.RecordQuotaMeasurement(ctx, id, &input, &output, "", nil); err != nil {
		t.Fatal(err)
	}
	_, fp, err := s.QuotaMeasurement(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReconcileQuotaReservation(ctx, QuotaReconcileInput{ID: "reconcile", ReservationID: id, MeasurementFingerprint: fp, Version: 0}, "measurement-request"); err != nil {
		t.Fatal(err)
	}
	var used int64
	if err = s.pool.QueryRow(ctx, `SELECT used FROM gateway_quota_counters WHERE dimension='lifetime'`).Scan(&used); err != nil || used != 35_000_000 {
		t.Fatal("USD attestation baseline lost after migration", used, err)
	}
	var raw []byte
	if err = s.pool.QueryRow(ctx, `SELECT charges FROM gateway_quota_reservations WHERE id=$1`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var charges []quotaCharge
	json.Unmarshal(raw, &charges)
	for _, charge := range charges {
		if charge.Reserved != 70_000_000 {
			t.Fatal("original evidence reserve changed")
		}
	}
}
