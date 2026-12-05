package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"testing"
)

func TestBootSettingsCASAuditStrictReadAndMigrationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	history := pendingMigrationHistory(t, ctx, s)
	if _, ok := history[100]; !ok {
		t.Fatal("boot_settings schema missing")
	}
	// Reconstruct the accepted pre-100 prefix, including the pre-101 charge
	// constraint, and replay only those two migrations: later ones are not
	// re-runnable over their own objects. A real old-binary upgrade remains
	// separate proof.
	if _, err := s.pool.Exec(ctx, `DROP TABLE gateway_boot_settings_override;ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_reservations_charges_check;ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_reservations_charges_check CHECK(jsonb_typeof(charges)='array' AND jsonb_array_length(charges)<=18 AND octet_length(charges::text)<=16384);DELETE FROM gateway_schema_migrations WHERE version IN (100,101)`); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	upgraded := pendingMigrationHistory(t, ctx, s)
	for id, stamp := range history {
		if (id < 100 || id > 101) && upgraded[id] != stamp {
			t.Fatal("replaying 100/101 changed other migration history", id)
		}
	}
	before, err := s.ControlSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	warn := config.HTTPBootPolicy{ReadTimeout: "45s", ReadHeaderTimeout: "7s", IdleTimeout: "2m"}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.SetBootSettings(cancelled, &warn, before.Version, "cancelled"); err == nil {
		t.Fatal("cancelled transaction succeeded")
	}
	still, err := s.ControlSnapshot(ctx)
	if err != nil || still.Version != before.Version || still.BootSettings != nil {
		t.Fatal("cancelled transaction changed configuration")
	}

	version, err := s.SetBootSettings(WithAuditActor(ctx, "boot_settings-fixture-admin"), &warn, before.Version, "boot_settings-request")
	if err != nil {
		t.Fatal(err)
	}
	after, err := s.ControlSnapshot(ctx)
	if err != nil || after.BootSettings == nil || after.BootSettings.ReadTimeout != "45s" || after.Version != version {
		t.Fatal("stored boot_settings roundtrip")
	}
	if _, err := s.SetBootSettings(ctx, &warn, before.Version, "stale"); !errors.Is(err, ErrConflict) {
		t.Fatal("stale boot_settings CAS accepted")
	}
	bad := warn
	bad.IdleTimeout = "0s"
	if _, err := s.SetBootSettings(ctx, &bad, version, "invalid"); err == nil {
		t.Fatal("invalid stored API enum accepted")
	}
	var actor, request string
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT actor,request_id FROM gateway_control_audit WHERE action='boot_settings.set' AND version=$1`, version).Scan(&actor, &request); err != nil || actor != "boot_settings-fixture-admin" || request != "boot_settings-request" {
		t.Fatal("audit actor/request missing")
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE target_id='boot_settings'`).Scan(&count); err != nil || count != 1 {
		t.Fatal("failed writes audited/mutated")
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_boot_settings_override SET body='{"private-stored-canary":true}'::jsonb WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ControlSnapshot(ctx); err == nil || err.Error() != "invalid persisted boot_settings override" {
		t.Fatal("corrupt stored level accepted or exposed")
	}
	if _, err := s.SetBootSettings(ctx, nil, version, "boot_settings-revert"); err != nil {
		t.Fatal(err)
	}
	after, err = s.ControlSnapshot(ctx)
	if err != nil || after.BootSettings != nil {
		t.Fatal("revert retained override")
	}
	if _, err := s.SetBootSettings(ctx, nil, after.Version, "missing"); !errors.Is(err, ErrBootSettingsNotFound) {
		t.Fatal("missing revert mutated version")
	}
	// A default backlog keeps the stored three-field shape that older
	// replicas read; an explicit one is stored and read back; a stored value
	// outside the Windows range is refused like any corrupt override.
	var body string
	if version, err = s.SetBootSettings(ctx, &warn, after.Version, "backlog-default"); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT body::text FROM gateway_boot_settings_override WHERE id=1`).Scan(&body); err != nil || body != `{"idle_timeout": "2m", "read_timeout": "45s", "read_header_timeout": "7s"}` {
		t.Fatal("default backlog changed the stored shape", body, err)
	}
	explicit := warn
	explicit.ListenBacklog = 4096
	if version, err = s.SetBootSettings(ctx, &explicit, version, "backlog-explicit-default"); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT body::text FROM gateway_boot_settings_override WHERE id=1`).Scan(&body); err != nil || body != `{"idle_timeout": "2m", "read_timeout": "45s", "read_header_timeout": "7s"}` {
		t.Fatal("explicit default backlog stored as a fourth field", body, err)
	}
	if explicit.ListenBacklog != 4096 {
		t.Fatal("caller policy mutated")
	}
	backlog := warn
	backlog.ListenBacklog = 300
	if _, err = s.SetBootSettings(ctx, &backlog, version, "backlog-explicit"); err != nil {
		t.Fatal(err)
	}
	if after, err = s.ControlSnapshot(ctx); err != nil || after.BootSettings == nil || *after.BootSettings != backlog {
		t.Fatal("stored backlog roundtrip")
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_boot_settings_override SET body=jsonb_set(body,'{listen_backlog}','100') WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ControlSnapshot(ctx); err == nil || err.Error() != "invalid persisted boot_settings override" {
		t.Fatal("out-of-range stored backlog accepted")
	}
}
