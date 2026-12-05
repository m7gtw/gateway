package store

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/license"
)

func migrateLicenseTrial(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_license_trials (
 license_id TEXT PRIMARY KEY CHECK(octet_length(license_id) BETWEEN 1 AND 128),
 fingerprint TEXT NOT NULL CHECK(fingerprint ~ '^[a-f0-9]{64}$'),
 activated_at BIGINT NOT NULL CHECK(activated_at>0),
 expires_at BIGINT NOT NULL CHECK(expires_at=activated_at+1209600),
 last_seen_at BIGINT NOT NULL CHECK(last_seen_at>=activated_at),
 status TEXT NOT NULL CHECK(status IN ('valid','expired','clock_rollback')));
 INSERT INTO gateway_schema_migrations(version) VALUES(102)`)
	return err
}

// observeTrial owns a row lock until the surrounding transaction ends. Its clock
// comes from PostgreSQL, shared by all replicas, never a client request field.
func observeTrial(ctx context.Context, tx pgx.Tx, claims license.Claims, fingerprint string, requestID string) (license.TrialState, error) {
	if claims.Validate() != nil || claims.Kind != "trial" || len(fingerprint) != 64 {
		return license.TrialState{}, license.ErrInvalid
	}
	// First activation and terminal clock decisions must survive an acknowledged commit.
	if _, err := tx.Exec(ctx, `SET LOCAL synchronous_commit='on'`); err != nil {
		return license.TrialState{}, err
	}
	var now int64
	if err := tx.QueryRow(ctx, `SELECT floor(extract(epoch FROM clock_timestamp()))::bigint`).Scan(&now); err != nil {
		return license.TrialState{}, err
	}
	if now < claims.NotBefore || now <= 0 || now > 253401091199 {
		return license.TrialState{}, license.ErrInvalid
	}
	inserted, err := tx.Exec(ctx, `INSERT INTO gateway_license_trials(license_id,fingerprint,activated_at,expires_at,last_seen_at,status)
 VALUES($1,$2,$3::bigint,$3::bigint+1209600,$3::bigint,'valid') ON CONFLICT(license_id) DO NOTHING`, claims.LicenseID, fingerprint, now)
	if err != nil {
		return license.TrialState{}, err
	}
	var state license.TrialState
	err = tx.QueryRow(ctx, `SELECT license_id,fingerprint,activated_at,expires_at,last_seen_at,status FROM gateway_license_trials WHERE license_id=$1 FOR UPDATE`, claims.LicenseID).Scan(&state.LicenseID, &state.Fingerprint, &state.ActivatedAt, &state.ExpiresAt, &state.LastSeenAt, &state.Status)
	if err != nil {
		return state, err
	}
	// Sample again after the row lock: waiting behind another replica is not a rollback.
	if err = tx.QueryRow(ctx, `SELECT floor(extract(epoch FROM clock_timestamp()))::bigint`).Scan(&now); err != nil {
		return state, err
	}
	if state.Fingerprint != fingerprint {
		return license.TrialState{}, license.ErrInvalid
	}
	previousStatus := state.Status
	if state.Status == "valid" {
		if now < state.LastSeenAt {
			state.Status = "clock_rollback"
		} else if now >= state.ExpiresAt {
			state.Status = "expired"
		}
	}
	if now > state.LastSeenAt {
		state.LastSeenAt = now
	}
	_, err = tx.Exec(ctx, `UPDATE gateway_license_trials SET last_seen_at=$2,status=$3 WHERE license_id=$1`, state.LicenseID, state.LastSeenAt, state.Status)
	if err != nil {
		return state, err
	}
	if inserted.RowsAffected() > 0 || previousStatus != state.Status {
		action := "license.trial.activate"
		if inserted.RowsAffected() == 0 {
			action = "license.trial." + state.Status
		}
		actor := auditActor(ctx)
		if requestID == "" {
			actor = "system:license"
		}
		_, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) SELECT $1,$2,$3,$4,version FROM gateway_control_state WHERE id=1`, action, state.LicenseID, actor, requestID)
	}
	return state, err
}

// ObserveTrial keeps first activation and terminal decisions after revert,
// restart or token replay. It does not mutate the configuration version.
func (s *Store) ObserveTrial(ctx context.Context, claims license.Claims, fingerprint string, requestID ...string) (license.TrialState, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return license.TrialState{}, err
	}
	defer tx.Rollback(ctx)
	id := ""
	if len(requestID) > 0 {
		id = requestID[0]
	}
	state, err := observeTrial(ctx, tx, claims, fingerprint, id)
	if err != nil {
		return state, err
	}
	return state, tx.Commit(ctx)
}

// SetTrialLicense performs CAS, encrypted override, activation and audit in one
// transaction. A stale configuration cannot consume a fresh trial.
func (s *Store) SetTrialLicense(ctx context.Context, cipher *[]byte, expected int64, requestID string, claims license.Claims, fingerprint string) (int64, error) {
	if cipher == nil {
		return 0, errors.New("trial activation requires encrypted key")
	}
	return s.setLicense(ctx, cipher, expected, requestID, &claims, fingerprint)
}
