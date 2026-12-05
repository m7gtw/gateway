package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

var ErrManagedKeyCachePolicyNotFound = errors.New("managed key cache override not found")

func migrateManagedKeyCache(ctx context.Context, tx pgx.Tx) error {
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_managed_key_cache_override(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=4096),base_fingerprint TEXT NOT NULL CHECK(base_fingerprint ~ '^[a-f0-9]{64}$')); INSERT INTO gateway_schema_migrations(version)VALUES(117)`)
	return e
}
func managedKeyCacheOverride(ctx context.Context, tx pgx.Tx) (*config.ManagedKeyCacheOverride, error) {
	var raw []byte
	var out config.ManagedKeyCacheOverride
	e := tx.QueryRow(ctx, `SELECT body,base_fingerprint FROM gateway_managed_key_cache_override WHERE id=1`).Scan(&raw, &out.BaseFingerprint)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	if json.Unmarshal(raw, &out.Policy) != nil || out.Policy.Validate() != nil {
		return nil, errors.New("invalid persisted managed key cache policy")
	}
	return &out, nil
}
func (s *Store) SetManagedKeyCachePolicy(ctx context.Context, value *config.ManagedKeyCachePolicy, base string, expected int64, requestID string) (int64, error) {
	if value != nil {
		if e := value.Validate(); e != nil {
			return 0, e
		}
	}
	return s.controlMutation(ctx, expected, requestID, "managed_key_cache."+map[bool]string{true: "revert", false: "set"}[value == nil], "managed_key_cache", func(tx pgx.Tx) error {
		if value == nil {
			tag, e := tx.Exec(ctx, `DELETE FROM gateway_managed_key_cache_override WHERE id=1`)
			if e == nil && tag.RowsAffected() == 0 {
				return ErrManagedKeyCachePolicyNotFound
			}
			return e
		}
		raw, e := json.Marshal(value)
		if e != nil {
			return e
		}
		_, e = tx.Exec(ctx, `INSERT INTO gateway_managed_key_cache_override(id,body,base_fingerprint)VALUES(1,$1,$2)ON CONFLICT(id)DO UPDATE SET body=EXCLUDED.body,base_fingerprint=EXCLUDED.base_fingerprint`, raw, base)
		return e
	})
}
