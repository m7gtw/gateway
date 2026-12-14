package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// MCP execution trail (mcp_execution_audit). One row per
// authorized MCP operation, written before a tool call is sent and finished
// after it; arguments, results, credentials and upstream session IDs are
// never stored, only their sizes. A row left in "dispatched" means the call
// was sent and its outcome was never recorded: readers see it as uncertain.

// ErrMCPCallAttempted is a second call with an Idempotency-Key the same key
// already used: the earlier attempt is returned and nothing is sent again.
var ErrMCPCallAttempted = errors.New("an MCP call with this idempotency key was already attempted")

// MCPExecution is one audited operation.
type MCPExecution struct {
	ID               string `json:"id"`
	RequestID        string `json:"request_id"`
	TraceID          string `json:"trace_id,omitempty"`
	Surface          string `json:"surface"`
	Operation        string `json:"operation"`
	ServerID         string `json:"server_id"`
	ServerKind       string `json:"server_kind"`
	ToolName         string `json:"tool_name,omitempty"`
	SchemaSHA256     string `json:"schema_sha256,omitempty"`
	KeyID            string `json:"key_id"`
	TeamID           string `json:"team_id"`
	UserID           string `json:"user_id,omitempty"`
	CredentialSource string `json:"credential_source"`
	SessionID        string `json:"session_id,omitempty"`
	// SubjectIssuer and Subject name the end user a delegated call acted
	// for; the token itself is never stored.
	SubjectIssuer  string     `json:"subject_issuer,omitempty"`
	Subject        string     `json:"subject,omitempty"`
	Idempotent     bool       `json:"idempotent"`
	ArgumentsBytes int        `json:"arguments_bytes"`
	ResultBytes    *int       `json:"result_bytes,omitempty"`
	State          string     `json:"state"`
	Sent           bool       `json:"sent"`
	HTTPStatus     *int       `json:"http_status,omitempty"`
	ErrorCode      string     `json:"error_code,omitempty"`
	ToolError      *bool      `json:"tool_error,omitempty"`
	StartedAt      time.Time  `json:"started_at"`
	EndedAt        *time.Time `json:"ended_at,omitempty"`
	DurationMS     *int64     `json:"duration_ms,omitempty"`
	// ProtocolVersion is the MCP revision the ingress client spoke (empty
	// for REST); UpstreamProtocolVersion the revision negotiated with the
	// server (migration 188). Empty means not negotiated or recorded
	// before migration 188.
	ProtocolVersion         string `json:"protocol_version,omitempty"`
	UpstreamProtocolVersion string `json:"upstream_protocol_version,omitempty"`
}

// v188: the negotiated MCP revisions of each operation.
func migrateMCPExecutionProtocol(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=188)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_mcp_executions ADD COLUMN protocol_version TEXT NOT NULL DEFAULT '' CHECK(protocol_version IN('','2025-11-25','2026-07-28'));
ALTER TABLE gateway_mcp_executions ADD COLUMN upstream_protocol_version TEXT NOT NULL DEFAULT '' CHECK(upstream_protocol_version IN('','2025-11-25','2026-07-28'));
INSERT INTO gateway_schema_migrations(version) VALUES(188)`)
	return err
}

// v150: the execution trail. Idempotency keys are stored as SHA-256 so a
// client-chosen value never becomes readable audit content.
func migrateMCPExecutions(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=150)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_mcp_executions(
 id TEXT PRIMARY KEY CHECK(id ~ '^mcx_[0-9a-f]{24}$'),
 request_id TEXT NOT NULL CHECK(char_length(request_id) BETWEEN 1 AND 128),
 trace_id TEXT NOT NULL DEFAULT '' CHECK(trace_id='' OR trace_id ~ '^[0-9a-f]{32}$'),
 surface TEXT NOT NULL CHECK(surface IN('rest','mcp')),
 operation TEXT NOT NULL CHECK(operation IN('tools/list','tools/call')),
 server_id TEXT NOT NULL CHECK(char_length(server_id) BETWEEN 1 AND 128),
 server_kind TEXT NOT NULL CHECK(server_kind IN('boot','managed','openapi')),
 tool_name TEXT CHECK(tool_name IS NULL OR tool_name ~ '^[A-Za-z0-9_.-]{1,128}$'),
 schema_sha256 TEXT CHECK(schema_sha256 IS NULL OR schema_sha256 ~ '^[0-9a-f]{64}$'),
 key_id TEXT NOT NULL CHECK(char_length(key_id) BETWEEN 1 AND 128),
 team_id TEXT NOT NULL CHECK(char_length(team_id)<=128),
 user_id TEXT NOT NULL DEFAULT '' CHECK(char_length(user_id)<=128),
 credential_source TEXT NOT NULL CHECK(credential_source IN('none','boot','team','user_oauth','user_oauth_reused','token_exchange')),
 session_id TEXT NOT NULL DEFAULT '' CHECK(char_length(session_id)<=64),
 subject_issuer TEXT NOT NULL DEFAULT '' CHECK(char_length(subject_issuer)<=2048),
 subject TEXT NOT NULL DEFAULT '' CHECK(char_length(subject)<=256),
 idempotency_sha256 TEXT CHECK(idempotency_sha256 IS NULL OR idempotency_sha256 ~ '^[0-9a-f]{64}$'),
 arguments_bytes INTEGER NOT NULL DEFAULT 0 CHECK(arguments_bytes>=0),
 result_bytes INTEGER CHECK(result_bytes IS NULL OR result_bytes>=0),
 state TEXT NOT NULL CHECK(state IN('started','dispatched','succeeded','failed','refused','uncertain')),
 sent BOOLEAN NOT NULL DEFAULT false,
 http_status INTEGER CHECK(http_status IS NULL OR http_status BETWEEN 100 AND 599),
 error_code TEXT CHECK(error_code IS NULL OR error_code ~ '^[a-z0-9_]{1,64}$'),
 tool_error BOOLEAN,
 started_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 ended_at TIMESTAMPTZ,
 CHECK((operation='tools/call')=(tool_name IS NOT NULL)),
 CHECK(state NOT IN('dispatched','uncertain') OR sent),
 CHECK(state IN('started','dispatched')=(ended_at IS NULL)));
CREATE INDEX gateway_mcp_executions_started_idx ON gateway_mcp_executions(started_at DESC,id DESC);
CREATE INDEX gateway_mcp_executions_team_idx ON gateway_mcp_executions(team_id,started_at DESC);
CREATE INDEX gateway_mcp_executions_server_idx ON gateway_mcp_executions(server_id,started_at DESC);
CREATE INDEX gateway_mcp_executions_request_idx ON gateway_mcp_executions(request_id);
CREATE UNIQUE INDEX gateway_mcp_executions_idempotency_idx ON gateway_mcp_executions(key_id,idempotency_sha256) WHERE idempotency_sha256 IS NOT NULL;
INSERT INTO gateway_schema_migrations(version) VALUES(150)`)
	return err
}

func newMCPExecutionID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "mcx_" + hex.EncodeToString(b[:]), nil
}

const mcpExecutionColumns = `id,request_id,trace_id,surface,operation,server_id,server_kind,COALESCE(tool_name,''),COALESCE(schema_sha256,''),key_id,team_id,user_id,credential_source,session_id,subject_issuer,subject,idempotency_sha256 IS NOT NULL,arguments_bytes,result_bytes,state,sent,http_status,COALESCE(error_code,''),tool_error,started_at,ended_at,protocol_version,upstream_protocol_version`

func scanMCPExecution(row pgx.Row) (MCPExecution, error) {
	var e MCPExecution
	err := row.Scan(&e.ID, &e.RequestID, &e.TraceID, &e.Surface, &e.Operation, &e.ServerID, &e.ServerKind, &e.ToolName, &e.SchemaSHA256, &e.KeyID, &e.TeamID, &e.UserID, &e.CredentialSource, &e.SessionID, &e.SubjectIssuer, &e.Subject, &e.Idempotent, &e.ArgumentsBytes, &e.ResultBytes, &e.State, &e.Sent, &e.HTTPStatus, &e.ErrorCode, &e.ToolError, &e.StartedAt, &e.EndedAt, &e.ProtocolVersion, &e.UpstreamProtocolVersion)
	if err != nil {
		return e, err
	}
	if e.EndedAt != nil {
		d := e.EndedAt.Sub(e.StartedAt).Milliseconds()
		e.DurationMS = &d
	}
	return e, nil
}

// BeginMCPExecution records an authorized operation before anything is sent.
// With an idempotency hash already used by the same key it returns the
// earlier attempt and ErrMCPCallAttempted.
func (s *Store) BeginMCPExecution(ctx context.Context, e MCPExecution, idempotencySHA256 string) (MCPExecution, error) {
	id, err := newMCPExecutionID()
	if err != nil {
		return e, err
	}
	var idem, tool, schema any
	if idempotencySHA256 != "" {
		idem = idempotencySHA256
	}
	if e.ToolName != "" {
		tool = e.ToolName
	}
	if e.SchemaSHA256 != "" {
		schema = e.SchemaSHA256
	}
	row := s.pool.QueryRow(ctx, `INSERT INTO gateway_mcp_executions(id,request_id,trace_id,surface,operation,server_id,server_kind,tool_name,schema_sha256,key_id,team_id,user_id,credential_source,session_id,idempotency_sha256,arguments_bytes,state,protocol_version)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,'started',$17) RETURNING `+mcpExecutionColumns,
		id, e.RequestID, e.TraceID, e.Surface, e.Operation, e.ServerID, e.ServerKind, tool, schema, e.KeyID, e.TeamID, e.UserID, e.CredentialSource, e.SessionID, idem, e.ArgumentsBytes, e.ProtocolVersion)
	out, err := scanMCPExecution(row)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && idem != nil {
		prior, readErr := scanMCPExecution(s.pool.QueryRow(ctx, `SELECT `+mcpExecutionColumns+` FROM gateway_mcp_executions WHERE key_id=$1 AND idempotency_sha256=$2`, e.KeyID, idempotencySHA256))
		if readErr != nil {
			return e, readErr
		}
		return prior, ErrMCPCallAttempted
	}
	return out, err
}

// DispatchMCPExecution marks the call as sent, immediately before the
// upstream request. A failure here keeps the call unsent.
func (s *Store) DispatchMCPExecution(ctx context.Context, id, schemaSHA256 string) error {
	var schema any
	if schemaSHA256 != "" {
		schema = schemaSHA256
	}
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_mcp_executions SET state='dispatched',sent=true,schema_sha256=COALESCE($2,schema_sha256) WHERE id=$1 AND state='started'`, id, schema)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return err
}

// MCPExecutionOutcome closes a record.
type MCPExecutionOutcome struct {
	State       string
	HTTPStatus  int
	ErrorCode   string
	ResultBytes *int
	ToolError   *bool
	// SubjectIssuer and Subject are set for a delegated call.
	SubjectIssuer, Subject string
	// UpstreamProtocolVersion is the revision negotiated with the server,
	// empty when no session was opened.
	UpstreamProtocolVersion string
}

// FinishMCPExecutionWith closes an open record once and records the
// credential class actually used; a closed record never changes. A sent call
// can never be closed as not sent.
func (s *Store) FinishMCPExecutionWith(ctx context.Context, id string, o MCPExecutionOutcome, credentialSource string) error {
	var code any
	if o.ErrorCode != "" {
		code = o.ErrorCode
	}
	var status any
	if o.HTTPStatus != 0 {
		status = o.HTTPStatus
	}
	var source any
	if credentialSource != "" {
		source = credentialSource
	}
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_mcp_executions SET state=CASE WHEN sent AND $2='refused' THEN 'uncertain' ELSE $2 END,http_status=$3,error_code=$4,result_bytes=$5,tool_error=$6,credential_source=COALESCE($7,credential_source),subject_issuer=$8,subject=$9,upstream_protocol_version=$10,ended_at=clock_timestamp()
WHERE id=$1 AND state IN('started','dispatched') AND ($2<>'uncertain' OR sent)`, id, o.State, status, code, o.ResultBytes, o.ToolError, source, o.SubjectIssuer, o.Subject, o.UpstreamProtocolVersion)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return err
}

// MCPExecutionFilter narrows a listing; empty fields do not filter.
type MCPExecutionFilter struct {
	ServerID, TeamID, KeyID, ToolName, State, RequestID, Surface, SessionID, Operation string
	From, To                                                                           *time.Time
	// TeamIDs, when non-nil, restricts rows to these teams before paging.
	TeamIDs []string
	Limit   int
	Cursor  string
}

// MCPExecutionCursor encodes the last row of a page.
func MCPExecutionCursor(e MCPExecution) string {
	return strconv.FormatInt(e.StartedAt.UnixMicro(), 10) + "." + e.ID
}

func parseMCPExecutionCursor(raw string) (time.Time, string, bool) {
	ts, id, ok := strings.Cut(raw, ".")
	micros, err := strconv.ParseInt(ts, 10, 64)
	if !ok || err != nil || len(id) != 28 || !strings.HasPrefix(id, "mcx_") {
		return time.Time{}, "", false
	}
	return time.UnixMicro(micros), id, true
}

// ErrInvalidCursor is a malformed page cursor.
var ErrInvalidCursor = errors.New("invalid cursor")

// ListMCPExecutions pages newest first. An open row older than openAfter
// was never finished by its process: a dispatched call is reported as
// uncertain, an unsent call as refused, a listing as failed. Staleness is
// measured from the start; every operation is bounded well below openAfter.
func (s *Store) ListMCPExecutions(ctx context.Context, f MCPExecutionFilter, openAfter time.Duration) ([]MCPExecution, string, error) {
	where := []string{"true"}
	args := []any{}
	add := func(clause string, v any) {
		args = append(args, v)
		where = append(where, strings.ReplaceAll(clause, "?", "$"+strconv.Itoa(len(args))))
	}
	for clause, v := range map[string]string{"server_id=?": f.ServerID, "team_id=?": f.TeamID, "key_id=?": f.KeyID, "tool_name=?": f.ToolName, "request_id=?": f.RequestID, "surface=?": f.Surface, "session_id=?": f.SessionID, "operation=?": f.Operation} {
		if v != "" {
			add(clause, v)
		}
	}
	if f.State != "" {
		// uncertain also matches a dispatched row whose process died.
		// A stale open row is reported with its effective state, and the
		// filter matches what is reported.
		// The staleness bound is a parameter only for the states that read
		// it: an unused parameter has no type and fails the query.
		stale := ""
		if f.State != "succeeded" {
			args = append(args, openAfter.Seconds())
			stale = "started_at < clock_timestamp()-make_interval(secs=>$" + strconv.Itoa(len(args)) + ")"
		}
		switch f.State {
		case "uncertain":
			where = append(where, "(state='uncertain' OR state='dispatched' AND "+stale+")")
		case "refused":
			where = append(where, "(state='refused' OR state='started' AND operation='tools/call' AND "+stale+")")
		case "failed":
			// Everything that is not a tool call: a listing or a
			// resource read.
			where = append(where, "(state='failed' OR state='started' AND operation<>'tools/call' AND "+stale+")")
		case "started", "dispatched":
			args = append(args, f.State)
			where = append(where, "(state=$"+strconv.Itoa(len(args))+" AND NOT "+stale+")")
		default:
			add("state=?", f.State)
		}
	}
	if f.TeamIDs != nil {
		add("team_id=ANY(?)", f.TeamIDs)
	}
	if f.From != nil {
		add("started_at>=?", *f.From)
	}
	if f.To != nil {
		add("started_at<?", *f.To)
	}
	if f.Cursor != "" {
		ts, id, ok := parseMCPExecutionCursor(f.Cursor)
		if !ok {
			return nil, "", ErrInvalidCursor
		}
		args = append(args, ts, id)
		where = append(where, "(started_at,id)<($"+strconv.Itoa(len(args)-1)+",$"+strconv.Itoa(len(args))+")")
	}
	limit := f.Limit
	if limit < 1 || limit > 200 {
		limit = 50
	}
	args = append(args, limit+1)
	rows, err := s.pool.Query(ctx, `SELECT `+mcpExecutionColumns+`,state IN('started','dispatched') AND started_at < clock_timestamp()-make_interval(secs=>`+strconv.FormatFloat(openAfter.Seconds(), 'f', 0, 64)+`) FROM gateway_mcp_executions WHERE `+strings.Join(where, " AND ")+` ORDER BY started_at DESC,id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []MCPExecution{}
	for rows.Next() {
		var e MCPExecution
		var stale bool
		if err := rows.Scan(&e.ID, &e.RequestID, &e.TraceID, &e.Surface, &e.Operation, &e.ServerID, &e.ServerKind, &e.ToolName, &e.SchemaSHA256, &e.KeyID, &e.TeamID, &e.UserID, &e.CredentialSource, &e.SessionID, &e.SubjectIssuer, &e.Subject, &e.Idempotent, &e.ArgumentsBytes, &e.ResultBytes, &e.State, &e.Sent, &e.HTTPStatus, &e.ErrorCode, &e.ToolError, &e.StartedAt, &e.EndedAt, &e.ProtocolVersion, &e.UpstreamProtocolVersion, &stale); err != nil {
			return nil, "", err
		}
		// An open row whose process never closed it: a sent call is
		// uncertain, an unsent call was refused, a listing failed.
		switch {
		case stale && e.State == "dispatched":
			e.State = "uncertain"
		case stale && e.Operation == "tools/call":
			e.State = "refused"
		case stale:
			e.State = "failed"
		}
		if e.EndedAt != nil {
			d := e.EndedAt.Sub(e.StartedAt).Milliseconds()
			e.DurationMS = &d
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = MCPExecutionCursor(out[limit-1])
	}
	return out, next, nil
}

// PruneMCPExecutions deletes at most batch rows older than retention.
func (s *Store) PruneMCPExecutions(ctx context.Context, retention time.Duration, batch int) (int64, error) {
	// A sealed record (mcp_execution_chain) is removed only by the chain
	// prune, so turning the chain off never purges its evidence.
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_mcp_executions WHERE id IN (SELECT id FROM gateway_mcp_executions WHERE chain_seq IS NULL AND started_at < clock_timestamp()-make_interval(secs=>$1) ORDER BY started_at LIMIT $2)`, retention.Seconds(), batch)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
