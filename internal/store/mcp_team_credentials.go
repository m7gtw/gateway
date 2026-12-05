package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

var ErrMCPCredentialNotFound = errors.New("MCP team credential not found")

type MCPTeamCredential struct {
	ServerID  string    `json:"server_id"`
	TeamID    string    `json:"team_id"`
	UpdatedAt time.Time `json:"updated_at"`
}

// v46 stores per-team MCP credentials (BYOK). The ciphertext is opaque to
// the store; the endpoint and tool grants stay in boot trust.
func migrateMCPTeamCredentials(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=46)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_mcp_team_credentials(server_id TEXT NOT NULL,team_id TEXT NOT NULL REFERENCES gateway_teams(id),ciphertext BYTEA NOT NULL,updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),PRIMARY KEY(server_id,team_id)); INSERT INTO gateway_schema_migrations(version) VALUES(46)`)
	return e
}

func (s *Store) auditIdentity(ctx context.Context, tx pgx.Tx, action, target, requestID string) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES($1,$2,$3,$4)`, action, target, auditActor(ctx), requestID)
	return err
}

func (s *Store) SetMCPTeamCredential(ctx context.Context, serverID, teamID string, ciphertext []byte, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var active bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL)`, teamID).Scan(&active); err != nil {
		return err
	}
	if !active {
		return ErrIdentityNotFound
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_mcp_team_credentials(server_id,team_id,ciphertext) VALUES($1,$2,$3) ON CONFLICT(server_id,team_id) DO UPDATE SET ciphertext=EXCLUDED.ciphertext,updated_at=now()`, serverID, teamID, ciphertext); err != nil {
		return err
	}
	if err = s.auditIdentity(ctx, tx, "mcp_credential.set", serverID+"/"+teamID, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) DeleteMCPTeamCredential(ctx context.Context, serverID, teamID, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_mcp_team_credentials WHERE server_id=$1 AND team_id=$2`, serverID, teamID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrMCPCredentialNotFound
	}
	if err = s.auditIdentity(ctx, tx, "mcp_credential.delete", serverID+"/"+teamID, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// MCPTeamCredentialCiphertext returns nil when the team has no credential.
func (s *Store) MCPTeamCredentialCiphertext(ctx context.Context, serverID, teamID string) ([]byte, error) {
	var ct []byte
	err := s.pool.QueryRow(ctx, `SELECT c.ciphertext FROM gateway_mcp_team_credentials c JOIN gateway_teams t ON t.id=c.team_id AND t.deleted_at IS NULL WHERE c.server_id=$1 AND c.team_id=$2`, serverID, teamID).Scan(&ct)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return ct, err
}

func (s *Store) ListMCPTeamCredentials(ctx context.Context, serverID string) ([]MCPTeamCredential, error) {
	rows, err := s.pool.Query(ctx, `SELECT server_id,team_id,updated_at FROM gateway_mcp_team_credentials WHERE server_id=$1 ORDER BY team_id`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MCPTeamCredential{}
	for rows.Next() {
		var v MCPTeamCredential
		if err := rows.Scan(&v.ServerID, &v.TeamID, &v.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
