package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Semantic chat cache. Rows hold an HMAC bucket, a hash of the
// exact question, its unit vector and the answer sealed by the gateway; the
// database never sees either in clear.

const semanticCacheBucketRows = 500

type SemanticCacheEntry struct {
	Model    string
	Bucket   []byte
	TextHash []byte
	Vector   []float32 // nil for exact-only policies
	Sealed   []byte
	Provider string
	Expires  time.Time
	// Group tags an answer stored in a cache group (cache_groups): a keyed
	// digest of the organization, team and group name, so a purge finds
	// the group's rows without the database seeing a name. Nil outside a
	// group.
	Group []byte
}

type SemanticCacheHit struct {
	Sealed   []byte
	Provider string
	Score    float64
	Exact    bool
}

func migrateSemanticCache(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=65)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_semantic_cache(id BIGSERIAL PRIMARY KEY,model TEXT NOT NULL,bucket BYTEA NOT NULL,text_hash BYTEA NOT NULL,embedding REAL[],sealed BYTEA NOT NULL,provider TEXT NOT NULL,expires_at TIMESTAMPTZ NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE INDEX gateway_semantic_cache_bucket_idx ON gateway_semantic_cache(bucket,id DESC);
CREATE INDEX gateway_semantic_cache_expiry_idx ON gateway_semantic_cache(expires_at);
CREATE INDEX gateway_semantic_cache_model_idx ON gateway_semantic_cache(model);
INSERT INTO gateway_schema_migrations(version) VALUES(65)`)
	return e
}

// LookupSemanticCacheExact finds the newest live answer to the same
// question in the bucket.
func (s *Store) LookupSemanticCacheExact(ctx context.Context, bucket, textHash []byte) (SemanticCacheHit, bool, error) {
	h := SemanticCacheHit{Score: 1, Exact: true}
	err := s.pool.QueryRow(ctx, `SELECT sealed,provider FROM gateway_semantic_cache WHERE bucket=$1 AND text_hash=$2 AND expires_at>now() ORDER BY id DESC LIMIT 1`, bucket, textHash).Scan(&h.Sealed, &h.Provider)
	if errors.Is(err, pgx.ErrNoRows) {
		return h, false, nil
	}
	return h, err == nil, err
}

// LookupSemanticCacheNearest ranks the newest rows of the bucket by inner
// product with a unit vector. Products are taken in float8, as in
// SearchVectorStore.
func (s *Store) LookupSemanticCacheNearest(ctx context.Context, bucket []byte, vector []float32, threshold float64) (SemanticCacheHit, bool, error) {
	var h SemanticCacheHit
	err := s.pool.QueryRow(ctx, `SELECT sealed,provider,score FROM (
  SELECT sealed,provider,(SELECT sum(a::float8*b::float8) FROM unnest(embedding,$2::real[]) AS t(a,b)) AS score
  FROM (SELECT sealed,provider,embedding FROM gateway_semantic_cache
        WHERE bucket=$1 AND expires_at>now() AND embedding IS NOT NULL AND cardinality(embedding)=cardinality($2::real[])
        ORDER BY id DESC LIMIT $4) newest
) ranked WHERE score >= $3 ORDER BY score DESC LIMIT 1`, bucket, vector, threshold, semanticCacheBucketRows).Scan(&h.Sealed, &h.Provider, &h.Score)
	if errors.Is(err, pgx.ErrNoRows) {
		return h, false, nil
	}
	return h, err == nil, err
}

// semanticCacheTrimSQL and semanticCacheSweepSQL lock their victims in id
// order and skip rows another writer already holds. Without that, two
// replicas trimming the same bucket or sweeping the same expired rows locked
// them in whatever order each plan produced and deadlocked (40P01). A row
// skipped now is left for the next write, so both bounds are eventual.
const semanticCacheTrimSQL = `DELETE FROM gateway_semantic_cache WHERE id IN (
  SELECT id FROM gateway_semantic_cache WHERE bucket=$1 AND id < (SELECT id FROM gateway_semantic_cache WHERE bucket=$1 ORDER BY id DESC OFFSET $2 LIMIT 1)
  ORDER BY id FOR UPDATE SKIP LOCKED)`

const semanticCacheSweepSQL = `DELETE FROM gateway_semantic_cache WHERE id IN (
  SELECT id FROM gateway_semantic_cache WHERE expires_at<=now() ORDER BY id LIMIT 100 FOR UPDATE SKIP LOCKED)`

// StoreSemanticCache inserts an entry and keeps the bucket and the table
// bounded: rows past the newest 500 of the bucket, and a slice of the
// expired ones, go in the same transaction.
func (s *Store) StoreSemanticCache(ctx context.Context, e SemanticCacheEntry) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var vector any
	if len(e.Vector) > 0 {
		vector = e.Vector
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_semantic_cache(model,bucket,text_hash,embedding,sealed,provider,expires_at,cache_group) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, e.Model, e.Bucket, e.TextHash, vector, e.Sealed, e.Provider, e.Expires, e.Group); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, semanticCacheTrimSQL, e.Bucket, semanticCacheBucketRows-1); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, semanticCacheSweepSQL); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// PurgeSemanticCache deletes every entry, or those of one alias. Rows hold
// the served name, so a declared wildcard ("openai/*") deletes every name
// it serves ("openai/gpt-4o"); a longer wildcard or an exact model under
// the same prefix is purged with it, never left behind.
func (s *Store) PurgeSemanticCache(ctx context.Context, model string) (int64, error) {
	if prefix, ok := strings.CutSuffix(model, "*"); ok && strings.HasSuffix(prefix, "/") {
		escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(prefix)
		tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_semantic_cache WHERE model LIKE $1 ESCAPE '\'`, escaped+"%")
		return tag.RowsAffected(), err
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_semantic_cache WHERE $1='' OR model=$1`, model)
	return tag.RowsAffected(), err
}

// PurgeSemanticCacheGroup deletes the entries of one cache group, on every
// alias. The tag is derived from the organization, team and group name, so
// it reaches that team's group and nothing else. The column has no index:
// a purge is an occasional administrative action and reads the tag column
// of a table whose rows expire within a day.
func (s *Store) PurgeSemanticCacheGroup(ctx context.Context, group []byte) (int64, error) {
	if len(group) == 0 {
		return 0, errors.New("cache group tag required")
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_semantic_cache WHERE cache_group=$1`, group)
	return tag.RowsAffected(), err
}

// SemanticCacheEntries counts live entries per alias.
func (s *Store) SemanticCacheEntries(ctx context.Context) (map[string]int64, error) {
	rows, err := s.pool.Query(ctx, `SELECT model,count(*) FROM gateway_semantic_cache WHERE expires_at>now() GROUP BY model`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var model string
		var n int64
		if err := rows.Scan(&model, &n); err != nil {
			return nil, err
		}
		out[model] = n
	}
	return out, rows.Err()
}
