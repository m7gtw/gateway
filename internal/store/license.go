package store

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/controlrepo"
	"github.com/m7gtw/gateway/internal/license"
)

var ErrLicenseNotFound = controlrepo.ErrLicenseNotFound

func migrateLicense(ctx context.Context, tx pgx.Tx) error {
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_license_override(id SMALLINT PRIMARY KEY CHECK(id=1),ciphertext BYTEA NOT NULL CHECK(octet_length(ciphertext)>0));INSERT INTO gateway_schema_migrations(version) VALUES(96)`)
	return e
}
func licenseOverride(ctx context.Context, tx pgx.Tx) (*[]byte, error) {
	var cipher []byte
	e := tx.QueryRow(ctx, `SELECT ciphertext FROM gateway_license_override WHERE id=1`).Scan(&cipher)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	return &cipher, nil
}
func (s *Store) SetLicense(ctx context.Context, cipher *[]byte, expected int64, requestID string) (int64, error) {
	return s.setLicense(ctx, cipher, expected, requestID, nil, "")
}
func (s *Store) setLicense(ctx context.Context, cipher *[]byte, expected int64, requestID string, trial *license.Claims, fingerprint string) (int64, error) {
	if cipher != nil && (len(*cipher) == 0 || len(*cipher) > 32768) {
		return 0, errors.New("invalid encrypted license")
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
	if trial != nil {
		if _, e = observeTrial(ctx, tx, *trial, fingerprint, requestID); e != nil {
			return 0, e
		}
	}
	action := "license.set"
	if cipher == nil {
		action = "license.revert"
		r, e := tx.Exec(ctx, `DELETE FROM gateway_license_override WHERE id=1`)
		if e != nil {
			return 0, e
		}
		if r.RowsAffected() == 0 {
			return version, ErrLicenseNotFound
		}
	} else {
		if _, e = tx.Exec(ctx, `INSERT INTO gateway_license_override(id,ciphertext) VALUES(1,$1) ON CONFLICT(id) DO UPDATE SET ciphertext=EXCLUDED.ciphertext`, *cipher); e != nil {
			return 0, e
		}
	}
	version++
	if _, e = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); e != nil {
		return 0, e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version)VALUES($1,'license',$2,$3,$4)`, action, auditActor(ctx), requestID, version); e != nil {
		return 0, e
	}
	return version, tx.Commit(ctx)
}
