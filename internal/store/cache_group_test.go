package store

import (
	"crypto/sha256"
	"reflect"
	"testing"
	"time"
)

// Migration 446: a fresh database has the key's two columns, with no group
// and at version 0, and the answer cache's tag column; an upgrade adds
// them, a key and a cached answer written by the previous release keep
// every value, the key authenticates as before with no group and the answer
// is still found; a second run changes nothing; a write afterwards is read
// back by the lookup and recorded once, with a repeat of the same version
// refused.
func TestCacheGroupsMigrationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	team, err := s.CreateTeam(ctx, "Cache group synthetic", "cache-group-team")
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("synthetic cache group fresh secret"))
	if err = s.CreateManagedKey(ctx, ManagedKey{ID: "sa_fresh", Alias: "Fresh", Kind: "service_account", Principal: "synthetic", Team: team.ID, AllowedModels: []string{"model"}, Scopes: []string{"route:chat"}}, digest[:], "fresh-create", 0); err != nil {
		t.Fatal(err)
	}
	var fresh string
	var freshVersion int64
	if err = s.pool.QueryRow(ctx, `SELECT cache_group,cache_group_version FROM gateway_managed_keys WHERE id='sa_fresh'`).Scan(&fresh, &freshVersion); err != nil || fresh != "" || freshVersion != 0 {
		t.Fatal("fresh default", fresh, freshVersion, err)
	}
	// The schema as the previous release left it, holding the key and the
	// answer it wrote.
	if _, err = s.pool.Exec(ctx, `ALTER TABLE gateway_managed_keys DROP COLUMN cache_group, DROP COLUMN cache_group_version; ALTER TABLE gateway_semantic_cache DROP COLUMN cache_group; DELETE FROM gateway_schema_migrations WHERE version=446`); err != nil {
		t.Fatal(err)
	}
	bucket, question := []byte("bucket of the previous release"), []byte("its question")
	if _, err = s.pool.Exec(ctx, `INSERT INTO gateway_semantic_cache(model,bucket,text_hash,sealed,provider,expires_at) VALUES('model',$1,$2,'sealed','provider',now()+interval '1 hour')`, bucket, question); err != nil {
		t.Fatal(err)
	}
	var before, after struct {
		Alias, Principal, Team string
		Models, Scopes         []string
		Owner, Source          int64
		CacheOnly              bool
	}
	const read = `SELECT alias,principal,team_id,allowed_models,scopes,owner_version,source_cidr_version,cache_only FROM gateway_managed_keys WHERE id='sa_fresh'`
	if err = s.pool.QueryRow(ctx, read).Scan(&before.Alias, &before.Principal, &before.Team, &before.Models, &before.Scopes, &before.Owner, &before.Source, &before.CacheOnly); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = migrateCacheGroups(ctx, tx); err != nil {
			t.Fatal("run", run, err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		var versions int
		if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_schema_migrations WHERE version=446`).Scan(&versions); err != nil || versions != 1 {
			t.Fatal("run", run, versions, err)
		}
		if err = s.pool.QueryRow(ctx, read).Scan(&after.Alias, &after.Principal, &after.Team, &after.Models, &after.Scopes, &after.Owner, &after.Source, &after.CacheOnly); err != nil || !reflect.DeepEqual(before, after) {
			t.Fatalf("run %d: the upgraded key changed: %+v, was %+v (%v)", run, after, before, err)
		}
		k, err := s.LookupManagedKey(ctx, digest[:])
		if err != nil || k == nil || k.ID != "sa_fresh" || k.CacheGroup != "" {
			t.Fatalf("run %d: lookup of the upgraded key: %+v %v", run, k, err)
		}
		// The previous release's answer is in the default space: found, and
		// in no group.
		hit, found, err := s.LookupSemanticCacheExact(ctx, bucket, question)
		var untagged int
		if scanErr := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_semantic_cache WHERE cache_group IS NULL`).Scan(&untagged); err != nil || scanErr != nil || !found || string(hit.Sealed) != "sealed" || untagged != 1 {
			t.Fatalf("run %d: the upgraded answer: found=%v untagged=%d (%v, %v)", run, found, untagged, err, scanErr)
		}
	}
	set, err := s.SetManagedKeyCacheGroup(ctx, "sa_fresh", "nightly", 0, "cache-group-set", "")
	if err != nil || set.CacheGroup != "nightly" || set.CacheGroupVersion != 1 {
		t.Fatal("set", set.CacheGroup, set.CacheGroupVersion, err)
	}
	// The same write again carries a stale version: refused, recorded once.
	if _, err = s.SetManagedKeyCacheGroup(ctx, "sa_fresh", "nightly", 0, "cache-group-set", ""); err != ErrConflict {
		t.Fatal("repeated write", err)
	}
	var audited int
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit WHERE action='key.cache_group' AND target_id='sa_fresh'`).Scan(&audited); err != nil || audited != 1 {
		t.Fatal("audit rows", audited, err)
	}
	if k, err := s.LookupManagedKey(ctx, digest[:]); err != nil || k == nil || k.CacheGroup != "nightly" {
		t.Fatal("lookup after the write", err)
	}
}

// A purge by group deletes the rows stored with that group's tag and no
// other: not another group's, not the default space's. A second run
// deletes nothing.
func TestPurgeSemanticCacheGroupPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	one, two := []byte("tag of the first group, 32 bytes"), []byte("tag of the second group 32 bytes")
	expires := time.Now().Add(time.Hour)
	for i, group := range [][]byte{one, one, two, nil} {
		if err := s.StoreSemanticCache(ctx, SemanticCacheEntry{Model: "model", Bucket: []byte{byte(i)}, TextHash: []byte("question"), Sealed: []byte("sealed"), Provider: "provider", Expires: expires, Group: group}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.PurgeSemanticCacheGroup(ctx, nil); err == nil {
		t.Fatal("a purge without a tag was accepted")
	}
	for run, want := range []int64{2, 0} {
		if n, err := s.PurgeSemanticCacheGroup(ctx, one); err != nil || n != want {
			t.Fatalf("run %d: purged %d rows, want %d (%v)", run+1, n, want, err)
		}
	}
	var other, plain int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE cache_group=$1),count(*) FILTER (WHERE cache_group IS NULL) FROM gateway_semantic_cache`, two).Scan(&other, &plain); err != nil || other != 1 || plain != 1 {
		t.Fatalf("after the purge: %d rows of the other group, %d of the default space (%v)", other, plain, err)
	}
}
