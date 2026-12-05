package store

import (
	"errors"
	"runtime"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Observe a real lock waiter before changing activation state; no sleep makes
// the verdict depend on request scheduling or a timing margin.
func TestFeatureGrantIndependentBlockedWriterRevalidatesLicensePostgres(t *testing.T) {
	for _, terminal := range []string{"version", "trial"} {
		t.Run(terminal, func(t *testing.T) {
			s, ctx := inventoryTestStore(t)
			admin := ownershipUser(t, s, ctx, "admin")
			var version int64
			if e := s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&version); e != nil {
				t.Fatal(e)
			}
			trial := ""
			if terminal == "trial" {
				trial = "independent-trial"
				if _, e := s.pool.Exec(ctx, `INSERT INTO gateway_license_trials(license_id,fingerprint,activated_at,expires_at,last_seen_at,status) VALUES($1,repeat('a',64),1,1209601,1,'valid')`, trial); e != nil {
					t.Fatal(e)
				}
			}
			guarded := WithEntitlementGrantVersion(WithEntitlementGrantGuard(ctx, func(before, after []string) error { return nil }), version, trial, "chat_completions")
			hold, e := s.pool.Begin(ctx)
			if e != nil {
				t.Fatal(e)
			}
			defer hold.Rollback(ctx)
			var blocker int
			if e = hold.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&blocker); e != nil {
				t.Fatal(e)
			}
			if _, e = hold.Exec(ctx, `SELECT id FROM gateway_console_users WHERE id=$1 FOR UPDATE`, admin); e != nil {
				t.Fatal(e)
			}
			done := make(chan error, 1)
			plan := config.EntitlementPlan{ID: "independent", Name: "Independent grant", Rights: []string{"chat_completions"}}
			go func() {
				_, err := s.SetEntitlementPlan(guarded, config.PlanEntitlementsConfig{}, plan, 0, false, admin, "independent-blocked-grant")
				done <- err
			}()
			for {
				var waiting bool
				e = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1::integer=ANY(pg_blocking_pids(pid)) AND query LIKE '%SELECT role FROM gateway_console_users%')`, blocker).Scan(&waiting)
				if e != nil {
					t.Fatal(e)
				}
				if waiting {
					break
				}
				select {
				case e := <-done:
					t.Fatal("writer did not wait", e)
				case <-ctx.Done():
					t.Fatal("writer barrier unavailable", ctx.Err())
				default:
					runtime.Gosched()
				}
			}
			if terminal == "version" {
				cipher := []byte("synthetic activation replacement")
				if _, e = s.SetLicense(ctx, &cipher, version, "independent-license-change"); e != nil {
					t.Fatal(e)
				}
			} else {
				if _, e = s.pool.Exec(ctx, `UPDATE gateway_license_trials SET status='expired' WHERE license_id=$1`, trial); e != nil {
					t.Fatal(e)
				}
			}
			if e = hold.Commit(ctx); e != nil {
				t.Fatal(e)
			}
			e = <-done
			expected := ErrConflict
			if terminal == "trial" {
				expected = ErrEntitlementLicense
			}
			if !errors.Is(e, expected) {
				t.Fatal("stale activation granted after lock wait", e)
			}
			var count int
			if e = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_entitlement_plans WHERE id='independent'`).Scan(&count); e != nil || count != 0 {
				t.Fatal("refused grant committed", count, e)
			}
			if e = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE request_id='independent-blocked-grant'`).Scan(&count); e != nil || count != 0 {
				t.Fatal("refused grant audited as success", count, e)
			}
			// Restricting an existing plan is not new growth and remains available
			// even when the captured activation version is stale/terminal.
			if _, e = s.SetEntitlementPlan(ctx, config.PlanEntitlementsConfig{}, plan, 0, false, "", "independent-existing"); e != nil {
				t.Fatal(e)
			}
			plan.Rights = []string{}
			if _, e = s.SetEntitlementPlan(guarded, config.PlanEntitlementsConfig{}, plan, 1, false, "", "independent-restrict"); e != nil {
				t.Fatal("restriction unavailable", e)
			}
		})
	}
}
