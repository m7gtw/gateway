package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"time"
)

var ErrSAMLState = errors.New("SAML flow or authentication generation unavailable")
var ErrSAMLReplay = errors.New("SAML response was already consumed or expired")
var ErrSAMLSettingsNotFound = errors.New("SAML settings override not found")

func migrateSAML(ctx context.Context, tx pgx.Tx) error {
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_saml_settings(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL);
 CREATE TABLE gateway_saml_auth_state(id SMALLINT PRIMARY KEY CHECK(id=1),generation BIGINT NOT NULL,baseline_fingerprint TEXT NOT NULL);
 INSERT INTO gateway_saml_auth_state VALUES(1,1,'');
 CREATE TABLE gateway_saml_replays(token_hash BYTEA PRIMARY KEY,expires_at TIMESTAMPTZ NOT NULL);
 CREATE INDEX gateway_saml_replays_expiry ON gateway_saml_replays(expires_at);
 INSERT INTO gateway_schema_migrations(version) VALUES(107)`)
	return e
}
func samlSettingsOverride(ctx context.Context, tx pgx.Tx) (*config.SAMLSettings, error) {
	var raw []byte
	e := tx.QueryRow(ctx, `SELECT body FROM gateway_saml_settings WHERE id=1`).Scan(&raw)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	var out config.SAMLSettings
	if json.Unmarshal(raw, &out) != nil {
		return nil, errors.New("invalid persisted SAML settings")
	}
	return &out, nil
}
func (s *Store) SetSAMLSettings(ctx context.Context, value *config.SAMLSettings, expected int64, requestID string) (int64, error) {
	if value != nil {
		if e := value.Validate(); e != nil {
			return 0, e
		}
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return 0, e
	}
	defer tx.Rollback(ctx)
	var version int64
	if e = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); e != nil {
		return 0, e
	}
	if version != expected {
		return version, ErrConflict
	}
	action := "saml.settings.revert"
	if value == nil {
		tag, e := tx.Exec(ctx, `DELETE FROM gateway_saml_settings WHERE id=1`)
		if e != nil {
			return version, e
		}
		if tag.RowsAffected() == 0 {
			return version, ErrSAMLSettingsNotFound
		}
	} else {
		action = "saml.settings.set"
		raw, e := json.Marshal(value.Effective())
		if e != nil {
			return version, e
		}
		if _, e = tx.Exec(ctx, `INSERT INTO gateway_saml_settings VALUES(1,$1) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body`, raw); e != nil {
			return version, e
		}
	}
	if _, e = tx.Exec(ctx, `UPDATE gateway_saml_auth_state SET generation=generation+1 WHERE id=1`); e != nil {
		return version, e
	}
	version++
	if _, e = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); e != nil {
		return version, e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version)VALUES($1,'saml',$2,$3,$4)`, action, auditActor(ctx), requestID, version); e != nil {
		return version, e
	}
	return version, tx.Commit(ctx)
}

// SyncSAMLBaseline runs once per gateway instance; equal baselines do not revoke
// sessions when another replica starts. The global CAS serializes settings/flags.
func (s *Store) SyncSAMLBaseline(ctx context.Context, expected int64, fingerprint string) error {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var v int64
	if e = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&v); e != nil {
		return e
	}
	if v != expected {
		return ErrConflict
	}
	if _, e = tx.Exec(ctx, `UPDATE gateway_saml_auth_state SET generation=generation+1,baseline_fingerprint=$1 WHERE id=1 AND baseline_fingerprint<>$1`, fingerprint); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
func (s *Store) SAMLGeneration(ctx context.Context) (generation, version int64, err error) {
	err = s.pool.QueryRow(ctx, `SELECT a.generation,c.version FROM gateway_saml_auth_state a CROSS JOIN gateway_control_state c WHERE a.id=1 AND c.id=1`).Scan(&generation, &version)
	return
}

// ConsumeSAMLLogin makes one verified login final. Started logins live only in
// the sealed browser cookie, so anonymous starts never write here; a row is
// written only after both IdP signatures verified. The AuthnRequest, Response
// and Assertion IDs are each accepted once while their window can still verify.
func (s *Store) ConsumeSAMLLogin(ctx context.Context, generation int64, ids [][]byte, replayTTL time.Duration) error {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = lockFederatedMFAProof(ctx, tx); e != nil {
		return e
	}
	var gen int64
	if e = tx.QueryRow(ctx, `SELECT generation FROM gateway_saml_auth_state WHERE id=1 FOR SHARE`).Scan(&gen); e != nil {
		return e
	}
	if gen != generation {
		return ErrSAMLState
	}
	if _, e = tx.Exec(ctx, `DELETE FROM gateway_saml_replays WHERE expires_at<clock_timestamp()`); e != nil {
		return e
	}
	for _, hash := range ids {
		tag, e := tx.Exec(ctx, `INSERT INTO gateway_saml_replays(token_hash,expires_at) VALUES($1,clock_timestamp()+make_interval(secs=>$2)) ON CONFLICT DO NOTHING`, hash, replayTTL.Seconds())
		if e != nil {
			return e
		}
		if tag.RowsAffected() != 1 {
			return ErrSAMLReplay
		}
	}
	return tx.Commit(ctx)
}
