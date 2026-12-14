package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
)

// migrateManagementMCP (migration 450) prepares the gateway's own MCP tools
// (management_mcp):
//
//   - the MCP execution trail records their server kind, gateway. The CHECK
//     on server_kind is replaced by one that also accepts it. It is NOT
//     VALID: every stored value already satisfies it (the old set is a
//     subset), so nothing needs the scan of the trail a validated
//     constraint would take under an exclusive lock; new rows are checked.
//   - gateway_policy_overrides holds the runtime policy of a settings block
//     by name, one row each, which the admin API and the console set and
//     the configuration snapshot reads. Its first name is management_mcp; a
//     later block adds its name to the CHECK. A new, empty table: nothing
//     the previous release wrote is read or rewritten.
func migrateManagementMCP(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=450)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_mcp_executions DROP CONSTRAINT gateway_mcp_executions_server_kind_check;
ALTER TABLE gateway_mcp_executions ADD CONSTRAINT gateway_mcp_executions_server_kind_check CHECK(server_kind IN('boot','managed','openapi','gateway')) NOT VALID;
CREATE TABLE gateway_policy_overrides(name TEXT PRIMARY KEY CHECK(name IN('management_mcp')),body JSONB NOT NULL CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=32768));
INSERT INTO gateway_schema_migrations(version) VALUES(450)`)
	return e
}

// policyOverride reads the runtime policy stored under name into a value
// of type T, nil while the YAML is in force. normalize brings a body an
// earlier release wrote to this release's form and validates it; a body
// that still does not decode or validate is an error: the snapshot is not
// applied half-read.
func policyOverride[T any](ctx context.Context, tx pgx.Tx, name string, normalize func(*T) error) (*T, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT body FROM gateway_policy_overrides WHERE name=$1`, name).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var value T
	if json.Unmarshal(raw, &value) != nil || normalize(&value) != nil {
		return nil, fmt.Errorf("invalid persisted %s override", name)
	}
	return &value, nil
}

// setPolicyOverride stores (value) or removes (nil) the runtime policy of
// a settings block under the global configuration CAS lock, with the
// actor's audit row (<name>.set or <name>.revert), and returns the
// configuration version and whether anything changed. A write that leaves
// the stored policy as it is (the same policy again, or a revert with none
// stored) changes nothing: no version, no audit row, whatever version it
// read, so a retried write is recorded once.
func setPolicyOverride[T any](ctx context.Context, s *Store, name string, value *T, validate func(T) error, expected int64, requestID string) (int64, bool, error) {
	return setPolicyOverrideThen(ctx, s, name, value, validate, expected, requestID, nil)
}

// setPolicyOverrideThen is setPolicyOverride with then, when not nil, run
// in the same transaction after a change is written: what the new policy
// must change in stored data commits with it, or nothing does.
func setPolicyOverrideThen[T any](ctx context.Context, s *Store, name string, value *T, validate func(T) error, expected int64, requestID string, then func(pgx.Tx) error) (int64, bool, error) {
	var body []byte
	if value != nil {
		if err := validate(*value); err != nil {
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
	switch err = tx.QueryRow(ctx, `SELECT body FROM gateway_policy_overrides WHERE name=$1`, name).Scan(&stored); {
	case errors.Is(err, pgx.ErrNoRows):
		stored = nil
	case err != nil:
		return 0, false, err
	}
	if same, err := samePolicy[T](stored, body); err != nil || same {
		return version, false, err
	}
	if version != expected {
		return version, false, ErrConflict
	}
	action := name + ".set"
	if value == nil {
		action = name + ".revert"
		if _, err = tx.Exec(ctx, `DELETE FROM gateway_policy_overrides WHERE name=$1`, name); err != nil {
			return 0, false, err
		}
	} else if _, err = tx.Exec(ctx, `INSERT INTO gateway_policy_overrides(name,body) VALUES($1,$2) ON CONFLICT(name) DO UPDATE SET body=EXCLUDED.body`, name, body); err != nil {
		return 0, false, err
	}
	version++
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, false, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,$2,$3,$4,$5)`, action, name, auditActor(ctx), requestID, version); err != nil {
		return 0, false, err
	}
	if then != nil {
		if err = then(tx); err != nil {
			return 0, false, err
		}
	}
	return version, true, tx.Commit(ctx)
}

// samePolicy reports whether the stored row already holds body (nil: no
// row on either side), comparing the decoded values so the stored JSONB's
// key order does not count.
func samePolicy[T any](stored, body []byte) (bool, error) {
	if stored == nil || body == nil {
		return stored == nil && body == nil, nil
	}
	var current T
	if err := json.Unmarshal(stored, &current); err != nil {
		return false, err
	}
	a, err := json.Marshal(current)
	if err != nil {
		return false, err
	}
	return bytes.Equal(a, body), nil
}

// managementMCPOverride reads the runtime policy of management_mcp. A tool
// name a later release no longer has leaves the allowlist, rather than the
// whole snapshot failing on it.
func managementMCPOverride(ctx context.Context, tx pgx.Tx) (*config.ManagementMCPPolicy, error) {
	return policyOverride(ctx, tx, "management_mcp", func(p *config.ManagementMCPPolicy) error {
		p.Tools = config.KnownManagementMCPTools(p.Tools)
		return p.Validate()
	})
}

// SetManagementMCPPolicy stores (value) or removes (nil) the runtime policy
// of management_mcp; see setPolicyOverride.
func (s *Store) SetManagementMCPPolicy(ctx context.Context, value *config.ManagementMCPPolicy, expected int64, requestID string) (int64, bool, error) {
	return setPolicyOverride(ctx, s, "management_mcp", value, config.ManagementMCPPolicy.Validate, expected, requestID)
}
