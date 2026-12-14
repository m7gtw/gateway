package store

import (
	"errors"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Migration 453: a fresh database lets the policy table name
// response_headers; as an upgrade from 452 it keeps every policy row, and a
// second run changes nothing.
func TestResponseHeadersMigrationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_policy_overrides(name,body) VALUES('response_headers','{}')`); err != nil {
		t.Fatal("fresh: the response_headers policy name was refused:", err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_policy_overrides(name,body) VALUES('unknown_block','{}')`); err == nil {
		t.Fatal("fresh: an unknown block was accepted")
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM gateway_policy_overrides WHERE name='response_headers';
ALTER TABLE gateway_policy_overrides DROP CONSTRAINT gateway_policy_overrides_name_check;
ALTER TABLE gateway_policy_overrides ADD CONSTRAINT gateway_policy_overrides_name_check CHECK(name IN('management_mcp','artifacts'));
INSERT INTO gateway_policy_overrides(name,body) VALUES('management_mcp','{"writes":"off"}'),('artifacts','{"max_per_user":7}');
DELETE FROM gateway_schema_migrations WHERE version=453`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_policy_overrides(name,body) VALUES('response_headers','{}')`); err == nil {
		t.Fatal("452: response_headers was accepted before the migration")
	}
	for run := 1; run <= 2; run++ {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = migrateResponseHeadersPolicy(ctx, tx); err != nil {
			t.Fatal("run", run, err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var kept, versions int
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_policy_overrides WHERE name IN('management_mcp','artifacts')),(SELECT count(*) FROM gateway_schema_migrations WHERE version=453)`).Scan(&kept, &versions); err != nil || kept != 2 || versions != 1 {
		t.Fatal("upgrade:", kept, versions, err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_policy_overrides(name,body) VALUES('response_headers','{}')`); err != nil {
		t.Fatal("upgraded: the response_headers policy name was refused:", err)
	}
}

// The runtime policy is stored once however often it is sent, refused at a
// stale version, read back by the snapshot and reverted once.
func TestResponseHeadersPolicyOverridePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	snapshot, err := s.ControlSnapshot(ctx)
	if err != nil || snapshot.ResponseHeaders != nil {
		t.Fatal(snapshot.ResponseHeaders, err)
	}
	p := config.ResponseHeadersPolicy{QuotaRemaining: true}
	version, changed, err := s.SetResponseHeadersPolicy(ctx, &p, snapshot.Version, "req-1")
	if err != nil || !changed || version != snapshot.Version+1 {
		t.Fatal(version, changed, err)
	}
	if again, repeated, err := s.SetResponseHeadersPolicy(ctx, &p, snapshot.Version, "req-2"); err != nil || repeated || again != version {
		t.Fatal("a repeated policy wrote again:", again, repeated, err)
	}
	stale := config.ResponseHeadersPolicy{QuotaRemaining: true, Cost: true}
	if _, _, err := s.SetResponseHeadersPolicy(ctx, &stale, snapshot.Version, "req-3"); !errors.Is(err, ErrConflict) {
		t.Fatal("a stale version:", err)
	}
	if _, _, err := s.SetResponseHeadersPolicy(ctx, &config.ResponseHeadersPolicy{StreamCost: true}, version, "req-4"); err == nil {
		t.Fatal("stream_cost without cost was stored")
	}
	if read, err := s.ControlSnapshot(ctx); err != nil || read.ResponseHeaders == nil || *read.ResponseHeaders != p || read.Version != version {
		t.Fatal("snapshot:", read.ResponseHeaders, err)
	}
	if _, reverted, err := s.SetResponseHeadersPolicy(ctx, nil, version, "req-5"); err != nil || !reverted {
		t.Fatal("revert:", reverted, err)
	}
	if _, reverted, err := s.SetResponseHeadersPolicy(ctx, nil, version, "req-6"); err != nil || reverted {
		t.Fatal("a second revert wrote:", reverted, err)
	}
	var audits int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE target_id='response_headers'`).Scan(&audits); err != nil || audits != 2 {
		t.Fatal("audit rows:", audits, err)
	}
}
