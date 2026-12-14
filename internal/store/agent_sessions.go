package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// v134 keeps the agent context of a session's requests in its own
// table: the client-asserted labels (agent, turn, parent session) and what
// the gateway observed (its server span, the client's parent span from
// traceparent, finish reasons, an MCP tool grant). Usage events, receipts,
// the ledger and their fingerprints never carry it.
//
// kind usage describes one usage event and is only read joined to it, by
// request, trace, key and the event's own start time (event_at), so a client
// that reuses a request ID gets one row per event, never another event's
// labels. kind tool is an MCP tool execution, which has no usage event: it
// carries its own team, principal, status and duration.
func migrateAgentSteps(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=134)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_agent_steps(
		request_id TEXT NOT NULL CHECK(length(request_id) BETWEEN 1 AND 128),
		trace_id TEXT NOT NULL CHECK(length(trace_id) <= 64),
		key_id TEXT NOT NULL CHECK(length(key_id) BETWEEN 1 AND 256),
		kind TEXT NOT NULL CHECK(kind IN ('usage','tool')),
		team TEXT NOT NULL DEFAULT '',
		principal TEXT NOT NULL DEFAULT '',
		session_id TEXT NOT NULL CHECK(char_length(session_id) BETWEEN 1 AND 128),
		parent_session_id TEXT CHECK(parent_session_id IS NULL OR char_length(parent_session_id) BETWEEN 1 AND 128),
		agent_id TEXT CHECK(agent_id IS NULL OR char_length(agent_id) BETWEEN 1 AND 128),
		turn_id TEXT CHECK(turn_id IS NULL OR char_length(turn_id) BETWEEN 1 AND 128),
		span_id TEXT NOT NULL DEFAULT '' CHECK(length(span_id) <= 16),
		parent_span_id TEXT NOT NULL DEFAULT '' CHECK(length(parent_span_id) <= 16),
		finish_reasons TEXT[] NOT NULL DEFAULT '{}' CHECK(cardinality(finish_reasons) <= 16),
		tool_name TEXT CHECK(tool_name IS NULL OR length(tool_name) BETWEEN 1 AND 256),
		tool_server TEXT CHECK(tool_server IS NULL OR length(tool_server) BETWEEN 1 AND 256),
		status INT NOT NULL DEFAULT 0,
		duration_ms BIGINT NOT NULL DEFAULT 0 CHECK(duration_ms >= 0),
		event_at TIMESTAMPTZ NOT NULL,
		observed_at TIMESTAMPTZ NOT NULL,
		PRIMARY KEY(request_id, trace_id, key_id, event_at));
	CREATE INDEX gateway_agent_steps_session_idx ON gateway_agent_steps(session_id, observed_at);
	CREATE INDEX gateway_agent_steps_parent_idx ON gateway_agent_steps(parent_session_id, observed_at) WHERE parent_session_id IS NOT NULL;
	CREATE INDEX gateway_agent_steps_observed_idx ON gateway_agent_steps(kind, observed_at);
	INSERT INTO gateway_schema_migrations(version) VALUES(134)`)
	return e
}

// Agent step kinds.
const (
	AgentStepUsage = "usage"
	AgentStepTool  = "tool"
)

// AgentStep is the agent context of one usage event (kind usage) or one MCP
// tool execution (kind tool, which also carries status and duration).
type AgentStep struct {
	Kind string
	// Organization is the one the request was admitted under, as its
	// request log row records it; empty records none.
	Organization              string
	RequestID, TraceID, KeyID string
	Team, Principal           string
	SessionID                 string
	ParentSessionID           string
	AgentID, TurnID           string
	SpanID, ParentSpanID      string
	FinishReasons             []string
	ToolName, ToolServer      string
	Status                    int
	DurationMS                int64
	// EventAt is the usage event's start (its occurred_at) for kind usage,
	// the execution start for kind tool.
	EventAt    time.Time
	ObservedAt time.Time
}

// RecordAgentStep stores the first observation of an event; a duplicate
// write of the same event keeps the first, so a late or repeated write never
// rewrites a step.
func (s *Store) RecordAgentStep(ctx context.Context, a AgentStep) error {
	if a.RequestID == "" || a.KeyID == "" || a.SessionID == "" || a.Kind != AgentStepUsage && a.Kind != AgentStepTool {
		return errors.New("agent step requires a kind, request, key and session")
	}
	if a.FinishReasons == nil {
		a.FinishReasons = []string{}
	}
	if a.DurationMS < 0 {
		a.DurationMS = 0
	}
	if a.EventAt.IsZero() {
		a.EventAt = a.ObservedAt
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_agent_steps(request_id,trace_id,key_id,kind,team,principal,session_id,parent_session_id,agent_id,turn_id,span_id,parent_span_id,finish_reasons,tool_name,tool_server,status,duration_ms,event_at,observed_at,organization_id)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,NULLIF($20,'')) ON CONFLICT DO NOTHING`,
		a.RequestID, a.TraceID, a.KeyID, a.Kind, a.Team, a.Principal, a.SessionID, nullable(a.ParentSessionID), nullable(a.AgentID), nullable(a.TurnID), a.SpanID, a.ParentSpanID, a.FinishReasons,
		nullable(a.ToolName), nullable(a.ToolServer), a.Status, a.DurationMS, a.EventAt, a.ObservedAt, a.Organization)
	return err
}

// Bounds of one session graph read.
const (
	AgentGraphStepLimit   = 200
	AgentGraphChildLimit  = 50
	AgentGraphParentLimit = 5
)

// AgentGraphStep is one step of the session: a usage event with its optional
// agent context, or an MCP tool execution. Recorded is false for a usage
// event without an agent row (the flag was off, the row was never written or
// the request predates it).
type AgentGraphStep struct {
	Kind            string
	At              time.Time
	RequestID       string
	TraceID         string
	KeyID           string
	Principal       string
	Team            string
	Operation       string
	Model           string
	Provider        string
	Status          int
	DurationMS      int64
	InputTokens     *int64
	OutputTokens    *int64
	Recorded        bool
	ParentSessionID string
	AgentID         string
	TurnID          string
	SpanID          string
	ParentSpanID    string
	FinishReasons   []string
	ToolName        string
	ToolServer      string
}

// AgentChildSession is a session whose steps assert this one as parent.
type AgentChildSession struct {
	SessionID string
	Steps     int64
	FirstAt   time.Time
	LastAt    time.Time
}

// AgentGraphRecords is what storage knows about one session inside the
// authorized team set and range. Teams nil means unscoped; an empty, non-nil
// slice matches nothing. The team predicate runs in SQL before every LIMIT.
type AgentGraphRecords struct {
	Steps          []AgentGraphStep
	StepsTruncated bool
	Parents        []string
	ParentsTrunc   bool
	ParentsVisible map[string]bool
	Children       []AgentChildSession
	ChildrenTrunc  bool
	ObservedAt     time.Time
}

// The reader's scope of a session's steps: its teams, and of each only the
// steps recorded in its current organization. A request log row names its
// organization; a tool step records none and is asked of the request log.
var (
	agentUsageScope = teamScopeRows("e.team", "e.organization_id", "$2")
	agentStepScope  = `($2::text[] IS NULL OR ` + requestRows("a.team", "a.request_id", "a.event_at", "a.organization_id", "$2") + `)`
)

// AgentSessionGraph returns pgx.ErrNoRows when the session has no authorized
// step in the range, so a missing and a foreign session answer alike.
func (s *Store) AgentSessionGraph(ctx context.Context, sessionID string, teams []string, from, to time.Time) (AgentGraphRecords, error) {
	out := AgentGraphRecords{Steps: []AgentGraphStep{}, Parents: []string{}, Children: []AgentChildSession{}, ParentsVisible: map[string]bool{}}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&out.ObservedAt); err != nil {
		return out, err
	}
	// The earliest steps are kept: a graph is read from its start.
	rows, err := tx.Query(ctx, `SELECT * FROM (
		SELECT 'usage' AS kind,e.occurred_at AS at,e.id AS ord,e.request_id,e.trace_id,e.key_id,e.principal,e.team,e.operation,e.model,e.provider,e.status,e.duration_ms,e.input_tokens,e.output_tokens,
			a.request_id IS NOT NULL,coalesce(a.parent_session_id,''),coalesce(a.agent_id,''),coalesce(a.turn_id,''),coalesce(a.span_id,''),coalesce(a.parent_span_id,''),coalesce(a.finish_reasons,'{}'),coalesce(a.tool_name,''),''::text
		FROM gateway_usage_events e
		LEFT JOIN gateway_agent_steps a ON a.kind='usage' AND a.request_id=e.request_id AND a.trace_id=e.trace_id AND a.key_id=e.key_id AND a.event_at=e.occurred_at AND a.session_id=e.session_id
		WHERE e.session_id=$1 AND `+agentUsageScope+` AND e.occurred_at>=$3 AND e.occurred_at<$4
		-- An MCP execution's request log row is its tool step below.
		AND e.operation NOT IN ('mcp_tools_call','mcp_tools_list','mcp_resources_list','mcp_resources_read')
		UNION ALL
		SELECT 'tool',a.observed_at,0,a.request_id,a.trace_id,a.key_id,a.principal,a.team,'mcp','','',a.status,a.duration_ms,NULL::bigint,NULL::bigint,
			true,coalesce(a.parent_session_id,''),coalesce(a.agent_id,''),coalesce(a.turn_id,''),a.span_id,a.parent_span_id,a.finish_reasons,coalesce(a.tool_name,''),coalesce(a.tool_server,'')
		FROM gateway_agent_steps a
		WHERE a.kind='tool' AND a.session_id=$1 AND `+agentStepScope+` AND a.observed_at>=$3 AND a.observed_at<$4
	) steps ORDER BY at,ord,request_id LIMIT $5`, sessionID, teams, from, to, AgentGraphStepLimit+1)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var st AgentGraphStep
		var ord int64
		if err := rows.Scan(&st.Kind, &st.At, &ord, &st.RequestID, &st.TraceID, &st.KeyID, &st.Principal, &st.Team, &st.Operation, &st.Model, &st.Provider, &st.Status, &st.DurationMS, &st.InputTokens, &st.OutputTokens,
			&st.Recorded, &st.ParentSessionID, &st.AgentID, &st.TurnID, &st.SpanID, &st.ParentSpanID, &st.FinishReasons, &st.ToolName, &st.ToolServer); err != nil {
			rows.Close()
			return out, err
		}
		if len(out.Steps) == AgentGraphStepLimit {
			out.StepsTruncated = true
			continue
		}
		out.Steps = append(out.Steps, st)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
	if len(out.Steps) == 0 {
		return out, pgx.ErrNoRows
	}
	seen := map[string]bool{}
	for _, st := range out.Steps {
		if st.ParentSessionID == "" || st.ParentSessionID == sessionID || seen[st.ParentSessionID] {
			continue
		}
		seen[st.ParentSessionID] = true
		if len(out.Parents) == AgentGraphParentLimit {
			out.ParentsTrunc = true
			continue
		}
		out.Parents = append(out.Parents, st.ParentSessionID)
	}
	// A parent session is offered as a link only when the reader can see a
	// step of it in the range; otherwise only its asserted ID is shown.
	if len(out.Parents) > 0 {
		visible, err := tx.Query(ctx, `SELECT DISTINCT e.session_id FROM gateway_usage_events e
			WHERE e.session_id = ANY($1::text[]) AND `+agentUsageScope+` AND e.occurred_at>=$3 AND e.occurred_at<$4
			UNION SELECT DISTINCT a.session_id FROM gateway_agent_steps a
			WHERE a.kind='tool' AND a.session_id = ANY($1::text[]) AND `+agentStepScope+` AND a.observed_at>=$3 AND a.observed_at<$4`, out.Parents, teams, from, to)
		if err != nil {
			return out, err
		}
		for visible.Next() {
			var id string
			if err := visible.Scan(&id); err != nil {
				visible.Close()
				return out, err
			}
			out.ParentsVisible[id] = true
		}
		visible.Close()
		if err := visible.Err(); err != nil {
			return out, err
		}
	}
	// Child sessions: other sessions whose authorized steps name this one as
	// parent. Their usage is listed apart and never added to this session.
	children, err := tx.Query(ctx, `SELECT a.session_id,count(*),min(a.observed_at),max(a.observed_at)
		FROM gateway_agent_steps a
		WHERE a.parent_session_id=$1 AND a.session_id<>$1 AND `+agentStepScope+` AND a.observed_at>=$3 AND a.observed_at<$4
		GROUP BY a.session_id ORDER BY min(a.observed_at),a.session_id LIMIT $5`, sessionID, teams, from, to, AgentGraphChildLimit+1)
	if err != nil {
		return out, err
	}
	defer children.Close()
	for children.Next() {
		var c AgentChildSession
		if err := children.Scan(&c.SessionID, &c.Steps, &c.FirstAt, &c.LastAt); err != nil {
			return out, err
		}
		if len(out.Children) == AgentGraphChildLimit {
			out.ChildrenTrunc = true
			continue
		}
		out.Children = append(out.Children, c)
	}
	if err := children.Err(); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

// PurgeOrphanAgentSteps deletes up to batch agent rows past their cutoff.
// A usage row goes once it is older than the oldest remaining usage event:
// usage retention deletes the oldest events first and a row is written after
// its event, so its event is gone and the table never outlives usage
// retention. A row whose event was deleted out of order stays invisible
// (usage rows are only read joined to their event) until it ages past that
// bound. Tool rows (written only with usage_analytics on) have no event to
// follow: with an active metadata retention policy (toolRetainDays > 0) they
// expire after the same number of days; while metadata is preserved they
// follow the oldest usage event, but never before 90 days, the longest read
// range. Without any usage event, usage rows older than a minute go. Each cutoff is one scalar
// computed first, so both deletes are bounded index ranges; every replica may
// run them and deletes are idempotent.
func (s *Store) PurgeOrphanAgentSteps(ctx context.Context, batch, toolRetainDays int) (int64, error) {
	var oldest *time.Time
	var now time.Time
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT min(occurred_at) FROM gateway_usage_events), now()`).Scan(&oldest, &now); err != nil {
		return 0, err
	}
	usageCutoff, toolCutoff := now.Add(-time.Minute), now.Add(-90*24*time.Hour)
	if oldest != nil {
		usageCutoff = *oldest
		if oldest.Before(toolCutoff) {
			toolCutoff = *oldest
		}
	}
	if toolRetainDays > 0 {
		toolCutoff = now.AddDate(0, 0, -toolRetainDays)
	}
	var total int64
	for _, step := range []struct {
		kind   string
		cutoff time.Time
	}{{AgentStepUsage, usageCutoff}, {AgentStepTool, toolCutoff}} {
		tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_agent_steps WHERE ctid IN (
			SELECT ctid FROM gateway_agent_steps WHERE kind=$1 AND observed_at < $2 ORDER BY observed_at LIMIT $3)`, step.kind, step.cutoff, batch)
		if err != nil {
			return total, err
		}
		total += tag.RowsAffected()
	}
	return total, nil
}
