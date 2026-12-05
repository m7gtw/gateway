package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Team-scoped customer administration. A customer record write
// is authorized live, inside its transaction: the bootstrap administrator,
// a live global administrator, a live team administrator of the record's
// operator team, or a live scoped customer credential of that team. The
// credential is a server-side secret for the operator's backend: it is
// bound to one team and to customer management only, can be read-only,
// expires when the creator chose an expiry, and is revoked transactionally.

var (
	// ErrCustomerCredentialLimit: a team already holds the maximum number
	// of active credentials.
	ErrCustomerCredentialLimit = errors.New("customer credential limit reached")
)

const (
	// CustomerCredentialIDPrefix marks a credential's audit actor; no
	// console user ID or bootstrap principal starts with it.
	CustomerCredentialIDPrefix = "cpc_"
	// CustomerCredentialTokenPrefix starts every credential secret so a
	// Bearer value is recognized without a database read.
	CustomerCredentialTokenPrefix = "gwcp_"
	// MaxCustomerCredentials bounds the active credentials of one team.
	MaxCustomerCredentials = 100
	// MaxCustomerCredentialLifetime bounds an explicit expiry.
	MaxCustomerCredentialLifetime = 1095 * 24 * time.Hour
)

// v161: scoped customer administration credentials. Only the SHA-256 of the
// secret is stored; revocation keeps the row as a tombstone.
func migrateCustomerCredentials(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=161)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_customer_credentials(
 id TEXT PRIMARY KEY CHECK(id ~ '^cpc_[a-f0-9]{16}$'),
 team_id TEXT NOT NULL CHECK(team_id ~ '^[a-z][a-z0-9_-]{1,63}$'),
 name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 120),
 access TEXT NOT NULL CHECK(access IN('read','manage')),
 token_hash BYTEA NOT NULL UNIQUE CHECK(octet_length(token_hash)=32),
 expires_at TIMESTAMPTZ,
 revoked_at TIMESTAMPTZ,
 created_by TEXT NOT NULL CHECK(char_length(created_by)<=256),
 revoked_by TEXT CHECK(revoked_by IS NULL OR char_length(revoked_by)<=256),
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 last_used_at TIMESTAMPTZ,
 CHECK(expires_at IS NULL OR expires_at>created_at));
CREATE INDEX gateway_customer_credentials_team ON gateway_customer_credentials(team_id,created_at DESC);
INSERT INTO gateway_schema_migrations(version) VALUES(161)`)
	return err
}

// CustomerCredential is one scoped credential; the secret is never stored
// or returned after creation.
type CustomerCredential struct {
	ID         string     `json:"id"`
	TeamID     string     `json:"team_id"`
	Name       string     `json:"name"`
	Access     string     `json:"access"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	CreatedBy  string     `json:"created_by"`
	RevokedBy  string     `json:"revoked_by,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	// State is active, expired or revoked at the read's database time.
	State string `json:"state"`
}

// customerCredentialActor reports whether the audit actor is a credential.
func customerCredentialActor(actor string) bool {
	return strings.HasPrefix(actor, CustomerCredentialIDPrefix)
}

// customerAdminTx authorizes a customer write (manage) or a scoped read of
// one operator team by the live actor. It locks the actor's row like every
// other administrative write, so a revocation or a role change waits for
// the write it races and the next write sees it.
func customerAdminTx(ctx context.Context, tx pgx.Tx, team string, manage bool) error {
	actor := auditActor(ctx)
	if actor == "bootstrap_admin" {
		return nil
	}
	if customerCredentialActor(actor) {
		var owner, access string
		err := tx.QueryRow(ctx, `SELECT c.team_id,c.access FROM gateway_customer_credentials c WHERE c.id=$2 AND c.revoked_at IS NULL AND (c.expires_at IS NULL OR c.expires_at>clock_timestamp()) AND EXISTS(SELECT 1 FROM gateway_teams t WHERE t.id=c.team_id AND t.deleted_at IS NULL) AND `+customerIssuerLive+` FOR SHARE OF c`, membershipRolesEnabled(ctx), actor, organizationAdminsOn(ctx)).Scan(&owner, &access)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTeamForbidden
		}
		if err != nil {
			return err
		}
		if owner != team || manage && access != "manage" {
			return ErrTeamForbidden
		}
		return nil
	}
	var role string
	err := tx.QueryRow(ctx, `SELECT role FROM gateway_console_users WHERE id=$1 AND disabled_at IS NULL FOR UPDATE`, actor).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrTeamForbidden
	}
	if err != nil {
		return err
	}
	if role == "admin" {
		return nil
	}
	if role != "team_admin" {
		return ErrTeamForbidden
	}
	var member bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_effective_user_teams m JOIN gateway_teams t ON t.id=m.team_id WHERE m.user_id=$1 AND m.team_id=$2 AND t.deleted_at IS NULL AND (NOT $3 OR m.role='admin'))`, actor, team, membershipRolesEnabled(ctx)).Scan(&member); err != nil {
		return err
	}
	if !member {
		return ErrTeamForbidden
	}
	return nil
}

// customerIssuerLive is true while the person who issued credential c
// still administers its team: the bootstrap administrator, a live global
// administrator, or a live team administrator holding (with
// membership_roles, as administrator) a membership of that team. $1 is the
// membership_roles flag and $3 the organization_admins flag: an organization
// admin's authority ends with the mode.
const customerIssuerLive = `(c.created_by='bootstrap_admin' OR EXISTS(SELECT 1 FROM gateway_console_users u WHERE u.id=c.created_by AND u.disabled_at IS NULL AND (u.role='admin' OR (u.role='team_admin' AND (NOT u.organization_admin OR $3) AND EXISTS(SELECT 1 FROM gateway_effective_user_teams m JOIN gateway_teams t ON t.id=m.team_id WHERE m.user_id=u.id AND m.team_id=c.team_id AND t.deleted_at IS NULL AND (NOT $1 OR m.role='admin'))))))`

// revokeOrphanedCustomerCredentials revokes, with an audit row each, the
// active credentials whose issuer no longer administers their team or
// whose team was deleted (only the one with id when id is set).
func revokeOrphanedCustomerCredentials(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, membershipRoles bool, id string) ([]string, error) {
	rows, err := q.Query(ctx, `UPDATE gateway_customer_credentials c SET revoked_at=clock_timestamp(),revoked_by='system:issuer-lost' WHERE c.revoked_at IS NULL AND ($2='' OR c.id=$2) AND (NOT `+customerIssuerLive+` OR NOT EXISTS(SELECT 1 FROM gateway_teams t WHERE t.id=c.team_id AND t.deleted_at IS NULL)) RETURNING c.team_id||'/'||c.id`, membershipRoles, id, organizationAdminsOn(ctx))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// RevokeOrphanedCustomerCredentials is the periodic sweep: every active
// credential whose issuer lost the administration of its team (role,
// membership, disabled or deleted user) or whose team was deleted is
// revoked and audited as customer.credential.revoke_issuer_lost.
func (s *Store) RevokeOrphanedCustomerCredentials(ctx context.Context, membershipRoles bool) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	revoked, err := revokeOrphanedCustomerCredentials(ctx, tx, membershipRoles, "")
	if err != nil {
		return 0, err
	}
	for _, target := range revoked {
		if err = quotaGovernanceAudit(WithAuditActor(ctx, "system:customer-credentials"), tx, "customer.credential.revoke_issuer_lost", target, "", 1); err != nil {
			return 0, err
		}
	}
	return len(revoked), tx.Commit(ctx)
}

func customerCredentialToken() (id, token string, digest [32]byte, err error) {
	idRaw, secret := make([]byte, 8), make([]byte, 24)
	if _, err = rand.Read(idRaw); err != nil {
		return
	}
	if _, err = rand.Read(secret); err != nil {
		return
	}
	id = CustomerCredentialIDPrefix + hex.EncodeToString(idRaw)
	token = CustomerCredentialTokenPrefix + hex.EncodeToString(secret)
	digest = sha256.Sum256([]byte(token))
	return
}

const customerCredentialColumns = `id,team_id,name,access,expires_at,revoked_at,created_by,coalesce(revoked_by,''),created_at,last_used_at,CASE WHEN revoked_at IS NOT NULL THEN 'revoked' WHEN expires_at IS NOT NULL AND expires_at<=clock_timestamp() THEN 'expired' ELSE 'active' END`

func scanCustomerCredential(row pgx.Row) (CustomerCredential, error) {
	var v CustomerCredential
	err := row.Scan(&v.ID, &v.TeamID, &v.Name, &v.Access, &v.ExpiresAt, &v.RevokedAt, &v.CreatedBy, &v.RevokedBy, &v.CreatedAt, &v.LastUsedAt, &v.State)
	return v, err
}

// CreateCustomerCredential issues a credential of team. Only a person (the
// bootstrap or a global administrator, or a team administrator of team)
// may issue one: a credential never mints another. The secret is returned
// once.
func (s *Store) CreateCustomerCredential(ctx context.Context, team, name, access string, expiresAt *time.Time, request string) (CustomerCredential, string, error) {
	if !validCustomerName(name) || name == "" || access != "read" && access != "manage" {
		return CustomerCredential{}, "", ErrCustomerInvalid
	}
	if customerCredentialActor(auditActor(ctx)) {
		return CustomerCredential{}, "", ErrTeamForbidden
	}
	id, token, digest, err := customerCredentialToken()
	if err != nil {
		return CustomerCredential{}, "", err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CustomerCredential{}, "", err
	}
	defer tx.Rollback(ctx)
	if err = customerAdminTx(ctx, tx, team, true); err != nil {
		return CustomerCredential{}, "", err
	}
	var teamExists bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL)`, team).Scan(&teamExists); err != nil {
		return CustomerCredential{}, "", err
	}
	if !teamExists {
		return CustomerCredential{}, "", ErrCustomerNotFound
	}
	if expiresAt != nil {
		var valid bool
		if err = tx.QueryRow(ctx, `SELECT $1::timestamptz>clock_timestamp() AND $1::timestamptz<=clock_timestamp()+$2::interval`, *expiresAt, fmt.Sprintf("%d seconds", int64(MaxCustomerCredentialLifetime/time.Second))).Scan(&valid); err != nil {
			return CustomerCredential{}, "", err
		}
		if !valid {
			return CustomerCredential{}, "", ErrCustomerInvalid
		}
	}
	// Serialize issuance per team on a transaction-scoped advisory lock so
	// the active-credential bound holds under concurrency.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('gateway_customer_credentials:'||$1))`, team); err != nil {
		return CustomerCredential{}, "", err
	}
	var active int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_customer_credentials WHERE team_id=$1 AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at>clock_timestamp())`, team).Scan(&active); err != nil {
		return CustomerCredential{}, "", err
	}
	if active >= MaxCustomerCredentials {
		return CustomerCredential{}, "", ErrCustomerCredentialLimit
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_customer_credentials(id,team_id,name,access,token_hash,expires_at,created_by) VALUES($1,$2,$3,$4,$5,$6,$7)`, id, team, name, access, digest[:], expiresAt, auditActor(ctx)); err != nil {
		return CustomerCredential{}, "", err
	}
	if err = quotaGovernanceAudit(ctx, tx, "customer.credential.create", team+"/"+id, request, 1); err != nil {
		return CustomerCredential{}, "", err
	}
	v, err := scanCustomerCredential(tx.QueryRow(ctx, `SELECT `+customerCredentialColumns+` FROM gateway_customer_credentials WHERE id=$1`, id))
	if err != nil {
		return CustomerCredential{}, "", err
	}
	if err = tx.Commit(ctx); err != nil {
		return CustomerCredential{}, "", err
	}
	return v, token, nil
}

// RevokeCustomerCredential revokes a credential of its team. The row stays
// as a tombstone; a credential cannot revoke itself or another.
func (s *Store) RevokeCustomerCredential(ctx context.Context, id, request string) (CustomerCredential, error) {
	if customerCredentialActor(auditActor(ctx)) {
		return CustomerCredential{}, ErrTeamForbidden
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CustomerCredential{}, err
	}
	defer tx.Rollback(ctx)
	var team string
	var revoked *time.Time
	err = tx.QueryRow(ctx, `SELECT team_id,revoked_at FROM gateway_customer_credentials WHERE id=$1`, id).Scan(&team, &revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		return CustomerCredential{}, ErrCustomerNotFound
	}
	if err != nil {
		return CustomerCredential{}, err
	}
	if err = customerAdminTx(ctx, tx, team, true); err != nil {
		return CustomerCredential{}, err
	}
	tag, err := tx.Exec(ctx, `UPDATE gateway_customer_credentials SET revoked_at=clock_timestamp(),revoked_by=$2 WHERE id=$1 AND revoked_at IS NULL`, id, auditActor(ctx))
	if err != nil {
		return CustomerCredential{}, err
	}
	if tag.RowsAffected() == 1 {
		if err = quotaGovernanceAudit(ctx, tx, "customer.credential.revoke", team+"/"+id, request, 1); err != nil {
			return CustomerCredential{}, err
		}
	}
	v, err := scanCustomerCredential(tx.QueryRow(ctx, `SELECT `+customerCredentialColumns+` FROM gateway_customer_credentials WHERE id=$1`, id))
	if err != nil {
		return CustomerCredential{}, err
	}
	return v, tx.Commit(ctx)
}

// CustomerCredentials lists the credentials of the given teams (nil: all),
// newest first, tombstones included, at most 1,000.
func (s *Store) CustomerCredentials(ctx context.Context, teams []string) ([]CustomerCredential, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+customerCredentialColumns+` FROM gateway_customer_credentials WHERE $1::text[] IS NULL OR team_id=ANY($1) ORDER BY created_at DESC,id LIMIT 1000`, teams)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CustomerCredential{}
	for rows.Next() {
		v, err := scanCustomerCredential(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// CustomerCredentialByToken authenticates a presented secret live: unknown,
// revoked and expired credentials (by the database clock), credentials of a
// deleted team, and credentials whose issuer no longer administers their
// team all fail the same way. A credential found with a lost issuer is
// revoked on the spot (audited). The use time is recorded at most once a
// minute.
func (s *Store) CustomerCredentialByToken(ctx context.Context, token string, membershipRoles bool) (CustomerCredential, error) {
	if !strings.HasPrefix(token, CustomerCredentialTokenPrefix) || len(token) > 128 {
		return CustomerCredential{}, ErrCustomerNotFound
	}
	digest := sha256.Sum256([]byte(token))
	var id string
	var live bool
	err := s.pool.QueryRow(ctx, `SELECT c.id,`+customerIssuerLive+` AND EXISTS(SELECT 1 FROM gateway_teams t WHERE t.id=c.team_id AND t.deleted_at IS NULL AND t.disabled_at IS NULL) FROM gateway_customer_credentials c WHERE c.token_hash=$2 AND c.revoked_at IS NULL AND (c.expires_at IS NULL OR c.expires_at>clock_timestamp())`, membershipRoles, digest[:], organizationAdminsOn(ctx)).Scan(&id, &live)
	if errors.Is(err, pgx.ErrNoRows) {
		return CustomerCredential{}, ErrCustomerNotFound
	}
	if err != nil {
		return CustomerCredential{}, err
	}
	if !live {
		tx, e := s.pool.Begin(ctx)
		if e != nil {
			return CustomerCredential{}, e
		}
		defer tx.Rollback(ctx)
		revoked, e := revokeOrphanedCustomerCredentials(ctx, tx, membershipRoles, id)
		if e != nil {
			return CustomerCredential{}, e
		}
		for _, target := range revoked {
			if e = quotaGovernanceAudit(WithAuditActor(ctx, "system:customer-credentials"), tx, "customer.credential.revoke_issuer_lost", target, "", 1); e != nil {
				return CustomerCredential{}, e
			}
		}
		if e = tx.Commit(ctx); e != nil {
			return CustomerCredential{}, e
		}
		return CustomerCredential{}, ErrCustomerNotFound
	}
	v, err := scanCustomerCredential(s.pool.QueryRow(ctx, `SELECT `+customerCredentialColumns+` FROM gateway_customer_credentials WHERE id=$1`, id))
	if err != nil {
		return v, err
	}
	_, _ = s.pool.Exec(ctx, `UPDATE gateway_customer_credentials SET last_used_at=clock_timestamp() WHERE id=$1 AND (last_used_at IS NULL OR last_used_at<clock_timestamp()-interval '1 minute')`, v.ID)
	return v, nil
}
