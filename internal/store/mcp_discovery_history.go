package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// MCP discovery and grant history (mcp_discovery_history). The
// append-only snapshots of a managed server gain their provenance (what
// recorded them, from which parent, in which request); every approval is an
// immutable numbered grant revision with the grants before and after and
// the snapshot it was reviewed against.

// ErrMCPReviewBase is an approval whose reviewed base snapshot is no longer
// the approved one: the reviewer saw a different diff.
var ErrMCPReviewBase = errors.New("the reviewed base snapshot is no longer the approved snapshot")

// v151: provenance columns on snapshots (older rows read as legacy) and the
// grant revision history, which outlives the server it describes.
func migrateMCPDiscoveryHistory(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=151)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_mcp_tool_snapshots ADD COLUMN source TEXT NOT NULL DEFAULT 'legacy' CHECK(source IN('legacy','test','drift','import'));
ALTER TABLE gateway_mcp_tool_snapshots ADD COLUMN parent_id BIGINT;
ALTER TABLE gateway_mcp_tool_snapshots ADD COLUMN request_id TEXT NOT NULL DEFAULT '' CHECK(char_length(request_id)<=128);
CREATE TABLE gateway_mcp_grant_revisions(
 server_id TEXT NOT NULL CHECK(char_length(server_id) BETWEEN 1 AND 128),
 revision INTEGER NOT NULL CHECK(revision>=1),
 reason TEXT NOT NULL DEFAULT 'approve' CHECK(reason IN('approve','reset','delete')),
 server_created_at TIMESTAMPTZ,
 snapshot_id BIGINT,
 base_snapshot_id BIGINT,
 approvals JSONB NOT NULL,
 previous JSONB NOT NULL,
 actor TEXT NOT NULL,
 notes TEXT NOT NULL DEFAULT '' CHECK(char_length(notes)<=500),
 request_id TEXT NOT NULL DEFAULT '' CHECK(char_length(request_id)<=128),
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 CHECK((reason='approve')=(snapshot_id IS NOT NULL)),
 PRIMARY KEY(server_id,revision));
INSERT INTO gateway_schema_migrations(version) VALUES(151)`)
	return err
}

// MCPSnapshotSummary is one entry of a server's discovery history.
type MCPSnapshotSummary struct {
	ID          int64     `json:"id"`
	CapturedAt  time.Time `json:"captured_at"`
	Source      string    `json:"source"`
	ParentID    *int64    `json:"parent_id,omitempty"`
	RequestID   string    `json:"request_id,omitempty"`
	Tools       int       `json:"tools"`
	Unsupported int       `json:"unsupported"`
	Approved    bool      `json:"approved"`
}

// ListMCPSnapshots pages a managed server's snapshots newest first.
func (s *Store) ListMCPSnapshots(ctx context.Context, serverID string, beforeID int64, limit int) ([]MCPSnapshotSummary, error) {
	if limit < 1 || limit > 100 {
		limit = 20
	}
	var approved *int64
	if err := s.pool.QueryRow(ctx, `SELECT approved_snapshot FROM gateway_mcp_managed_servers WHERE id=$1`, serverID).Scan(&approved); errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrIdentityNotFound
	} else if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT id,captured_at,source,parent_id,request_id,tools FROM gateway_mcp_tool_snapshots WHERE server_id=$1 AND ($2::bigint=0 OR id<$2::bigint) ORDER BY id DESC LIMIT $3`, serverID, beforeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MCPSnapshotSummary{}
	for rows.Next() {
		var m MCPSnapshotSummary
		var raw []byte
		if err := rows.Scan(&m.ID, &m.CapturedAt, &m.Source, &m.ParentID, &m.RequestID, &raw); err != nil {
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
		m.Approved = approved != nil && *approved == m.ID
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetMCPSnapshot reads one snapshot of one server.
func (s *Store) GetMCPSnapshot(ctx context.Context, serverID string, id int64) (MCPToolSnapshot, error) {
	var snap MCPToolSnapshot
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT id,captured_at,tools FROM gateway_mcp_tool_snapshots WHERE server_id=$1 AND id=$2`, serverID, id).Scan(&snap.ID, &snap.CapturedAt, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return snap, ErrIdentityNotFound
	}
	if err != nil {
		return snap, err
	}
	return snap, json.Unmarshal(raw, &snap.Tools)
}

// MCPSnapshotChange is one tool that differs between two snapshots.
type MCPSnapshotChange struct {
	Name   string `json:"name"`
	Change string `json:"change"`
	// Before/After are the schema hashes; Unsupported flags follow them.
	BeforeSchema       string `json:"before_schema_sha256,omitempty"`
	AfterSchema        string `json:"after_schema_sha256,omitempty"`
	BeforeUnsupported  bool   `json:"before_unsupported,omitempty"`
	AfterUnsupported   bool   `json:"after_unsupported,omitempty"`
	DescriptionChanged bool   `json:"description_changed,omitempty"`
	// Findings are the scan's findings on the tool as it is after.
	Findings []string `json:"findings,omitempty"`
}

// DiffMCPSnapshots lists added, removed, schema_changed, support_changed,
// description_changed and findings_changed tools from before to after,
// sorted by name. findings_changed is a tool whose stored fields are equal
// and whose scan findings are not: text past what a snapshot keeps changed,
// or the scan was turned on or off between the two.
func DiffMCPSnapshots(before, after []MCPSnapshotTool) ([]MCPSnapshotChange, int) {
	old := map[string]MCPSnapshotTool{}
	for _, t := range before {
		old[t.Name] = t
	}
	changes := []MCPSnapshotChange{}
	unchanged := 0
	seen := map[string]bool{}
	for _, t := range after {
		seen[t.Name] = true
		prev, ok := old[t.Name]
		c := MCPSnapshotChange{Name: t.Name, AfterSchema: t.SchemaSHA256, AfterUnsupported: t.Unsupported, Findings: t.Findings}
		switch {
		case !ok:
			c.Change = "added"
		case prev.SchemaSHA256 != t.SchemaSHA256:
			c.Change = "schema_changed"
		case prev.Unsupported != t.Unsupported:
			c.Change = "support_changed"
		case prev.Description != t.Description || prev.DescriptionSHA256 != t.DescriptionSHA256:
			c.Change = "description_changed"
		case !slices.Equal(prev.Findings, t.Findings):
			c.Change = "findings_changed"
		default:
			unchanged++
			continue
		}
		if ok {
			c.BeforeSchema, c.BeforeUnsupported = prev.SchemaSHA256, prev.Unsupported
			c.DescriptionChanged = prev.Description != t.Description
		}
		changes = append(changes, c)
	}
	for _, t := range before {
		if !seen[t.Name] {
			changes = append(changes, MCPSnapshotChange{Name: t.Name, Change: "removed", BeforeSchema: t.SchemaSHA256, BeforeUnsupported: t.Unsupported})
		}
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Name < changes[j].Name })
	return changes, unchanged
}

// MCPGrantRevision is one immutable approval of a managed server.
type MCPGrantRevision struct {
	ServerID string `json:"server_id"`
	Revision int    `json:"revision"`
	// Reason is approve, reset (an endpoint or auth change dropped every
	// approval) or delete; ServerCreatedAt tells incarnations of a reused ID
	// apart.
	Reason          string            `json:"reason"`
	ServerCreatedAt *time.Time        `json:"server_created_at,omitempty"`
	SnapshotID      *int64            `json:"snapshot_id,omitempty"`
	BaseSnapshotID  *int64            `json:"base_snapshot_id,omitempty"`
	Approvals       []MCPToolApproval `json:"approvals"`
	Previous        []MCPToolApproval `json:"previous"`
	Actor           string            `json:"actor"`
	Notes           string            `json:"notes,omitempty"`
	RequestID       string            `json:"request_id,omitempty"`
	CreatedAt       time.Time         `json:"created_at"`
}

// ListMCPGrantRevisions pages a server's grant history newest first. It
// stays readable after the server is deleted.
func (s *Store) ListMCPGrantRevisions(ctx context.Context, serverID string, limit int) ([]MCPGrantRevision, error) {
	if limit < 1 || limit > 100 {
		limit = 20
	}
	rows, err := s.pool.Query(ctx, `SELECT server_id,revision,reason,server_created_at,snapshot_id,base_snapshot_id,approvals,previous,actor,notes,request_id,created_at FROM gateway_mcp_grant_revisions WHERE server_id=$1 ORDER BY revision DESC LIMIT $2`, serverID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MCPGrantRevision{}
	for rows.Next() {
		var g MCPGrantRevision
		var approvals, previous []byte
		if err := rows.Scan(&g.ServerID, &g.Revision, &g.Reason, &g.ServerCreatedAt, &g.SnapshotID, &g.BaseSnapshotID, &approvals, &previous, &g.Actor, &g.Notes, &g.RequestID, &g.CreatedAt); err != nil {
			return nil, err
		}
		if json.Unmarshal(approvals, &g.Approvals) != nil || json.Unmarshal(previous, &g.Previous) != nil {
			return nil, errors.New("grant revision is not valid JSON")
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// MCPApprovalReview carries the explicit review of an approval: the base
// snapshot the reviewer compared against, and whether to record a revision.
type MCPApprovalReview struct {
	// Required refuses an approval of a previously approved server without
	// a base equal to its current approved snapshot.
	Required bool
	Base     *int64
	// Record appends the grant revision in the approval transaction.
	Record bool
}

func checkApprovalReview(cur MCPManagedServer, review MCPApprovalReview) error {
	if !review.Required || cur.ApprovedSnapshot == nil {
		if review.Base != nil && (cur.ApprovedSnapshot == nil || *review.Base != *cur.ApprovedSnapshot) {
			return ErrMCPReviewBase
		}
		return nil
	}
	if review.Base == nil || *review.Base != *cur.ApprovedSnapshot {
		return ErrMCPReviewBase
	}
	return nil
}

// recordGrantLoss appends a reset or delete revision when approvals are
// dropped outside an approval, but only continuing an existing history: a
// server never reviewed under mcp_discovery_history gains no rows.
func (s *Store) recordGrantLoss(ctx context.Context, tx pgx.Tx, cur MCPManagedServer, reason, actor, requestID string) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_mcp_grant_revisions WHERE server_id=$1)`, cur.ID).Scan(&exists); err != nil || !exists {
		return err
	}
	if err := s.loadManagedDetails(ctx, tx, &cur); err != nil {
		return err
	}
	before, _ := json.Marshal(cur.Approvals)
	_, err := tx.Exec(ctx, `INSERT INTO gateway_mcp_grant_revisions(server_id,revision,reason,server_created_at,snapshot_id,base_snapshot_id,approvals,previous,actor,request_id)
SELECT $1,COALESCE(MAX(revision),0)+1,$2,$3,NULL,$4,'[]',$5,$6,$7 FROM gateway_mcp_grant_revisions WHERE server_id=$1`, cur.ID, reason, cur.CreatedAt, cur.ApprovedSnapshot, before, actor, requestID)
	return err
}

func recordGrantRevision(ctx context.Context, tx pgx.Tx, id string, createdAt time.Time, snapshotID int64, base *int64, previous, approvals []MCPToolApproval, actor, notes, requestID string) error {
	if previous == nil {
		previous = []MCPToolApproval{}
	}
	if approvals == nil {
		approvals = []MCPToolApproval{}
	}
	before, _ := json.Marshal(previous)
	after, _ := json.Marshal(approvals)
	_, err := tx.Exec(ctx, `INSERT INTO gateway_mcp_grant_revisions(server_id,revision,reason,server_created_at,snapshot_id,base_snapshot_id,approvals,previous,actor,notes,request_id)
SELECT $1,COALESCE(MAX(revision),0)+1,'approve',$2,$3,$4,$5,$6,$7,$8,$9 FROM gateway_mcp_grant_revisions WHERE server_id=$1`, id, createdAt, snapshotID, base, after, before, actor, notes, requestID)
	return err
}
