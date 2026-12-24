package store

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/m7gtw/gateway/internal/config"
)

// This kills one positively identified backend of this test's Store, never the
// shared PostgreSQL server. The native standalone profile separately restarts
// the whole postmaster with a persistent volume and stable Docker DNS.
func TestPostgresRecoveryTypedFinalizationBackendLoss(t *testing.T) {
	base, ctx := inventoryTestStore(t)
	var schema string
	var schemaOID uint32
	if err := base.pool.QueryRow(ctx, `SELECT current_schema(),oid FROM pg_namespace WHERE nspname=current_schema()`).Scan(&schema, &schemaOID); err != nil {
		t.Fatal(err)
	}
	app := "recovery_" + schema
	cfg := base.pool.Config()
	cfg.MaxConns, cfg.MinConns = 1, 0
	cfg.ConnConfig.RuntimeParams["application_name"] = app
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{pool: pool}
	defer s.Close()
	observerCfg := cfg.ConnConfig.Copy()
	observerCfg.RuntimeParams["application_name"] = app + "_observer"
	observer, err := pgx.ConnectConfig(ctx, observerCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.Background())
	// Same application name is deliberate: a broad application-name kill would
	// terminate this peer too. PID and backend_start must narrow the operation.
	peer, err := pgx.ConnectConfig(ctx, cfg.ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close(context.Background())
	var peerPID, observerPID int32
	if err := peer.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&peerPID); err != nil {
		t.Fatal(err)
	}
	if err := observer.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&observerPID); err != nil {
		t.Fatal(err)
	}
	team, err := s.CreateTeam(ctx, "Backend recovery history", "recovery-team")
	if err != nil {
		t.Fatal(err)
	}
	const quotaID = "11111111111111111111111111111111"
	q := config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "restart_budget", Subject: "team", SubjectID: team.ID, BudgetUSD: "1", BudgetPeriod: "day"}}, Rates: []config.QuotaRate{{ProviderID: "test", Model: "upstream", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "restart_approved"}}}
	if err := config.ValidateQuotaConfig(q); err != nil {
		t.Fatal(err)
	}
	reservation, err := s.ReserveQuota(ctx, q, QuotaAdmission{ID: quotaID, RequestID: "recovery-settled", KeyID: "contract_key", TeamID: team.ID, Model: "public", ProviderID: "test", UpstreamModel: "upstream", Connection: strings.Repeat("a", 64), InputTokens: 3, OutputTokens: 2, EnforceBudget: true})
	if err != nil || reservation == nil {
		t.Fatalf("positive committed quota prerequisite: %v", err)
	}
	if err := s.SettleQuotaTokens(ctx, quotaID, &config.QuotaTokens{Input: 3, Output: 2}, true, false); err != nil {
		t.Fatal(err)
	}
	finance := func() string {
		t.Helper()
		var snapshot string
		if err := observer.QueryRow(ctx, `SELECT jsonb_build_object('reservation',(SELECT to_jsonb(q) FROM gateway_quota_reservations q WHERE id=$1),'counters',(SELECT jsonb_agg(to_jsonb(c) ORDER BY subject,subject_id,dimension,window_start) FROM gateway_quota_counters c))::text`, quotaID).Scan(&snapshot); err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	var settled string
	var units int64
	if err := observer.QueryRow(ctx, `SELECT state,actual_units FROM gateway_quota_reservations WHERE id=$1`, quotaID).Scan(&settled, &units); err != nil || settled != "settled" || units != 5_000_000 {
		t.Fatalf("settlement prerequisite: %s %d %v", settled, units, err)
	}
	committedFinance := finance()
	input, output := int64(3), int64(2)
	event := UsageEvent{At: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), RequestID: "recovery-history", TraceID: "recovery-trace", Principal: "contract", KeyID: "contract_key", Team: team.ID, Operation: "chat", Model: "public", Provider: "test", Status: 200, InputTokens: &input, OutputTokens: &output}
	rate := RateSnapshot{ProviderID: "test", ModelID: "upstream", Connection: "history-revision", Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "1", Source: "manual", SourceURL: "https://example.com/pricing", EffectiveFrom: "2026-01-01T00:00:00Z", Manual: true}
	valuation := EvaluateUsage(event, &rate, "")
	if valuation.State != "known" {
		t.Fatal("positive valuation prerequisite")
	}
	const historyID = "22222222222222222222222222222222"
	if err := s.BeginDurableUsage(ctx, historyID, event, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.FinalizeDurableUsage(ctx, historyID, event, &valuation, false); err != nil {
		t.Fatal(err)
	}
	// Counts alone cannot detect a completed row being rewritten during the
	// interrupted transaction or recovery. Preserve every field, including the
	// prior observation, immutable rate, valuation and receipt timestamps.
	history := func() string {
		t.Helper()
		var snapshot string
		if err := observer.QueryRow(ctx, `SELECT jsonb_build_object('event',to_jsonb(e),'valuation',to_jsonb(v),'rate',to_jsonb(r),'receipt',to_jsonb(d))::text FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id JOIN gateway_usage_rate_snapshots r ON r.id=v.rate_snapshot_id JOIN gateway_durable_usage d ON d.internal_event_id=e.internal_event_id WHERE e.internal_event_id=$1`, historyID).Scan(&snapshot); err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	committedHistory := history()
	const targetID = "33333333333333333333333333333333"
	event.RequestID, rate.Connection = "recovery-interrupted", "target-revision"
	valuation = EvaluateUsage(event, &rate, "")
	if err := s.BeginDurableUsage(ctx, targetID, event, nil); err != nil {
		t.Fatal(err)
	}
	const lockPart = 150015
	if _, err := observer.Exec(ctx, `SELECT pg_advisory_lock($1,$2)`, int32(schemaOID), lockPart); err != nil {
		t.Fatal(err)
	}
	unlock := func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = observer.Exec(cleanup, `SELECT pg_advisory_unlock($1,$2)`, int32(schemaOID), lockPart)
	}
	defer unlock()
	if _, err := observer.Exec(ctx, `CREATE FUNCTION recovery_final_write_barrier() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.internal_event_id='33333333333333333333333333333333' THEN
  IF NOT EXISTS(SELECT 1 FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id JOIN gateway_usage_rate_snapshots r ON r.id=v.rate_snapshot_id WHERE e.internal_event_id=NEW.internal_event_id AND v.state='known') THEN RAISE EXCEPTION 'late-write prerequisite missing'; END IF;
  PERFORM pg_advisory_xact_lock((SELECT oid::int FROM pg_namespace WHERE nspname=current_schema()),150015);
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER recovery_final_write_barrier BEFORE UPDATE ON gateway_durable_usage FOR EACH ROW EXECUTE FUNCTION recovery_final_write_barrier()`); err != nil {
		t.Fatal(err)
	}
	result, finished := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(finished)
		result <- s.FinalizeDurableUsage(ctx, targetID, event, &valuation, false)
	}()
	defer func() { unlock(); <-finished }()
	var victimPID int32
	var victimStart time.Time
	for {
		err = observer.QueryRow(ctx, `SELECT a.pid,a.backend_start FROM pg_stat_activity a JOIN pg_locks l ON l.pid=a.pid WHERE a.datname=current_database() AND a.application_name=$1 AND l.locktype='advisory' AND l.classid=$2::oid AND l.objid=$3::oid AND NOT l.granted AND $4=ANY(pg_blocking_pids(a.pid))`, app, schemaOID, uint32(lockPart), observerPID).Scan(&victimPID, &victimStart)
		if err == nil {
			break
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		select {
		case err := <-result:
			t.Fatalf("typed finalization returned before its causal barrier: %v", err)
		case <-ctx.Done():
			t.Fatal("owned last-write waiter was not observed")
		default:
			runtime.Gosched()
		}
	}
	if victimPID == peerPID || victimPID == observerPID {
		t.Fatal("attempted to target a non-victim session")
	}
	terminate := func(start time.Time) bool {
		t.Helper()
		var killed bool
		if err := observer.QueryRow(ctx, `SELECT coalesce((SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE pid=$1 AND backend_start=$2 AND application_name=$3 AND datname=current_database()),false)`, victimPID, start, app).Scan(&killed); err != nil {
			t.Fatal(err)
		}
		return killed
	}
	if terminate(victimStart.Add(time.Microsecond)) {
		t.Fatal("stale backend_start guard terminated a session")
	}
	if !terminate(victimStart) {
		t.Fatal("positively owned waiter was not terminated")
	}
	if err := <-result; err == nil {
		t.Fatal("killed typed mutation acknowledged a commit")
	}
	if err := peer.Ping(ctx); err != nil {
		t.Fatalf("same-name unrelated peer was terminated: %v", err)
	}
	assertState := func(want int, state string) {
		t.Helper()
		var events, rates, values int
		var targetState, historyState string
		if err := observer.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_usage_events),(SELECT count(*) FROM gateway_usage_rate_snapshots),(SELECT count(*) FROM gateway_usage_valuations),(SELECT state FROM gateway_durable_usage WHERE internal_event_id=$1),(SELECT state FROM gateway_durable_usage WHERE internal_event_id=$2)`, targetID, historyID).Scan(&events, &rates, &values, &targetState, &historyState); err != nil {
			t.Fatal(err)
		}
		if events != want || rates != want || values != want || targetState != state || historyState != "completed" || finance() != committedFinance || history() != committedHistory {
			t.Fatalf("rollback/recovery crossed commit boundaries: %d/%d/%d target=%s history=%s", events, rates, values, targetState, historyState)
		}
	}
	assertState(1, "pending")
	if _, err := observer.Exec(ctx, `DROP TRIGGER recovery_final_write_barrier ON gateway_durable_usage; DROP FUNCTION recovery_final_write_barrier()`); err != nil {
		t.Fatal(err)
	}
	unlock()
	var recoveredPID int32
	if err := s.pool.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&recoveredPID); err != nil || recoveredPID == victimPID {
		t.Fatalf("same Store pool did not reconnect: %d %v", recoveredPID, err)
	}
	if teams, err := s.ListTeams(ctx); err != nil || len(teams) != 1 || teams[0].ID != team.ID {
		t.Fatalf("committed authority history lost: %v", err)
	}
	assertState(1, "pending")
	for range 2 {
		if err := s.FinalizeDurableUsage(ctx, targetID, event, &valuation, false); err != nil {
			t.Fatal(err)
		}
		assertState(2, "completed")
	}
	changed := event
	changed.Status = 502
	if err := s.FinalizeDurableUsage(ctx, targetID, changed, &valuation, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("divergent recovery retry did not conflict: %v", err)
	}
	assertState(2, "completed")
}
