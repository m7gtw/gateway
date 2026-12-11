package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Discovery history of boot (YAML) MCP servers
// (mcp_boot_discovery_history). Health checks, manual or scheduled, append a
// snapshot of what the server listed when it differs from the latest one.
// Snapshots are read-only evidence: trust and grants stay in YAML, nothing
// here is approved. Tool descriptions are upstream text and are kept only as
// a hash, so a changed description is still visible in a diff.

// MCPBootSnapshotLimit bounds the history kept per server.
const MCPBootSnapshotLimit = 200

// v190: the boot snapshot history.
func migrateMCPBootSnapshots(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=190)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_mcp_boot_snapshots(
 id BIGSERIAL PRIMARY KEY,
 server_id TEXT NOT NULL CHECK(char_length(server_id) BETWEEN 1 AND 128),
 endpoint_url TEXT NOT NULL CHECK(char_length(endpoint_url) BETWEEN 1 AND 2048),
 captured_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 tools JSONB NOT NULL CHECK(jsonb_typeof(tools)='array'),
 source TEXT NOT NULL CHECK(source IN('test','scheduled')),
 parent_id BIGINT,
 request_id TEXT NOT NULL DEFAULT '' CHECK(char_length(request_id)<=128),
 protocol_version TEXT NOT NULL DEFAULT '' CHECK(protocol_version IN('','2025-11-25','2026-07-28')));
CREATE INDEX gateway_mcp_boot_snapshots_server_idx ON gateway_mcp_boot_snapshots(server_id,id DESC);
INSERT INTO gateway_schema_migrations(version) VALUES(190)`)
	return err
}

// MCPBootSnapshotSummary is one entry of a boot server's history.
type MCPBootSnapshotSummary struct {
	ID              int64     `json:"id"`
	CapturedAt      time.Time `json:"captured_at"`
	Source          string    `json:"source"`
	ParentID        *int64    `json:"parent_id,omitempty"`
	RequestID       string    `json:"request_id,omitempty"`
	EndpointURL     string    `json:"endpoint_url"`
	ProtocolVersion string    `json:"protocol_version,omitempty"`
	Tools           int       `json:"tools"`
	Unsupported     int       `json:"unsupported"`
}

// RecordMCPBootSnapshot appends a snapshot unless it equals the latest one of
// the same server and endpoint, and keeps at most MCPBootSnapshotLimit per
// server. It returns the latest snapshot ID and whether it is new.
func (s *Store) RecordMCPBootSnapshot(ctx context.Context, serverID, endpoint string, tools []MCPSnapshotTool, source, protocol, requestID string) (int64, bool, error) {
	clean := make([]MCPSnapshotTool, len(tools))
	for i, t := range tools {
		clean[i] = MCPSnapshotTool{Name: t.Name, SchemaSHA256: t.SchemaSHA256, Unsupported: t.Unsupported, DescriptionSHA256: t.DescriptionSHA256, Findings: t.Findings}
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return 0, false, err
	}
	if len(requestID) > 128 {
		requestID = ""
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)
	// Serialize writers of one server so two replicas never append twice.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('gateway_mcp_boot_snapshots:'||$1,0))`, serverID); err != nil {
		return 0, false, err
	}
	var latestID int64
	var latest []byte
	var latestEndpoint string
	err = tx.QueryRow(ctx, `SELECT id,tools,endpoint_url FROM gateway_mcp_boot_snapshots WHERE server_id=$1 ORDER BY id DESC LIMIT 1`, serverID).Scan(&latestID, &latest, &latestEndpoint)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, err
	}
	if err == nil && latestEndpoint == endpoint && jsonEqual(latest, raw) {
		return latestID, false, tx.Commit(ctx)
	}
	var parent any
	if latestID > 0 {
		parent = latestID
	}
	var id int64
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_mcp_boot_snapshots(server_id,endpoint_url,tools,source,parent_id,request_id,protocol_version) VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING id`, serverID, endpoint, raw, source, parent, requestID, protocol).Scan(&id); err != nil {
		return 0, false, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_mcp_boot_snapshots WHERE server_id=$1 AND id NOT IN (SELECT id FROM gateway_mcp_boot_snapshots WHERE server_id=$1 ORDER BY id DESC LIMIT $2)`, serverID, MCPBootSnapshotLimit); err != nil {
		return 0, false, err
	}
	return id, true, tx.Commit(ctx)
}

// ListMCPBootSnapshots pages a boot server's snapshots newest first.
func (s *Store) ListMCPBootSnapshots(ctx context.Context, serverID string, beforeID int64, limit int) ([]MCPBootSnapshotSummary, error) {
	if limit < 1 || limit > 100 {
		limit = 20
	}
	rows, err := s.pool.Query(ctx, `SELECT id,captured_at,source,parent_id,request_id,endpoint_url,protocol_version,tools FROM gateway_mcp_boot_snapshots WHERE server_id=$1 AND ($2::bigint=0 OR id<$2::bigint) ORDER BY id DESC LIMIT $3`, serverID, beforeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MCPBootSnapshotSummary{}
	for rows.Next() {
		var m MCPBootSnapshotSummary
		var raw []byte
		if err := rows.Scan(&m.ID, &m.CapturedAt, &m.Source, &m.ParentID, &m.RequestID, &m.EndpointURL, &m.ProtocolVersion, &raw); err != nil {
			return nil, err
		}
		var tools []MCPSnapshotTool
		if err := json.Unmarshal(raw, &tools); err != nil {
			return nil, err
		}
		for _, t := range tools {
			if t.Unsupported {
				m.Unsupported++
			} else {
				m.Tools++
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetMCPBootSnapshot reads one snapshot of one boot server; id 0 is the
// latest. Parent is the previous snapshot's ID, 0 for the first.
func (s *Store) GetMCPBootSnapshot(ctx context.Context, serverID string, id int64) (MCPToolSnapshot, int64, error) {
	var snap MCPToolSnapshot
	var raw []byte
	var parent *int64
	err := s.pool.QueryRow(ctx, `SELECT id,captured_at,tools,parent_id FROM gateway_mcp_boot_snapshots WHERE server_id=$1 AND ($2::bigint=0 OR id=$2::bigint) ORDER BY id DESC LIMIT 1`, serverID, id).Scan(&snap.ID, &snap.CapturedAt, &raw, &parent)
	if errors.Is(err, pgx.ErrNoRows) {
		return snap, 0, ErrIdentityNotFound
	}
	if err != nil {
		return snap, 0, err
	}
	p := int64(0)
	if parent != nil {
		p = *parent
	}
	return snap, p, json.Unmarshal(raw, &snap.Tools)
}
