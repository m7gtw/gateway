package store

import (
	"crypto/sha256"
	"reflect"
	"testing"
)

// Migration 445: a fresh database has both columns, off and at version 0;
// an upgrade adds them and a key written by the previous release keeps
// every value, authenticates as before and is not cache-only; a second run
// changes nothing; a write afterwards is read back by the lookup and
// recorded once, with a repeat of the same version refused.
func TestKeyCacheOnlyMigrationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	team, err := s.CreateTeam(ctx, "Cache only synthetic", "cache-only-team")
	if err != nil {
		t.Fatal(err)
	}
	var fresh bool
	var freshVersion int64
	digest := sha256.Sum256([]byte("synthetic cache-only fresh secret"))
	if err = s.CreateManagedKey(ctx, ManagedKey{ID: "sa_fresh", Alias: "Fresh", Kind: "service_account", Principal: "synthetic", Team: team.ID, AllowedModels: []string{"model"}, Scopes: []string{"route:chat"}}, digest[:], "fresh-create", 0); err != nil {
		t.Fatal(err)
	}
	if err = s.pool.QueryRow(ctx, `SELECT cache_only,cache_only_version FROM gateway_managed_keys WHERE id='sa_fresh'`).Scan(&fresh, &freshVersion); err != nil || fresh || freshVersion != 0 {
		t.Fatal("fresh default", fresh, freshVersion, err)
	}
	// The schema as the previous release left it, holding the key it wrote.
	if _, err = s.pool.Exec(ctx, `ALTER TABLE gateway_managed_keys DROP COLUMN cache_only, DROP COLUMN cache_only_version; DELETE FROM gateway_schema_migrations WHERE version=445`); err != nil {
		t.Fatal(err)
	}
	var before, after struct {
		Alias, Principal, Team string
		Models, Scopes         []string
		Owner, Source          int64
	}
	const read = `SELECT alias,principal,team_id,allowed_models,scopes,owner_version,source_cidr_version FROM gateway_managed_keys WHERE id='sa_fresh'`
	if err = s.pool.QueryRow(ctx, read).Scan(&before.Alias, &before.Principal, &before.Team, &before.Models, &before.Scopes, &before.Owner, &before.Source); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = migrateKeyCacheOnly(ctx, tx); err != nil {
			t.Fatal("run", run, err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		var versions int
		if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_schema_migrations WHERE version=445`).Scan(&versions); err != nil || versions != 1 {
			t.Fatal("run", run, versions, err)
		}
		if err = s.pool.QueryRow(ctx, read).Scan(&after.Alias, &after.Principal, &after.Team, &after.Models, &after.Scopes, &after.Owner, &after.Source); err != nil || !reflect.DeepEqual(before, after) {
			t.Fatalf("run %d: the upgraded key changed: %+v, was %+v (%v)", run, after, before, err)
		}
		k, err := s.LookupManagedKey(ctx, digest[:])
		if err != nil || k == nil || k.ID != "sa_fresh" || k.CacheOnly {
			t.Fatalf("run %d: lookup of the upgraded key: %+v %v", run, k, err)
		}
	}
	set, err := s.SetManagedKeyCacheOnly(ctx, "sa_fresh", true, 0, "cache-only-set", "")
	if err != nil || !set.CacheOnly || set.CacheOnlyVersion != 1 {
		t.Fatal("set", set.CacheOnly, set.CacheOnlyVersion, err)
	}
	// The same write again carries a stale version: refused, recorded once.
	if _, err = s.SetManagedKeyCacheOnly(ctx, "sa_fresh", true, 0, "cache-only-set", ""); err != ErrConflict {
		t.Fatal("repeated write", err)
	}
	var audited int
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit WHERE action='key.cache_only' AND target_id='sa_fresh'`).Scan(&audited); err != nil || audited != 1 {
		t.Fatal("audit rows", audited, err)
	}
	if k, err := s.LookupManagedKey(ctx, digest[:]); err != nil || k == nil || !k.CacheOnly {
		t.Fatal("lookup after the write", err)
	}
}
