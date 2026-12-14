package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
)

// migrateMCPApps (migration 448) lets the MCP execution trail record the two
// resource operations of MCP Apps, and an ingress session remember that its
// client declared the extension.
//
// The CHECK on operation is replaced by one that also accepts
// resources/list and resources/read. It is NOT VALID: every stored value
// already satisfies it (the old set is a subset), so nothing needs the scan
// of the trail a validated constraint would take under an exclusive lock;
// new rows are checked. The table's other CHECK keeps a tool name on
// tools/call only, which holds for the new operations as it is.
//
// The session column is a boolean with a constant default, which PostgreSQL
// adds in the catalog without rewriting the table; a session opened by the
// previous release reads as not having declared the extension, which is
// what it did.
func migrateMCPApps(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=448)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_mcp_executions DROP CONSTRAINT gateway_mcp_executions_operation_check;
ALTER TABLE gateway_mcp_executions ADD CONSTRAINT gateway_mcp_executions_operation_check CHECK(operation IN('tools/list','tools/call','resources/list','resources/read')) NOT VALID;
ALTER TABLE gateway_mcp_ingress_sessions ADD COLUMN apps BOOLEAN NOT NULL DEFAULT false;
INSERT INTO gateway_schema_migrations(version) VALUES(448)`)
	return e
}

// migrateMCPAppsOverride (migration 449) adds the runtime policy of
// mcp_execution.apps: one row, the whole policy, which the admin API and
// the console set and the configuration snapshot reads. A new, empty table:
// nothing the previous release wrote is read or rewritten.
func migrateMCPAppsOverride(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=449)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_mcp_apps_override(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=32768));
INSERT INTO gateway_schema_migrations(version) VALUES(449)`)
	return e
}

// mcpAppsOverride reads the runtime policy of mcp_execution.apps, nil
// while the YAML is in force.
func mcpAppsOverride(ctx context.Context, tx pgx.Tx) (*config.MCPAppsPolicy, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT body FROM gateway_mcp_apps_override WHERE id=1`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var value config.MCPAppsPolicy
	if json.Unmarshal(raw, &value) != nil || value.Validate() != nil {
		return nil, errors.New("invalid persisted mcp_execution.apps override")
	}
	return &value, nil
}

// SetMCPAppsPolicy stores (value) or removes (nil) the runtime policy of
// mcp_execution.apps under the global configuration CAS lock, with the
// actor's audit row, and returns the configuration version and whether
// anything changed. A write that leaves the stored policy as it is (the
// same policy again, or a revert with none stored) changes nothing:
// no version, no audit row, whatever version it read, so a retried write is
// recorded once.
func (s *Store) SetMCPAppsPolicy(ctx context.Context, value *config.MCPAppsPolicy, expected int64, requestID string) (int64, bool, error) {
	var body []byte
	if value != nil {
		if err := value.Validate(); err != nil {
			return 0, false, err
		}
		var err error
		if body, err = json.Marshal(value); err != nil {
			return 0, false, err
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, false, err
	}
	var stored []byte
	switch err = tx.QueryRow(ctx, `SELECT body FROM gateway_mcp_apps_override WHERE id=1`).Scan(&stored); {
	case errors.Is(err, pgx.ErrNoRows):
		stored = nil
	case err != nil:
		return 0, false, err
	}
	if same, err := sameMCPAppsPolicy(stored, value); err != nil || same {
		return version, false, err
	}
	if version != expected {
		return version, false, ErrConflict
	}
	action := "mcp_apps.set"
	if value == nil {
		action = "mcp_apps.revert"
		if _, err = tx.Exec(ctx, `DELETE FROM gateway_mcp_apps_override WHERE id=1`); err != nil {
			return 0, false, err
		}
	} else if _, err = tx.Exec(ctx, `INSERT INTO gateway_mcp_apps_override(id,body) VALUES(1,$1) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body`, body); err != nil {
		return 0, false, err
	}
	version++
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, false, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,'mcp_apps',$2,$3,$4)`, action, auditActor(ctx), requestID, version); err != nil {
		return 0, false, err
	}
	return version, true, tx.Commit(ctx)
}

// sameMCPAppsPolicy reports whether the stored row already holds value
// (nil: no row).
func sameMCPAppsPolicy(stored []byte, value *config.MCPAppsPolicy) (bool, error) {
	if stored == nil || value == nil {
		return stored == nil && value == nil, nil
	}
	var current config.MCPAppsPolicy
	if err := json.Unmarshal(stored, &current); err != nil {
		return false, err
	}
	a, _ := json.Marshal(current)
	b, _ := json.Marshal(value)
	return bytes.Equal(a, b), nil
}
