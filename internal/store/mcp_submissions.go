package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Delegated MCP submissions (mcp_submissions). A team
// administrator proposes a remote MCP server for one administered team; it
// enters the existing review queue as pending_review and becomes executable
// only through the global reviewer's test and per-tool approval. A
// submission never carries network trust, credentials or grants.

// MCPSubmission is the submitting team's view of its server: no grants of
// other teams, no reviewer-only detail.
type MCPSubmission struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	EndpointURL   string `json:"endpoint_url"`
	Status        string `json:"status"`
	SubmittedTeam string `json:"submitted_team"`
	SubmittedBy   string `json:"submitted_by"`
	// SubmissionNotes are the submitter's; ReviewNotes only the reviewer's.
	SubmissionNotes string     `json:"submission_notes,omitempty"`
	ReviewNotes     string     `json:"review_notes,omitempty"`
	ReviewedAt      *time.Time `json:"reviewed_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	Version         int64      `json:"version"`
	// TeamTools are the approved tools granted to the submitting team.
	TeamTools []string `json:"team_tools"`
}

// v153: the submitting team of a managed server and the submission source.
func migrateMCPSubmissions(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=153)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_mcp_managed_servers ADD COLUMN submitted_team TEXT CHECK(submitted_team IS NULL OR char_length(submitted_team) BETWEEN 1 AND 128);
ALTER TABLE gateway_mcp_managed_servers ADD COLUMN submission_notes TEXT NOT NULL DEFAULT '' CHECK(char_length(submission_notes)<=500);
ALTER TABLE gateway_mcp_ingress_sessions DROP CONSTRAINT IF EXISTS gateway_mcp_ingress_sessions_termination_reason_check;
ALTER TABLE gateway_mcp_ingress_sessions ADD CONSTRAINT gateway_mcp_ingress_sessions_termination_reason_check CHECK(termination_reason IN('','client','expired','administrator','owner','team_administrator'));
ALTER TABLE gateway_mcp_managed_servers DROP CONSTRAINT IF EXISTS gateway_mcp_managed_servers_source_check;
ALTER TABLE gateway_mcp_managed_servers ADD CONSTRAINT gateway_mcp_managed_servers_source_check CHECK(source IN('console','import','openapi','submission'));
ALTER TABLE gateway_mcp_managed_servers ADD CONSTRAINT gateway_mcp_managed_servers_submission_check CHECK((source='submission')=(submitted_team IS NOT NULL)) NOT VALID;
CREATE INDEX gateway_mcp_managed_servers_team_idx ON gateway_mcp_managed_servers(submitted_team) WHERE submitted_team IS NOT NULL;
INSERT INTO gateway_schema_migrations(version) VALUES(153)`)
	return err
}

// SubmitMCPServer stores a team's proposal as pending_review. The team must
// be active; the ID must be free.
func (s *Store) SubmitMCPServer(ctx context.Context, id, name, endpoint, team, actor, notes, requestID string) (MCPSubmission, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return MCPSubmission{}, err
	}
	defer tx.Rollback(ctx)
	var active bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL)`, team).Scan(&active); err != nil {
		return MCPSubmission{}, err
	}
	if !active {
		return MCPSubmission{}, ErrMCPUnknownTeam
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_mcp_managed_servers(id,name,endpoint_url,auth,status,source,submitted_by,submitted_team,submission_notes) VALUES($1,$2,$3,'none','pending_review','submission',$4,$5,$6)`, id, name, endpoint, actor, team, notes); err != nil {
		return MCPSubmission{}, duplicate(err)
	}
	if err = managedAudit(ctx, tx, "submit", id, actor, requestID); err != nil {
		return MCPSubmission{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return MCPSubmission{}, err
	}
	items, err := s.ListMCPSubmissions(ctx, []string{team})
	for _, m := range items {
		if m.ID == id {
			return m, err
		}
	}
	return MCPSubmission{}, ErrIdentityNotFound
}

// ListMCPSubmissions lists submissions of the given teams (nil: all).
func (s *Store) ListMCPSubmissions(ctx context.Context, teams []string) ([]MCPSubmission, error) {
	rows, err := s.pool.Query(ctx, `SELECT s.id,s.name,s.endpoint_url,s.status,s.submitted_team,s.submitted_by,s.submission_notes,COALESCE(s.review_notes,''),s.reviewed_at,s.created_at,s.version,
  COALESCE((SELECT array_agg(a.tool_name ORDER BY a.tool_name) FROM gateway_mcp_tool_approvals a WHERE a.server_id=s.id AND s.status='active' AND s.submitted_team=ANY(a.allowed_team_ids)),'{}')
FROM gateway_mcp_managed_servers s WHERE s.source='submission' AND ($1::text[] IS NULL OR s.submitted_team=ANY($1)) ORDER BY s.created_at DESC,s.id`, teams)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MCPSubmission{}
	for rows.Next() {
		var m MCPSubmission
		if err := rows.Scan(&m.ID, &m.Name, &m.EndpointURL, &m.Status, &m.SubmittedTeam, &m.SubmittedBy, &m.SubmissionNotes, &m.ReviewNotes, &m.ReviewedAt, &m.CreatedAt, &m.Version, &m.TeamTools); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// WithdrawMCPSubmission deletes a team's own submission while it is not
// active; teams limits it to administered teams.
func (s *Store) WithdrawMCPSubmission(ctx context.Context, id string, teams []string, version int64, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	cur, err := scanManaged(tx.QueryRow(ctx, `SELECT `+managedColumns+` FROM gateway_mcp_managed_servers WHERE id=$1 AND source='submission' FOR UPDATE`, id))
	status, team, current := cur.Status, cur.SubmittedTeam, cur.Version
	if err != nil {
		return err
	}
	allowed := teams == nil
	for _, t := range teams {
		allowed = allowed || t == team
	}
	if !allowed {
		return ErrIdentityNotFound
	}
	if current != version {
		return ErrConflict
	}
	// Only a proposal the reviewer has not taken further is withdrawn: an
	// active or disabled server stays with its reviewer.
	if status != "pending_review" && status != "rejected" && status != "draft" {
		return ErrMCPManagedState
	}
	if err = s.recordGrantLoss(ctx, tx, cur, "delete", actor, requestID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_mcp_managed_servers WHERE id=$1`, id); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_mcp_team_credentials WHERE server_id=$1`, id); err != nil {
		return err
	}
	if err = managedAudit(ctx, tx, "withdraw", id, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// TerminateMCPIngressSessionAudited ends a session by public ID with an
// audit row in the same statement; teams limits it (nil: any team).
func (s *Store) TerminateMCPIngressSessionAudited(ctx context.Context, id string, teams []string, actor, reason, requestID string) (MCPIngressSession, error) {
	return scanMCPSession(s.pool.QueryRow(ctx, `WITH ended AS (
 UPDATE gateway_mcp_ingress_sessions SET terminated_at=clock_timestamp(),terminated_by=$2,termination_reason=$3
 WHERE id=$1 AND terminated_at IS NULL AND expires_at>clock_timestamp() AND ($4::text[] IS NULL OR team_id=ANY($4)) RETURNING `+mcpSessionColumns+`),
audit AS (INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) SELECT 'mcp_session.terminate',id,$2,$5 FROM ended)
SELECT `+mcpSessionColumns+` FROM ended`, id, actor, reason, teams, requestID))
}
