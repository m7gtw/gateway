package store

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// A declared wildcard alias purges every served name under its prefix, and
// LIKE metacharacters in the prefix match only themselves.
func TestSemanticCachePurgeOfAWildcardAlias(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	for i, model := range []string{"open_ai/gpt-4o", "open_ai/mini", "openXai/other", "open_ai", "public"} {
		e := semanticTestEntry("b", i)
		e.Model = model
		if err := s.StoreSemanticCache(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.PurgeSemanticCache(ctx, "open_ai/*")
	if err != nil || n != 2 {
		t.Fatalf("wildcard purge deleted %d: %v", n, err)
	}
	left, err := s.SemanticCacheEntries(ctx)
	if err != nil || left["openXai/other"] != 1 || left["open_ai"] != 1 || left["public"] != 1 || len(left) != 3 {
		t.Fatalf("left %v: %v", left, err)
	}
	if n, err = s.PurgeSemanticCache(ctx, "public"); err != nil || n != 1 {
		t.Fatalf("exact purge deleted %d: %v", n, err)
	}
}

func semanticTestEntry(bucket string, n int) SemanticCacheEntry {
	return SemanticCacheEntry{Model: "m", Bucket: []byte(bucket), TextHash: []byte(fmt.Sprintf("h%d", n)), Sealed: []byte("sealed"), Provider: "p", Expires: time.Now().Add(time.Hour)}
}

// The trim and the expiry sweep locked rows with no order and waited on
// rows another replica held, so two writers deadlocked (40P01). A writer must
// now never wait on a row another transaction holds.
func TestSemanticCacheStoreDoesNotWaitOnLockedRows(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_semantic_cache(model,bucket,text_hash,sealed,provider,expires_at) SELECT 'm','b'::bytea,convert_to('old'||n,'UTF8'),'x'::bytea,'p',now()-interval '1 hour' FROM generate_series(1,20) n`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_semantic_cache(model,bucket,text_hash,sealed,provider,expires_at) SELECT 'm','b'::bytea,convert_to('live'||n,'UTF8'),'x'::bytea,'p',now()+interval '1 hour' FROM generate_series(1,$1::int) n`, semanticCacheBucketRows+10); err != nil {
		t.Fatal(err)
	}
	held, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(ctx)
	// Another replica holds every row: the expired ones and the oldest of the bucket.
	if _, err = held.Exec(ctx, `SELECT id FROM gateway_semantic_cache ORDER BY id LIMIT 40 FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	start := time.Now()
	if err = s.StoreSemanticCache(bounded, semanticTestEntry("b", 1)); err != nil {
		t.Fatal("writer waited on rows another transaction holds:", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("writer was slowed by held rows")
	}
	if err = held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	// Skipped rows are trimmed and swept by a later write.
	if err = s.StoreSemanticCache(ctx, semanticTestEntry("b", 2)); err != nil {
		t.Fatal(err)
	}
	var total, expired int
	if err = s.pool.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE expires_at<=now()) FROM gateway_semantic_cache WHERE bucket='b'::bytea`).Scan(&total, &expired); err != nil {
		t.Fatal(err)
	}
	if total != semanticCacheBucketRows || expired != 0 {
		t.Fatalf("bucket has %d rows (%d expired), want %d and 0", total, expired, semanticCacheBucketRows)
	}
}

// Many writers on one bucket with expired rows, as replicas under load:
// no deadlock, no error, and the bucket stays bounded.
func TestSemanticCacheConcurrentWritersNoDeadlock(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_semantic_cache(model,bucket,text_hash,sealed,provider,expires_at) SELECT 'm',CASE WHEN n%2=0 THEN 'b' ELSE 'c' END::bytea,convert_to('old'||n,'UTF8'),'x'::bytea,'p',now()-interval '1 hour' FROM generate_series(1,400) n`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_semantic_cache(model,bucket,text_hash,sealed,provider,expires_at) SELECT 'm','b'::bytea,convert_to('live'||n,'UTF8'),'x'::bytea,'p',now()+interval '1 hour' FROM generate_series(1,$1::int) n`, semanticCacheBucketRows); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for w := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 15 {
				bucket := "b"
				if i%3 == 0 {
					bucket = "c"
				}
				bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
				err := s.StoreSemanticCache(bounded, semanticTestEntry(bucket, w*100+i))
				cancel()
				if err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal("concurrent writer:", err)
	}
	if err := s.StoreSemanticCache(ctx, semanticTestEntry("b", 9999)); err != nil {
		t.Fatal(err)
	}
	var total int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_semantic_cache WHERE bucket='b'::bytea`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total > semanticCacheBucketRows {
		t.Fatalf("bucket grew to %d rows", total)
	}
}
