package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/usagerepo"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type retentionFixture struct {
	rotationFixture
	conn *pgx.Conn
	base config.MetadataRetentionConfig
}

func newRetentionFixture(t *testing.T) retentionFixture {
	t.Helper()
	f := newRotationFixture(t)
	conn, err := pgx.Connect(context.Background(), f.url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	base := config.MetadataRetentionConfig{Revision: 1, RetainDays: 7, BatchSize: 3, Interval: "10m"}
	f.server.base.MetadataRetention = base
	f.server.base.Features["metadata_retention"] = true
	f.server.config.Store(f.server.base)
	if err = f.server.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	return retentionFixture{f, conn, base}
}
func (f retentionFixture) due(t *testing.T) {
	t.Helper()
	if _, err := f.db.RunRetentionBatch(context.Background(), f.base, true, "prepare"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.conn.Exec(context.Background(), `UPDATE gateway_metadata_retention SET next_run_at=clock_timestamp()-interval '1 minute' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
}
func (f retentionFixture) event(t *testing.T, id string, age time.Duration, durable, uncertain bool) {
	t.Helper()
	e := store.UsageEvent{At: time.Now().Add(-age), RequestID: "same-client-id", Principal: "synthetic", KeyID: "synthetic-key", Team: "platform", Operation: "embeddings", Model: "public", Provider: "a", Status: 200, DurationMS: 10}
	tokens := int64(1)
	e.InputTokens = &tokens
	e.OutputTokens = &tokens
	rate := &store.RateSnapshot{ProviderID: "a", ModelID: "model", Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "1", Source: "manual"}
	v := store.EvaluateUsage(e, rate, "")
	if uncertain {
		v = usagerepo.EvaluateUsageWithEvidence(e, rate, usagerepo.DurableOutcomeIndeterminate, usagerepo.EstimateEvidence{})
	}
	if durable {
		if err := f.db.BeginDurableUsage(context.Background(), id, e, nil); err != nil {
			t.Fatal(err)
		}
		if err := f.db.FinalizeDurableUsage(context.Background(), id, e, &v, uncertain); err != nil {
			t.Fatal(err)
		}
		if _, err := f.conn.Exec(context.Background(), `UPDATE gateway_durable_usage SET accepted_at=$2::timestamptz,lease_until=$2::timestamptz+interval '5 minutes',finalized_at=$2::timestamptz,updated_at=$2::timestamptz WHERE internal_event_id=$1`, id, e.At); err != nil {
			t.Fatal(err)
		}
	} else if err := f.db.RecordValuedUsage(context.Background(), id, e, v); err != nil {
		t.Fatal(err)
	}
}
func (f retentionFixture) count(t *testing.T, table string) int {
	t.Helper()
	allowed := map[string]bool{"gateway_usage_events": true, "gateway_usage_valuations": true, "gateway_usage_rate_snapshots": true, "gateway_durable_usage": true, "gateway_teams": true, "gateway_control_audit": true}
	if !allowed[table] {
		t.Fatal("invalid fixture table")
	}
	var n int
	if err := f.conn.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
func TestMetadataRetentionBundlesBoundedCadenceAndPreservesRatesProofWithPostgres(t *testing.T) {
	f := newRetentionFixture(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		f.event(t, fmt.Sprintf("%032x", i+1), 10*24*time.Hour, true, i == 2)
	}
	f.event(t, fmt.Sprintf("%032x", 4), 10*24*time.Hour, false, false)
	f.event(t, fmt.Sprintf("%032x", 5), time.Hour, true, false)
	// A crash/reconciliation without final observation is preserved
	// indefinitely, and so is the request row recovery records for it.
	pendingID := fmt.Sprintf("%032x", 6)
	e := store.UsageEvent{At: time.Now().Add(-30 * 24 * time.Hour), RequestID: "same-client-id", Principal: "synthetic", KeyID: "synthetic-key", Team: "platform", Operation: "embeddings", Model: "public"}
	attempt := valuationAttempt{rate: valuationRate(), model: "upstream", inputPayload: []byte(`{"input":"hello"}`)}
	estimate := attempt.recoveryEstimate()
	if estimate == nil {
		t.Fatal("priced receipt fixture has no recovery estimate")
	}
	if err := f.db.BeginDurableUsage(ctx, pendingID, e, estimate); err != nil {
		t.Fatal(err)
	}
	if _, err := f.conn.Exec(ctx, `UPDATE gateway_durable_usage SET accepted_at=$2,lease_until=$2 WHERE internal_event_id=$1`, pendingID, e.At); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReconcileDurableUsage(ctx, 10); err != nil {
		t.Fatal(err)
	}
	rates, teams := f.count(t, "gateway_usage_rate_snapshots"), f.count(t, "gateway_teams")
	preview, err := f.db.PreviewRetention(ctx, f.base)
	if err != nil || preview.EligibleUsageSample != 4 || preview.EligibleReceiptsSample != 3 {
		t.Fatalf("preview %+v %v", preview, err)
	}
	if f.count(t, "gateway_usage_events") != 6 {
		t.Fatal("preview changed data")
	}
	first, err := f.db.RunRetentionBatch(ctx, f.base, true, "first-not-due")
	if err != nil || first.Skipped != "not_due" || f.count(t, "gateway_usage_events") != 6 {
		t.Fatal("activation deleted before one interval")
	}
	f.due(t)
	run, err := f.db.RunRetentionBatch(ctx, f.base, true, "purge-bundle")
	if err != nil || run.DeletedUsage != 3 || run.DeletedReceipts != 3 {
		t.Fatalf("batch %+v %v", run, err)
	}
	// The interrupted request's row stays with its unfinished
	// receipt, valuation included.
	if f.count(t, "gateway_usage_valuations") != 3 || f.count(t, "gateway_usage_events") != 3 || f.count(t, "gateway_durable_usage") != 2 {
		t.Fatal("bundle was incomplete or exceeded batch")
	}
	if f.count(t, "gateway_usage_rate_snapshots") != rates || f.count(t, "gateway_teams") != teams {
		t.Fatal("retention removed prices or identities")
	}
	if next, err := f.db.RunRetentionBatch(ctx, f.base, true, "not-due"); err != nil || next.Skipped != "not_due" {
		t.Fatal("cadence ignored")
	}
	f.due(t)
	run, err = f.db.RunRetentionBatch(ctx, f.base, true, "purge-legacy")
	if err != nil || run.DeletedUsage != 1 || run.DeletedReceipts != 0 {
		t.Fatal("legacy usage not retained independently")
	}
	if f.count(t, "gateway_durable_usage") != 2 || f.count(t, "gateway_usage_rate_snapshots") != rates {
		t.Fatal("unfinished proof or rate snapshot removed")
	}
	var state, amount string
	var basis []string
	if err := f.conn.QueryRow(ctx, `SELECT v.state, v.amount_usd::text, v.basis
FROM gateway_usage_events u JOIN gateway_usage_valuations v ON v.usage_id=u.id
WHERE u.internal_event_id=$1`, pendingID).Scan(&state, &amount, &basis); err != nil ||
		state != "estimated" || strings.TrimRight(amount, "0") != "0.00000125" || len(basis) == 0 {
		t.Fatalf("unfinished valuation lost its estimate: %q %q %v, error=%v", state, amount, basis, err)
	}
}
func TestMetadataRetentionEpochFenceOptInAndSharedDisableWithPostgres(t *testing.T) {
	f := newRetentionFixture(t)
	ctx := context.Background()
	f.event(t, fmt.Sprintf("%032x", 11), 10*24*time.Hour, true, false)
	f.due(t)
	for _, enabled := range []bool{false, false} {
		run, err := f.db.RunRetentionBatch(ctx, f.base, enabled, "disabled")
		if err != nil || run.Skipped != "disabled" {
			t.Fatal("flag off failed")
		}
	}
	if _, err := f.conn.Exec(ctx, `INSERT INTO gateway_feature_overrides(id,enabled) VALUES('metadata_retention',false)`); err != nil {
		t.Fatal(err)
	}
	if run, err := f.db.RunRetentionBatch(ctx, f.base, true, "stale-replica-flag"); err != nil || run.Skipped != "disabled" {
		t.Fatal("stale enabled replica ignored shared off switch")
	}
	if _, err := f.conn.Exec(ctx, `DELETE FROM gateway_feature_overrides WHERE id='metadata_retention'`); err != nil {
		t.Fatal(err)
	}
	conflicting := f.base
	conflicting.RetainDays = 90
	if _, err := f.db.RunRetentionBatch(ctx, conflicting, true, "conflict"); !errors.Is(err, store.ErrRetentionBase) {
		t.Fatal("equal epoch different base accepted")
	}
	if _, err := f.db.RunRetentionBatch(ctx, f.base, true, "old-continues"); !errors.Is(err, store.ErrRetentionBase) {
		t.Fatal("conflicting base did not fence original replica")
	}
	newer := conflicting
	newer.Revision++
	if run, err := f.db.RunRetentionBatch(ctx, newer, true, "new-base"); err != nil || run.Skipped != "not_due" {
		t.Fatalf("new base did not resolve fence %+v %v", run, err)
	}
	if _, err := f.db.RunRetentionBatch(ctx, f.base, true, "stale-base"); !errors.Is(err, store.ErrRetentionBase) {
		t.Fatal("old epoch resumed deleting")
	}
	if f.count(t, "gateway_usage_events") != 1 {
		t.Fatal("fence/disable removed metadata")
	}
	view, err := f.db.Retention(ctx, newer)
	if err != nil {
		t.Fatal(err)
	}
	preserve := config.RetentionPolicy{RetainDays: 0, BatchSize: 250, Interval: "1m"}
	view, err = f.db.SetRetention(ctx, newer, &preserve, view.Version, false, "", "preserve")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.db.SetRetention(ctx, newer, nil, view.Version, false, "", "unconfirmed-revert"); !errors.Is(err, store.ErrRetentionConfirmation) {
		t.Fatal("destructive reversion lacked confirmation")
	}
	if run, err := f.db.RunRetentionBatch(ctx, newer, true, "preserving"); err != nil || run.Skipped != "preserve" {
		t.Fatal("zero did not preserve")
	}
}
func TestMetadataRetentionConcurrentWorkersRollbackAndLateFinalizeWithPostgres(t *testing.T) {
	f := newRetentionFixture(t)
	ctx := context.Background()
	f.event(t, fmt.Sprintf("%032x", 21), 10*24*time.Hour, true, false)
	f.due(t)
	if _, err := f.conn.Exec(ctx, `CREATE FUNCTION retention_audit_failure() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.request_id='fail-purge' THEN RAISE EXCEPTION 'synthetic audit failure'; END IF; RETURN NEW; END $$; CREATE TRIGGER retention_audit_failure BEFORE INSERT ON gateway_control_audit FOR EACH ROW EXECUTE FUNCTION retention_audit_failure()`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.RunRetentionBatch(ctx, f.base, true, "fail-purge"); err == nil {
		t.Fatal("purge succeeded without audit")
	}
	if f.count(t, "gateway_usage_events") != 1 || f.count(t, "gateway_usage_valuations") != 1 || f.count(t, "gateway_durable_usage") != 1 {
		t.Fatal("failed purge leaked partial deletes")
	}
	var wg sync.WaitGroup
	results := make(chan store.RetentionRun, 2)
	failures := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, e := f.db.RunRetentionBatch(ctx, f.base, true, "concurrent")
			results <- r
			failures <- e
		}()
	}
	wg.Wait()
	close(results)
	close(failures)
	deleted := int64(0)
	for r := range results {
		deleted += r.DeletedUsage
	}
	for e := range failures {
		if e != nil {
			t.Fatal(e)
		}
	}
	if deleted != 1 {
		t.Fatal("workers did not share one bounded batch/cadence")
	}
	// A late final observation starts its own retention age, independent of request ID.
	id := fmt.Sprintf("%032x", 22)
	event := store.UsageEvent{At: time.Now().Add(-30 * 24 * time.Hour), RequestID: "same-client-id", Principal: "synthetic", KeyID: "synthetic-key", Team: "platform", Operation: "embeddings", Model: "public", Status: 200, DurationMS: 10}
	if err := f.db.BeginDurableUsage(ctx, id, event, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.db.FinalizeDurableUsage(ctx, id, event, nil, false); err != nil {
		t.Fatal(err)
	}
	f.due(t)
	if run, err := f.db.RunRetentionBatch(ctx, f.base, true, "late-finalize"); err != nil || run.DeletedUsage != 0 {
		t.Fatal("late finalization was immediately deleted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := f.db.RunRetentionBatch(cancelled, f.base, true, "cancelled"); err == nil {
		t.Fatal("cancelled purge accepted")
	}
}
func TestMetadataRetentionAPIAdminCSRFVersionAndShutdownWithPostgres(t *testing.T) {
	f := newRetentionFixture(t)
	get := func() *httptest.ResponseRecorder {
		return adminProviderRequest(f.server, "GET", "/api/v1/admin/retention", f.cookie, "", "")
	}
	if got := get(); got.Code != 200 || got.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("GET %d %s", got.Code, got.Body.String())
	}
	body := func(version int64, confirmed bool) string {
		raw, _ := json.Marshal(map[string]any{"version": version, "base_fingerprint": f.base.Fingerprint(), "policy": config.RetentionPolicy{RetainDays: 7, BatchSize: 3, Interval: "1m"}, "confirm_delete_expired_metadata": confirmed})
		return string(raw)
	}
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/retention", f.cookie, "", body(0, true)); got.Code != 403 {
		t.Fatal("CSRF missing accepted")
	}
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/retention", f.cookie, f.csrf, body(0, false)); got.Code != 400 {
		t.Fatalf("confirmation bypassed: %d", got.Code)
	}
	for _, role := range []string{"viewer", "operator", "user", "team_viewer", "team_admin"} {
		var teams []string
		if role == "user" || strings.HasPrefix(role, "team_") {
			teams = []string{"platform"}
		}
		u := entitlementConsoleUser(t, f.rotationFixture, role, teams)
		for _, path := range []string{"/retention", "/retention/preview"} {
			if got := adminProviderRequest(f.server, "GET", "/api/v1/admin"+path, u.Cookie, "", ""); got.Code != 403 {
				t.Fatalf("%s read retention %d", role, got.Code)
			}
		}
	}
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/retention", f.cookie, f.csrf, body(0, true)); got.Code != 204 {
		t.Fatalf("PUT %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/retention", f.cookie, f.csrf, body(0, true)); got.Code != 409 {
		t.Fatal("stale policy version accepted")
	}
	if got := adminProviderRequest(f.server, "GET", "/api/v1/admin/retention/preview?team=other", f.cookie, "", ""); got.Code != 400 {
		t.Fatal("arbitrary preview filters accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := f.server.StartMetadataRetention(ctx)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("worker did not stop")
	}
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["metadata_retention"] = false })
	if got := get(); got.Code != 404 {
		t.Fatal("flag off ignored")
	}
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["metadata_retention"] = true })
	// The outage is checked last: since native MFA a session read
	// needs PostgreSQL too, so with the pool closed every admin read is 503.
	f.db.Close()
	if got := get(); got.Code != 503 {
		t.Fatal("database outage fabricated retention state")
	}
}

func TestMetadataRetentionPreviewIsBoundedWithoutMutatingLargeLegacyBacklogWithPostgres(t *testing.T) {
	f := newRetentionFixture(t)
	ctx := context.Background()
	if _, err := f.conn.Exec(ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms) SELECT clock_timestamp()-interval '10 days','repeat-correlation','','synthetic','synthetic-key','platform','embeddings','public','a',200,1 FROM generate_series(1,1005)`); err != nil {
		t.Fatal(err)
	}
	preview, err := f.db.PreviewRetention(ctx, f.base)
	if err != nil || preview.EligibleUsageSample != 1000 || !preview.Truncated || preview.EligibleReceiptsSample != 0 {
		t.Fatalf("bounded preview %+v %v", preview, err)
	}
	if f.count(t, "gateway_usage_events") != 1005 {
		t.Fatal("preview deleted metadata")
	}
	zero := f.base
	zero.RetainDays = 0
	view, err := f.db.Retention(ctx, zero)
	if err != nil || view.Effective.RetainDays != 0 {
		t.Fatal("unpublished zero policy should preserve")
	}
	preview, err = f.db.PreviewRetention(ctx, zero)
	if err != nil || !preview.Preserving || preview.Cutoff != nil || preview.EligibleUsageSample != 0 {
		t.Fatal("zero policy produced a destructive preview")
	}
}
