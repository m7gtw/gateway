package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/m7gtw/gateway/internal/config"
)

func calendarRestore119(t *testing.T, s *Store, ctx context.Context) {
	t.Helper()
	lifetimeRestore120(t, s, ctx)
	_, err := s.pool.Exec(ctx, `ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_calendar_shape;ALTER TABLE gateway_quota_reservations DROP COLUMN calendar_captured;DROP FUNCTION gateway_calendar_charge_shape(JSONB);ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_reservations_charges_check;ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_reservations_charges_check CHECK(jsonb_typeof(charges)='array' AND jsonb_array_length(charges)<=28 AND octet_length(charges::text)<=16384);ALTER TABLE gateway_quota_counters DROP CONSTRAINT gateway_quota_counters_dimension_check;ALTER TABLE gateway_quota_counters ADD CONSTRAINT gateway_quota_counters_dimension_check CHECK(dimension IN('tokens','tokens_day','day','month'));ALTER TABLE gateway_quota_state DROP COLUMN base_calendar_periods_present;DELETE FROM gateway_schema_migrations WHERE version=120`)
	if err != nil {
		t.Fatal(err)
	}
}
func calendarLegacyRow(t *testing.T, s *Store, ctx context.Context, id, state string, held int64, actual *int64, at time.Time) config.QuotaRate {
	t.Helper()
	rate := config.QuotaRate{ProviderID: "provider", Model: "upstream", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "approved"}
	rawRate, _ := json.Marshal(rate)
	day, _ := quotaWindow(at, "day")
	month, _ := quotaWindow(at, "month")
	charges, _ := json.Marshal([]quotaCharge{{Subject: "key", SubjectID: "key_id", Dimension: "day", Window: day, Reserved: held}, {Subject: "key", SubjectID: "key_id", Dimension: "month", Window: month, Reserved: held}})
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_reservations(id,key_id,team_id,model,provider_id,upstream_model,state,reserved_tokens,reserved_units,rate,charges,request_id,trace_id,actual_units,created_at)VALUES($1,'key_id','','public','provider','upstream',$2,$3,$4,$5,$6,'calendar-request','calendar-trace',$7,$8)`, id, state, held/1000000, held, rawRate, charges, actual, at)
	if err != nil {
		t.Fatal(err)
	}
	return rate
}
func calendarMigrateAt(t *testing.T, s *Store, ctx context.Context, now time.Time) error {
	t.Helper()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `LOCK TABLE gateway_quota_reservations,gateway_quota_ledger_archive,gateway_quota_charge_reconciliation,gateway_quota_counters IN ACCESS EXCLUSIVE MODE`); err != nil {
		return err
	}
	if err = migrateCalendarBudgetsAt(ctx, tx, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func TestQuotaCalendarMigrationHistoryOpenSettlementArchiveAndStatusPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	calendarRestore119(t, s, ctx)
	now := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	closed, open, paid, archived := strings.Repeat("1", 32), strings.Repeat("2", 32), strings.Repeat("3", 32), strings.Repeat("4", 32)
	actual := int64(30_000_000)
	rate := calendarLegacyRow(t, s, ctx, closed, "settled", 50_000_000, &actual, now)
	calendarLegacyRow(t, s, ctx, open, "reserved", 40_000_000, nil, now)
	calendarLegacyRow(t, s, ctx, paid, "unknown", 70_000_000, nil, now)
	actual = 25_000_000
	calendarLegacyRow(t, s, ctx, archived, "settled", 25_000_000, &actual, now)
	var archiveBody []byte
	if err := s.pool.QueryRow(ctx, `SELECT to_jsonb(r) FROM gateway_quota_reservations r WHERE id=$1`, archived).Scan(&archiveBody); err != nil {
		t.Fatal(err)
	}
	fp := sha256.Sum256(archiveBody)
	fingerprint := hex.EncodeToString(fp[:])
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_ledger_archive(id,body,fingerprint,actor,request_id)VALUES($1,$2,$3,'bootstrap_admin','archive-request')`, archived, archiveBody, fingerprint); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM gateway_quota_reservations WHERE id=$1`, archived); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_billing_imports(id,fingerprint,body,source,account_id,period_start,period_end,currency,coverage,source_sha256,actor,request_id)VALUES('import','fp','{}','synthetic','account',$1,$2,'USD','exact','source','bootstrap_admin','import-request')`, now, now.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_billing_lines(import_id,id,provider_id,connection,upstream_model,inference_id,kind,amount_units,match_state)VALUES('import','line','provider','connection','upstream',$1,'charge',35000000,'matched')`, paid); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_charge_reconciliation(id,reservation_id,import_id,line_id,amount_units,evidence_fingerprint,body,actor,request_id)VALUES('charge_recon',$1,'import','line',35000000,'fp','{}','bootstrap_admin','charge-request')`, paid); err != nil {
		t.Fatal(err)
	}

	for _, dim := range []string{"day", "month"} {
		window, _ := quotaWindow(now, dim)
		if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_counters(subject,subject_id,dimension,window_start,used)VALUES('key','key_id',$1,$2,130000000)`, dim, window); err != nil {
			t.Fatal(err)
		}
	}
	if err := calendarMigrateAt(t, s, ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal("subsequent current schema", err)
	}
	for _, dim := range []string{"week", "quarter", "year"} {
		var used int64
		if err := s.pool.QueryRow(ctx, `SELECT used FROM gateway_quota_counters WHERE subject='key' AND subject_id='key_id' AND dimension=$1`, dim).Scan(&used); err != nil || used != 130_000_000 {
			t.Fatalf("%s adoption=%d %v", dim, used, err)
		}
	}
	var preserved []byte
	var keptFP string
	if err := s.pool.QueryRow(ctx, `SELECT body,fingerprint FROM gateway_quota_ledger_archive WHERE id=$1`, archived).Scan(&preserved, &keptFP); err != nil || string(preserved) != string(archiveBody) || keptFP != fingerprint {
		t.Fatal("immutable archive/proof changed", err)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT jsonb_array_length(charges) FROM gateway_quota_reservations WHERE id=$1`, closed).Scan(&count); err != nil || count != 2 {
		t.Fatal("terminal original charges changed", err)
	}
	input, output := int64(10), int64(10)
	if err := s.SettleQuota(ctx, open, &input, &output, true, false); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordQuotaMeasurement(ctx, paid, &input, &output, "", nil); err != nil {
		t.Fatal(err)
	}
	_, measureFP, err := s.QuotaMeasurement(ctx, paid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReconcileQuotaReservation(ctx, QuotaReconcileInput{ID: "calendar_reconcile", ReservationID: paid, MeasurementFingerprint: measureFP, Version: 0}, "reconcile-request"); err != nil {
		t.Fatal(err)
	}
	for _, dim := range []string{"day", "week", "month", "quarter", "year"} {
		var used int64
		if err := s.pool.QueryRow(ctx, `SELECT used FROM gateway_quota_counters WHERE subject='key' AND subject_id='key_id' AND dimension=$1`, dim).Scan(&used); err != nil || used != 110_000_000 {
			t.Fatalf("%s future delta=%d %v", dim, used, err)
		}
	}
	q := config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "mixed", Subject: "key", SubjectID: "key_id", TPM: 100, BudgetUSD: "1", BudgetPeriod: "year", SoftBudget: true, AlertThresholds: []int{50}}, {ID: "money_only", Subject: "key", SubjectID: "key_id", BudgetUSD: "1", BudgetPeriod: "week"}}, Rates: []config.QuotaRate{rate}}
	v1, err := s.QuotaStatus(ctx, q, true, true)
	if err != nil || len(v1.Items) != 1 || v1.Items[0].BudgetUSD != "" || v1.Items[0].BudgetPeriod != "" || v1.Items[0].CommittedUSD != nil || v1.Items[0].SoftBudget || len(v1.Items[0].AlertThresholds) != 0 || v1.Items[0].TPM != 100 {
		t.Fatal("V1 leaked new calendar USD or lost token identity", err)
	}
	v2, err := s.QuotaStatusV2(ctx, q, true, true, true)
	if err != nil || len(v2.Items) != 2 || v2.BaseFingerprint != config.QuotaBaseFingerprint(q) || !v2.CalendarBudgetPeriodsEnabled {
		t.Fatal("V2 coherent catalog/clock missing", err)
	}
	for _, row := range v2.Items {
		start, end := quotaWindow(v2.ObservedAt, row.BudgetPeriod)
		if row.BudgetWindowStart == nil || !row.BudgetWindowStart.Equal(start) || row.BudgetResetsAt == nil || !row.BudgetResetsAt.Equal(end) {
			t.Fatal("calendar status window not actual UTC interval")
		}
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal("idempotent current migration", err)
	}
}

func TestQuotaCalendarMigrationCorruptionOverflowAndCancellationRollbackPostgres(t *testing.T) {
	for _, mode := range []string{"corrupt", "overflow", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			s := validatorStore(t)
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			calendarRestore119(t, s, ctx)
			now := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
			for _, id := range []string{strings.Repeat("5", 32), strings.Repeat("6", 32)} {
				actual := int64(math.MaxInt64)
				calendarLegacyRow(t, s, ctx, id, "settled", actual, &actual, now)
			}
			if mode == "corrupt" {
				if _, err := s.pool.Exec(ctx, `UPDATE gateway_quota_reservations SET charges=charges-'0'::int WHERE id=$1`, strings.Repeat("5", 32)); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "cancel" {
				canceled, stop := context.WithCancel(ctx)
				stop()
				if err := calendarMigrateAt(t, s, canceled, now); !errors.Is(err, context.Canceled) {
					t.Fatal("canceled migration unexpectedly committed", err)
				}
			} else if err := calendarMigrateAt(t, s, ctx, now); err == nil {
				t.Fatal("invalid/unrepresentable history accepted")
			}
			var marked bool
			if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=120)`).Scan(&marked); err != nil || marked {
				t.Fatal("failed adoption recorded complete", err)
			}
			var column bool
			if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='gateway_quota_reservations' AND column_name='calendar_captured')`).Scan(&column); err != nil || column {
				t.Fatal("failed migration left partial DDL", err)
			}
		})
	}
}

func TestQuotaCalendarPruneUTCAndPerSubjectWriterShapePostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SET LOCAL TimeZone='America/New_York'`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ dimension, at, end string }{{"month", "2026-03-01T00:00:00Z", "2026-04-01T00:00:00Z"}, {"quarter", "2026-01-01T00:00:00Z", "2026-04-01T00:00:00Z"}, {"week", "2026-03-02T00:00:00Z", "2026-03-09T00:00:00Z"}, {"year", "2026-01-01T00:00:00Z", "2027-01-01T00:00:00Z"}} {
		var end time.Time
		if err = tx.QueryRow(ctx, `SELECT `+quotaCounterWindowEndSQL+` FROM(SELECT $1::text AS dimension,$2::timestamptz AS window_start)c`, tc.dimension, tc.at).Scan(&end); err != nil || end.UTC().Format(time.RFC3339) != tc.end {
			t.Fatal("session timezone changed UTC calendar end", err)
		}
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	// At least one of every dimension globally is insufficient: each subject
	// must own all five. A defaulttrue old insert with onlyday/month is denied.
	base := calendarHistoryFixture()
	raw, _ := json.Marshal(base.Charges)
	_, err = s.pool.Exec(ctx, `INSERT INTO gateway_quota_reservations(id,key_id,team_id,model,provider_id,upstream_model,state,reserved_tokens,reserved_units,rate,charges,request_id,trace_id)VALUES($1,'key_id','','public','provider','upstream','reserved',1,100,'{}',$2,'request','trace')`, strings.Repeat("7", 32), raw)
	if err == nil {
		t.Fatal("old writer could create an untracked new budget reservation")
	}
	charges := []quotaCharge{}
	for i, dim := range []string{"day", "week", "month", "quarter", "year"} {
		id := "one"
		if i > 2 {
			id = "two"
		}
		w, _ := quotaWindow(base.CreatedAt, dim)
		charges = append(charges, quotaCharge{Subject: "key", SubjectID: id, Dimension: dim, Window: w, Reserved: 100})
	}
	raw, _ = json.Marshal(charges)
	_, err = s.pool.Exec(ctx, `INSERT INTO gateway_quota_reservations(id,key_id,team_id,model,provider_id,upstream_model,state,reserved_tokens,reserved_units,rate,charges,request_id,trace_id)VALUES($1,'key_id','','public','provider','upstream','reserved',1,100,'{}',$2,'request','trace')`, strings.Repeat("8", 32), raw)
	if err == nil {
		t.Fatal("global dimension presence bypassed per-subject tracking")
	}
}

// The decorator preserves the real PostgreSQL transaction and cancels only
// after migration120 has successfully created its last DDL object. It adds no
// production hook and cannot pass on a failure before the positive witness.
type calendarCancelAfterDDL struct {
	pgx.Tx
	cancel    context.CancelFunc
	witnessed bool
}

func (tx *calendarCancelAfterDDL) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tag, err := tx.Tx.Exec(ctx, sql, args...)
	if err == nil && strings.HasPrefix(sql, "CREATE TEMP TABLE gateway_calendar_seed(") {
		tx.witnessed = true
		tx.cancel()
	}
	return tag, err
}
func TestQuotaCalendarMigrationCancellationAfterDDLRollbackPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, stop := context.WithTimeout(context.Background(), 12*time.Second)
	defer stop()
	calendarRestore119(t, s, ctx)
	now := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	id := strings.Repeat("9", 32)
	calendarLegacyRow(t, s, ctx, id, "unknown", 100, nil, now)
	var original string
	if err := s.pool.QueryRow(ctx, `SELECT charges::text FROM gateway_quota_reservations WHERE id=$1`, id).Scan(&original); err != nil {
		t.Fatal(err)
	}
	inner, cancel := context.WithCancel(ctx)
	defer cancel()
	realTx, err := s.pool.Begin(inner)
	if err != nil {
		t.Fatal(err)
	}
	wrapped := &calendarCancelAfterDDL{Tx: realTx, cancel: cancel}
	err = migrateCalendarBudgetsAt(inner, wrapped, now)
	if !wrapped.witnessed || !errors.Is(inner.Err(), context.Canceled) || err == nil {
		_ = realTx.Rollback(ctx)
		t.Fatal("missing successful-DDL cancellation witness", wrapped.witnessed, err)
	}
	// Rollback uses the still-live parent context, not the canceled command.
	if err = realTx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var marked, column, markerColumn, function bool
	var charges string
	if err = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=120),EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='gateway_quota_reservations' AND column_name='calendar_captured'),EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='gateway_quota_state' AND column_name='base_calendar_periods_present'),EXISTS(SELECT 1 FROM pg_proc WHERE pronamespace=current_schema()::regnamespace AND proname='gateway_calendar_charge_shape'),(SELECT charges::text FROM gateway_quota_reservations WHERE id=$1)`, id).Scan(&marked, &column, &markerColumn, &function, &charges); err != nil {
		t.Fatal(err)
	}
	if marked || column || markerColumn || function || charges != original {
		t.Fatal("interrupted migration committed partial schema/history")
	}
}

func calendarHistoryFixture() calendarLedger {
	now := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	day, _ := quotaWindow(now, "day")
	month, _ := quotaWindow(now, "month")
	held := int64(100)
	return calendarLedger{ID: strings.Repeat("a", 32), State: "unknown", CreatedAt: now, ReservedUnits: &held, Rate: json.RawMessage(`{"provider_id":"provider"}`), Charges: []quotaCharge{{Subject: "key", SubjectID: "key_id", Dimension: "day", Window: day, Reserved: held}, {Subject: "key", SubjectID: "key_id", Dimension: "month", Window: month, Reserved: held}}}
}
