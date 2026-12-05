package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ErrJITNotPending reports an approval or rejection of a user that is not a
// pending JIT user.
var ErrJITNotPending = errors.New("user is not pending JIT approval")

// ErrJITPendingLimit refuses a new pending user while too many wait.
var ErrJITPendingLimit = errors.New("too many users wait for JIT approval")

// migrateFederatedJIT links a verified federated identity (protocol, issuer,
// subject) to the one local user created for it on its first login. The key
// makes concurrent first logins create a single user, and a rejected or
// disabled identity is never created again.
func migrateFederatedJIT(ctx context.Context, tx pgx.Tx) error {
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_federated_identities(
 protocol TEXT NOT NULL CHECK(protocol IN('oidc','saml')),
 issuer TEXT NOT NULL CHECK(char_length(issuer) BETWEEN 1 AND 1024),
 subject TEXT NOT NULL CHECK(char_length(subject) BETWEEN 1 AND 1024),
 user_id TEXT NOT NULL UNIQUE REFERENCES gateway_console_users(id),
 state TEXT NOT NULL CHECK(state IN('pending','approved','rejected')),
 email TEXT NOT NULL DEFAULT '' CHECK(char_length(email)<=320),
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 decided_at TIMESTAMPTZ,
 decided_by TEXT,
 PRIMARY KEY(protocol,issuer,subject));
 CREATE INDEX gateway_federated_identities_pending ON gateway_federated_identities(created_at) WHERE state='pending';
 ALTER TABLE gateway_console_users DROP CONSTRAINT IF EXISTS gateway_console_users_disabled_by_check;
 ALTER TABLE gateway_console_users ADD CONSTRAINT gateway_console_users_disabled_by_check CHECK(disabled_by IN('console','scim','jit'));
 INSERT INTO gateway_schema_migrations(version) VALUES(108)`)
	return e
}

// FederatedUser resolves a verified federated identity to its JIT user and
// that link's state ("pending", "approved" or "rejected").
func (s *Store) FederatedUser(ctx context.Context, protocol, issuer, subject string) (string, string, error) {
	var id, state string
	err := s.pool.QueryRow(ctx, `SELECT user_id,state FROM gateway_federated_identities WHERE protocol=$1 AND issuer=$2 AND subject=$3`, protocol, issuer, subject).Scan(&id, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrIdentityNotFound
	}
	return id, state, err
}

// FederatedSessionUser reports whether userID holds an approved JIT link of
// the protocol, so its federated session stays valid after sign-in.
func (s *Store) FederatedSessionUser(ctx context.Context, protocol, userID string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_federated_identities WHERE protocol=$1 AND user_id=$2 AND state='approved')`, protocol, userID).Scan(&ok)
	return ok, err
}

// CreateFederatedUser creates the local user of a first federated login: the
// user role, no teams, a random unusable local token, and the link. With
// approval the user starts disabled (disabled_by jit) and the link pending.
// When the identity is already linked, it returns that user and false.
func (s *Store) CreateFederatedUser(ctx context.Context, protocol, issuer, subject, name, email string, approval bool, maxPending int, requestID string) (string, bool, error) {
	if id, _, err := s.FederatedUser(ctx, protocol, issuer, subject); err == nil {
		return id, false, nil
	} else if !errors.Is(err, ErrIdentityNotFound) {
		return "", false, err
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return "", false, err
	}
	digest := sha256.Sum256(secret)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback(ctx)
	if err = lockFederatedMFAProof(ctx, tx); err != nil {
		return "", false, err
	}
	if approval {
		var waiting int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM gateway_federated_identities WHERE state='pending'`).Scan(&waiting); err != nil {
			return "", false, err
		}
		if waiting >= maxPending {
			return "", false, ErrJITPendingLimit
		}
	}
	user, err := createConsoleUserTx(ctx, tx, name, "user", nil, nil, digest[:], "jit", requestID)
	if err != nil {
		return "", false, err
	}
	state := "approved"
	if approval {
		state = "pending"
		// No session exists yet, so sessions_not_before stays unset: a session
		// cutoff here would reject a login made in the same second as approval.
		if _, err = tx.Exec(ctx, `UPDATE gateway_console_users SET disabled_at=now(),disabled_by='jit' WHERE id=$1`, user.ID); err != nil {
			return "", false, err
		}
	}
	// The one organization that lists the verified e-mail domain
	// receives the user, so its organization admin decides on it.
	if err = routeJITUser(ctx, tx, user.ID, email); err != nil {
		return "", false, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO gateway_federated_identities(protocol,issuer,subject,user_id,state,email) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT (protocol,issuer,subject) DO NOTHING`, protocol, issuer, subject, user.ID, state, email)
	if err != nil {
		return "", false, err
	}
	if tag.RowsAffected() == 0 {
		// A concurrent first login won: drop this user, return that one.
		_ = tx.Rollback(ctx)
		id, _, err := s.FederatedUser(ctx, protocol, issuer, subject)
		return id, false, err
	}
	// The console_user.create row of createConsoleUserTx predates the routing;
	// recorded organizations follow the user's placement from here on.
	if _, err = tx.Exec(ctx, `UPDATE gateway_identity_audit SET organization_id=(SELECT COALESCE(organization_id,'') FROM gateway_console_users WHERE id=$1) WHERE target_id=$1 AND action='console_user.create' AND chain_seq IS NULL`, user.ID); err != nil {
		return "", false, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('console_user.jit_create',$1,$2,$3)`, user.ID, protocol, requestID); err != nil {
		return "", false, err
	}
	return user.ID, true, tx.Commit(ctx)
}

// DecideFederatedUser approves (enables the user) or rejects (keeps it
// disabled for good, by the console) a pending JIT user.
func (s *Store) DecideFederatedUser(ctx context.Context, userID string, approve bool, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	state, action := "rejected", "console_user.jit_reject"
	if approve {
		state, action = "approved", "console_user.jit_approve"
	}
	// An organization admin decides only on users routed to its organization.
	tag, err := tx.Exec(ctx, `UPDATE gateway_federated_identities SET state=$2,decided_at=now(),decided_by=$3 WHERE user_id=$1 AND state='pending' AND ($4='' OR EXISTS(SELECT 1 FROM gateway_console_users u WHERE u.id=$1 AND u.organization_id=$4 AND NOT u.organization_admin))`, userID, state, actor, organizationScope(ctx))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrJITNotPending
	}
	user := `UPDATE gateway_console_users SET disabled_by='console',sessions_not_before=clock_timestamp() WHERE id=$1 AND disabled_by='jit'`
	if approve {
		user = `UPDATE gateway_console_users SET disabled_at=NULL,disabled_by=NULL WHERE id=$1 AND disabled_by='jit'`
	}
	if tag, err = tx.Exec(ctx, user, userID); err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrJITNotPending
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ($1,$2,$3,$4)`, action, userID, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
