package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"testing"
)

func TestLogDestinationPolicyCASAuditStrictReadAndMigrationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	history := pendingMigrationHistory(t, ctx, s)
	if _, ok := history[99]; !ok {
		t.Fatal("log_destination_policy schema missing")
	}
	// The preceding production schema is identical after removing only the new,
	// empty additive object/history. A real old-binary upgrade is separate proof.
	if _, err := s.pool.Exec(ctx, `DROP TABLE gateway_log_destination_policy_override;DELETE FROM gateway_schema_migrations WHERE version=99`); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	upgraded := pendingMigrationHistory(t, ctx, s)
	for id, stamp := range history {
		if id != 99 && upgraded[id] != stamp {
			t.Fatal("upgrade changed older migration history")
		}
	}
	before, err := s.ControlSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	warn := config.LogDestinationPolicy{{ID: "export", TemplateID: "http", FlushSeconds: 1, MaxBatch: 1, Prefix: "", Service: ""}}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.SetLogDestinationPolicy(cancelled, &warn, before.Version, "cancelled"); err == nil {
		t.Fatal("cancelled transaction succeeded")
	}
	still, err := s.ControlSnapshot(ctx)
	if err != nil || still.Version != before.Version || still.LogDestinationPolicy != nil {
		t.Fatal("cancelled transaction changed configuration")
	}

	version, err := s.SetLogDestinationPolicy(WithAuditActor(ctx, "log_destination_policy-fixture-admin"), &warn, before.Version, "log_destination_policy-request")
	if err != nil {
		t.Fatal(err)
	}
	after, err := s.ControlSnapshot(ctx)
	if err != nil || after.LogDestinationPolicy == nil || (*after.LogDestinationPolicy)[0].MaxBatch != 1 || after.Version != version {
		t.Fatal("stored log_destination_policy roundtrip")
	}
	if _, err := s.SetLogDestinationPolicy(ctx, &warn, before.Version, "stale"); !errors.Is(err, ErrConflict) {
		t.Fatal("stale log_destination_policy CAS accepted")
	}
	bad := warn
	bad = config.CloneLogDestinationPolicy(bad)
	bad[0].MaxBatch = 5001
	if _, err := s.SetLogDestinationPolicy(ctx, &bad, version, "invalid"); err == nil {
		t.Fatal("invalid stored API enum accepted")
	}
	var actor, request string
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT actor,request_id FROM gateway_control_audit WHERE action='log_destination_policy.set' AND version=$1`, version).Scan(&actor, &request); err != nil || actor != "log_destination_policy-fixture-admin" || request != "log_destination_policy-request" {
		t.Fatal("audit actor/request missing")
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE target_id='log_destination_policy'`).Scan(&count); err != nil || count != 1 {
		t.Fatal("failed writes audited/mutated")
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_log_destination_policy_override SET body='{"private-stored-canary":true}'::jsonb WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ControlSnapshot(ctx); err == nil || err.Error() != "invalid persisted log_destination_policy override" {
		t.Fatal("corrupt stored level accepted or exposed")
	}
	if _, err := s.SetLogDestinationPolicy(ctx, nil, version, "log_destination_policy-revert"); err != nil {
		t.Fatal(err)
	}
	after, err = s.ControlSnapshot(ctx)
	if err != nil || after.LogDestinationPolicy != nil {
		t.Fatal("revert retained override")
	}
	if _, err := s.SetLogDestinationPolicy(ctx, nil, after.Version, "missing"); !errors.Is(err, ErrLogDestinationPolicyNotFound) {
		t.Fatal("missing revert mutated version")
	}
}
