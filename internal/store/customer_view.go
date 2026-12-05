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
	"github.com/m7gtw/gateway/internal/config"
)

// Self-service customer view. The operator's backend mints a
// short-lived, read-only view token for one customer organization or one
// member and hands its link to that customer; the token reads only that
// scope's ceiling, committed spend and usage, and nothing else. Only the
// SHA-256 of the token is stored; it expires by the database clock and can
// be revoked.

const (
	// CustomerViewTokenPrefix starts every view token.
	CustomerViewTokenPrefix = "gwcv_"
	// maxCustomerViewTokens bounds the live tokens of one organization.
	maxCustomerViewTokens = 1000
)

// v165: the customer of batches and evaluation runs, and the view tokens.
// The new batch and run columns have no default (no rewrite).
func migrateCustomerSelfService(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=165)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_batches ADD COLUMN customer_org TEXT, ADD COLUMN customer_team TEXT, ADD COLUMN customer_member TEXT;
ALTER TABLE gateway_batches ADD CONSTRAINT gateway_batches_customer_shape CHECK(gateway_customer_shape(customer_org,customer_team,customer_member)) NOT VALID;
ALTER TABLE gateway_eval_runs ADD COLUMN customer_org TEXT, ADD COLUMN customer_team TEXT, ADD COLUMN customer_member TEXT;
ALTER TABLE gateway_eval_runs ADD CONSTRAINT gateway_eval_runs_customer_shape CHECK(gateway_customer_shape(customer_org,customer_team,customer_member)) NOT VALID;
CREATE TABLE gateway_customer_view_tokens(
 id TEXT PRIMARY KEY CHECK(id ~ '^cvt_[a-f0-9]{16}$'),
 team_id TEXT NOT NULL CHECK(team_id ~ '^[a-z][a-z0-9_-]{1,63}$'),
 org_id TEXT NOT NULL CHECK(org_id ~ '^[A-Za-z0-9][A-Za-z0-9._@:-]{0,63}$'),
 member TEXT CHECK(member IS NULL OR member ~ '^[A-Za-z0-9][A-Za-z0-9._@:-]{0,63}$'),
 token_hash BYTEA NOT NULL UNIQUE CHECK(octet_length(token_hash)=32),
 expires_at TIMESTAMPTZ NOT NULL,
 revoked_at TIMESTAMPTZ,
 created_by TEXT NOT NULL CHECK(char_length(created_by)<=256),
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 CHECK(expires_at>created_at));
CREATE INDEX gateway_customer_view_tokens_scope ON gateway_customer_view_tokens(team_id,org_id,expires_at);
INSERT INTO gateway_schema_migrations(version) VALUES(165)`)
	return err
}

// CustomerViewToken is one minted view token; the secret is returned once.
type CustomerViewToken struct {
	ID        string    `json:"id"`
	TeamID    string    `json:"team_id"`
	OrgID     string    `json:"org_id"`
	Member    string    `json:"member,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// MintCustomerViewToken issues a view token for an organization (member
// empty) or one member, valid for ttl.
func (s *Store) MintCustomerViewToken(ctx context.Context, team, org, member string, ttl time.Duration, request string) (CustomerViewToken, string, error) {
	if !config.ValidTeamID(team) || !config.ValidCustomerID(org) || member != "" && !config.ValidCustomerID(member) || ttl < time.Minute {
		return CustomerViewToken{}, "", ErrCustomerInvalid
	}
	idRaw, secret := make([]byte, 8), make([]byte, 24)
	if _, err := rand.Read(idRaw); err != nil {
		return CustomerViewToken{}, "", err
	}
	if _, err := rand.Read(secret); err != nil {
		return CustomerViewToken{}, "", err
	}
	token := CustomerViewTokenPrefix + hex.EncodeToString(secret)
	digest := sha256.Sum256([]byte(token))
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CustomerViewToken{}, "", err
	}
	defer tx.Rollback(ctx)
	if err = customerAdminTx(ctx, tx, team, true); err != nil {
		return CustomerViewToken{}, "", err
	}
	if err = lockCustomerOrg(ctx, tx, team, org); err != nil {
		return CustomerViewToken{}, "", err
	}
	if member != "" {
		if ok, e := customerRecordExistsTx(ctx, tx, team, org, CustomerKindMember, member); e != nil || !ok {
			return CustomerViewToken{}, "", errors.Join(ErrCustomerNotFound, e)
		}
	}
	var live int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_customer_view_tokens WHERE team_id=$1 AND org_id=$2 AND revoked_at IS NULL AND expires_at>clock_timestamp()`, team, org).Scan(&live); err != nil {
		return CustomerViewToken{}, "", err
	}
	if live >= maxCustomerViewTokens {
		return CustomerViewToken{}, "", ErrCustomerCredentialLimit
	}
	v := CustomerViewToken{ID: "cvt_" + hex.EncodeToString(idRaw), TeamID: team, OrgID: org, Member: member, CreatedBy: auditActor(ctx)}
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_customer_view_tokens(id,team_id,org_id,member,token_hash,expires_at,created_by) VALUES($1,$2,$3,NULLIF($4,''),$5,clock_timestamp()+$6::interval,$7) RETURNING expires_at,created_at`, v.ID, team, org, member, digest[:], fmt.Sprintf("%d seconds", int64(ttl/time.Second)), v.CreatedBy).Scan(&v.ExpiresAt, &v.CreatedAt); err != nil {
		return CustomerViewToken{}, "", err
	}
	if err = quotaGovernanceAudit(ctx, tx, "customer.view_token.create", team+"/"+org+"/"+v.ID, request, 1); err != nil {
		return CustomerViewToken{}, "", err
	}
	return v, token, tx.Commit(ctx)
}

// RevokeCustomerViewToken revokes a view token of team.
func (s *Store) RevokeCustomerViewToken(ctx context.Context, team, id, request string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = customerAdminTx(ctx, tx, team, true); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE gateway_customer_view_tokens SET revoked_at=clock_timestamp() WHERE id=$1 AND team_id=$2 AND revoked_at IS NULL`, id, team)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrCustomerNotFound
	}
	if err = quotaGovernanceAudit(ctx, tx, "customer.view_token.revoke", team+"/"+id, request, 1); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// CustomerViewByToken authenticates a view token live (unknown, revoked,
// expired and tokens of a deleted organization or member all fail alike).
func (s *Store) CustomerViewByToken(ctx context.Context, token string) (CustomerViewToken, error) {
	if !strings.HasPrefix(token, CustomerViewTokenPrefix) || len(token) > 128 {
		return CustomerViewToken{}, ErrCustomerNotFound
	}
	digest := sha256.Sum256([]byte(token))
	var v CustomerViewToken
	var member *string
	err := s.pool.QueryRow(ctx, `SELECT t.id,t.team_id,t.org_id,t.member,t.expires_at,t.created_by,t.created_at FROM gateway_customer_view_tokens t WHERE t.token_hash=$1 AND t.revoked_at IS NULL AND t.expires_at>clock_timestamp()
	 AND EXISTS(SELECT 1 FROM gateway_customer_records o WHERE o.team_id=t.team_id AND o.org_id=t.org_id AND o.kind='org' AND o.id=t.org_id)
	 AND (t.member IS NULL OR EXISTS(SELECT 1 FROM gateway_customer_records m WHERE m.team_id=t.team_id AND m.org_id=t.org_id AND m.kind='member' AND m.id=t.member))`, digest[:]).Scan(&v.ID, &v.TeamID, &v.OrgID, &member, &v.ExpiresAt, &v.CreatedBy, &v.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrCustomerNotFound
	}
	if member != nil {
		v.Member = *member
	}
	return v, err
}

// CustomerSelfView is what a view token may read: the scope's ceiling and
// committed spend, without any other record of the organization.
type CustomerSelfView struct {
	Scope        string             `json:"scope"`
	Organization string             `json:"organization"`
	Name         string             `json:"name,omitempty"`
	Member       string             `json:"member,omitempty"`
	Effective    *CustomerEffective `json:"effective,omitempty"`
	ExpiresAt    time.Time          `json:"expires_at"`
}

// CustomerSelfViewOf reads the scope of a view token.
func (s *Store) CustomerSelfViewOf(ctx context.Context, v CustomerViewToken) (*CustomerSelfView, error) {
	kind, id := CustomerKindOrg, v.OrgID
	if v.Member != "" {
		kind, id = CustomerKindMember, v.Member
	}
	rec, err := s.CustomerRecordByID(ctx, v.TeamID, v.OrgID, kind, id)
	if err != nil {
		return nil, err
	}
	profiles := map[string]CustomerRecord{}
	if rec.Kind == CustomerKindMember && rec.ProfileID != "" {
		if p, e := s.CustomerRecordByID(ctx, v.TeamID, v.OrgID, CustomerKindProfile, rec.ProfileID); e == nil {
			profiles[p.ID] = p
		}
	}
	levels := []CustomerRecord{rec}
	if err = s.customerStatus(ctx, levels, profiles); err != nil {
		return nil, err
	}
	out := &CustomerSelfView{Scope: "organization", Organization: v.OrgID, Effective: levels[0].Effective, ExpiresAt: v.ExpiresAt}
	if rec.Kind == CustomerKindMember {
		out.Scope, out.Member = "member", rec.ID
	} else {
		out.Name = rec.Name
	}
	return out, nil
}
