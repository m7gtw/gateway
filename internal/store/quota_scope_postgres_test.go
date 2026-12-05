package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"math"
	"strings"
	"testing"
	"time"
)

func scopeRestore122(t *testing.T, s *Store, ctx context.Context) {
	t.Helper()
	_, err := s.pool.Exec(ctx, `ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_scope_shape;ALTER TABLE gateway_quota_reservations DROP COLUMN scope_captured;DROP FUNCTION gateway_scope_charge_shape(JSONB,TEXT);ALTER TABLE gateway_quota_state DROP COLUMN base_global_budgets_present;ALTER TABLE gateway_quota_state DROP COLUMN base_provider_budgets_present;ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_reservations_charges_check;ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_reservations_charges_check CHECK(jsonb_typeof(charges)='array' AND jsonb_array_length(charges)<=56 AND octet_length(charges::text)<=32768);DELETE FROM gateway_schema_migrations WHERE version=123`)
	if err != nil {
		t.Fatal(err)
	}
}
func scopeLegacyRow(t *testing.T, s *Store, ctx context.Context, id, state, provider string, held int64, actual *int64, at time.Time) {
	t.Helper()
	rate := config.QuotaRate{ProviderID: provider, Model: "upstream", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "approved"}
	rawRate, _ := json.Marshal(rate)
	day, _ := quotaWindow(at, "day")
	month, _ := quotaWindow(at, "month")
	charges, _ := json.Marshal([]quotaCharge{{Subject: "key", SubjectID: "key_id", Dimension: "day", Window: day, Reserved: held}, {Subject: "key", SubjectID: "key_id", Dimension: "month", Window: month, Reserved: held}})
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_reservations(id,key_id,team_id,model,provider_id,upstream_model,state,reserved_tokens,reserved_units,rate,charges,request_id,trace_id,actual_units,created_at,calendar_captured,lifetime_captured)VALUES($1,'key_id','','public',$2,'upstream',$3,$4,$5,$6,$7,'scope-request','scope-trace',$8,$9,false,false)`, id, provider, state, held/1000000, held, rawRate, charges, actual, at)
	if err != nil {
		t.Fatal(err)
	}
}
func TestQuotaScopeRetainedAncientUnknownReconcilePostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	scopeRestore122(t, s, ctx)
	old := time.Date(2001, 2, 3, 0, 0, 0, 0, time.UTC)
	archived, unknown, closed := strings.Repeat("1", 32), strings.Repeat("2", 32), strings.Repeat("3", 32)
	actual := int64(30_000_000)
	scopeLegacyRow(t, s, ctx, archived, "settled", "provider", 50_000_000, &actual, old)
	scopeLegacyRow(t, s, ctx, unknown, "unknown", "provider", 70_000_000, nil, old)
	actual = 20_000_000
	scopeLegacyRow(t, s, ctx, closed, "settled", "provider_two", 25_000_000, &actual, old)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_billing_imports(id,fingerprint,body,source,account_id,period_start,period_end,currency,coverage,source_sha256,actor,request_id)VALUES('import','fp','{}','synthetic','account',$1,$2,'USD','exact','source','bootstrap_admin','import-request')`, old, old.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_billing_lines(import_id,id,provider_id,connection,upstream_model,inference_id,kind,amount_units,match_state)VALUES('import','line','provider','connection','upstream',$1,'charge',35000000,'matched')`, unknown); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_charge_reconciliation(id,reservation_id,import_id,line_id,amount_units,evidence_fingerprint,body,actor,request_id)VALUES('paid',$1,'import','line',35000000,'fp','{}','bootstrap_admin','paid-request')`, unknown); err != nil {
		t.Fatal(err)
	}
	lifetimeSeedExistingViews(t, s, ctx)
	var body []byte
	if err := s.pool.QueryRow(ctx, `SELECT to_jsonb(r) FROM gateway_quota_reservations r WHERE id=$1`, archived).Scan(&body); err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(body)
	fp := hex.EncodeToString(h[:])
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_ledger_archive(id,body,fingerprint,actor,request_id)VALUES($1,$2,$3,'bootstrap_admin','archive')`, archived, body, fp); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM gateway_quota_reservations WHERE id=$1`, archived); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		subject, id string
		used        int64
	}{{"global", "gateway", 85_000_000}, {"provider", "provider", 65_000_000}, {"provider", "provider_two", 20_000_000}} {
		var used int64
		if err := s.pool.QueryRow(ctx, `SELECT used FROM gateway_quota_counters WHERE subject=$1 AND subject_id=$2 AND dimension='lifetime'`, tc.subject, tc.id).Scan(&used); err != nil || used != tc.used {
			t.Fatal("views counted as duplicate bills", tc.subject, used, err)
		}
	}
	var charges []byte
	if err := s.pool.QueryRow(ctx, `SELECT charges FROM gateway_quota_reservations WHERE id=$1`, unknown).Scan(&charges); err != nil {
		t.Fatal(err)
	}
	var parsed []quotaCharge
	json.Unmarshal(charges, &parsed)
	if len(parsed) != 14 {
		t.Fatal("ancient OPEN lacks all six views per new scope", len(parsed))
	}
	for _, c := range parsed {
		if c.Subject != "global" && c.Subject != "provider" {
			continue
		}
		var used int64
		if err := s.pool.QueryRow(ctx, `SELECT used FROM gateway_quota_counters WHERE subject=$1 AND subject_id=$2 AND dimension=$3 AND window_start=$4`, c.Subject, c.SubjectID, c.Dimension, c.Window).Scan(&used); err != nil || used < 35_000_000 || c.Reserved != 70_000_000 {
			t.Fatal("missing original-window backing or reserve proof", err)
		}
	}
	input, output := int64(20), int64(20)
	if err := s.RecordQuotaMeasurement(ctx, unknown, &input, &output, "", nil); err != nil {
		t.Fatal(err)
	}
	_, measure, err := s.QuotaMeasurement(ctx, unknown)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReconcileQuotaReservation(ctx, QuotaReconcileInput{ID: "scope_reconcile", ReservationID: unknown, MeasurementFingerprint: measure, Version: 0}, "proof"); err != nil {
		t.Fatal("ancient USD reconciliation lost seeded baseline", err)
	}
	var used int64
	if err = s.pool.QueryRow(ctx, `SELECT used FROM gateway_quota_counters WHERE subject='global' AND dimension='lifetime'`).Scan(&used); err != nil || used != 85_000_000 {
		t.Fatal("terminal token proof altered paid total", used, err)
	}
	var kept []byte
	var keptFP string
	if err = s.pool.QueryRow(ctx, `SELECT body,fingerprint FROM gateway_quota_ledger_archive WHERE id=$1`, archived).Scan(&kept, &keptFP); err != nil || string(kept) != string(body) || fp != keptFP {
		t.Fatal("immutable archive changed", err)
	}
}
func TestQuotaScopeCumulativeConcurrencyAndProjectionPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	q := config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "global", Subject: "global", SubjectID: "gateway", BudgetUSD: "0.000004", BudgetPeriod: "lifetime"}, {ID: "provider_one", Subject: "provider", SubjectID: "provider", BudgetUSD: "0.000003", BudgetPeriod: "lifetime"}, {ID: "provider_two", Subject: "provider", SubjectID: "provider_two", BudgetUSD: "0.000003", BudgetPeriod: "lifetime"}}}
	for _, id := range []string{"provider", "provider_two"} {
		q.Rates = append(q.Rates, config.QuotaRate{ProviderID: id, Model: "upstream", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "approved"})
	}
	admission := func(i int) QuotaAdmission {
		provider := "provider"
		if i%2 == 1 {
			provider = "provider_two"
		}
		return QuotaAdmission{ID: fmt.Sprintf("%032x", i+1), KeyID: "key_id", Model: "public", ProviderID: provider, UpstreamModel: "upstream", Connection: strings.Repeat("a", 64), InputTokens: 1, OutputTokens: 1, RequestID: "concurrent", EnforceBudget: true, LifetimeBudgetsEnabled: true, GlobalBudgetsEnabled: true, ProviderBudgetsEnabled: true}
	}
	staged := admission(0)
	staged.GlobalBudgetsEnabled = false
	if _, err := s.ReserveQuota(ctx, q, staged); !errors.Is(err, quotarepo.ErrQuotaGlobalDisabled) {
		t.Fatal("disabled applicable global ceiling ignored", err)
	}
	start := make(chan struct{})
	results := make(chan error, 8)
	for i := 0; i < 8; i++ {
		a := admission(i)
		go func() { <-start; _, err := s.ReserveQuota(ctx, q, a); results <- err }()
	}
	close(start)
	accepted := 0
	for range 8 {
		err := <-results
		if err == nil {
			accepted++
		} else {
			var exceeded *QuotaExceeded
			if !errors.As(err, &exceeded) {
				t.Fatal(err)
			}
		}
	}
	if accepted != 2 {
		t.Fatal("global/provider aggregate overspent", accepted)
	}
	var used int64
	if err := s.pool.QueryRow(ctx, `SELECT used FROM gateway_quota_counters WHERE subject='global' AND dimension='lifetime'`).Scan(&used); err != nil || used != 4_000_000 {
		t.Fatal("global scope not shared", used, err)
	}
	legacy, err := s.QuotaStatusV4(ctx, q, false, true, false, true, false)
	if err != nil || len(legacy.Items) != 0 {
		t.Fatal("V4 exposed unfamiliar monetary scopes", err)
	}
	current, err := s.QuotaStatusV5(ctx, q, false, true, false, true, false, true, true)
	if err != nil || len(current.Items) != 3 || !current.GlobalBudgetLimitsEnabled || !current.ProviderBudgetLimitsEnabled {
		t.Fatal("V5 missing current scopes", err)
	}
}

func TestQuotaScopeProviderReferenceAndIndependentEditorsPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	p := config.Provider{ID: "provider", Protocol: "openai", BaseURL: "https://example.invalid/v1", APIKey: "synthetic"}
	version, err := s.UpsertProvider(ctx, p, []byte("synthetic-cipher"), 0, "create")
	if err != nil {
		t.Fatal(err)
	}
	base := config.QuotaConfig{}
	catalog, err := s.QuotaCatalog(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	policy := config.QuotaPolicy{ID: "provider_limit", Subject: "provider", SubjectID: "provider", BudgetUSD: "1", BudgetPeriod: "day"}
	reviewed := WithQuotaProviderRegistry(WithQuotaCalendarMutation(ctx, version), []string{"provider"})
	quotaVersion, err := s.UpsertQuotaPolicy(reviewed, base, policy, catalog.Version, catalog.BaseFingerprint, "quota-create")
	if err != nil {
		t.Fatal(err)
	}
	// Rates/settings cannot change provider references and preserve ordinary contexts.
	quotaVersion, err = s.ReplaceQuotaRates(ctx, base, nil, quotaVersion, catalog.BaseFingerprint, "rate-edit")
	if err != nil {
		t.Fatal("rate writer regressed", err)
	}
	quotaVersion, err = s.RevertQuotaRates(ctx, base, quotaVersion, catalog.BaseFingerprint, "rate-revert")
	if err != nil {
		t.Fatal("rate revert regressed", err)
	}
	quotaVersion, err = s.ReplaceQuotaSettings(ctx, base, config.QuotaSettings{MaxItems: 100}, quotaVersion, catalog.BaseFingerprint, "settings-edit")
	if err != nil {
		t.Fatal("settings writer regressed", err)
	}
	_, err = s.RevertQuotaSettings(ctx, base, quotaVersion, catalog.BaseFingerprint, "settings-revert")
	if err != nil {
		t.Fatal("settings revert regressed", err)
	}
	if _, err = s.DeleteProviderOverride(WithQuotaProviderDeletion(ctx, base, nil), p.ID, version, "delete-referenced"); !errors.Is(err, ErrQuotaProviderInUse) {
		t.Fatal("provider deletion orphaned policy", err)
	}
	if err = s.ValidateQuotaProviderRegistry(ctx, base, nil, version); !errors.Is(err, ErrQuotaPolicyInvalid) {
		t.Fatal("startup/refresh accepted missing provider", err)
	}
	if err = s.ValidateQuotaProviderRegistry(ctx, base, []string{p.ID}, version); err != nil {
		t.Fatal("valid reviewed registry rejected", err)
	}
	// Removing an override that restores the same configured YAML ID is legal.
	version, err = s.DeleteProviderOverride(WithQuotaProviderDeletion(ctx, base, []string{p.ID}), p.ID, version, "revert-yaml")
	if err != nil {
		t.Fatal("safe YAML provider revert blocked", err)
	}
	if err = s.ValidateQuotaProviderRegistry(ctx, base, []string{p.ID}, version-1); !errors.Is(err, ErrConflict) {
		t.Fatal("stale global proof accepted", err)
	}
}

type scopeCancelAfterDDL struct {
	pgx.Tx
	cancel    context.CancelFunc
	witnessed bool
}

func (tx *scopeCancelAfterDDL) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tag, err := tx.Tx.Exec(ctx, sql, args...)
	if err == nil && strings.HasPrefix(sql, "CREATE TEMP TABLE gateway_scope_seed(") {
		tx.witnessed = true
		tx.cancel()
	}
	return tag, err
}
func TestQuotaScopeMigrationFailureAtomicPostgres(t *testing.T) {
	for _, mode := range []string{"provider_mismatch", "overflow", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			s := validatorStore(t)
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			scopeRestore122(t, s, ctx)
			old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
			for i, provider := range []string{"provider", "provider_two"} {
				actual := int64(math.MaxInt64)
				scopeLegacyRow(t, s, ctx, fmt.Sprintf("%032x", i+1), "settled", provider, actual, &actual, old)
			}
			if mode == "provider_mismatch" {
				if _, err := s.pool.Exec(ctx, `UPDATE gateway_quota_reservations SET rate=jsonb_set(rate,'{provider_id}','"wrong_provider"')WHERE id=$1`, fmt.Sprintf("%032x", 1)); err != nil {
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
				wrapped := &scopeCancelAfterDDL{Tx: tx, cancel: stop}
				err = migrateQuotaScopes(inner, wrapped)
				if !wrapped.witnessed || inner.Err() != context.Canceled || err == nil {
					_ = tx.Rollback(ctx)
					t.Fatal("missing after-DDL cancellation witness", err)
				}
				if err = tx.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			} else if err := s.migrate(ctx); err == nil {
				t.Fatal("invalid/overflow history accepted")
			}
			var marked, column bool
			if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=123),EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema()AND table_name='gateway_quota_reservations'AND column_name='scope_captured')`).Scan(&marked, &column); err != nil || marked || column {
				t.Fatal("partial scope migration committed", err)
			}
		})
	}
}
