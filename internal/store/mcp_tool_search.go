package store

import "context"

// MCPApprovedTool is one approved tool of an active console-managed server,
// with the description recorded in the snapshot that was reviewed.
// Search reads it instead of calling the upstream: the text it ranks is the
// text an administrator saw when approving.
type MCPApprovedTool struct {
	ServerID       string
	ServerName     string
	Kind           string
	SnapshotID     int64
	Name           string
	SchemaSHA256   string
	AllowedTeamIDs []string
	Description    string
	// Quarantined: the server recorded drift and its latest snapshot no
	// longer carries this tool with the approved schema; a call answers 409.
	Quarantined bool
}

// ListMCPApprovedTools reads every approval of active servers in one
// statement. A description is taken only from the approved snapshot entry
// whose schema hash equals the approval, so a later drift snapshot never
// changes what search shows.
func (s *Store) ListMCPApprovedTools(ctx context.Context) ([]MCPApprovedTool, error) {
	rows, err := s.pool.Query(ctx, `SELECT s.id,s.name,s.kind,COALESCE(s.approved_snapshot,0),a.tool_name,a.schema_sha256,a.allowed_team_ids,
  COALESCE((SELECT t->>'description' FROM gateway_mcp_tool_snapshots sn CROSS JOIN LATERAL jsonb_array_elements(sn.tools) t
            WHERE sn.id=s.approved_snapshot AND sn.server_id=s.id AND t->>'name'=a.tool_name AND t->>'schema_sha256'=a.schema_sha256 LIMIT 1),''),
  s.drift_pending AND NOT EXISTS(SELECT 1 FROM gateway_mcp_tool_snapshots sn CROSS JOIN LATERAL jsonb_array_elements(sn.tools) t
            WHERE sn.id=(SELECT max(id) FROM gateway_mcp_tool_snapshots WHERE server_id=s.id) AND t->>'name'=a.tool_name
              AND t->>'schema_sha256'=a.schema_sha256 AND COALESCE((t->>'unsupported')::boolean,false)=false)
FROM gateway_mcp_managed_servers s JOIN gateway_mcp_tool_approvals a ON a.server_id=s.id
WHERE s.status='active' ORDER BY s.id,a.tool_name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MCPApprovedTool{}
	for rows.Next() {
		var t MCPApprovedTool
		if err := rows.Scan(&t.ServerID, &t.ServerName, &t.Kind, &t.SnapshotID, &t.Name, &t.SchemaSHA256, &t.AllowedTeamIDs, &t.Description, &t.Quarantined); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
