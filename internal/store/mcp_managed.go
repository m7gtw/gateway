package store

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
)

// Managed MCP servers: added at runtime, executable only after an
// administrator approves tools from a versioned snapshot. Boot trust in YAML
// is untouched; these rows are a second, reviewed source of trust.

var ErrMCPManagedState = errors.New("MCP server state does not allow this action")

// ErrMCPSubmissionGrant rejects an approval of a team's submission that
// grants another team.
var ErrMCPSubmissionGrant = errors.New("a submitted MCP server can be granted only to its submitting team")

// ErrMCPUnknownTeam rejects an approval that grants a team that is not active.
var ErrMCPUnknownTeam = errors.New("mcp approval grants an unknown team")

type MCPSnapshotTool struct {
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	SchemaSHA256 string `json:"schema_sha256"`
	// Unsupported tools use schema constructs the gateway does not validate
	// (combinators, refs, formats); they are shown but can never be approved.
	Unsupported bool `json:"unsupported,omitempty"`
	// DescriptionSHA256 replaces the description of a boot server's tool:
	// upstream text is not kept, its change still shows in a diff.
	DescriptionSHA256 string `json:"description_sha256,omitempty"`
	// Findings names what the review-time scan matched in the tool's name
	// and whole description (sorted detector names, never the text).
	Findings []string `json:"findings,omitempty"`
	// ReadOnlyHint and DestructiveHint are the tool's annotations as the
	// server declared them, read with mcp_request_replay on (nil:
	// undeclared, or not read). A review approves them with the rest of
	// the snapshot, and a replayed call is checked against them.
	ReadOnlyHint    *bool `json:"read_only_hint,omitempty"`
	DestructiveHint *bool `json:"destructive_hint,omitempty"`
}

type MCPToolSnapshot struct {
	ID         int64             `json:"id"`
	CapturedAt time.Time         `json:"captured_at"`
	Tools      []MCPSnapshotTool `json:"tools"`
}

type MCPToolApproval struct {
	Name           string   `json:"name"`
	SchemaSHA256   string   `json:"schema_sha256"`
	AllowedTeamIDs []string `json:"allowed_team_ids"`
	// Arguments narrows the grant by the values of named arguments
	// (mcp_argument_conditions); every condition must hold.
	Arguments []config.MCPArgumentCondition `json:"arguments,omitempty"`
}

// migrateMCPArgumentConditions (migration 440) gives a tool approval its
// argument conditions. The column is added with a constant default, which
// PostgreSQL stores in the catalog without rewriting the table, and the
// table holds one row per approved tool of a console-managed server, so it
// does not grow with traffic. Existing approvals keep every value and get
// no condition.
func migrateMCPArgumentConditions(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=440)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_mcp_tool_approvals ADD COLUMN argument_conditions JSONB NOT NULL DEFAULT '[]'::jsonb;
INSERT INTO gateway_schema_migrations(version) VALUES(440)`)
	return e
}

type MCPManagedServer struct {
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	EndpointURL      string            `json:"endpoint_url"`
	Auth             string            `json:"auth"`
	Status           string            `json:"status"`
	DriftPending     bool              `json:"drift_pending"`
	Source           string            `json:"source"`
	SubmittedBy      string            `json:"submitted_by"`
	ReviewedBy       string            `json:"reviewed_by,omitempty"`
	ReviewedAt       *time.Time        `json:"reviewed_at,omitempty"`
	ReviewNotes      string            `json:"review_notes,omitempty"`
	ApprovedSnapshot *int64            `json:"approved_snapshot,omitempty"`
	Version          int64             `json:"version"`
	CreatedAt        time.Time         `json:"created_at"`
	Approvals        []MCPToolApproval `json:"approvals"`
	// Kind is mcp (a remote MCP server) or openapi (a reviewed generated
	// API source); it never changes after creation.
	Kind           string           `json:"kind"`
	LatestSnapshot *MCPToolSnapshot `json:"latest_snapshot,omitempty"`
	// SubmittedTeam is the team that proposed a server of source
	// submission; its grants are limited to that team.
	SubmittedTeam string `json:"submitted_team,omitempty"`
}

// v55: servers, append-only snapshots and per-tool approvals pinned to the
// schema hash that was reviewed.
func migrateMCPManaged(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=55)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_mcp_managed_servers(id TEXT PRIMARY KEY CHECK(id ~ '^[a-z][a-z0-9_-]{1,63}$'),name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 80),endpoint_url TEXT NOT NULL,auth TEXT NOT NULL CHECK(auth IN('none','per_user_oauth')),status TEXT NOT NULL CHECK(status IN('draft','pending_review','active','rejected','disabled')),drift_pending BOOLEAN NOT NULL DEFAULT false,source TEXT NOT NULL CHECK(source IN('console','import')),submitted_by TEXT NOT NULL,reviewed_by TEXT,reviewed_at TIMESTAMPTZ,review_notes TEXT,approved_snapshot BIGINT,version BIGINT NOT NULL DEFAULT 0,created_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE TABLE gateway_mcp_tool_snapshots(id BIGSERIAL PRIMARY KEY,server_id TEXT NOT NULL REFERENCES gateway_mcp_managed_servers(id) ON DELETE CASCADE,captured_at TIMESTAMPTZ NOT NULL DEFAULT now(),tools JSONB NOT NULL);
CREATE INDEX gateway_mcp_tool_snapshots_server_idx ON gateway_mcp_tool_snapshots(server_id,id DESC);
CREATE TABLE gateway_mcp_tool_approvals(server_id TEXT NOT NULL REFERENCES gateway_mcp_managed_servers(id) ON DELETE CASCADE,tool_name TEXT NOT NULL,schema_sha256 TEXT NOT NULL,allowed_team_ids TEXT[] NOT NULL,PRIMARY KEY(server_id,tool_name));
INSERT INTO gateway_schema_migrations(version) VALUES(55)`)
	return e
}

const managedColumns = `id,name,endpoint_url,auth,status,drift_pending,source,submitted_by,COALESCE(reviewed_by,''),reviewed_at,COALESCE(review_notes,''),approved_snapshot,version,created_at,kind,COALESCE(submitted_team,'')`

func scanManaged(row pgx.Row) (MCPManagedServer, error) {
	var m MCPManagedServer
	err := row.Scan(&m.ID, &m.Name, &m.EndpointURL, &m.Auth, &m.Status, &m.DriftPending, &m.Source, &m.SubmittedBy, &m.ReviewedBy, &m.ReviewedAt, &m.ReviewNotes, &m.ApprovedSnapshot, &m.Version, &m.CreatedAt, &m.Kind, &m.SubmittedTeam)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrIdentityNotFound
	}
	return m, err
}

func (s *Store) loadManagedDetails(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}, m *MCPManagedServer) error {
	m.Approvals = []MCPToolApproval{}
	rows, err := q.Query(ctx, `SELECT tool_name,schema_sha256,allowed_team_ids,argument_conditions FROM gateway_mcp_tool_approvals WHERE server_id=$1 ORDER BY tool_name`, m.ID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var a MCPToolApproval
		var conditions []byte
		if err := rows.Scan(&a.Name, &a.SchemaSHA256, &a.AllowedTeamIDs, &conditions); err != nil {
			rows.Close()
			return err
		}
		// A condition that cannot be read must not become no condition.
		if err := json.Unmarshal(conditions, &a.Arguments); err != nil {
			rows.Close()
			return err
		}
		m.Approvals = append(m.Approvals, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var snap MCPToolSnapshot
	var raw []byte
	err = q.QueryRow(ctx, `SELECT id,captured_at,tools FROM gateway_mcp_tool_snapshots WHERE server_id=$1 ORDER BY id DESC LIMIT 1`, m.ID).Scan(&snap.ID, &snap.CapturedAt, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = json.Unmarshal(raw, &snap.Tools); err != nil {
		return err
	}
	m.LatestSnapshot = &snap
	return nil
}

// listManagedSQL reads every server with its approvals and its latest
// snapshot in one statement; loading the details per server cost two more
// queries per row (N+1) on every GET /v1/mcp/servers.
const listManagedSQL = `SELECT ` + managedColumns + `,
  COALESCE((SELECT json_agg(json_build_object('name',a.tool_name,'schema_sha256',a.schema_sha256,'allowed_team_ids',a.allowed_team_ids,'arguments',a.argument_conditions) ORDER BY a.tool_name)
            FROM gateway_mcp_tool_approvals a WHERE a.server_id=s.id),'[]'::json),
  snap.snap_id,snap.snap_captured_at,snap.snap_tools
FROM gateway_mcp_managed_servers s
LEFT JOIN LATERAL (SELECT t.id AS snap_id,t.captured_at AS snap_captured_at,t.tools AS snap_tools FROM gateway_mcp_tool_snapshots t WHERE t.server_id=s.id ORDER BY t.id DESC LIMIT 1) snap ON true
ORDER BY s.created_at,s.id`

func (s *Store) ListMCPManaged(ctx context.Context) ([]MCPManagedServer, error) {
	rows, err := s.pool.Query(ctx, listManagedSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MCPManagedServer{}
	for rows.Next() {
		var m MCPManagedServer
		var approvals, tools []byte
		var snapID *int64
		var capturedAt *time.Time
		if err := rows.Scan(&m.ID, &m.Name, &m.EndpointURL, &m.Auth, &m.Status, &m.DriftPending, &m.Source, &m.SubmittedBy, &m.ReviewedBy, &m.ReviewedAt, &m.ReviewNotes, &m.ApprovedSnapshot, &m.Version, &m.CreatedAt, &m.Kind, &m.SubmittedTeam, &approvals, &snapID, &capturedAt, &tools); err != nil {
			return nil, err
		}
		m.Approvals = []MCPToolApproval{}
		if err := json.Unmarshal(approvals, &m.Approvals); err != nil {
			return nil, err
		}
		for i := range m.Approvals {
			// An empty team array aggregates as JSON null; keep it a list.
			if m.Approvals[i].AllowedTeamIDs == nil {
				m.Approvals[i].AllowedTeamIDs = []string{}
			}
		}
		if snapID != nil {
			snap := MCPToolSnapshot{ID: *snapID, CapturedAt: *capturedAt}
			if err := json.Unmarshal(tools, &snap.Tools); err != nil {
				return nil, err
			}
			m.LatestSnapshot = &snap
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) GetMCPManaged(ctx context.Context, id string) (MCPManagedServer, error) {
	m, err := scanManaged(s.pool.QueryRow(ctx, `SELECT `+managedColumns+` FROM gateway_mcp_managed_servers WHERE id=$1`, id))
	if err != nil {
		return m, err
	}
	return m, s.loadManagedDetails(ctx, s.pool, &m)
}

func managedAudit(ctx context.Context, tx pgx.Tx, action, id, actor, requestID string) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ($1,$2,$3,$4)`, "mcp_server."+action, id, actor, requestID)
	return err
}

// CreateMCPManaged always starts as a draft: neither the console nor an
// import makes a server executable without review.
func (s *Store) CreateMCPManaged(ctx context.Context, m MCPManagedServer, requestID string) (MCPManagedServer, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return m, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_mcp_managed_servers(id,name,endpoint_url,auth,status,source,submitted_by) VALUES($1,$2,$3,$4,'draft',$5,$6)`, m.ID, m.Name, m.EndpointURL, m.Auth, m.Source, m.SubmittedBy); err != nil {
		return m, duplicate(err)
	}
	if err = managedAudit(ctx, tx, "create", m.ID, m.SubmittedBy, requestID); err != nil {
		return m, err
	}
	if err = tx.Commit(ctx); err != nil {
		return m, err
	}
	return s.GetMCPManaged(ctx, m.ID)
}

// UpdateMCPManaged edits name, endpoint or auth. Changing what is executed
// (endpoint or auth) returns the server to draft and drops its approvals.
func (s *Store) UpdateMCPManaged(ctx context.Context, id, name, endpoint, auth string, version int64, actor, requestID string) (MCPManagedServer, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return MCPManagedServer{}, err
	}
	defer tx.Rollback(ctx)
	cur, err := scanManaged(tx.QueryRow(ctx, `SELECT `+managedColumns+` FROM gateway_mcp_managed_servers WHERE id=$1 FOR UPDATE`, id))
	if err != nil {
		return cur, err
	}
	if cur.Version != version {
		return cur, ErrConflict
	}
	reset := cur.EndpointURL != endpoint || cur.Auth != auth
	if _, err = tx.Exec(ctx, `UPDATE gateway_mcp_managed_servers SET name=$2,endpoint_url=$3,auth=$4,version=version+1,
		status=CASE WHEN $5 THEN 'draft' ELSE status END,approved_snapshot=CASE WHEN $5 THEN NULL ELSE approved_snapshot END,drift_pending=CASE WHEN $5 THEN false ELSE drift_pending END WHERE id=$1`, id, name, endpoint, auth, reset); err != nil {
		return cur, err
	}
	if reset {
		if err = s.recordGrantLoss(ctx, tx, cur, "reset", actor, requestID); err != nil {
			return cur, err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM gateway_mcp_tool_approvals WHERE server_id=$1`, id); err != nil {
			return cur, err
		}
	}
	if err = managedAudit(ctx, tx, "update", id, actor, requestID); err != nil {
		return cur, err
	}
	if err = tx.Commit(ctx); err != nil {
		return cur, err
	}
	return s.GetMCPManaged(ctx, id)
}

// RecordMCPSnapshot appends a snapshot unless it equals the latest one, and
// flags drift on an active server whose approved tools no longer match.
func (s *Store) RecordMCPSnapshot(ctx context.Context, id string, tools []MCPSnapshotTool, drift bool) (int64, error) {
	return s.RecordMCPSnapshotFrom(ctx, id, tools, drift, "")
}

// RecordMCPSnapshotFrom is RecordMCPSnapshot with the request that
// discovered it; a new snapshot names its parent and source.
func (s *Store) RecordMCPSnapshotFrom(ctx context.Context, id string, tools []MCPSnapshotTool, drift bool, requestID string) (int64, error) {
	source := "test"
	if drift {
		source = "drift"
	}
	return s.recordMCPSnapshot(ctx, id, tools, drift, source, requestID)
}

func (s *Store) recordMCPSnapshot(ctx context.Context, id string, tools []MCPSnapshotTool, drift bool, source, requestID string) (int64, error) {
	raw, err := json.Marshal(tools)
	if err != nil {
		return 0, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var latestID int64
	var latest []byte
	err = tx.QueryRow(ctx, `SELECT id,tools FROM gateway_mcp_tool_snapshots WHERE server_id=$1 ORDER BY id DESC LIMIT 1 FOR UPDATE`, id).Scan(&latestID, &latest)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	snapshotID := latestID
	if err != nil || !jsonEqual(latest, raw) {
		var parent any
		if latestID > 0 {
			parent = latestID
		}
		if len(requestID) > 128 {
			requestID = ""
		}
		if err = tx.QueryRow(ctx, `INSERT INTO gateway_mcp_tool_snapshots(server_id,tools,source,parent_id,request_id) VALUES($1,$2,$3,$4,$5) RETURNING id`, id, raw, source, parent, requestID).Scan(&snapshotID); err != nil {
			return 0, err
		}
	}
	if drift {
		if _, err = tx.Exec(ctx, `UPDATE gateway_mcp_managed_servers SET drift_pending=true WHERE id=$1 AND status='active'`, id); err != nil {
			return 0, err
		}
	}
	return snapshotID, tx.Commit(ctx)
}

func jsonEqual(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	ja, _ := json.Marshal(x)
	jb, _ := json.Marshal(y)
	return string(ja) == string(jb)
}

// ApproveMCPManaged approves tools of one snapshot with their reviewed schema
// hash. Tools missing from the snapshot cannot be approved.
func (s *Store) ApproveMCPManaged(ctx context.Context, id string, snapshotID int64, tools []MCPToolApproval, notes string, version int64, actor, requestID string) (MCPManagedServer, error) {
	return s.ApproveMCPManagedReviewed(ctx, id, snapshotID, tools, notes, version, actor, requestID, MCPApprovalReview{})
}

// ApproveMCPManagedReviewed is ApproveMCPManaged with the explicit review of
// The base snapshot compare-and-set and the grant revision.
func (s *Store) ApproveMCPManagedReviewed(ctx context.Context, id string, snapshotID int64, tools []MCPToolApproval, notes string, version int64, actor, requestID string, review MCPApprovalReview) (MCPManagedServer, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return MCPManagedServer{}, err
	}
	defer tx.Rollback(ctx)
	cur, err := scanManaged(tx.QueryRow(ctx, `SELECT `+managedColumns+` FROM gateway_mcp_managed_servers WHERE id=$1 FOR UPDATE`, id))
	if err != nil {
		return cur, err
	}
	if cur.Version != version {
		return cur, ErrConflict
	}
	if cur.Status == "disabled" {
		return cur, ErrMCPManagedState
	}
	if err = checkApprovalReview(cur, review); err != nil {
		return cur, err
	}
	var previous []MCPToolApproval
	if review.Record {
		if err = s.loadManagedDetails(ctx, tx, &cur); err != nil {
			return cur, err
		}
		previous = cur.Approvals
	}
	var raw []byte
	if err = tx.QueryRow(ctx, `SELECT tools FROM gateway_mcp_tool_snapshots WHERE id=$1 AND server_id=$2`, snapshotID, id).Scan(&raw); errors.Is(err, pgx.ErrNoRows) {
		return cur, ErrIdentityNotFound
	} else if err != nil {
		return cur, err
	}
	var snap []MCPSnapshotTool
	if err = json.Unmarshal(raw, &snap); err != nil {
		return cur, err
	}
	hashes := map[string]string{}
	for _, t := range snap {
		if !t.Unsupported {
			hashes[t.Name] = t.SchemaSHA256
		}
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_mcp_tool_approvals WHERE server_id=$1`, id); err != nil {
		return cur, err
	}
	approved := make([]MCPToolApproval, 0, len(tools))
	for _, t := range tools {
		// The reviewer approves what they saw: a hash that differs from the
		// snapshot means a stale screen, not a request to approve anyway.
		hash, ok := hashes[t.Name]
		if !ok || len(t.AllowedTeamIDs) == 0 || (t.SchemaSHA256 != "" && t.SchemaSHA256 != hash) {
			return cur, ErrMCPManagedState
		}
		// A team's submission is approved for that team only:
		// review never turns one team's proposal into another team's grant.
		if cur.SubmittedTeam != "" {
			for _, team := range t.AllowedTeamIDs {
				if team != cur.SubmittedTeam {
					return cur, ErrMCPSubmissionGrant
				}
			}
		}
		// A typo would otherwise become a latent grant for whichever team is
		// later created with that ID.
		var active int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_teams WHERE id=ANY($1) AND deleted_at IS NULL`, t.AllowedTeamIDs).Scan(&active); err != nil {
			return cur, err
		}
		if active != len(t.AllowedTeamIDs) {
			return cur, ErrMCPUnknownTeam
		}
		if err = config.ValidateMCPArgumentConditions(t.Arguments); err != nil {
			return cur, ErrMCPManagedState
		}
		conditions := t.Arguments
		if conditions == nil {
			conditions = []config.MCPArgumentCondition{}
		}
		rawConditions, _ := json.Marshal(conditions)
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_mcp_tool_approvals(server_id,tool_name,schema_sha256,allowed_team_ids,argument_conditions) VALUES($1,$2,$3,$4,$5)`, id, t.Name, hash, t.AllowedTeamIDs, rawConditions); err != nil {
			return cur, err
		}
		approved = append(approved, MCPToolApproval{Name: t.Name, SchemaSHA256: hash, AllowedTeamIDs: t.AllowedTeamIDs, Arguments: t.Arguments})
	}
	if review.Record {
		sort.Slice(approved, func(i, j int) bool { return approved[i].Name < approved[j].Name })
		if err = recordGrantRevision(ctx, tx, id, cur.CreatedAt, snapshotID, cur.ApprovedSnapshot, previous, approved, actor, notes, requestID); err != nil {
			return cur, err
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_mcp_managed_servers SET status='active',drift_pending=false,approved_snapshot=$2,reviewed_by=$3,reviewed_at=now(),review_notes=NULLIF($4,''),version=version+1 WHERE id=$1`, id, snapshotID, actor, notes); err != nil {
		return cur, err
	}
	if err = managedAudit(ctx, tx, "approve", id, actor, requestID); err != nil {
		return cur, err
	}
	if err = tx.Commit(ctx); err != nil {
		return cur, err
	}
	return s.GetMCPManaged(ctx, id)
}

// SetMCPManagedStatus handles submit, reject and disable transitions.
func (s *Store) SetMCPManagedStatus(ctx context.Context, id, status, notes string, version int64, actor, requestID string) (MCPManagedServer, error) {
	allowed := map[string][]string{"pending_review": {"draft", "rejected"}, "rejected": {"draft", "pending_review", "active"}, "disabled": {"draft", "pending_review", "active", "rejected"}}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return MCPManagedServer{}, err
	}
	defer tx.Rollback(ctx)
	cur, err := scanManaged(tx.QueryRow(ctx, `SELECT `+managedColumns+` FROM gateway_mcp_managed_servers WHERE id=$1 FOR UPDATE`, id))
	if err != nil {
		return cur, err
	}
	if cur.Version != version {
		return cur, ErrConflict
	}
	ok := false
	for _, from := range allowed[status] {
		ok = ok || cur.Status == from
	}
	if !ok {
		return cur, ErrMCPManagedState
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_mcp_managed_servers SET status=$2,review_notes=CASE WHEN $3='' THEN review_notes ELSE $3 END,reviewed_by=CASE WHEN $2='rejected' THEN $4 ELSE reviewed_by END,reviewed_at=CASE WHEN $2='rejected' THEN now() ELSE reviewed_at END,version=version+1 WHERE id=$1`, id, status, notes, actor); err != nil {
		return cur, err
	}
	if err = managedAudit(ctx, tx, status, id, actor, requestID); err != nil {
		return cur, err
	}
	if err = tx.Commit(ctx); err != nil {
		return cur, err
	}
	return s.GetMCPManaged(ctx, id)
}

// DeleteMCPManaged removes a server that is not active; an active server is
// disabled first so the removal is a deliberate second step.
func (s *Store) DeleteMCPManaged(ctx context.Context, id string, version int64, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	cur, err := scanManaged(tx.QueryRow(ctx, `SELECT `+managedColumns+` FROM gateway_mcp_managed_servers WHERE id=$1 FOR UPDATE`, id))
	if err != nil {
		return err
	}
	if cur.Version != version {
		return ErrConflict
	}
	if cur.Status == "active" {
		return ErrMCPManagedState
	}
	if err = s.recordGrantLoss(ctx, tx, cur, "delete", actor, requestID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_mcp_managed_servers WHERE id=$1`, id); err != nil {
		return err
	}
	// Team credentials are keyed by server ID only: a later server with the
	// same ID must not inherit them.
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_mcp_team_credentials WHERE server_id=$1`, id); err != nil {
		return err
	}
	if err = managedAudit(ctx, tx, "delete", id, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
