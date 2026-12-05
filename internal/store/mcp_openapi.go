package store

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// OpenAPI-generated API sources reuse the console-managed MCP
// lifecycle: a source is a managed server of kind openapi, each imported
// document is a snapshot whose tools are the generated operations, and
// per-tool approvals pin the hash of the whole mapping. The document itself
// is kept with each snapshot, so execution always runs the reviewed mapping
// of the approved snapshot, never a later import.

// MCPOpenAPISpec is the generated mapping and provenance of one snapshot.
type MCPOpenAPISpec struct {
	SnapshotID     int64           `json:"snapshot_id"`
	ServerID       string          `json:"server_id"`
	SpecSHA256     string          `json:"spec_sha256"`
	OpenAPIVersion string          `json:"openapi_version"`
	Title          string          `json:"title"`
	SpecVersion    string          `json:"spec_version"`
	BaseURL        string          `json:"base_url"`
	SecurityScheme string          `json:"security_scheme"`
	SecurityHeader string          `json:"security_header"`
	SecurityPrefix string          `json:"security_prefix"`
	Operations     json.RawMessage `json:"operations"`
	Diagnostics    json.RawMessage `json:"diagnostics"`
	CreatedAt      time.Time       `json:"created_at"`
}

// v142: the managed-server kind, the team_credential auth of generated
// sources, and the per-snapshot generated mapping.
func migrateMCPOpenAPISources(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=142)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_mcp_managed_servers ADD COLUMN kind TEXT NOT NULL DEFAULT 'mcp' CHECK(kind IN('mcp','openapi'));
ALTER TABLE gateway_mcp_managed_servers DROP CONSTRAINT IF EXISTS gateway_mcp_managed_servers_auth_check;
ALTER TABLE gateway_mcp_managed_servers ADD CONSTRAINT gateway_mcp_managed_servers_auth_check CHECK((kind='mcp' AND auth IN('none','per_user_oauth')) OR (kind='openapi' AND auth IN('none','team_credential')));
ALTER TABLE gateway_mcp_managed_servers DROP CONSTRAINT IF EXISTS gateway_mcp_managed_servers_source_check;
ALTER TABLE gateway_mcp_managed_servers ADD CONSTRAINT gateway_mcp_managed_servers_source_check CHECK(source IN('console','import','openapi'));
CREATE TABLE gateway_mcp_openapi_specs(snapshot_id BIGINT PRIMARY KEY REFERENCES gateway_mcp_tool_snapshots(id) ON DELETE CASCADE,server_id TEXT NOT NULL REFERENCES gateway_mcp_managed_servers(id) ON DELETE CASCADE,spec_sha256 TEXT NOT NULL CHECK(spec_sha256 ~ '^[0-9a-f]{64}$'),openapi_version TEXT NOT NULL,title TEXT NOT NULL,spec_version TEXT NOT NULL,base_url TEXT NOT NULL,security_scheme TEXT NOT NULL DEFAULT '',security_header TEXT NOT NULL DEFAULT '',security_prefix TEXT NOT NULL DEFAULT '',operations JSONB NOT NULL,diagnostics JSONB NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE INDEX gateway_mcp_openapi_specs_server_idx ON gateway_mcp_openapi_specs(server_id,snapshot_id DESC);
INSERT INTO gateway_schema_migrations(version) VALUES(142)`)
	return e
}

func insertOpenAPISnapshot(ctx context.Context, tx pgx.Tx, id string, spec MCPOpenAPISpec, tools []MCPSnapshotTool) (int64, error) {
	raw, err := json.Marshal(tools)
	if err != nil {
		return 0, err
	}
	var snapshotID int64
	// Provenance: an imported document names the previous snapshot.
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_mcp_tool_snapshots(server_id,tools,source,parent_id) VALUES($1,$2,'import',(SELECT max(id) FROM gateway_mcp_tool_snapshots WHERE server_id=$1)) RETURNING id`, id, raw).Scan(&snapshotID); err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO gateway_mcp_openapi_specs(snapshot_id,server_id,spec_sha256,openapi_version,title,spec_version,base_url,security_scheme,security_header,security_prefix,operations,diagnostics) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		snapshotID, id, spec.SpecSHA256, spec.OpenAPIVersion, spec.Title, spec.SpecVersion, spec.BaseURL, spec.SecurityScheme, spec.SecurityHeader, spec.SecurityPrefix, []byte(spec.Operations), []byte(spec.Diagnostics))
	return snapshotID, err
}

// CreateMCPOpenAPISource stores a new source as a draft with its first
// generated snapshot; nothing is callable before an approval.
func (s *Store) CreateMCPOpenAPISource(ctx context.Context, m MCPManagedServer, spec MCPOpenAPISpec, tools []MCPSnapshotTool, requestID string) (MCPManagedServer, int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return m, 0, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_mcp_managed_servers(id,name,endpoint_url,auth,status,source,submitted_by,kind) VALUES($1,$2,$3,$4,'draft','openapi',$5,'openapi')`, m.ID, m.Name, spec.BaseURL, m.Auth, m.SubmittedBy); err != nil {
		return m, 0, duplicate(err)
	}
	snapshotID, err := insertOpenAPISnapshot(ctx, tx, m.ID, spec, tools)
	if err != nil {
		return m, 0, err
	}
	if err = managedAudit(ctx, tx, "openapi_create", m.ID, m.SubmittedBy, requestID); err != nil {
		return m, 0, err
	}
	if err = tx.Commit(ctx); err != nil {
		return m, 0, err
	}
	out, err := s.GetMCPManaged(ctx, m.ID)
	return out, snapshotID, err
}

// UpdateMCPOpenAPISource records a new document as a new snapshot. The
// approved snapshot keeps running until a reviewer approves the new one;
// changing the credential mode returns the source to draft without
// approvals, because what is sent changes.
func (s *Store) UpdateMCPOpenAPISource(ctx context.Context, id, name, auth string, version int64, spec MCPOpenAPISpec, tools []MCPSnapshotTool, actor, requestID string) (MCPManagedServer, int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return MCPManagedServer{}, 0, err
	}
	defer tx.Rollback(ctx)
	cur, err := scanManaged(tx.QueryRow(ctx, `SELECT `+managedColumns+` FROM gateway_mcp_managed_servers WHERE id=$1 FOR UPDATE`, id))
	if err != nil {
		return cur, 0, err
	}
	if cur.Kind != "openapi" || cur.Status == "disabled" {
		return cur, 0, ErrMCPManagedState
	}
	if cur.Version != version {
		return cur, 0, ErrConflict
	}
	// What a credential is sent to: a new auth mode, origin or credential
	// header returns the source to draft, drops its approvals and erases the
	// teams' stored credentials, which were given for the old target.
	var header, prefix string
	if err = tx.QueryRow(ctx, `SELECT security_header,security_prefix FROM gateway_mcp_openapi_specs WHERE server_id=$1 ORDER BY snapshot_id DESC LIMIT 1`, id).Scan(&header, &prefix); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return cur, 0, err
	}
	reset := cur.Auth != auth || originOf(cur.EndpointURL) != originOf(spec.BaseURL) || header != spec.SecurityHeader || prefix != spec.SecurityPrefix
	if reset {
		if _, err = tx.Exec(ctx, `DELETE FROM gateway_mcp_team_credentials WHERE server_id=$1`, id); err != nil {
			return cur, 0, err
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_mcp_managed_servers SET name=$2,endpoint_url=$3,auth=$4,version=version+1,
		status=CASE WHEN $5 THEN 'draft' ELSE status END,approved_snapshot=CASE WHEN $5 THEN NULL ELSE approved_snapshot END WHERE id=$1`, id, name, spec.BaseURL, auth, reset); err != nil {
		return cur, 0, err
	}
	if reset {
		if err = s.recordGrantLoss(ctx, tx, cur, "reset", actor, requestID); err != nil {
			return cur, 0, err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM gateway_mcp_tool_approvals WHERE server_id=$1`, id); err != nil {
			return cur, 0, err
		}
	}
	snapshotID, err := insertOpenAPISnapshot(ctx, tx, id, spec, tools)
	if err != nil {
		return cur, 0, err
	}
	if err = managedAudit(ctx, tx, "openapi_update", id, actor, requestID); err != nil {
		return cur, 0, err
	}
	if err = tx.Commit(ctx); err != nil {
		return cur, 0, err
	}
	out, err := s.GetMCPManaged(ctx, id)
	return out, snapshotID, err
}

func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

// GetMCPOpenAPISpec reads the generated mapping of one snapshot.
func (s *Store) GetMCPOpenAPISpec(ctx context.Context, id string, snapshotID int64) (MCPOpenAPISpec, error) {
	var spec MCPOpenAPISpec
	var ops, diags []byte
	err := s.pool.QueryRow(ctx, `SELECT snapshot_id,server_id,spec_sha256,openapi_version,title,spec_version,base_url,security_scheme,security_header,security_prefix,operations,diagnostics,created_at FROM gateway_mcp_openapi_specs WHERE server_id=$1 AND snapshot_id=$2`, id, snapshotID).
		Scan(&spec.SnapshotID, &spec.ServerID, &spec.SpecSHA256, &spec.OpenAPIVersion, &spec.Title, &spec.SpecVersion, &spec.BaseURL, &spec.SecurityScheme, &spec.SecurityHeader, &spec.SecurityPrefix, &ops, &diags, &spec.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return spec, ErrIdentityNotFound
	}
	spec.Operations, spec.Diagnostics = ops, diags
	return spec, err
}
