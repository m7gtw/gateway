package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Consented credential reuse (mcp_credential_reuse). A user's
// encrypted grant for a source server may serve a target server only
// through an explicit consent row that records the binding the user agreed
// to: source, issuer, client, audience and scopes. The token itself is
// never copied; the source grant stays the only ciphertext and is refreshed
// and revoked in one place.

// MCPReuseConsent is one user's consent to use a source grant for a target.
type MCPReuseConsent struct {
	UserID         string `json:"-"`
	TargetServerID string `json:"server_id"`
	SourceServerID string `json:"source_server_id"`
	Issuer         string `json:"issuer"`
	ClientID       string `json:"client_id"`
	Audience       string `json:"audience"`
	// TargetEndpoint is where the user agreed the token may be sent.
	TargetEndpoint string    `json:"target_endpoint"`
	Scopes         []string  `json:"scopes"`
	CreatedAt      time.Time `json:"created_at"`
}

// v154: reuse consents; a user's deletion removes them.
func migrateMCPCredentialReuse(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=154)`).Scan(&exists); e != nil || exists {
		return e
	}
	// Grants record the RFC 8707 resource they were obtained for; rows from
	// before read as empty (unknown) and are never reused.
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_mcp_user_tokens ADD COLUMN resource TEXT NOT NULL DEFAULT '' CHECK(char_length(resource)<=2048);
CREATE TABLE gateway_mcp_oauth_reuse_consents(
 user_id TEXT NOT NULL REFERENCES gateway_console_users(id) ON DELETE CASCADE,
 target_server_id TEXT NOT NULL CHECK(char_length(target_server_id) BETWEEN 1 AND 128),
 source_server_id TEXT NOT NULL CHECK(char_length(source_server_id) BETWEEN 1 AND 128 AND source_server_id<>target_server_id),
 issuer TEXT NOT NULL CHECK(char_length(issuer) BETWEEN 1 AND 2048),
 client_id TEXT NOT NULL CHECK(char_length(client_id) BETWEEN 1 AND 256),
 audience TEXT NOT NULL CHECK(char_length(audience) BETWEEN 1 AND 2048),
 target_endpoint TEXT NOT NULL CHECK(char_length(target_endpoint) BETWEEN 1 AND 2048),
 scopes TEXT[] NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(user_id,target_server_id));
CREATE INDEX gateway_mcp_oauth_reuse_source_idx ON gateway_mcp_oauth_reuse_consents(user_id,source_server_id);
INSERT INTO gateway_schema_migrations(version) VALUES(154)`)
	return err
}

// ConsentMCPReuse records (or replaces) a user's consent, audited.
func (s *Store) ConsentMCPReuse(ctx context.Context, c MCPReuseConsent, requestID string) (MCPReuseConsent, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return c, err
	}
	defer tx.Rollback(ctx)
	// The source grant must exist and be active when the user consents.
	var active bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_mcp_user_tokens WHERE user_id=$1 AND server_id=$2 AND issuer=$3 AND resource=$4 AND status='active')`, c.UserID, c.SourceServerID, c.Issuer, c.Audience).Scan(&active); err != nil {
		return c, err
	}
	if !active {
		return c, ErrIdentityNotFound
	}
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_mcp_oauth_reuse_consents(user_id,target_server_id,source_server_id,issuer,client_id,audience,target_endpoint,scopes) VALUES($1,$2,$3,$4,$5,$6,$7,$8)
ON CONFLICT(user_id,target_server_id) DO UPDATE SET source_server_id=EXCLUDED.source_server_id,issuer=EXCLUDED.issuer,client_id=EXCLUDED.client_id,audience=EXCLUDED.audience,target_endpoint=EXCLUDED.target_endpoint,scopes=EXCLUDED.scopes,created_at=clock_timestamp() RETURNING created_at`,
		c.UserID, c.TargetServerID, c.SourceServerID, c.Issuer, c.ClientID, c.Audience, c.TargetEndpoint, c.Scopes).Scan(&c.CreatedAt); err != nil {
		return c, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('mcp_oauth.reuse_consent',$1,$2,$3)`, c.TargetServerID, c.UserID, requestID); err != nil {
		return c, err
	}
	return c, tx.Commit(ctx)
}

// MCPReuseConsentFor reads a user's consent for a target.
func (s *Store) MCPReuseConsentFor(ctx context.Context, userID, target string) (MCPReuseConsent, error) {
	c := MCPReuseConsent{UserID: userID}
	err := s.pool.QueryRow(ctx, `SELECT target_server_id,source_server_id,issuer,client_id,audience,target_endpoint,scopes,created_at FROM gateway_mcp_oauth_reuse_consents WHERE user_id=$1 AND target_server_id=$2`, userID, target).Scan(&c.TargetServerID, &c.SourceServerID, &c.Issuer, &c.ClientID, &c.Audience, &c.TargetEndpoint, &c.Scopes, &c.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrIdentityNotFound
	}
	return c, err
}

// ListMCPReuseConsents lists a user's consents.
func (s *Store) ListMCPReuseConsents(ctx context.Context, userID string) ([]MCPReuseConsent, error) {
	rows, err := s.pool.Query(ctx, `SELECT target_server_id,source_server_id,issuer,client_id,audience,target_endpoint,scopes,created_at FROM gateway_mcp_oauth_reuse_consents WHERE user_id=$1 ORDER BY target_server_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MCPReuseConsent{}
	for rows.Next() {
		c := MCPReuseConsent{UserID: userID}
		if err := rows.Scan(&c.TargetServerID, &c.SourceServerID, &c.Issuer, &c.ClientID, &c.Audience, &c.TargetEndpoint, &c.Scopes, &c.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// RevokeMCPReuse removes one consent (targeted revocation), audited; the
// source grant and other consents are untouched.
func (s *Store) RevokeMCPReuse(ctx context.Context, userID, target, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_mcp_oauth_reuse_consents WHERE user_id=$1 AND target_server_id=$2`, userID, target)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIdentityNotFound
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('mcp_oauth.reuse_revoke',$1,$2,$3)`, target, userID, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
