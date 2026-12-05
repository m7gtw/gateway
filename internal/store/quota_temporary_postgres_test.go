package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// A schema-owned real PostgreSQL clock fixture makes expiry/order deterministic
// without a public clock knob or dependence on sleeping past a wall deadline.
func temporaryClockStore(t *testing.T) (*Store, context.Context, time.Time) {
	t.Helper()
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	now := time.Date(2026, 11, 12, 21, 0, 0, 0, time.UTC)
	if _, err := s.pool.Exec(ctx, `CREATE TABLE temporary_fixture_clock(value TIMESTAMPTZ NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO temporary_fixture_clock VALUES($1)`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `CREATE FUNCTION clock_timestamp()RETURNS TIMESTAMPTZ LANGUAGE SQL VOLATILE AS 'SELECT value FROM temporary_fixture_clock'`); err != nil {
		t.Fatal(err)
	}
	cfg := s.pool.Config().Copy()
	// The fixture's clock_timestamp() shadows pg_catalog's: its schema comes
	// first (public in a clone of the test template, internal/testdatabase).
	var schema string
	if err := s.pool.QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema + ",pg_catalog"
	cfg.MaxConns = 5
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	out := &Store{pool: pool}
	var observed time.Time
	if err = pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&observed); err != nil || !observed.Equal(now) {
		t.Fatal("PostgreSQL fixture clock not authoritative", err, observed)
	}
	return out, WithAuditActor(ctx, "bootstrap_admin"), now
}
func temporaryTestProfile(now time.Time) (config.QuotaConfig, QuotaAdmission) {
	q := config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "temporary", Subject: "key", SubjectID: "key_id", BudgetUSD: "0.000001", BudgetPeriod: "day", AlertThresholds: []int{100}, TemporaryBudgetIncrease: &config.QuotaTemporaryBudgetIncrease{AmountUSD: "0.000001", ExpiresAt: now.Add(time.Hour).Format(time.RFC3339Nano)}}}, Rates: []config.QuotaRate{{ProviderID: "provider", Model: "upstream", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "approved"}}}
	a := QuotaAdmission{ID: strings.Repeat("a", 32), KeyID: "key_id", Model: "public", ProviderID: "provider", UpstreamModel: "upstream", Connection: strings.Repeat("a", 64), InputTokens: 1, OutputTokens: 1, RequestID: "temporary-request", TraceID: strings.Repeat("b", 32), EnforceBudget: true, TemporaryBudgetIncreasesEnabled: true}
	return q, a
}
func TestQuotaTemporaryCaptureExpiryAndStatusPostgres(t *testing.T) {
	s, ctx, now := temporaryClockStore(t)
	q, a := temporaryTestProfile(now)
	staged := a
	staged.TemporaryBudgetIncreasesEnabled = false
	_, err := s.ReserveQuota(ctx, q, staged)
	var exceeded *QuotaExceeded
	if !errors.As(err, &exceeded) || exceeded.TemporaryDecision == nil || exceeded.TemporaryDecision.Applied {
		t.Fatal("staged bonus did not retain base", err)
	}
	a.OutputTokens = 0
	if _, err = s.ReserveQuota(ctx, q, a); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err = s.pool.QueryRow(ctx, `SELECT alert_policies FROM gateway_quota_reservations WHERE id=$1`, a.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	capture, err := decodeQuotaCapturedPolicies(raw)
	if err != nil || len(capture) != 1 || capture[0].TemporaryBudgetDecision.EffectiveBudgetUSD != "0.000002" || !*capture[0].TemporaryBudgetDecision.Applied {
		t.Fatal("missing applied decision", err)
	}
	expiry, _ := config.QuotaTemporaryExpiry(q.Policies[0].TemporaryBudgetIncrease.ExpiresAt)
	if _, err = s.pool.Exec(ctx, `UPDATE temporary_fixture_clock SET value=$1`, expiry); err != nil {
		t.Fatal(err)
	}
	input, output := int64(2), int64(0)
	if err = s.SettleQuota(ctx, a.ID, &input, &output, true, false); err != nil {
		t.Fatal(err)
	}
	alerts, err := s.QuotaAlerts(ctx, 10, 0)
	if err != nil || len(alerts) != 1 || alerts[0].BudgetUSD != "0.000002" || alerts[0].RequestID != a.RequestID || alerts[0].TraceID != a.TraceID {
		t.Fatal("settlement recomputed expired denominator", err)
	}
	status, err := s.QuotaStatusV4(ctx, q, false, true, false, false, true)
	if err != nil || len(status.Items) != 1 || status.Items[0].TemporaryIncreaseState != "expired" || *status.Items[0].EffectiveBudgetUSD != "0.000001" || *status.Items[0].RemainingUSD != "0" {
		t.Fatal("status expiry not DB observed", err)
	}
	v1, e := s.QuotaStatus(ctx, q, false, true)
	if e != nil || len(v1.Items) != 0 {
		t.Fatal("legacy status invented temporary headroom", e)
	}
	var body map[string]any
	wire, _ := json.Marshal(status.Items[0])
	json.Unmarshal(wire, &body)
	if body["temporary_budget_increase"] == nil {
		t.Fatal("configured profile lost after expiry")
	}
}
func TestQuotaTemporaryHeldLockExpiryPostgres(t *testing.T) {
	s, ctx, now := temporaryClockStore(t)
	q, a := temporaryTestProfile(now)
	for _, dim := range config.MoneyQuotaBudgetPeriods() {
		w, _ := quotaWindow(now, dim)
		if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_counters(subject,subject_id,dimension,window_start,used)VALUES('key','key_id',$1,$2,0)`, dim, w); err != nil {
			t.Fatal(err)
		}
	}
	hold, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(ctx)
	if _, err = hold.Exec(ctx, `SELECT used FROM gateway_quota_counters WHERE dimension='day' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { _, err := s.ReserveQuota(ctx, q, a); result <- err }()
	for {
		var blocked bool
		if err = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%gateway_quota_counters%' AND pid<>pg_backend_pid())`).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("reserve never reached held counter lock")
		}
	}
	expiry, _ := config.QuotaTemporaryExpiry(q.Policies[0].TemporaryBudgetIncrease.ExpiresAt)
	if _, err = s.pool.Exec(ctx, `UPDATE temporary_fixture_clock SET value=$1`, expiry); err != nil {
		t.Fatal(err)
	}
	if err = hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	err = <-result
	var exceeded *QuotaExceeded
	if !errors.As(err, &exceeded) || exceeded.TemporaryDecision == nil || exceeded.TemporaryDecision.Applied || !exceeded.TemporaryDecision.ObservedAt.Equal(expiry) {
		t.Fatal("expiry while waiting used stale grant", err)
	}
	var count int
	var used int64
	if err = s.pool.QueryRow(ctx, `SELECT(SELECT count(*) FROM gateway_quota_reservations),(SELECT sum(used) FROM gateway_quota_counters)`).Scan(&count, &used); err != nil || count != 0 || used != 0 {
		t.Fatal("denied request changed balance", err)
	}
}

func TestQuotaTemporaryMutationHistoryCASAndAdoptPostgres(t *testing.T) {
	s, ctx, now := temporaryClockStore(t)
	ctx = WithQuotaTemporaryHistoryTrace(ctx, strings.Repeat("c", 32))
	q, _ := temporaryTestProfile(now)
	q.Policies[0].TemporaryBudgetIncrease = nil
	catalog, err := s.QuotaCatalog(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	version := catalog.Version
	fp := config.QuotaBaseFingerprint(q)
	p := config.CloneQuotaPolicies(q.Policies)[0]
	p.TemporaryBudgetIncrease = &config.QuotaTemporaryBudgetIncrease{AmountUSD: "0.000001", ExpiresAt: now.Add(time.Hour).Format(time.RFC3339Nano)}
	version, err = s.UpsertQuotaPolicy(ctx, q, p, version, fp, "create-profile")
	if err != nil {
		t.Fatal(err)
	}
	oldClient := config.CloneQuotaPolicies(q.Policies)[0]
	oldClient.BudgetUSD = "0.000002"
	version, err = s.UpsertQuotaPolicy(WithQuotaTemporaryIncreaseInput(ctx, false), q, oldClient, version, fp, "old-client-edit")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.QuotaCatalog(ctx, q)
	if err != nil || got.Policies[0].TemporaryBudgetIncrease == nil {
		t.Fatal("old client erased profile", err)
	}
	invalid := oldClient
	invalid.BudgetUSD = ""
	invalid.TPM = 100
	if _, err = s.UpsertQuotaPolicy(WithQuotaTemporaryIncreaseInput(ctx, false), q, invalid, version, fp, "old-client-invalid"); !errors.Is(err, ErrQuotaPolicyInvalid) {
		t.Fatal("omission created invalid retained profile", err)
	}
	version, err = s.UpsertQuotaPolicy(WithQuotaTemporaryIncreaseInput(ctx, true), q, oldClient, version, fp, "explicit-clear")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.UpsertQuotaPolicy(ctx, q, p, version-1, fp, "stale-replay"); !errors.Is(err, ErrConflict) {
		t.Fatal("stale replay accepted", err)
	}
	count := func() int {
		var n int
		if e := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_temporary_history`).Scan(&n); e != nil {
			t.Fatal(e)
		}
		return n
	}
	if count() != 3 {
		t.Fatal("missing/extra mutation journal rows", count())
	}
	if _, err = s.pool.Exec(ctx, `ALTER TABLE gateway_control_audit ADD CONSTRAINT temporary_audit_failure CHECK(request_id<>'rollback-request')`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.UpsertQuotaPolicy(ctx, q, p, version, fp, "rollback-request"); err == nil {
		t.Fatal("audit failure did not fail mutation")
	}
	current, err := s.QuotaCatalog(ctx, q)
	if err != nil || current.Version != version || count() != 3 {
		t.Fatal("journal/config did not roll back atomically", err)
	}
	declared := config.CloneQuotaConfig(q)
	declared.Policies[0].TemporaryBudgetIncrease = p.TemporaryBudgetIncrease
	version, err = s.AdoptQuotaBase(ctx, declared, version, config.QuotaBaseFingerprint(declared), "adopt-declared")
	if err != nil {
		t.Fatal(err)
	}
	changed := config.CloneQuotaConfig(declared)
	changed.Policies[0].TemporaryBudgetIncrease.AmountUSD = "0.000002"
	current, err = s.QuotaCatalog(ctx, changed)
	if err != nil || !current.BaseMismatch || !current.BaseTemporaryIncreasePresent {
		t.Fatal("old adopted snapshot not retained on mismatch", err)
	}
	version, err = s.AdoptQuotaBase(ctx, changed, version, config.QuotaBaseFingerprint(changed), "adopt-changed")
	if err != nil {
		t.Fatal(err)
	}
	var before, after []byte
	var source, trace string
	if err = s.pool.QueryRow(ctx, `SELECT before_policy,after_policy,source,trace_id FROM gateway_quota_temporary_history WHERE request_id='adopt-changed'`).Scan(&before, &after, &source, &trace); err != nil {
		t.Fatal(err)
	}
	var l, r quotaTemporaryContext
	json.Unmarshal(before, &l)
	json.Unmarshal(after, &r)
	if source != "yaml" || trace != strings.Repeat("c", 32) || l.TemporaryBudgetIncrease.AmountUSD != "0.000001" || r.TemporaryBudgetIncrease.AmountUSD != "0.000002" {
		t.Fatal("YAML journal invented old context")
	}
	if _, err = s.DeleteQuotaPolicy(ctx, changed, p.ID, version, config.QuotaBaseFingerprint(changed), "revert-to-yaml"); err != nil {
		t.Fatal(err)
	}
	if count() != 6 {
		t.Fatal("clear/adoption/revert history incomplete", count())
	}
}
func TestQuotaTemporaryMaximumSnapshotPostgres(t *testing.T) {
	s, ctx, now := temporaryClockStore(t)
	q, a := temporaryTestProfile(now)
	q.Policies = nil
	alias := strings.Repeat("\x01", 96)
	a.Model = alias
	for i := 0; i < 128; i++ {
		q.Policies = append(q.Policies, config.QuotaPolicy{ID: strings.Repeat("p", 61) + fmt.Sprintf("%03d", i), Subject: "model", SubjectID: alias, TPM: 100000000, TPD: 100000000000, BudgetUSD: "0.1", BudgetPeriod: "lifetime", SoftBudget: true, AlertThresholds: []int{20, 40, 60, 80, 100}, TemporaryBudgetIncrease: &config.QuotaTemporaryBudgetIncrease{AmountUSD: "0.1", ExpiresAt: "9999-12-31T23:59:59.999999999Z"}})
	}
	a.EnforceTPM = true
	a.EnforceTPD = true
	a.LifetimeBudgetsEnabled = true
	if err := config.ValidateQuotaConfig(q); err != nil {
		t.Fatal("max public snapshot invalid", err)
	}
	if _, err := s.ReserveQuota(ctx, q, a); err != nil {
		t.Fatal(err)
	}
	var n, bytes int
	if err := s.pool.QueryRow(ctx, `SELECT jsonb_array_length(alert_policies),octet_length(alert_policies::text) FROM gateway_quota_reservations WHERE id=$1`, a.ID).Scan(&n, &bytes); err != nil || n != 128 || bytes <= 65536 || bytes > 262144 {
		t.Fatal("typed snapshot bound not sufficient", n, bytes, err)
	}
	t.Logf("actual PostgreSQL JSONB snapshot bytes=%d", bytes)
}
