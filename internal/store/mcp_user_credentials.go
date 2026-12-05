package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Static per-user MCP credentials (mcp_user_static_credentials). A
// console user stores their own API key for a server that allows it; the
// ciphertext is sealed with the control-plane key under a label bound to
// the server and the user, is never returned, and is used only for calls
// made with a key that user owns. Each change is audited without the value.

// v192: the credential table and the user_static credential class.
func migrateMCPUserCredentials(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=192)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_mcp_user_credentials(
 user_id TEXT NOT NULL REFERENCES gateway_console_users(id) ON DELETE CASCADE,
 server_id TEXT NOT NULL CHECK(char_length(server_id) BETWEEN 1 AND 128),
 ciphertext BYTEA NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(user_id,server_id));
ALTER TABLE gateway_mcp_executions DROP CONSTRAINT IF EXISTS gateway_mcp_executions_credential_source_check;
ALTER TABLE gateway_mcp_executions ADD CONSTRAINT gateway_mcp_executions_credential_source_check CHECK(credential_source IN('none','boot','team','user_oauth','user_oauth_reused','token_exchange','user_static'));
INSERT INTO gateway_schema_migrations(version) VALUES(192)`)
	return err
}

// MCPUserCredential is the metadata of one stored credential; the
// ciphertext is read only by MCPUserCredentialCiphertext.
type MCPUserCredential struct {
	ServerID  string    `json:"server_id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// SetMCPUserCredential stores or rotates the user's credential for a server.
func (s *Store) SetMCPUserCredential(ctx context.Context, userID, serverID string, ciphertext []byte, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var rotated bool
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_mcp_user_credentials(user_id,server_id,ciphertext) VALUES($1,$2,$3)
ON CONFLICT(user_id,server_id) DO UPDATE SET ciphertext=EXCLUDED.ciphertext,updated_at=clock_timestamp() RETURNING created_at<>updated_at`, userID, serverID, ciphertext).Scan(&rotated); err != nil {
		return err
	}
	action := "mcp_user_credential.set"
	if rotated {
		action = "mcp_user_credential.rotate"
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES($1,$2,$3,$4)`, action, serverID+"/"+userID, userID, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DeleteMCPUserCredential removes the user's credential for a server.
func (s *Store) DeleteMCPUserCredential(ctx context.Context, userID, serverID, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_mcp_user_credentials WHERE user_id=$1 AND server_id=$2`, userID, serverID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIdentityNotFound
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES('mcp_user_credential.delete',$1,$2,$3)`, serverID+"/"+userID, userID, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ListMCPUserCredentials lists one user's credentials, metadata only.
func (s *Store) ListMCPUserCredentials(ctx context.Context, userID string) ([]MCPUserCredential, error) {
	rows, err := s.pool.Query(ctx, `SELECT server_id,created_at,updated_at FROM gateway_mcp_user_credentials WHERE user_id=$1 ORDER BY server_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MCPUserCredential{}
	for rows.Next() {
		var c MCPUserCredential
		if err := rows.Scan(&c.ServerID, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ErrMCPUserDisabled is a stored credential whose user is disabled: it is
// never used, and the call never falls back to another identity.
var ErrMCPUserDisabled = errors.New("the credential owner is disabled")

// MCPUserCredentialCiphertext reads the sealed credential of one user for
// one server, for that user's own call; the user must still be active.
func (s *Store) MCPUserCredentialCiphertext(ctx context.Context, userID, serverID string) ([]byte, error) {
	var ct []byte
	var disabled bool
	err := s.pool.QueryRow(ctx, `SELECT c.ciphertext,u.disabled_at IS NOT NULL FROM gateway_mcp_user_credentials c JOIN gateway_console_users u ON u.id=c.user_id WHERE c.user_id=$1 AND c.server_id=$2`, userID, serverID).Scan(&ct, &disabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrIdentityNotFound
	}
	if err == nil && disabled {
		return nil, ErrMCPUserDisabled
	}
	return ct, err
}
