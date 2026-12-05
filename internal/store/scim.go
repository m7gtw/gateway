package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/identityrepo"

	"github.com/jackc/pgx/v5"
)

var ErrSCIMConflict = identityrepo.ErrSCIMConflict

// SCIMUser links a provisioned console user to its identity provider record.
type SCIMUser = identityrepo.SCIMUser

// v49 keeps the SCIM identity of provisioned console users. userName and
// externalId are unique; roles and teams stay decided in the console.
func migrateSCIM(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=49)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_scim_users(user_id TEXT PRIMARY KEY REFERENCES gateway_console_users(id),user_name TEXT NOT NULL UNIQUE CHECK(char_length(user_name) BETWEEN 1 AND 128),external_id TEXT UNIQUE CHECK(external_id IS NULL OR char_length(external_id) BETWEEN 1 AND 255),created_at TIMESTAMPTZ NOT NULL DEFAULT now()); INSERT INTO gateway_schema_migrations(version) VALUES(49)`)
	return e
}

const scimColumns = `s.user_id,s.user_name,COALESCE(s.external_id,''),s.created_at,u.disabled_at,COALESCE(u.disabled_by,'')`

func scanSCIM(row pgx.Row) (SCIMUser, error) {
	var v SCIMUser
	err := row.Scan(&v.ID, &v.UserName, &v.ExternalID, &v.CreatedAt, &v.DisabledAt, &v.DisabledBy)
	return v, err
}

// CreateSCIMUser provisions a console user with the minimal role "user" and
// no teams. The login token is random and never returned: provisioned users
// sign in through the identity provider.
func (s *Store) CreateSCIMUser(ctx context.Context, userName, externalID string, digest []byte, requestID string) (SCIMUser, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SCIMUser{}, err
	}
	defer tx.Rollback(ctx)
	var taken bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_scim_users WHERE user_name=$1 OR (external_id IS NOT NULL AND external_id=NULLIF($2,'')))`, userName, externalID).Scan(&taken); err != nil {
		return SCIMUser{}, err
	}
	if taken {
		return SCIMUser{}, ErrSCIMConflict
	}
	// authentik sends two creates for one person in the same millisecond;
	// both pass the check above and the loser must see 409, which the IdP
	// reconciles with a filtered GET, not a 500 it retries forever.
	user, err := createConsoleUserTx(ctx, tx, userName, "user", nil, nil, digest, "scim", requestID)
	if uniqueViolation(err) || errors.Is(err, ErrIdentityExists) {
		return SCIMUser{}, ErrSCIMConflict
	}
	if err != nil {
		return SCIMUser{}, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_scim_users(user_id,user_name,external_id) VALUES($1,$2,NULLIF($3,''))`, user.ID, userName, externalID); err != nil {
		if uniqueViolation(err) {
			return SCIMUser{}, ErrSCIMConflict
		}
		return SCIMUser{}, err
	}
	v, err := scanSCIM(tx.QueryRow(ctx, `SELECT `+scimColumns+` FROM gateway_scim_users s JOIN gateway_console_users u ON u.id=s.user_id WHERE s.user_id=$1`, user.ID))
	if err != nil {
		return SCIMUser{}, err
	}
	return v, tx.Commit(ctx)
}

func (s *Store) SCIMUserByID(ctx context.Context, id string) (SCIMUser, error) {
	v, err := scanSCIM(s.pool.QueryRow(ctx, `SELECT `+scimColumns+` FROM gateway_scim_users s JOIN gateway_console_users u ON u.id=s.user_id WHERE s.user_id=$1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrIdentityNotFound
	}
	return v, err
}

// ListSCIMUsers pages provisioned users, optionally filtered by exact userName
// or externalId (IdPs reconcile with either before creating).
func (s *Store) ListSCIMUsers(ctx context.Context, userName, externalID string, offset, limit int) ([]SCIMUser, int, error) {
	const where = ` WHERE ($1='' OR s.user_name=$1) AND ($2='' OR s.external_id=$2)`
	var total int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_scim_users s`+where, userName, externalID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+scimColumns+` FROM gateway_scim_users s JOIN gateway_console_users u ON u.id=s.user_id`+where+` ORDER BY s.created_at,s.user_id LIMIT $3 OFFSET $4`, userName, externalID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []SCIMUser{}
	for rows.Next() {
		v, err := scanSCIM(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, v)
	}
	return out, total, rows.Err()
}

// SCIMUserIDByExternalID resolves an OIDC subject to its provisioned user.
func (s *Store) SCIMUserIDByExternalID(ctx context.Context, externalID string) (string, error) {
	var id string
	err := s.pool.QueryRow(ctx, `SELECT user_id FROM gateway_scim_users WHERE external_id=$1`, externalID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrIdentityNotFound
	}
	return id, err
}

var ErrSCIMNotReactivatable = identityrepo.ErrSCIMNotReactivatable

// v52 records who disabled a console user and from when older sessions are
// invalid. Rows disabled before it have no origin and count as console
// disables, so SCIM can never resurrect them.
func migrateSCIMReactivation(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=52)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_console_users ADD COLUMN disabled_by TEXT CHECK(disabled_by IN('console','scim'));
ALTER TABLE gateway_console_users ADD COLUMN sessions_not_before TIMESTAMPTZ;
INSERT INTO gateway_schema_migrations(version) VALUES(52)`)
	return e
}

// ReactivateSCIMUser undoes a disable made through SCIM. Role, teams and
// owned keys were kept while disabled (Entra and Okta reactivate the same
// resource and expect the app to remember them); keys revoked by an
// administrator stay revoked because revocation is a separate state.
func (s *Store) ReactivateSCIMUser(ctx context.Context, id, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE gateway_console_users u SET disabled_at=NULL,disabled_by=NULL WHERE u.id=$1 AND u.disabled_at IS NOT NULL AND u.disabled_by='scim' AND EXISTS(SELECT 1 FROM gateway_scim_users s WHERE s.user_id=u.id)`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrSCIMNotReactivatable
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('console_user.reactivate',$1,'scim',$2)`, id, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
