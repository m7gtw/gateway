package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Scheduled MCP health and discovery (mcp_scheduled_health). One row
// per server holds the console override of its schedule, the next due time,
// the lease of the replica checking it and the last scheduled result. The
// lease is taken and released on the database clock, so across replicas a
// server is checked by one process at a time; a lease left by a crashed
// process expires.

// v189: the schedule and results, and the "scheduled" snapshot source.
func migrateMCPScheduledHealth(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=189)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_mcp_scheduled_health(
 server_id TEXT PRIMARY KEY CHECK(char_length(server_id) BETWEEN 1 AND 128),
 enabled BOOLEAN,
 updated_by TEXT NOT NULL DEFAULT '' CHECK(char_length(updated_by)<=256),
 updated_at TIMESTAMPTZ,
 next_due_at TIMESTAMPTZ,
 lease_token TEXT CHECK(lease_token IS NULL OR char_length(lease_token)=32),
 lease_until TIMESTAMPTZ,
 checked_at TIMESTAMPTZ,
 result JSONB CHECK(result IS NULL OR jsonb_typeof(result)='object'),
 CHECK((lease_token IS NULL)=(lease_until IS NULL)));
ALTER TABLE gateway_mcp_tool_snapshots DROP CONSTRAINT IF EXISTS gateway_mcp_tool_snapshots_source_check;
ALTER TABLE gateway_mcp_tool_snapshots ADD CONSTRAINT gateway_mcp_tool_snapshots_source_check CHECK(source IN('legacy','test','drift','import','scheduled'));
INSERT INTO gateway_schema_migrations(version) VALUES(189)`)
	return err
}

// MCPScheduledHealth is one server's schedule state.
type MCPScheduledHealth struct {
	ServerID  string          `json:"server_id"`
	Enabled   *bool           `json:"enabled"`
	UpdatedBy string          `json:"updated_by,omitempty"`
	UpdatedAt *time.Time      `json:"updated_at,omitempty"`
	NextDueAt *time.Time      `json:"next_due_at,omitempty"`
	CheckedAt *time.Time      `json:"checked_at,omitempty"`
	Leased    bool            `json:"checking"`
	Result    json.RawMessage `json:"result,omitempty"`
}

// ListMCPScheduledHealth reads every schedule row.
func (s *Store) ListMCPScheduledHealth(ctx context.Context) ([]MCPScheduledHealth, error) {
	rows, err := s.pool.Query(ctx, `SELECT server_id,enabled,updated_by,updated_at,next_due_at,checked_at,lease_until IS NOT NULL AND lease_until>clock_timestamp(),result FROM gateway_mcp_scheduled_health ORDER BY server_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MCPScheduledHealth{}
	for rows.Next() {
		var h MCPScheduledHealth
		var result []byte
		if err := rows.Scan(&h.ServerID, &h.Enabled, &h.UpdatedBy, &h.UpdatedAt, &h.NextDueAt, &h.CheckedAt, &h.Leased, &result); err != nil {
			return nil, err
		}
		if result != nil {
			h.Result = result
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// SetMCPScheduledHealth stores the console override (nil returns the server
// to its YAML or default choice) and audits it. Turning a server on makes it
// due at once.
func (s *Store) SetMCPScheduledHealth(ctx context.Context, serverID string, enabled *bool, requestID string) error {
	actor := auditActor(ctx)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_mcp_scheduled_health(server_id,enabled,updated_by,updated_at) VALUES($1,$2,$3,clock_timestamp())
ON CONFLICT(server_id) DO UPDATE SET enabled=EXCLUDED.enabled,updated_by=EXCLUDED.updated_by,updated_at=EXCLUDED.updated_at,next_due_at=CASE WHEN EXCLUDED.enabled THEN NULL ELSE gateway_mcp_scheduled_health.next_due_at END`, serverID, enabled, actor); err != nil {
		return err
	}
	action := "mcp_scheduled_health.inherit"
	if enabled != nil && *enabled {
		action = "mcp_scheduled_health.enable"
	} else if enabled != nil {
		action = "mcp_scheduled_health.disable"
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES($1,$2,$3,$4)`, action, serverID, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ErrMCPHealthNotDue is a claim that found the server not due or checked by
// another replica.
var ErrMCPHealthNotDue = errors.New("MCP server is not due or is being checked by another replica")

// ClaimMCPScheduledHealth takes the server's lease when it is due (never
// checked, or next_due_at passed) and no unexpired lease exists. It returns
// the previous result, the baseline the new check compares with.
func (s *Store) ClaimMCPScheduledHealth(ctx context.Context, serverID, token string, lease time.Duration) (json.RawMessage, error) {
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_mcp_scheduled_health(server_id) VALUES($1) ON CONFLICT(server_id) DO NOTHING`, serverID); err != nil {
		return nil, err
	}
	var prev []byte
	err := s.pool.QueryRow(ctx, `UPDATE gateway_mcp_scheduled_health SET lease_token=$2,lease_until=clock_timestamp()+make_interval(secs=>$3)
WHERE server_id=$1 AND (next_due_at IS NULL OR next_due_at<=clock_timestamp()) AND (lease_until IS NULL OR lease_until<=clock_timestamp()) RETURNING result`, serverID, token, lease.Seconds()).Scan(&prev)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrMCPHealthNotDue
	}
	return prev, err
}

// HoldsMCPScheduledLease reports whether this replica still holds the
// server's lease, before a check writes anything else.
func (s *Store) HoldsMCPScheduledLease(ctx context.Context, serverID, token string) bool {
	var held bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_mcp_scheduled_health WHERE server_id=$1 AND lease_token=$2 AND lease_until>clock_timestamp())`, serverID, token).Scan(&held)
	return err == nil && held
}

// FinishMCPScheduledHealth stores the result and the next due time, only
// while this replica still holds the lease: a check that outlived its lease
// writes nothing.
func (s *Store) FinishMCPScheduledHealth(ctx context.Context, serverID, token string, result json.RawMessage, next time.Duration) error {
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_mcp_scheduled_health SET result=$3,checked_at=clock_timestamp(),next_due_at=clock_timestamp()+make_interval(secs=>$4),lease_token=NULL,lease_until=NULL
WHERE server_id=$1 AND lease_token=$2 AND lease_until>clock_timestamp()`, serverID, token, result, next.Seconds())
	if err == nil && tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return err
}

// RecordMCPSnapshotSource is RecordMCPSnapshotFrom with an explicit source
// ("scheduled" for the background checks).
func (s *Store) RecordMCPSnapshotSource(ctx context.Context, id string, tools []MCPSnapshotTool, drift bool, source, requestID string) (int64, error) {
	return s.recordMCPSnapshot(ctx, id, tools, drift, source, requestID)
}
