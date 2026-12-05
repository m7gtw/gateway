package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"testing"
)

func TestRealtimePolicyCASAuditStrictReadAndMigrationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	history := pendingMigrationHistory(t, ctx, s)
	if _, ok := history[98]; !ok {
		t.Fatal("realtime_policy schema missing")
	}
	// The preceding production schema is identical after removing only the new,
	// empty additive object/history. A real old-binary upgrade is separate proof.
	if _, err := s.pool.Exec(ctx, `DROP TABLE gateway_realtime_policy_override;DELETE FROM gateway_schema_migrations WHERE version=98`); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	upgraded := pendingMigrationHistory(t, ctx, s)
	for id, stamp := range history {
		if id != 98 && upgraded[id] != stamp {
			t.Fatal("upgrade changed older migration history")
		}
	}
	before, err := s.ControlSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	warn := config.RealtimePolicy{MaxSession: "1m", MaxSessionsPerKey: 2, KeySessionLimits: map[string]int{}, DefaultMaxOutputTokens: 77}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.SetRealtimePolicy(cancelled, &warn, before.Version, "cancelled"); err == nil {
		t.Fatal("cancelled transaction succeeded")
	}
	still, err := s.ControlSnapshot(ctx)
	if err != nil || still.Version != before.Version || still.RealtimePolicy != nil {
		t.Fatal("cancelled transaction changed configuration")
	}

	version, err := s.SetRealtimePolicy(WithAuditActor(ctx, "realtime_policy-fixture-admin"), &warn, before.Version, "realtime_policy-request")
	if err != nil {
		t.Fatal(err)
	}
	after, err := s.ControlSnapshot(ctx)
	if err != nil || after.RealtimePolicy == nil || after.RealtimePolicy.DefaultMaxOutputTokens != 77 || after.Version != version {
		t.Fatal("stored realtime_policy roundtrip")
	}
	if _, err := s.SetRealtimePolicy(ctx, &warn, before.Version, "stale"); !errors.Is(err, ErrConflict) {
		t.Fatal("stale realtime_policy CAS accepted")
	}
	bad := warn
	bad.MaxSession = "1s"
	if _, err := s.SetRealtimePolicy(ctx, &bad, version, "invalid"); err == nil {
		t.Fatal("invalid stored API enum accepted")
	}
	var actor, request string
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT actor,request_id FROM gateway_control_audit WHERE action='realtime_policy.set' AND version=$1`, version).Scan(&actor, &request); err != nil || actor != "realtime_policy-fixture-admin" || request != "realtime_policy-request" {
		t.Fatal("audit actor/request missing")
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE target_id='realtime_policy'`).Scan(&count); err != nil || count != 1 {
		t.Fatal("failed writes audited/mutated")
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_realtime_policy_override SET body='{"private-stored-canary":true}'::jsonb WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ControlSnapshot(ctx); err == nil || err.Error() != "invalid persisted realtime_policy override" {
		t.Fatal("corrupt stored level accepted or exposed")
	}
	if _, err := s.SetRealtimePolicy(ctx, nil, version, "realtime_policy-revert"); err != nil {
		t.Fatal(err)
	}
	after, err = s.ControlSnapshot(ctx)
	if err != nil || after.RealtimePolicy != nil {
		t.Fatal("revert retained override")
	}
	if _, err := s.SetRealtimePolicy(ctx, nil, after.Version, "missing"); !errors.Is(err, ErrRealtimePolicyNotFound) {
		t.Fatal("missing revert mutated version")
	}
}
