package store

import (
	"context"
	"errors"
	"testing"
)

func TestLoggingOverrideCASAuditStrictReadAndMigrationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	history := pendingMigrationHistory(t, ctx, s)
	if _, ok := history[97]; !ok {
		t.Fatal("logging schema missing")
	}
	// The preceding production schema is identical after removing only the new,
	// empty additive object/history. A real old-binary upgrade is separate proof.
	if _, err := s.pool.Exec(ctx, `DROP TABLE gateway_logging_override;DELETE FROM gateway_schema_migrations WHERE version=97`); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	upgraded := pendingMigrationHistory(t, ctx, s)
	for id, stamp := range history {
		if id != 97 && upgraded[id] != stamp {
			t.Fatal("upgrade changed older migration history")
		}
	}
	before, err := s.ControlSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	warn := "warn"
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.SetLogging(cancelled, &warn, before.Version, "cancelled"); err == nil {
		t.Fatal("cancelled transaction succeeded")
	}
	still, err := s.ControlSnapshot(ctx)
	if err != nil || still.Version != before.Version || still.LoggingLevel != nil {
		t.Fatal("cancelled transaction changed configuration")
	}

	version, err := s.SetLogging(WithAuditActor(ctx, "logging-fixture-admin"), &warn, before.Version, "logging-request")
	if err != nil {
		t.Fatal(err)
	}
	after, err := s.ControlSnapshot(ctx)
	if err != nil || after.LoggingLevel == nil || *after.LoggingLevel != "warn" || after.Version != version {
		t.Fatal("stored logging roundtrip")
	}
	if _, err := s.SetLogging(ctx, &warn, before.Version, "stale"); !errors.Is(err, ErrConflict) {
		t.Fatal("stale logging CAS accepted")
	}
	bad := "INFO"
	if _, err := s.SetLogging(ctx, &bad, version, "invalid"); err == nil {
		t.Fatal("invalid stored API enum accepted")
	}
	var actor, request string
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT actor,request_id FROM gateway_control_audit WHERE action='logging.set' AND version=$1`, version).Scan(&actor, &request); err != nil || actor != "logging-fixture-admin" || request != "logging-request" {
		t.Fatal("audit actor/request missing")
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE target_id='logging'`).Scan(&count); err != nil || count != 1 {
		t.Fatal("failed writes audited/mutated")
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_logging_override SET level='private-stored-canary' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ControlSnapshot(ctx); err == nil || err.Error() != "invalid persisted logging override" {
		t.Fatal("corrupt stored level accepted or exposed")
	}
	if _, err := s.SetLogging(ctx, nil, version, "logging-revert"); err != nil {
		t.Fatal(err)
	}
	after, err = s.ControlSnapshot(ctx)
	if err != nil || after.LoggingLevel != nil {
		t.Fatal("revert retained override")
	}
	if _, err := s.SetLogging(ctx, nil, after.Version, "missing"); !errors.Is(err, ErrLoggingNotFound) {
		t.Fatal("missing revert mutated version")
	}
}
