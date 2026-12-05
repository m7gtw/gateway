package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// How a recorded per-user OAuth client was obtained. A pre-registered
// client comes from the YAML on every resolution and is never recorded.
const (
	MCPClientRegistered       = "registered"
	MCPClientMetadataDocument = "metadata_document"
)

// migrateMCPOAuthClientKind (425) records how each MCP OAuth client was
// obtained, so a registered client is never taken for the gateway's own
// metadata document client because of the shape of its ID. Every row
// written before this step came from RFC 7591 registration, the only
// kind the previous release recorded.
func migrateMCPOAuthClientKind(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=425)`).Scan(&exists); e != nil || exists {
		return e
	}
	// migration-guard:data-rewrite gateway_mcp_oauth_clients holds one row per MCP server and authorization server, bounded by the configured servers
	// migration-guard:table-scan the CHECK scans that same small table once, a few hundred rows at most
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_mcp_oauth_clients ADD COLUMN IF NOT EXISTS obtained TEXT CHECK(obtained IN('registered','metadata_document'));
UPDATE gateway_mcp_oauth_clients SET obtained='registered' WHERE obtained IS NULL;
INSERT INTO gateway_schema_migrations(version) VALUES(425)`)
	return e
}
