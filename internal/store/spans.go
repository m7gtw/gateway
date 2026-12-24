package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/m7gtw/gateway/internal/usagerepo"

	"github.com/m7gtw/gateway/internal/config"
)

// The span store. gateway_spans holds one row per
// gateway step of a request, range-partitioned by day on started_at so that
// retention drops whole partitions instead of deleting rows. Rows carry no
// content: identifiers, timing, status, tokens, the ledger cost of the step
// and a typed attribute allowlist. Trace and session summaries are derived
// data, kept up to date by the writer in the same transaction as the spans
// and rebuildable from them.

// Span kinds (fixed taxonomy). helper calls are request spans with origin
// helper; judge and app are produced by later slices (judge runs, OTLP
// ingest) and accepted by the table already.
const (
	SpanKindRequest         = "request"
	SpanKindRouting         = "routing"
	SpanKindProviderAttempt = "provider_attempt"
	SpanKindCache           = "cache"
	SpanKindGuardrail       = "guardrail"
	SpanKindTool            = "tool"
	SpanKindJudge           = "judge"
	SpanKindHelper          = "helper"
	SpanKindApp             = "app"
)

// SpanKinds lists the kinds in display order.
var SpanKinds = []string{SpanKindRequest, SpanKindRouting, SpanKindProviderAttempt, SpanKindCache, SpanKindGuardrail, SpanKindTool, SpanKindJudge, SpanKindHelper, SpanKindApp}

// SpanTraceLimit bounds the spans one trace read returns.
const SpanTraceLimit = 2000

const spanColumnsDDL = `
 team_id TEXT NOT NULL CHECK(char_length(team_id)<=256),
 trace_id TEXT NOT NULL CHECK(char_length(trace_id)=32),
 span_id TEXT NOT NULL CHECK(char_length(span_id)=16),
 parent_span_id TEXT CHECK(char_length(parent_span_id)=16),
 trace_source TEXT NOT NULL CHECK(trace_source IN('gateway','caller')),
 caller_trace_id TEXT CHECK(char_length(caller_trace_id)=32),
 caller_parent_span_id TEXT CHECK(char_length(caller_parent_span_id)=16),
 request_id TEXT CHECK(char_length(request_id) BETWEEN 1 AND 256),
 usage_id BIGINT,
 attempt SMALLINT CHECK(attempt BETWEEN 1 AND 100),
 kind TEXT NOT NULL CHECK(kind IN('request','routing','provider_attempt','cache','guardrail','tool','judge','helper','app')),
 subkind TEXT CHECK(char_length(subkind) BETWEEN 1 AND 64),
 name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 200),
 origin TEXT NOT NULL CHECK(origin IN('app','evaluation','experiment','playground','helper','shadow')),
 started_at TIMESTAMPTZ NOT NULL,
 duration_us BIGINT NOT NULL CHECK(duration_us>=0),
 status TEXT NOT NULL CHECK(status IN('ok','error','unset')),
 http_status INT CHECK(http_status BETWEEN 100 AND 599),
 error_code TEXT CHECK(char_length(error_code) BETWEEN 1 AND 64),
 model TEXT CHECK(char_length(model)<=256),
 provider TEXT CHECK(char_length(provider)<=256),
 provider_model TEXT CHECK(char_length(provider_model)<=256),
 input_tokens BIGINT CHECK(input_tokens>=0),
 output_tokens BIGINT CHECK(output_tokens>=0),
 cache_read_tokens BIGINT CHECK(cache_read_tokens>=0),
 cache_write_tokens BIGINT CHECK(cache_write_tokens>=0),
 reasoning_tokens BIGINT CHECK(reasoning_tokens>=0),
 cost_state TEXT NOT NULL CHECK(cost_state IN('known','partial','unknown','none')),
 cost_usd NUMERIC CHECK(cost_usd>=0),
 key_id TEXT, principal TEXT, session_id TEXT, end_user TEXT,
 customer_org TEXT, customer_team TEXT, customer_member TEXT,
 tags JSONB CHECK(tags IS NULL OR octet_length(tags::text)<=4096),
 capture_id TEXT,
 attributes JSONB CHECK(attributes IS NULL OR octet_length(attributes::text)<=32768),
 events JSONB CHECK(events IS NULL OR jsonb_array_length(events)<=16),
 links JSONB CHECK(links IS NULL OR jsonb_array_length(links)<=8),
 issues JSONB,
 written_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 CHECK(cost_state<>'known' OR cost_usd IS NOT NULL),
 CHECK(cost_state<>'none' OR cost_usd IS NULL)`

// v197: the span table (partitioned by day, no partition yet: the writer
// and the maintenance pass create them), the retained copy of annotated
// traces, the summaries, the runtime override and the analytics store copy
// state of the spans (cursor, gaps and change log, as for usage events).
//
// Every index on gateway_spans is paid on each span written, so it keeps
// only those a reader uses: the trace (every trace and span read), the
// request and session lookups (partial, request spans only) and copy_id. No
// primary key: the writer generates the identifiers and never writes a
// request twice, and no reader needs one. copy_id stays a B-tree, not a
// BRIN: the copy reads the lowest identifiers after its cursor with a limit,
// and over a backlog a BRIN would read and sort the whole backlog on every
// pass. The identifier CHECKs test length, not a hex pattern: a regular
// expression per identifier was a third of the insert's CPU. The summaries'
// time index is a BRIN on first_at, which only retention reads; their
// updates then touch one index, the primary key.
// v198: the request log rows and the spans keep the team's
// organization, so each carries the whole identity hierarchy (key,
// principal, team, organization) without a join. A column added to the
// partitioned parent reaches every partition; no backfill (older rows keep
// NULL, read as no organization).
func migrateIdentityOrganization(ctx context.Context, tx pgx.Tx) error {
	// The bound is added NOT VALID: a CHECK on ADD COLUMN would scan every
	// existing row under an exclusive lock and stall usage writes during the
	// upgrade (as v147 avoided). The partitioned span table takes none: the
	// writer bounds the value it copies.
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_usage_events ADD COLUMN IF NOT EXISTS organization_id TEXT;
ALTER TABLE gateway_usage_events ADD CONSTRAINT gateway_usage_events_organization_id_len CHECK(char_length(organization_id)<=256) NOT VALID;
ALTER TABLE gateway_spans ADD COLUMN IF NOT EXISTS organization_id TEXT;
ALTER TABLE gateway_spans_retained ADD COLUMN IF NOT EXISTS organization_id TEXT;
ALTER TABLE gateway_spans_retained ADD CONSTRAINT gateway_spans_retained_organization_id_len CHECK(char_length(organization_id)<=256) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(198)`)
	return err
}

func migrateSpanStore(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=197)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `CREATE SEQUENCE gateway_spans_copy_seq;
CREATE TABLE gateway_spans(
 copy_id BIGINT NOT NULL DEFAULT nextval('gateway_spans_copy_seq'),`+spanColumnsDDL+`) PARTITION BY RANGE(started_at);
CREATE INDEX gateway_spans_trace_idx ON gateway_spans(trace_id);
CREATE INDEX gateway_spans_request_idx ON gateway_spans(request_id) WHERE kind='request';
CREATE INDEX gateway_spans_session_idx ON gateway_spans(session_id,started_at) WHERE kind='request' AND session_id IS NOT NULL;
CREATE INDEX gateway_spans_copy_idx ON gateway_spans(copy_id);
CREATE TABLE gateway_spans_retained(
 copy_id BIGINT NOT NULL,`+spanColumnsDDL+`,
 retained_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(trace_id,span_id,started_at));
CREATE INDEX gateway_spans_retained_team_idx ON gateway_spans_retained(team_id,trace_id);
CREATE INDEX gateway_spans_retained_request_idx ON gateway_spans_retained(request_id) WHERE request_id IS NOT NULL;
CREATE TABLE gateway_trace_summaries(
 team_id TEXT NOT NULL,
 trace_id TEXT NOT NULL CHECK(char_length(trace_id)=32),
 first_at TIMESTAMPTZ NOT NULL,
 last_at TIMESTAMPTZ NOT NULL,
 root_span_id TEXT, root_request_id TEXT, root_name TEXT, root_origin TEXT,
 spans INT NOT NULL DEFAULT 0 CHECK(spans>=0),
 requests INT NOT NULL DEFAULT 0 CHECK(requests>=0),
 llm_calls INT NOT NULL DEFAULT 0 CHECK(llm_calls>=0),
 tool_calls INT NOT NULL DEFAULT 0 CHECK(tool_calls>=0),
 errors INT NOT NULL DEFAULT 0 CHECK(errors>=0),
 fell_back BOOLEAN NOT NULL DEFAULT false,
 cache_hits INT NOT NULL DEFAULT 0 CHECK(cache_hits>=0),
 guardrail_flags INT NOT NULL DEFAULT 0 CHECK(guardrail_flags>=0),
 dropped_spans INT NOT NULL DEFAULT 0 CHECK(dropped_spans>=0),
 cost_state TEXT NOT NULL CHECK(cost_state IN('known','partial','unknown','none')),
 cost_usd NUMERIC CHECK(cost_usd>=0),
 input_tokens BIGINT, output_tokens BIGINT,
 models TEXT[] NOT NULL DEFAULT '{}',
 session_id TEXT, end_user TEXT,
 origin TEXT NOT NULL,
 eval_failed INT NOT NULL DEFAULT 0, eval_passed INT NOT NULL DEFAULT 0, eval_neutral INT NOT NULL DEFAULT 0,
 eval_error INT NOT NULL DEFAULT 0, eval_pending INT NOT NULL DEFAULT 0,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(team_id,trace_id));
CREATE INDEX gateway_trace_summaries_first_idx ON gateway_trace_summaries USING brin(first_at);
CREATE TABLE gateway_session_summaries(
 team_id TEXT NOT NULL,
 session_id TEXT NOT NULL,
 first_at TIMESTAMPTZ NOT NULL,
 last_at TIMESTAMPTZ NOT NULL,
 traces INT NOT NULL DEFAULT 0 CHECK(traces>=0),
 requests INT NOT NULL DEFAULT 0 CHECK(requests>=0),
 cost_state TEXT NOT NULL CHECK(cost_state IN('known','partial','unknown','none')),
 cost_usd NUMERIC CHECK(cost_usd>=0),
 tokens BIGINT,
 end_user TEXT, parent_session_id TEXT, first_trace_id TEXT,
 agents TEXT[] NOT NULL DEFAULT '{}',
 eval_failed INT NOT NULL DEFAULT 0, eval_passed INT NOT NULL DEFAULT 0, eval_neutral INT NOT NULL DEFAULT 0,
 eval_error INT NOT NULL DEFAULT 0, eval_pending INT NOT NULL DEFAULT 0,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(team_id,session_id));
CREATE INDEX gateway_session_summaries_first_idx ON gateway_session_summaries USING brin(first_at);
CREATE TABLE gateway_span_store_override(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL);
CREATE TABLE gateway_span_copy_erasures(
 seq BIGSERIAL PRIMARY KEY,
 team_id TEXT NOT NULL,
 subject_kind TEXT NOT NULL CHECK(subject_kind IN('end_user','customer_member')),
 subject TEXT NOT NULL,
 logged_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
CREATE TABLE gateway_span_copy_state(
 id SMALLINT PRIMARY KEY CHECK(id=1),
 enabled BOOLEAN NOT NULL DEFAULT false,
 truncate_pending BOOLEAN NOT NULL DEFAULT false,
 cursor_id BIGINT NOT NULL DEFAULT 0 CHECK(cursor_id>=0),
 caught_up_through TIMESTAMPTZ,
 last_pass_at TIMESTAMPTZ,
 last_error TEXT CHECK(last_error ~ '^[a-z][a-z0-9_]{0,63}$'),
 last_error_at TIMESTAMPTZ,
 copied_total BIGINT NOT NULL DEFAULT 0 CHECK(copied_total>=0),
 resets BIGINT NOT NULL DEFAULT 0 CHECK(resets>=0),
 enable_xid xid8);
INSERT INTO gateway_span_copy_state(id) VALUES(1);
CREATE TABLE gateway_span_copy_gaps(
 from_id BIGINT PRIMARY KEY,
 to_id BIGINT NOT NULL,
 first_seen TIMESTAMPTZ NOT NULL,
 fence_xid xid8 NOT NULL,
 CHECK(from_id>0 AND to_id>=from_id));
CREATE TABLE gateway_span_copy_changes(
 seq BIGSERIAL PRIMARY KEY,
 event_id BIGINT NOT NULL,
 logged_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
CREATE FUNCTION gateway_span_copy_log() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF EXISTS (SELECT 1 FROM gateway_span_copy_state WHERE id=1 AND enabled) THEN
  INSERT INTO gateway_span_copy_changes(event_id) SELECT copy_id FROM changed_rows;
 END IF;
 RETURN NULL;
END $$;
CREATE TRIGGER gateway_span_copy_update AFTER UPDATE ON gateway_spans REFERENCING OLD TABLE AS changed_rows FOR EACH STATEMENT EXECUTE FUNCTION gateway_span_copy_log();
CREATE TRIGGER gateway_span_copy_delete AFTER DELETE ON gateway_spans REFERENCING OLD TABLE AS changed_rows FOR EACH STATEMENT EXECUTE FUNCTION gateway_span_copy_log();
INSERT INTO gateway_schema_migrations(version) VALUES(197)`)
	return err
}

// spanStoreOverride reads the runtime policy override, nil when the YAML
// is in force.
func spanStoreOverride(ctx context.Context, tx pgx.Tx) (*config.SpanStorePolicy, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT body FROM gateway_span_store_override WHERE id=1`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var value config.SpanStorePolicy
	if json.Unmarshal(raw, &value) != nil {
		return nil, errors.New("invalid persisted span store override")
	}
	return &value, nil
}

// ErrSpanStorePolicyNotFound: a revert with no stored override.
var ErrSpanStorePolicyNotFound = errors.New("span store override not found")

// SetSpanStorePolicy stores (value) or removes (nil) the runtime override
// under the global configuration CAS lock, with the actor's audit row. The
// gateway validates its whole candidate before calling it.
func (s *Store) SetSpanStorePolicy(ctx context.Context, value *config.SpanStorePolicy, expected int64, requestID string) (int64, error) {
	if value != nil {
		if err := value.Validate(); err != nil {
			return 0, err
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, err
	}
	if version != expected {
		return version, ErrConflict
	}
	action := "span_store.revert"
	if value == nil {
		result, err := tx.Exec(ctx, `DELETE FROM gateway_span_store_override WHERE id=1`)
		if err != nil {
			return 0, err
		}
		if result.RowsAffected() == 0 {
			return version, ErrSpanStorePolicyNotFound
		}
	} else {
		action = "span_store.set"
		raw, err := json.Marshal(value)
		if err != nil {
			return 0, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_span_store_override(id,body) VALUES(1,$1) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body`, raw); err != nil {
			return 0, err
		}
	}
	version++
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,'span_store',$2,$3,$4)`, action, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}

// SpanRow is one stored span. Empty strings are stored as NULL.
type SpanRow struct {
	TeamID string `json:"-"`
	// OrganizationID is the team's organization (organizations on), so a
	// span joins the whole identity hierarchy without a lookup.
	OrganizationID     string            `json:"organization_id,omitempty"`
	TraceID            string            `json:"trace_id"`
	SpanID             string            `json:"span_id"`
	ParentSpanID       string            `json:"parent_span_id,omitempty"`
	TraceSource        string            `json:"trace_source"`
	CallerTraceID      string            `json:"caller_trace_id,omitempty"`
	CallerParentSpanID string            `json:"caller_parent_span_id,omitempty"`
	RequestID          string            `json:"request_id,omitempty"`
	UsageID            *int64            `json:"-"`
	Attempt            *int16            `json:"attempt,omitempty"`
	Kind               string            `json:"kind"`
	Subkind            string            `json:"subkind,omitempty"`
	Name               string            `json:"name"`
	Origin             string            `json:"origin"`
	StartedAt          time.Time         `json:"started_at"`
	DurationUS         int64             `json:"duration_us"`
	Status             string            `json:"status"`
	HTTPStatus         *int              `json:"http_status,omitempty"`
	ErrorCode          string            `json:"error_code,omitempty"`
	Model              string            `json:"model,omitempty"`
	Provider           string            `json:"provider,omitempty"`
	ProviderModel      string            `json:"provider_model,omitempty"`
	InputTokens        *int64            `json:"input_tokens,omitempty"`
	OutputTokens       *int64            `json:"output_tokens,omitempty"`
	CacheReadTokens    *int64            `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens   *int64            `json:"cache_write_tokens,omitempty"`
	ReasoningTokens    *int64            `json:"reasoning_tokens,omitempty"`
	CostState          string            `json:"cost_state"`
	CostUSD            *string           `json:"cost_usd,omitempty"`
	KeyID              string            `json:"key_id,omitempty"`
	Principal          string            `json:"principal,omitempty"`
	SessionID          string            `json:"session_id,omitempty"`
	EndUser            string            `json:"end_user,omitempty"`
	CustomerOrg        string            `json:"customer_org,omitempty"`
	CustomerTeam       string            `json:"customer_team,omitempty"`
	CustomerMember     string            `json:"customer_member,omitempty"`
	Tags               map[string]string `json:"tags,omitempty"`
	CaptureID          string            `json:"capture_id,omitempty"`
	Attributes         json.RawMessage   `json:"attributes,omitempty"`
	Events             json.RawMessage   `json:"events,omitempty"`
	Links              json.RawMessage   `json:"links,omitempty"`
	WrittenAt          time.Time         `json:"written_at"`
	// The facts below feed the summaries; they are not columns.
	FellBack         bool   `json:"-"`
	CacheHit         bool   `json:"-"`
	GuardrailFlagged bool   `json:"-"`
	LLMCall          bool   `json:"-"`
	ParentSessionID  string `json:"-"`
	AgentID          string `json:"-"`
	// AgentVersion is the agent's version on a request span
	// (agent_insights): written to the version catalogue.
	AgentVersion *AgentVersionFacts `json:"-"`
	DroppedSpans int                `json:"-"`
	// AppServed marks an application span whose call a gateway
	// request span served: the ledger's cost is counted, not the span's.
	AppServed bool `json:"-"`
	// CostResolved: usage_id and cost are already set from the request's
	// own write (ApplyRequestLedger, ApplyNoLedger); the writer reads the
	// ledger back only for rows without it.
	CostResolved bool `json:"-"`
}

var spanCopyColumns = []string{"team_id", "trace_id", "span_id", "parent_span_id", "trace_source", "caller_trace_id", "caller_parent_span_id", "request_id", "usage_id", "attempt", "kind", "subkind", "name", "origin", "started_at", "duration_us", "status", "http_status", "error_code",
	"model", "provider", "provider_model", "input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens", "reasoning_tokens", "cost_state", "cost_usd", "key_id", "principal", "session_id", "end_user", "customer_org", "customer_team", "customer_member", "tags", "capture_id", "attributes", "events", "links", "organization_id"}

func nullText(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func nullNumeric(v *string) (any, error) {
	if v == nil {
		return nil, nil
	}
	var n pgtype.Numeric
	if err := n.Scan(*v); err != nil {
		return nil, err
	}
	return n, nil
}

func (r SpanRow) copyValues() ([]any, error) {
	cost, err := nullNumeric(r.CostUSD)
	if err != nil {
		return nil, err
	}
	var tags any
	if len(r.Tags) > 0 {
		b, err := json.Marshal(r.Tags)
		if err != nil {
			return nil, err
		}
		tags = string(b)
	}
	return []any{r.TeamID, r.TraceID, r.SpanID, nullText(r.ParentSpanID), r.TraceSource, nullText(r.CallerTraceID), nullText(r.CallerParentSpanID), nullText(r.RequestID), r.UsageID, r.Attempt, r.Kind, nullText(r.Subkind), r.Name, r.Origin, r.StartedAt, r.DurationUS, r.Status, r.HTTPStatus, nullText(r.ErrorCode),
		nullText(r.Model), nullText(r.Provider), nullText(r.ProviderModel), r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheWriteTokens, r.ReasoningTokens, r.CostState, cost, nullText(r.KeyID), nullText(r.Principal), nullText(r.SessionID), nullText(r.EndUser),
		nullText(r.CustomerOrg), nullText(r.CustomerTeam), nullText(r.CustomerMember), tags, nullText(r.CaptureID), nullJSON(r.Attributes), nullJSON(r.Events), nullJSON(r.Links), nullText(r.OrganizationID)}, nil
}

// spanPool is the span writer's own small pool (spans.max_connections), so
// span writes can never take a connection the request path waits for.
type spanPool struct {
	mu   sync.Mutex
	pool *pgxpool.Pool
	size int
}

func (p *spanPool) get(ctx context.Context, shared *pgxpool.Pool, size int) (*pgxpool.Pool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pool != nil {
		return p.pool, nil
	}
	cfg := sidePoolConfig(shared)
	if size < 1 {
		size = 1
	}
	cfg.MaxConns, cfg.MinConns = int32(size), 0 // #nosec G115 -- bounded by spans.max_connections (1-16)
	cfg.ConnConfig.RuntimeParams["application_name"] = "m7gtw-span-writer"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	p.pool, p.size = pool, size
	return pool, nil
}

func (p *spanPool) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pool != nil {
		p.pool.Close()
		p.pool = nil
	}
}

// SpanPartitionName is the daily partition holding day (UTC).
func SpanPartitionName(day time.Time) string {
	return "gateway_spans_p" + day.UTC().Format("20060102")
}

const spanPartitionLock int64 = 714662197

// EnsureSpanPartitions creates the daily partitions of the given days that
// do not exist yet. Concurrent replicas serialize on an advisory lock, so
// two writers never race on the same CREATE.
func (s *Store) EnsureSpanPartitions(ctx context.Context, days []time.Time, connections int) error {
	pool, err := s.spanPool.get(ctx, s.pool, connections)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, spanPartitionLock); err != nil {
		return err
	}
	for _, d := range days {
		day := time.Date(d.UTC().Year(), d.UTC().Month(), d.UTC().Day(), 0, 0, 0, 0, time.UTC)
		name := SpanPartitionName(day)
		if seen[name] {
			continue
		}
		seen[name] = true
		// The name and bounds are built from a date only, never from input.
		if _, err = tx.Exec(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s PARTITION OF gateway_spans FOR VALUES FROM ('%s') TO ('%s')`, name, day.Format(time.RFC3339), day.AddDate(0, 0, 1).Format(time.RFC3339))); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// SpanPartition is one daily partition with its planner row estimate.
type SpanPartition struct {
	Name         string    `json:"name"`
	Day          time.Time `json:"day"`
	EstimateRows int64     `json:"estimated_rows"`
}

// SpanPartitions lists the partitions, oldest first.
func (s *Store) SpanPartitions(ctx context.Context) ([]SpanPartition, error) {
	rows, err := s.pool.Query(ctx, `SELECT c.relname,greatest(c.reltuples,0)::bigint FROM pg_inherits i JOIN pg_class c ON c.oid=i.inhrelid WHERE i.inhparent='gateway_spans'::regclass ORDER BY c.relname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SpanPartition{}
	for rows.Next() {
		var p SpanPartition
		if err := rows.Scan(&p.Name, &p.EstimateRows); err != nil {
			return nil, err
		}
		day, err := time.Parse("20060102", strings.TrimPrefix(p.Name, "gateway_spans_p"))
		if err != nil {
			continue
		}
		p.Day = day
		out = append(out, p)
	}
	return out, rows.Err()
}

// SpanRetentionResult is what one retention pass did.
type SpanRetentionResult struct {
	DroppedPartitions []string `json:"dropped_partitions"`
	RetainedSpans     int64    `json:"retained_spans"`
	RetainedFull      bool     `json:"retained_full"`
	DeletedTraces     int64    `json:"deleted_trace_summaries"`
	DeletedSessions   int64    `json:"deleted_session_summaries"`
}

// annotatedSpanFilter selects the spans of traces a person annotated or
// queued for review: their requests have a human score or a review queue
// item, or the trace or one of its spans is itself a queue item.
// Those traces outlive normal retention in gateway_spans_retained.
const annotatedSpanFilter = `(p.team_id,p.trace_id) IN (SELECT DISTINCT q.team_id,q.trace_id FROM %[1]s q WHERE (q.request_id IS NOT NULL AND (
 EXISTS(SELECT 1 FROM gateway_eval_scores sc WHERE sc.team_id=q.team_id AND (sc.target_type='request' AND sc.target_id=q.request_id OR sc.request_id=q.request_id) AND sc.source IN('annotation','human'))
 OR EXISTS(SELECT 1 FROM gateway_eval_queue_items qi JOIN gateway_eval_queues qq ON qq.id=qi.queue_id WHERE qq.team_id=q.team_id AND qi.target_type='request' AND qi.target_id=q.request_id)))
 OR EXISTS(SELECT 1 FROM gateway_eval_queue_items qi JOIN gateway_eval_queues qq ON qq.id=qi.queue_id WHERE qq.team_id=q.team_id AND qi.target_type IN('trace','span') AND split_part(qi.target_id,'/',1)=q.trace_id))`

// DropSpanPartitionsBefore drops every daily partition whose whole day is
// before cutoff, after copying the spans of annotated traces into the
// retained table (bounded by retainedMax traces), and deletes the
// summaries last updated before cutoff whose trace is not retained.
func (s *Store) DropSpanPartitionsBefore(ctx context.Context, cutoff time.Time, retainedMax int) (SpanRetentionResult, error) {
	out := SpanRetentionResult{DroppedPartitions: []string{}}
	parts, err := s.SpanPartitions(ctx)
	if err != nil {
		return out, err
	}
	for _, p := range parts {
		// Only a partition whose whole day ended by the cutoff goes.
		if p.Day.AddDate(0, 0, 1).After(cutoff) {
			continue
		}
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return out, err
		}
		if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, spanPartitionLock); err != nil {
			tx.Rollback(ctx)
			return out, err
		}
		var held int
		if err = tx.QueryRow(ctx, `SELECT count(DISTINCT (team_id,trace_id)) FROM gateway_spans_retained`).Scan(&held); err != nil {
			tx.Rollback(ctx)
			return out, err
		}
		if room := retainedMax - held; room > 0 {
			tag, err := tx.Exec(ctx, fmt.Sprintf(`INSERT INTO gateway_spans_retained(copy_id,`+spanColumnNames+`,retained_at) SELECT p.copy_id,p.`+strings.ReplaceAll(spanColumnNames, ",", ",p.")+`,clock_timestamp() FROM %[1]s p WHERE `+annotatedSpanFilter+`
 AND (p.team_id,p.trace_id) IN (SELECT DISTINCT p2.team_id,p2.trace_id FROM %[1]s p2 WHERE `+strings.ReplaceAll(annotatedSpanFilter, "(p.team_id,p.trace_id)", "(p2.team_id,p2.trace_id)")+` LIMIT $1) ON CONFLICT DO NOTHING`, p.Name), room)
			if err != nil {
				tx.Rollback(ctx)
				return out, err
			}
			out.RetainedSpans += tag.RowsAffected()
		} else if retainedMax > 0 {
			var annotated bool
			if err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT EXISTS(SELECT 1 FROM %[1]s p WHERE `+annotatedSpanFilter+`)`, p.Name)).Scan(&annotated); err != nil {
				tx.Rollback(ctx)
				return out, err
			}
			out.RetainedFull = out.RetainedFull || annotated
		}
		if _, err = tx.Exec(ctx, `DROP TABLE IF EXISTS `+pgx.Identifier{p.Name}.Sanitize()); err != nil {
			tx.Rollback(ctx)
			return out, err
		}
		if err = tx.Commit(ctx); err != nil {
			return out, err
		}
		out.DroppedPartitions = append(out.DroppedPartitions, p.Name)
	}
	// first_at <= last_at: the BRIN on first_at narrows the scan.
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_trace_summaries t WHERE t.first_at < $1 AND t.last_at < $1 AND NOT EXISTS(SELECT 1 FROM gateway_spans_retained r WHERE r.team_id=t.team_id AND r.trace_id=t.trace_id)`, cutoff)
	if err != nil {
		return out, err
	}
	out.DeletedTraces = tag.RowsAffected()
	if tag, err = s.pool.Exec(ctx, `DELETE FROM gateway_session_org_summaries WHERE first_at < $1 AND last_at < $1`, cutoff); err != nil {
		return out, err
	}
	out.DeletedSessions = tag.RowsAffected()
	if _, err = s.pool.Exec(ctx, `DELETE FROM gateway_agent_versions WHERE last_at < $1`, cutoff); err != nil {
		return out, err
	}
	// The table of the previous release (before migration 281), no longer
	// written by this one, follows the same retention.
	if _, err = s.pool.Exec(ctx, `DELETE FROM gateway_session_summaries WHERE first_at < $1 AND last_at < $1`, cutoff); err != nil {
		return out, err
	}
	return out, nil
}

// SpanWriteResult is what one batch write did.
type SpanWriteResult struct {
	Written int
	// OverTrace counts spans dropped because their trace already holds
	// spans.max_spans_per_trace spans, by kind.
	OverTrace map[string]int
	// DroppedTraces are the (team, trace) pairs whose spans of the batch
	// were left out by that bound: the bound is decided per trace, so a
	// caller knows which of its rows the store does not hold (the live
	// evaluators match only what was written).
	DroppedTraces map[[2]string]bool
	// LedgerReads counts the requests whose cost was read back from the
	// ledger because the request did not carry it.
	LedgerReads int
	// LockTimeouts counts batches written without their traces' ingest
	// locks because an upload held one past the lock timeout.
	LockTimeouts int
}

// usageCost is the ledger of one request as the writer reads it.
type usageCost struct {
	id     int64
	state  string
	amount *string
	lines  map[int16]chargeLineCost
}

type chargeLineCost struct {
	State        string  `json:"s"`
	Amount       *string `json:"u"`
	InputTokens  *int64  `json:"i"`
	OutputTokens *int64  `json:"o"`
}

// resolveSpanCosts fills usage_id and the ledger cost of request and
// provider attempt spans from the usage event of their request (the
// latest one of a reused request ID, as the journey reads it), its
// valuation and its charge lines. A request span costs the valuation, or
// the sum of its known lines when the valuation is partial or unknown; an
// attempt costs its own line, or the whole valuation when the request made
// one send. Unknown is never zero.
func resolveSpanCosts(ctx context.Context, tx pgx.Tx, rows []SpanRow) (int, error) {
	var ids, teams, organizations []string
	seen := map[[3]string]bool{}
	since := time.Now()
	for _, r := range rows {
		if r.CostResolved || r.RequestID == "" || r.Kind != SpanKindRequest && r.Kind != SpanKindProviderAttempt {
			continue
		}
		if r.StartedAt.Before(since) {
			since = r.StartedAt
		}
		k := [3]string{r.RequestID, r.TeamID, r.OrganizationID}
		if !seen[k] {
			seen[k] = true
			ids, teams, organizations = append(ids, r.RequestID), append(teams, r.TeamID), append(organizations, r.OrganizationID)
		}
	}
	if len(ids) == 0 {
		return 0, nil
	}
	q, err := tx.Query(ctx, `SELECT DISTINCT ON (e.request_id,e.team,k.organization_id) e.request_id,e.team,k.organization_id,e.id,coalesce(v.state,''),v.amount_usd::text,
 (SELECT json_object_agg(l.attempt,json_build_object('s',l.state,'u',l.amount_usd::text,'i',l.input_tokens,'o',l.output_tokens)) FROM gateway_usage_charge_lines l WHERE l.usage_id=e.id)
 FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id
 JOIN unnest($1::text[],$2::text[],$3::text[]) AS k(request_id,team,organization_id) ON k.request_id=e.request_id AND k.team=e.team AND k.organization_id=coalesce(e.organization_id,'')
 WHERE e.occurred_at >= $4::timestamptz - interval '1 minute'
 ORDER BY e.request_id,e.team,k.organization_id,e.occurred_at DESC,e.id DESC`, ids, teams, organizations, since)
	if err != nil {
		return 0, err
	}
	costs := map[[3]string]*usageCost{}
	for q.Next() {
		var rid, team, organization string
		c := &usageCost{}
		var lines []byte
		if err := q.Scan(&rid, &team, &organization, &c.id, &c.state, &c.amount, &lines); err != nil {
			q.Close()
			return 0, err
		}
		if len(lines) > 0 {
			var raw map[string]chargeLineCost
			if err := json.Unmarshal(lines, &raw); err != nil {
				q.Close()
				return 0, err
			}
			c.lines = map[int16]chargeLineCost{}
			for k, v := range raw {
				var n int16
				if _, err := fmt.Sscan(k, &n); err == nil {
					c.lines[n] = v
				}
			}
		}
		costs[[3]string{rid, team, organization}] = c
	}
	q.Close()
	if err := q.Err(); err != nil {
		return 0, err
	}
	for i := range rows {
		r := &rows[i]
		if r.CostResolved || r.Kind != SpanKindRequest && r.Kind != SpanKindProviderAttempt || r.RequestID == "" {
			continue
		}
		applyUsageCost(r, costs[[3]string{r.RequestID, r.TeamID, r.OrganizationID}])
	}
	return len(ids), nil
}

// applyUsageCost sets one row's usage_id and ledger cost from its request's
// usage event (nil: no usage event, the cost is unknown). The read-back and
// the in-memory path (ApplyRequestLedger) share it, so both value a span the
// same way.
func applyUsageCost(r *SpanRow, c *usageCost) {
	r.CostResolved = true
	if c == nil {
		if r.Kind == SpanKindRequest || r.LLMCall {
			r.CostState, r.CostUSD = "unknown", nil
		}
		return
	}
	if r.Kind == SpanKindRequest {
		if c.id > 0 {
			id := c.id
			r.UsageID = &id
		}
		r.CostState, r.CostUSD = requestCost(c)
		return
	}
	if !r.LLMCall || r.Attempt == nil {
		return
	}
	if l, ok := c.lines[*r.Attempt]; ok {
		r.CostState, r.CostUSD = l.State, l.Amount
		if r.InputTokens == nil {
			r.InputTokens = l.InputTokens
		}
		if r.OutputTokens == nil {
			r.OutputTokens = l.OutputTokens
		}
		return
	}
	if len(c.lines) == 0 {
		// One send: the attempt is the whole request.
		r.CostState, r.CostUSD = requestCost(c)
		return
	}
	r.CostState, r.CostUSD = "unknown", nil
}

// ApplyRequestLedger values the rows of one request from the usage row the
// request itself wrote (UsageRecordObserver): no read-back. A request that
// wrote no valuation (valuation off) has an unknown cost, never zero.
func ApplyRequestLedger(rows []SpanRow, o *UsageRecordObserver) {
	c := &usageCost{id: o.UsageID}
	if v := o; v.Valued {
		c.state, c.amount = v.State, v.AmountUSD
		if c.state != "known" && c.state != usagerepo.ValuationEstimated {
			c.amount = nil
		}
		if len(v.Lines) > 0 {
			c.lines = make(map[int16]chargeLineCost, len(v.Lines))
			for _, l := range v.Lines {
				line := chargeLineCost{State: l.State, Amount: l.AmountUSD, InputTokens: l.InputTokens, OutputTokens: l.OutputTokens}
				if line.State != "known" && line.State != usagerepo.ValuationEstimated {
					line.Amount = nil
				}
				c.lines[int16(l.Attempt)] = line // #nosec G115 -- attempts are 1-100 by the charge line bound
			}
		}
	}
	for i := range rows {
		if rows[i].Kind == SpanKindRequest || rows[i].Kind == SpanKindProviderAttempt {
			applyUsageCost(&rows[i], c)
		}
	}
}

// ApplyNoLedger marks a request that wrote no usage row (or whose write
// failed): its cost is unknown, without a read.
func ApplyNoLedger(rows []SpanRow) {
	for i := range rows {
		if rows[i].Kind == SpanKindRequest || rows[i].Kind == SpanKindProviderAttempt {
			applyUsageCost(&rows[i], nil)
		}
	}
}

func requestCost(c *usageCost) (string, *string) {
	switch c.state {
	case "known":
		return "known", c.amount
	case usagerepo.ValuationEstimated:
		return usagerepo.ValuationEstimated, c.amount
	case "":
		return "unknown", nil
	case usagerepo.ValuationCovered:
		// Paid by the person's own provider plan: the request has
		// no cost to show, and that is not an unknown one.
		return "none", nil
	}
	// Partial or unknown valuation: the known lines are still exact.
	var known []string
	all := len(c.lines) > 0
	for _, l := range c.lines {
		if l.Amount != nil {
			all = all && l.State == "known"
			known = append(known, *l.Amount)
		} else {
			all = false
		}
	}
	if len(known) == 0 {
		return "unknown", nil
	}
	sum := addDecimals(known)
	if all {
		return "known", &sum
	}
	return "partial", &sum
}

// addDecimals sums decimal strings exactly (the ledger's NUMERIC text):
// a sum of decimals has no more fractional digits than its longest term.
func addDecimals(values []string) string {
	sum, scale := new(big.Rat), 0
	for _, v := range values {
		n, ok := new(big.Rat).SetString(v)
		if !ok {
			continue
		}
		sum.Add(sum, n)
		if i := strings.IndexByte(v, '.'); i >= 0 && len(v)-i-1 > scale {
			scale = len(v) - i - 1
		}
	}
	return sum.FloatString(scale)
}

// mergeCostState combines two cost states the way the summaries do.
func mergeCostState(a, b string) string {
	switch {
	case a == "" || a == "none":
		return b
	case b == "" || b == "none":
		return a
	case a == b:
		return a
	case (a == "known" && b == "estimated") || (a == "estimated" && b == "known"):
		return "estimated"
	}
	return "partial"
}

type traceDelta struct {
	team, trace string
	// organization is the team's organization on the batch's spans (the
	// first one named): the summary belongs to it, as its spans do.
	organization                      string
	first, last                       time.Time
	rootSpan, rootRequest, rootName   string
	rootOrigin                        string
	rootStart                         time.Time
	spans, requests, llm, tools, errs int
	cacheHits, flags, dropped         int
	fellBack                          bool
	costState                         string
	costs                             []string
	input, output                     *int64
	models                            []string
	session, endUser, origin          string
	parentSession, agent              string
}

func addInt(a, b *int64) *int64 {
	if b == nil {
		return a
	}
	if a == nil {
		v := *b
		return &v
	}
	v := *a + *b
	return &v
}

// WriteSpans writes one batch: the ledger costs are resolved, spans past
// maxPerTrace for their trace are left out (counted), the rows are copied
// in and the trace and session summaries take the batch's deltas, all in
// one transaction. A failure writes nothing.
func (s *Store) WriteSpans(ctx context.Context, rows []SpanRow, maxPerTrace, connections int) (SpanWriteResult, error) {
	// A gateway request under a span stored apart (an application's, over
	// OTLP) may serve a call a summary already counted: the batch is
	// written holding the traces' ingest locks, so it and an upload of
	// the same trace never miss each other, and takes that call's cost out
	// of the summary in the same transaction.
	if pairs := ExternalParentTraces(rows); len(pairs) > 0 {
		var out SpanWriteResult
		err := s.WithTraceLocks(ctx, pairs, func() error {
			var err error
			out, err = s.writeSpans(ctx, rows, maxPerTrace, connections, pairs)
			return err
		})
		if IsTraceLockTimeout(err) {
			// An upload holding a trace past the lock timeout never stalls
			// the writer: the batch is written and corrected from what is
			// committed, counted.
			out, err = s.writeSpans(ctx, rows, maxPerTrace, connections, pairs)
			out.LockTimeouts++
		}
		return out, err
	}
	return s.writeSpans(ctx, rows, maxPerTrace, connections, nil)
}

func (s *Store) writeSpans(ctx context.Context, rows []SpanRow, maxPerTrace, connections int, pairs [][2]string) (SpanWriteResult, error) {
	var out SpanWriteResult
	if len(rows) == 0 {
		return out, nil
	}
	pool, err := s.spanPool.get(ctx, s.pool, connections)
	if err != nil {
		return out, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(context.Background())
	// Spans are best-effort telemetry: a full queue already drops them. The
	// commit does not wait for its WAL flush, so span batches never queue
	// behind (or delay) the synchronous usage and ledger commits. A database
	// crash can lose the last few hundred milliseconds of spans, never a
	// charge line (https://m7gtw.com/docs/performance/method/).
	// A span write is bounded by its caller (past it the batch is dropped
	// and counted), on the database too, so it never runs on abandoned.
	settings := `SET LOCAL synchronous_commit = off`
	if bounds := stepBoundsSQL(ctx, 0, 0); bounds != "" {
		settings += "; " + bounds
	}
	if _, err = tx.Exec(ctx, settings); err != nil {
		return out, err
	}
	if out.LedgerReads, err = resolveSpanCosts(ctx, tx, rows); err != nil {
		return out, err
	}
	// The trace summaries go first: their upsert enforces the per-trace
	// bound (a trace whose summary already holds max spans is not updated
	// and its spans are left out), so no read precedes the write. A trace
	// below the bound takes the whole batch's spans: it can pass the bound
	// by at most one batch.
	// A span already stored is left out before anything is counted:
	// an OTLP client retries a batch it got no answer for, and the summaries
	// and the end-user hours add what a batch brings. Under each trace's
	// lock, so two copies of one batch cannot both pass the check.
	{
		seen, lockKeys := map[[2]string]bool{}, [][2]string{}
		for _, r := range rows {
			if k := [2]string{r.TeamID, r.TraceID}; !seen[k] {
				seen[k] = true
				lockKeys = append(lockKeys, k)
			}
		}
		if err = lockTraces(ctx, tx, lockKeys); err != nil {
			return out, err
		}
		if rows, err = withoutStoredSpans(ctx, tx, rows); err != nil {
			return out, err
		}
		if len(rows) == 0 {
			return out, tx.Commit(ctx)
		}
	}
	var served []ServedSpan
	if len(pairs) > 0 {
		stored, err := storedServedCandidates(ctx, tx, pairs)
		if err != nil {
			return out, err
		}
		served = NewlyServedAppSpans(stored, rows)
	}
	deltas := traceDeltas(rows)
	// The end user rollup moves from the batch's traces as they were to
	// the traces as they are: read before (locked, in the key
	// order the upsert locks them in) and after.
	keys := make([][2]string, len(deltas))
	for i, d := range deltas {
		keys[i] = [2]string{d.team, d.trace}
	}
	// The row trigger that keeps the rollup for every other writer stays
	// out of this transaction: the difference below is the writer's own.
	if _, err = tx.Exec(ctx, `SELECT set_config('gateway.end_user_rollup','writer',true)`); err != nil {
		return out, err
	}
	// Two writers creating the same trace at once would both read it as
	// absent: a transaction lock per trace, taken in one order, makes the
	// second read it as the first committed it.
	if err = lockTraces(ctx, tx, keys); err != nil {
		return out, err
	}
	before, err := readTraceFacts(ctx, tx, keys, true)
	if err != nil {
		return out, err
	}
	accepted, err := upsertTraceSummaries(ctx, tx, deltas, maxPerTrace)
	if err != nil {
		return out, err
	}
	// The served calls come out of their trace summary in the same
	// transaction: an update of the stored row, since an upsert checks
	// its proposed row (a negative cost) before it meets the conflict.
	// Session summaries never counted them (they take requests only).
	isAccepted := func(team, trace string) bool { _, ok := accepted[[2]string{team, trace}]; return ok }
	// The call comes out of llm_calls only against a model attempt the
	// batch counts (a cache hit or a refusal made none), as the analytics
	// store engine can, so both engines read the same count.
	attempts := map[[2]string]int{}
	for _, d := range deltas {
		attempts[[2]string{d.team, d.trace}] = d.llm
	}
	for _, sv := range served {
		if !isAccepted(sv.App.TeamID, sv.App.TraceID) {
			continue
		}
		call := 0
		if k := [2]string{sv.App.TeamID, sv.App.TraceID}; attempts[k] > 0 {
			call = 1
			attempts[k]--
		}
		var cost any
		if sv.App.CostState == "known" && sv.App.CostUSD != nil {
			cost = *sv.App.CostUSD
		}
		if _, err = tx.Exec(ctx, `UPDATE gateway_trace_summaries SET llm_calls=greatest(llm_calls-$6,0),
 cost_usd=CASE WHEN cost_usd IS NULL OR $3::numeric IS NULL THEN cost_usd ELSE greatest(cost_usd-$3::numeric,0) END,
 input_tokens=CASE WHEN input_tokens IS NULL OR $4::bigint IS NULL THEN input_tokens ELSE greatest(input_tokens-$4,0) END,
 output_tokens=CASE WHEN output_tokens IS NULL OR $5::bigint IS NULL THEN output_tokens ELSE greatest(output_tokens-$5,0) END,
 updated_at=clock_timestamp() WHERE team_id=$1 AND trace_id=$2`, sv.App.TeamID, sv.App.TraceID, cost, sv.App.InputTokens, sv.App.OutputTokens, call); err != nil {
			return out, err
		}
	}
	for _, r := range servedRows(served, isAccepted) {
		if _, err = tx.Exec(ctx, `UPDATE gateway_spans SET cost_state=$5,cost_usd=NULL,attributes=$6 WHERE team_id=$1 AND trace_id=$2 AND span_id=$3 AND started_at=$4`, r.TeamID, r.TraceID, r.SpanID, r.StartedAt, r.CostState, nullJSON(r.Attributes)); err != nil {
			return out, err
		}
	}
	kept2 := keys[:0:0]
	for _, k := range keys {
		if _, ok := accepted[k]; ok {
			kept2 = append(kept2, k)
		}
	}
	after, err := readTraceFacts(ctx, tx, kept2, false)
	if err != nil {
		return out, err
	}
	if err = applyEndUserHours(ctx, tx, before, after, deltas, accepted); err != nil {
		return out, err
	}
	kept := rows[:0:0]
	for _, r := range rows {
		if _, ok := accepted[[2]string{r.TeamID, r.TraceID}]; !ok {
			if out.OverTrace == nil {
				out.OverTrace, out.DroppedTraces = map[string]int{}, map[[2]string]bool{}
			}
			out.OverTrace[r.Kind]++
			out.DroppedTraces[[2]string{r.TeamID, r.TraceID}] = true
			continue
		}
		kept = append(kept, r)
	}
	if len(kept) == 0 {
		return out, tx.Commit(ctx)
	}
	values := make([][]any, 0, len(kept))
	for _, r := range kept {
		v, err := r.copyValues()
		if err != nil {
			return out, err
		}
		values = append(values, v)
	}
	if _, err = tx.CopyFrom(ctx, pgx.Identifier{"gateway_spans"}, spanCopyColumns, pgx.CopyFromRows(values)); err != nil {
		return out, err
	}
	if err = upsertSessionSummaries(ctx, tx, deltas, accepted); err != nil {
		return out, err
	}
	out.Written = len(kept)
	return out, tx.Commit(ctx)
}

// ServedAppSpans maps each application model span (llm or embedding)
// that a gateway request span of the same team and trace served to that
// request span: the request's parent, or its nearest ancestor through
// connector spans (the HTTP call an agent made). The gateway's
// ledger already counts such a call, so its own cost is never added again.
func ServedAppSpans(spans []SpanRow) map[[3]string]SpanRow {
	index := make(map[[3]string]*SpanRow, len(spans))
	for i := range spans {
		index[[3]string{spans[i].TeamID, spans[i].TraceID, spans[i].SpanID}] = &spans[i]
	}
	out := map[[3]string]SpanRow{}
	for _, r := range spans {
		if r.Kind != SpanKindRequest {
			continue
		}
		parent := r.ParentSpanID
		for step := 0; parent != "" && step < 32; step++ {
			k := [3]string{r.TeamID, r.TraceID, parent}
			p := index[k]
			if p == nil || p.Kind != SpanKindApp {
				break
			}
			if p.Subkind == "llm" || p.Subkind == "embedding" {
				out[k] = r
				break
			}
			if p.Subkind != "connector" {
				break
			}
			parent = p.ParentSpanID
		}
	}
	return out
}

func traceDeltas(rows []SpanRow) []*traceDelta {
	// An application model span a gateway request span of the batch
	// served: the request span already counts the call.
	servedInBatch := ServedAppSpans(rows)
	byTrace := map[[2]string]*traceDelta{}
	var order []*traceDelta
	for _, r := range rows {
		k := [2]string{r.TeamID, r.TraceID}
		d := byTrace[k]
		end := r.StartedAt.Add(time.Duration(r.DurationUS) * time.Microsecond)
		if d == nil {
			d = &traceDelta{team: r.TeamID, trace: r.TraceID, first: r.StartedAt, last: end, costState: "none"}
			byTrace[k] = d
			order = append(order, d)
		}
		if r.StartedAt.Before(d.first) {
			d.first = r.StartedAt
		}
		if end.After(d.last) {
			d.last = end
		}
		if d.organization == "" {
			d.organization = r.OrganizationID
		}
		d.spans++
		d.dropped += r.DroppedSpans
		if r.Status == "error" {
			d.errs++
		}
		switch r.Kind {
		case SpanKindRequest:
			d.requests++
			d.fellBack = d.fellBack || r.FellBack
			d.costState = mergeCostState(d.costState, r.CostState)
			if r.CostUSD != nil {
				d.costs = append(d.costs, *r.CostUSD)
			}
			d.input, d.output = addInt(d.input, r.InputTokens), addInt(d.output, r.OutputTokens)
			if r.Model != "" && !containsText(d.models, r.Model) && len(d.models) < 16 {
				d.models = append(d.models, r.Model)
			}
			if d.session == "" {
				d.session = r.SessionID
			}
			if d.endUser == "" {
				d.endUser = r.EndUser
			}
			if d.parentSession == "" {
				d.parentSession = r.ParentSessionID
			}
			if d.agent == "" {
				d.agent = r.AgentID
			}
			// The batch's root candidate: its earliest request span, an
			// application request before a helper call.
			if d.rootSpan == "" || d.rootOrigin == "helper" && r.Origin != "helper" || r.StartedAt.Before(d.rootStart) && (r.Origin != "helper" || d.rootOrigin == "helper") {
				d.rootSpan, d.rootRequest, d.rootName, d.rootOrigin, d.rootStart = r.SpanID, r.RequestID, r.Name, r.Origin, r.StartedAt
			}
		case SpanKindJudge:
			// A judge run's own span is its trace's root: it
			// starts before the judge's model call and has no parent.
			if r.ParentSpanID == "" && (d.rootSpan == "" || !r.StartedAt.After(d.rootStart)) {
				d.rootSpan, d.rootRequest, d.rootName, d.rootOrigin, d.rootStart = r.SpanID, r.RequestID, r.Name, r.Origin, r.StartedAt
			}
		case SpanKindProviderAttempt:
			if r.LLMCall {
				d.llm++
			}
		case SpanKindApp:
			// An application model span sent over OTLP counts
			// in the totals only when no gateway request span served its
			// call: then the ledger's cost is the one counted.
			if (r.Subkind == "llm" || r.Subkind == "embedding") && !r.AppServed && !servedOf(servedInBatch, r) && (r.CostState != "none" || r.InputTokens != nil || r.OutputTokens != nil) {
				d.costState = mergeCostState(d.costState, r.CostState)
				if r.CostUSD != nil {
					d.costs = append(d.costs, *r.CostUSD)
				}
				d.input, d.output = addInt(d.input, r.InputTokens), addInt(d.output, r.OutputTokens)
				d.llm++
				if r.Model != "" && !containsText(d.models, r.Model) && len(d.models) < 16 {
					d.models = append(d.models, r.Model)
				}
			}
			// An uploaded span: its session and agent name the
			// trace when no request of the gateway does, and one without a
			// parent is the root when the trace has no other.
			if d.session == "" {
				d.session = r.SessionID
			}
			if d.agent == "" {
				d.agent = r.AgentID
			}
			if r.ParentSpanID == "" && d.rootSpan == "" {
				d.rootSpan, d.rootRequest, d.rootName, d.rootOrigin, d.rootStart = r.SpanID, r.RequestID, r.Name, r.Origin, r.StartedAt
			}
		case SpanKindTool:
			d.tools++
		case SpanKindCache:
			if r.CacheHit {
				d.cacheHits++
			}
		case SpanKindGuardrail:
			if r.GuardrailFlagged {
				d.flags++
			}
		}
	}
	// One lock order for every writer: two replicas updating the same
	// summaries in opposite orders would deadlock and drop a batch.
	sort.Slice(order, func(i, j int) bool {
		if order[i].team != order[j].team {
			return order[i].team < order[j].team
		}
		return order[i].trace < order[j].trace
	})
	for _, d := range order {
		d.origin = d.rootOrigin
		if d.origin == "" {
			d.origin = "app"
		}
		sort.Strings(d.models)
	}
	return order
}

func containsText(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

const traceSummaryUpsert = `INSERT INTO gateway_trace_summaries AS t(team_id,trace_id,first_at,last_at,root_span_id,root_request_id,root_name,root_origin,spans,requests,llm_calls,tool_calls,errors,fell_back,cache_hits,guardrail_flags,dropped_spans,cost_state,cost_usd,input_tokens,output_tokens,models,session_id,end_user,origin,organization_id)
SELECT team_id,trace_id,first_at,last_at,root_span_id,root_request_id,root_name,root_origin,spans,requests,llm_calls,tool_calls,errors,fell_back,cache_hits,guardrail_flags,dropped_spans,cost_state,cost_usd,input_tokens,output_tokens,
 CASE WHEN models='' THEN '{}'::text[] ELSE string_to_array(models,E'\x1f') END,session_id,end_user,origin,organization_id
FROM unnest($1::text[],$2::text[],$3::timestamptz[],$4::timestamptz[],$5::text[],$6::text[],$7::text[],$8::text[],$9::int[],$10::int[],$11::int[],$12::int[],$13::int[],$14::bool[],$15::int[],$16::int[],$17::int[],$18::text[],$19::numeric[],$20::bigint[],$21::bigint[],$22::text[],$23::text[],$24::text[],$25::text[],$26::text[])
 WITH ORDINALITY AS d(team_id,trace_id,first_at,last_at,root_span_id,root_request_id,root_name,root_origin,spans,requests,llm_calls,tool_calls,errors,fell_back,cache_hits,guardrail_flags,dropped_spans,cost_state,cost_usd,input_tokens,output_tokens,models,session_id,end_user,origin,organization_id,ord)
ORDER BY ord
ON CONFLICT(team_id,trace_id) DO UPDATE SET
 root_span_id=CASE WHEN ` + betterRoot + ` THEN EXCLUDED.root_span_id ELSE t.root_span_id END,
 root_request_id=CASE WHEN ` + betterRoot + ` THEN EXCLUDED.root_request_id ELSE t.root_request_id END,
 root_name=CASE WHEN ` + betterRoot + ` THEN EXCLUDED.root_name ELSE t.root_name END,
 origin=CASE WHEN ` + betterRoot + ` THEN EXCLUDED.origin ELSE t.origin END,
 root_origin=CASE WHEN ` + betterRoot + ` THEN EXCLUDED.root_origin ELSE t.root_origin END,
 first_at=least(t.first_at,EXCLUDED.first_at),last_at=greatest(t.last_at,EXCLUDED.last_at),
 spans=t.spans+EXCLUDED.spans,requests=t.requests+EXCLUDED.requests,llm_calls=t.llm_calls+EXCLUDED.llm_calls,tool_calls=t.tool_calls+EXCLUDED.tool_calls,
 errors=t.errors+EXCLUDED.errors,fell_back=t.fell_back OR EXCLUDED.fell_back,cache_hits=t.cache_hits+EXCLUDED.cache_hits,
 guardrail_flags=t.guardrail_flags+EXCLUDED.guardrail_flags,dropped_spans=t.dropped_spans+EXCLUDED.dropped_spans,
 cost_state=` + mergedCostStateSQL + `,
 cost_usd=CASE WHEN t.cost_usd IS NULL THEN EXCLUDED.cost_usd WHEN EXCLUDED.cost_usd IS NULL THEN t.cost_usd ELSE t.cost_usd+EXCLUDED.cost_usd END,
 input_tokens=CASE WHEN t.input_tokens IS NULL THEN EXCLUDED.input_tokens WHEN EXCLUDED.input_tokens IS NULL THEN t.input_tokens ELSE t.input_tokens+EXCLUDED.input_tokens END,
 output_tokens=CASE WHEN t.output_tokens IS NULL THEN EXCLUDED.output_tokens WHEN EXCLUDED.output_tokens IS NULL THEN t.output_tokens ELSE t.output_tokens+EXCLUDED.output_tokens END,
 models=(SELECT coalesce(array_agg(m ORDER BY m),'{}') FROM (SELECT DISTINCT m FROM unnest(t.models||EXCLUDED.models) m ORDER BY m LIMIT 16) x),
 session_id=coalesce(t.session_id,EXCLUDED.session_id),end_user=coalesce(t.end_user,EXCLUDED.end_user),organization_id=coalesce(t.organization_id,EXCLUDED.organization_id),updated_at=clock_timestamp()
 WHERE t.spans < $27
RETURNING t.team_id,t.trace_id,(t.xmax=0)`

// betterRoot: the incoming batch names a root and the stored one is
// missing, a helper call while this is an application request, or later.
const betterRoot = `(EXCLUDED.root_span_id IS NOT NULL AND (t.root_span_id IS NULL OR (t.root_origin='helper' AND EXCLUDED.root_origin<>'helper') OR (EXCLUDED.first_at<t.first_at AND (EXCLUDED.root_origin<>'helper' OR t.root_origin='helper'))))`

const mergedCostStateSQL = `CASE WHEN t.cost_state='none' THEN EXCLUDED.cost_state WHEN EXCLUDED.cost_state='none' THEN t.cost_state WHEN t.cost_state=EXCLUDED.cost_state THEN t.cost_state WHEN t.cost_state IN('known','estimated') AND EXCLUDED.cost_state IN('known','estimated') THEN 'estimated' ELSE 'partial' END`

// sessionSummaryUpsert adds a batch's sessions to the summaries, one row
// per team, organization and session (migration 281): a team
// that moves keeps each organization's part of a session apart.
const sessionSummaryUpsert = `INSERT INTO gateway_session_org_summaries AS t(team_id,session_id,first_at,last_at,traces,requests,cost_state,cost_usd,tokens,end_user,parent_session_id,first_trace_id,agents,organization_id)
SELECT team_id,session_id,first_at,last_at,traces,requests,cost_state,cost_usd,tokens,end_user,parent_session_id,first_trace_id,
 CASE WHEN agents='' THEN '{}'::text[] ELSE string_to_array(agents,E'\x1f') END,organization_id
FROM unnest($1::text[],$2::text[],$3::timestamptz[],$4::timestamptz[],$5::int[],$6::int[],$7::text[],$8::numeric[],$9::bigint[],$10::text[],$11::text[],$12::text[],$13::text[],$14::text[])
 WITH ORDINALITY AS d(team_id,session_id,first_at,last_at,traces,requests,cost_state,cost_usd,tokens,end_user,parent_session_id,first_trace_id,agents,organization_id,ord)
ORDER BY ord
ON CONFLICT(session_id,team_id,organization_id) DO UPDATE SET
 first_trace_id=CASE WHEN EXCLUDED.first_at<t.first_at THEN EXCLUDED.first_trace_id ELSE t.first_trace_id END,
 first_at=least(t.first_at,EXCLUDED.first_at),last_at=greatest(t.last_at,EXCLUDED.last_at),
 traces=t.traces+EXCLUDED.traces,requests=t.requests+EXCLUDED.requests,
 cost_state=` + mergedCostStateSQL + `,
 cost_usd=CASE WHEN t.cost_usd IS NULL THEN EXCLUDED.cost_usd WHEN EXCLUDED.cost_usd IS NULL THEN t.cost_usd ELSE t.cost_usd+EXCLUDED.cost_usd END,
 tokens=CASE WHEN t.tokens IS NULL THEN EXCLUDED.tokens WHEN EXCLUDED.tokens IS NULL THEN t.tokens ELSE t.tokens+EXCLUDED.tokens END,
 end_user=coalesce(t.end_user,EXCLUDED.end_user),parent_session_id=coalesce(t.parent_session_id,EXCLUDED.parent_session_id),
 agents=(SELECT coalesce(array_agg(a ORDER BY a),'{}') FROM (SELECT DISTINCT a FROM unnest(t.agents||EXCLUDED.agents) a ORDER BY a LIMIT 16) x),
 updated_at=clock_timestamp()`

// upsertSpanSummaries adds a set of spans to the trace and session
// summaries, with no per-trace bound (the summary rebuild).
func upsertSpanSummaries(ctx context.Context, tx pgx.Tx, rows []SpanRow) error {
	deltas := traceDeltas(rows)
	accepted, err := upsertTraceSummaries(ctx, tx, deltas, math.MaxInt32)
	if err != nil {
		return err
	}
	return upsertSessionSummaries(ctx, tx, deltas, accepted)
}

// upsertTraceSummaries adds the batch's deltas to the trace summaries, one
// statement in the fixed key order, and returns the traces it accepted,
// with whether each summary was created. A trace whose summary already
// holds maxPerTrace spans is not updated and not returned.
func upsertTraceSummaries(ctx context.Context, tx pgx.Tx, deltas []*traceDelta, maxPerTrace int) (map[[2]string]bool, error) {
	// One statement per table, its rows in the fixed key order (deltas are
	// sorted): the same lock order on every writer, and no per-row round
	// trip, plan or execution overhead.
	n := len(deltas)
	teams, traces, rootSpan, rootRequest, rootName, rootOrigin := make([]string, n), make([]string, n), make([]*string, n), make([]*string, n), make([]*string, n), make([]*string, n)
	first, last := make([]time.Time, n), make([]time.Time, n)
	spans, requests, llm, tools, errs, hits, flags, dropped := make([]int, n), make([]int, n), make([]int, n), make([]int, n), make([]int, n), make([]int, n), make([]int, n), make([]int, n)
	fell := make([]bool, n)
	states, costs := make([]string, n), make([]*string, n)
	inputs, outputs := make([]*int64, n), make([]*int64, n)
	models, sessions, endUsers, origins := make([]string, n), make([]*string, n), make([]*string, n), make([]string, n)
	organizations := make([]*string, n)
	for i, d := range deltas {
		teams[i], traces[i], first[i], last[i] = d.team, d.trace, d.first, d.last
		rootSpan[i], rootRequest[i], rootName[i], rootOrigin[i] = textOrNil(d.rootSpan), textOrNil(d.rootRequest), textOrNil(d.rootName), textOrNil(d.rootOrigin)
		spans[i], requests[i], llm[i], tools[i], errs[i], hits[i], flags[i], dropped[i] = d.spans, d.requests, d.llm, d.tools, d.errs, d.cacheHits, d.flags, d.dropped
		fell[i], states[i], inputs[i], outputs[i] = d.fellBack, d.costState, d.input, d.output
		if len(d.costs) > 0 {
			v := addDecimals(d.costs)
			costs[i] = &v
		}
		models[i], sessions[i], endUsers[i], origins[i] = strings.Join(d.models, "\x1f"), textOrNil(d.session), textOrNil(d.endUser), d.origin
		organizations[i] = textOrNil(d.organization)
	}
	q, err := tx.Query(ctx, traceSummaryUpsert, teams, traces, first, last, rootSpan, rootRequest, rootName, rootOrigin, spans, requests, llm, tools, errs, fell, hits, flags, dropped, states, costs, inputs, outputs, models, sessions, endUsers, origins, organizations, maxPerTrace)
	if err != nil {
		return nil, err
	}
	created := make(map[[2]string]bool, n)
	for q.Next() {
		var team, trace string
		var isNew bool
		if err := q.Scan(&team, &trace, &isNew); err != nil {
			q.Close()
			return nil, err
		}
		created[[2]string{team, trace}] = isNew
	}
	q.Close()
	return created, q.Err()
}

// upsertSessionSummaries adds the accepted traces' deltas to the session
// summaries, one statement in the fixed key order; a trace counts for the
// session of the request that created its summary.
func upsertSessionSummaries(ctx context.Context, tx pgx.Tx, deltas []*traceDelta, accepted map[[2]string]bool) error {
	// Sessions: one delta per session of the batch; a trace counts for the
	// session of the request that created its summary.
	type sessionDelta struct {
		team, session, endUser, parent, firstTrace string
		organization                               string
		first, last                                time.Time
		endUserAt, parentAt                        time.Time
		traces, requests                           int
		costState                                  string
		costs                                      []string
		tokens                                     *int64
		agents                                     []string
	}
	bySession := map[[3]string]*sessionDelta{}
	var order []*sessionDelta
	for _, d := range deltas {
		isNew, ok := accepted[[2]string{d.team, d.trace}]
		if !ok || d.session == "" || d.requests == 0 {
			continue
		}
		k := [3]string{d.team, d.session, d.organization}
		sd := bySession[k]
		if sd == nil {
			sd = &sessionDelta{team: d.team, session: d.session, organization: d.organization, first: d.first, last: d.last, costState: "none", firstTrace: d.trace}
			bySession[k] = sd
			order = append(order, sd)
		}
		if d.first.Before(sd.first) {
			sd.first, sd.firstTrace = d.first, d.trace
		}
		if d.last.After(sd.last) {
			sd.last = d.last
		}
		if isNew {
			sd.traces++
		}
		sd.requests += d.requests
		sd.costState = mergeCostState(sd.costState, d.costState)
		sd.costs = append(sd.costs, d.costs...)
		sd.tokens = addInt(addInt(sd.tokens, d.input), d.output)
		// Within one batch the earliest trace names the session's end user
		// and parent, as the analytics store's argMin over (written_at,
		// first_at) does; across batches the first written keeps them.
		if d.endUser != "" && (sd.endUser == "" || d.first.Before(sd.endUserAt)) {
			sd.endUser, sd.endUserAt = d.endUser, d.first
		}
		if d.parentSession != "" && (sd.parent == "" || d.first.Before(sd.parentAt)) {
			sd.parent, sd.parentAt = d.parentSession, d.first
		}
		if d.agent != "" && !containsText(sd.agents, d.agent) && len(sd.agents) < 16 {
			sd.agents = append(sd.agents, d.agent)
		}
	}
	if len(order) == 0 {
		return nil
	}
	sort.Slice(order, func(i, j int) bool {
		// Team, session, organization: the order in which a replica of the
		// previous release (through the old table's trigger) locks the same
		// rows, so the two never wait on each other in opposite orders.
		if order[i].team != order[j].team {
			return order[i].team < order[j].team
		}
		if order[i].session != order[j].session {
			return order[i].session < order[j].session
		}
		return order[i].organization < order[j].organization
	})
	m := len(order)
	sOrgs := make([]string, m)
	sTeams, sIDs, sFirst, sLast, sTraces, sRequests := make([]string, m), make([]string, m), make([]time.Time, m), make([]time.Time, m), make([]int, m), make([]int, m)
	sStates, sCosts, sTokens, sEndUsers, sParents, sFirstTraces, sAgents := make([]string, m), make([]*string, m), make([]*int64, m), make([]*string, m), make([]*string, m), make([]string, m), make([]string, m)
	for i, sd := range order {
		sTeams[i], sIDs[i], sFirst[i], sLast[i], sTraces[i], sRequests[i] = sd.team, sd.session, sd.first, sd.last, sd.traces, sd.requests
		sStates[i], sTokens[i], sEndUsers[i], sParents[i], sFirstTraces[i], sAgents[i] = sd.costState, sd.tokens, textOrNil(sd.endUser), textOrNil(sd.parent), sd.firstTrace, strings.Join(sd.agents, "\x1f")
		sOrgs[i] = sd.organization
		if len(sd.costs) > 0 {
			v := addDecimals(sd.costs)
			sCosts[i] = &v
		}
	}
	_, err := tx.Exec(ctx, sessionSummaryUpsert, sTeams, sIDs, sFirst, sLast, sTraces, sRequests, sStates, sCosts, sTokens, sEndUsers, sParents, sFirstTraces, sAgents, sOrgs)
	return err
}

func textOrNil(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

// TraceSummary is the stored summary of one trace in one team.
type TraceSummary struct {
	TraceID        string    `json:"trace_id"`
	FirstAt        time.Time `json:"first_at"`
	LastAt         time.Time `json:"last_at"`
	RootSpanID     string    `json:"root_span_id,omitempty"`
	RootRequestID  string    `json:"root_request_id,omitempty"`
	RootName       string    `json:"root_name,omitempty"`
	Spans          int       `json:"spans"`
	Requests       int       `json:"requests"`
	LLMCalls       int       `json:"llm_calls"`
	ToolCalls      int       `json:"tool_calls"`
	Errors         int       `json:"errors"`
	FellBack       bool      `json:"fell_back"`
	CacheHits      int       `json:"cache_hits"`
	GuardrailFlags int       `json:"guardrail_flags"`
	DroppedSpans   int       `json:"dropped_spans"`
	CostState      string    `json:"cost_state"`
	CostUSD        *string   `json:"cost_usd,omitempty"`
	InputTokens    *int64    `json:"input_tokens,omitempty"`
	OutputTokens   *int64    `json:"output_tokens,omitempty"`
	Models         []string  `json:"models"`
	SessionID      string    `json:"session_id,omitempty"`
	EndUser        string    `json:"end_user,omitempty"`
	Origin         string    `json:"origin"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// TraceRead is one trace as an authorized reader sees it: the spans of the
// reader's teams only (a W3C trace may cross teams; the others are never
// shown or counted) and, when one team owns them all, its summary.
type TraceRead struct {
	TraceID   string        `json:"trace_id"`
	Summary   *TraceSummary `json:"summary,omitempty"`
	Spans     []SpanRow     `json:"spans"`
	Truncated bool          `json:"truncated"`
	Retained  bool          `json:"retained"`
}

// spanTeamScope is the reader's scope of the span tables: the reader's
// teams, and of each only the spans recorded in its current organization
// (a team that moved keeps its ID; its earlier spans stay with the
// organization it left).
var spanTeamScope = teamScopeRows("team_id", "organization_id", "$2")

const spanSelectColumns = `trace_id,span_id,coalesce(parent_span_id,''),trace_source,coalesce(caller_trace_id,''),coalesce(caller_parent_span_id,''),coalesce(request_id,''),attempt,kind,coalesce(subkind,''),name,origin,started_at,duration_us,status,http_status,coalesce(error_code,''),
 coalesce(model,''),coalesce(provider,''),coalesce(provider_model,''),input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,reasoning_tokens,cost_state,cost_usd::text,coalesce(key_id,''),coalesce(principal,''),coalesce(session_id,''),coalesce(end_user,''),
 coalesce(customer_org,''),coalesce(customer_team,''),coalesce(customer_member,''),tags,coalesce(capture_id,''),attributes,events,links,written_at,team_id,coalesce(organization_id,'')`

func scanSpan(rows pgx.Rows) (SpanRow, error) {
	var r SpanRow
	var tags, attrs, events, links []byte
	err := rows.Scan(&r.TraceID, &r.SpanID, &r.ParentSpanID, &r.TraceSource, &r.CallerTraceID, &r.CallerParentSpanID, &r.RequestID, &r.Attempt, &r.Kind, &r.Subkind, &r.Name, &r.Origin, &r.StartedAt, &r.DurationUS, &r.Status, &r.HTTPStatus, &r.ErrorCode,
		&r.Model, &r.Provider, &r.ProviderModel, &r.InputTokens, &r.OutputTokens, &r.CacheReadTokens, &r.CacheWriteTokens, &r.ReasoningTokens, &r.CostState, &r.CostUSD, &r.KeyID, &r.Principal, &r.SessionID, &r.EndUser,
		&r.CustomerOrg, &r.CustomerTeam, &r.CustomerMember, &tags, &r.CaptureID, &attrs, &events, &links, &r.WrittenAt, &r.TeamID, &r.OrganizationID)
	if err != nil {
		return r, err
	}
	if len(tags) > 0 {
		_ = json.Unmarshal(tags, &r.Tags)
	}
	r.Attributes, r.Events, r.Links = attrs, events, links
	return r, nil
}

// ReadTrace returns the trace's spans in the authorized teams (nil teams:
// unscoped, an empty slice: nothing), oldest first, from the live table
// and the retained copy. pgx.ErrNoRows when the reader sees none.
func (s *Store) ReadTrace(ctx context.Context, traceID string, teams []string) (TraceRead, error) {
	out := TraceRead{TraceID: traceID, Spans: []SpanRow{}}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	visible := ` FROM (
 SELECT copy_id,` + spanColumnNames + `,false AS retained FROM gateway_spans WHERE trace_id=$1 AND ` + spanTeamScope + `
 UNION ALL
 SELECT r.copy_id,r.` + strings.ReplaceAll(spanColumnNames, ",", ",r.") + `,true FROM gateway_spans_retained r WHERE r.trace_id=$1 AND ` + teamScopeRows("r.team_id", "r.organization_id", "$2") + `
   AND NOT EXISTS(SELECT 1 FROM gateway_spans g WHERE g.trace_id=r.trace_id AND g.span_id=r.span_id AND g.started_at=r.started_at)
) s`
	rows, err := tx.Query(ctx, `SELECT `+spanSelectColumns+`,usage_id,retained`+visible+` ORDER BY started_at,span_id LIMIT $3`, traceID, teams, SpanTraceLimit+1)
	if err != nil {
		return out, err
	}
	teamSet := map[string]bool{}
	for rows.Next() {
		var r SpanRow
		var tags, attrs, events, links []byte
		var retained bool
		if err := rows.Scan(&r.TraceID, &r.SpanID, &r.ParentSpanID, &r.TraceSource, &r.CallerTraceID, &r.CallerParentSpanID, &r.RequestID, &r.Attempt, &r.Kind, &r.Subkind, &r.Name, &r.Origin, &r.StartedAt, &r.DurationUS, &r.Status, &r.HTTPStatus, &r.ErrorCode,
			&r.Model, &r.Provider, &r.ProviderModel, &r.InputTokens, &r.OutputTokens, &r.CacheReadTokens, &r.CacheWriteTokens, &r.ReasoningTokens, &r.CostState, &r.CostUSD, &r.KeyID, &r.Principal, &r.SessionID, &r.EndUser,
			&r.CustomerOrg, &r.CustomerTeam, &r.CustomerMember, &tags, &r.CaptureID, &attrs, &events, &links, &r.WrittenAt, &r.TeamID, &r.OrganizationID, &r.UsageID, &retained); err != nil {
			rows.Close()
			return out, err
		}
		if len(tags) > 0 {
			_ = json.Unmarshal(tags, &r.Tags)
		}
		r.Attributes, r.Events, r.Links = attrs, events, links
		out.Retained = out.Retained || retained
		teamSet[r.TeamID] = true
		out.Spans = append(out.Spans, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
	if len(out.Spans) == 0 {
		return out, pgx.ErrNoRows
	}
	if len(out.Spans) > SpanTraceLimit {
		out.Spans, out.Truncated = out.Spans[:SpanTraceLimit], true
	}
	// The stored summary predates organization-specific trace keys. A team
	// can reuse a trace ID after moving. Compare its aggregate span count
	// with the authorized rows before returning the aggregate to a scoped
	// reader. Complete visible traces can be folded from those rows instead.
	if len(teamSet) == 1 {
		for team := range teamSet {
			sum, err := readTraceSummary(ctx, tx, team, traceID, teams != nil)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return out, err
			}
			visibleCount := len(out.Spans)
			if err == nil && teams != nil && out.Truncated {
				if countErr := tx.QueryRow(ctx, `SELECT count(*)`+visible, traceID, teams).Scan(&visibleCount); countErr != nil {
					return out, countErr
				}
			}
			if err == nil && (teams == nil || sum.Spans == visibleCount) {
				out.Summary = &sum
			} else if teams != nil && !out.Truncated {
				if scoped, ok := FoldTraceSummary(RebuildTraceDeltas(append([]SpanRow(nil), out.Spans...))); ok {
					out.Summary = &scoped
				}
			}
		}
	}
	return out, nil
}

const spanColumnNames = `team_id,trace_id,span_id,parent_span_id,trace_source,caller_trace_id,caller_parent_span_id,request_id,usage_id,attempt,kind,subkind,name,origin,started_at,duration_us,status,http_status,error_code,model,provider,provider_model,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,reasoning_tokens,cost_state,cost_usd,key_id,principal,session_id,end_user,customer_org,customer_team,customer_member,tags,capture_id,attributes,events,links,issues,written_at,organization_id`

func readTraceSummary(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, team, traceID string, scoped bool) (TraceSummary, error) {
	var t TraceSummary
	// A scoped reader's summary is the one recorded in the team's current
	// organization, as its spans are.
	current := ""
	if scoped {
		current = inCurrentOrganization("organization_id")
	}
	err := q.QueryRow(ctx, `SELECT trace_id,first_at,last_at,coalesce(root_span_id,''),coalesce(root_request_id,''),coalesce(root_name,''),spans,requests,llm_calls,tool_calls,errors,fell_back,cache_hits,guardrail_flags,dropped_spans,cost_state,cost_usd::text,input_tokens,output_tokens,models,coalesce(session_id,''),coalesce(end_user,''),origin,updated_at
 FROM gateway_trace_summaries WHERE team_id=$1 AND trace_id=$2`+current, team, traceID).Scan(&t.TraceID, &t.FirstAt, &t.LastAt, &t.RootSpanID, &t.RootRequestID, &t.RootName, &t.Spans, &t.Requests, &t.LLMCalls, &t.ToolCalls, &t.Errors, &t.FellBack, &t.CacheHits, &t.GuardrailFlags, &t.DroppedSpans, &t.CostState, &t.CostUSD, &t.InputTokens, &t.OutputTokens, &t.Models, &t.SessionID, &t.EndUser, &t.Origin, &t.UpdatedAt)
	return t, err
}

// SpanSessionSummary is the stored summary of one session.
type SpanSessionSummary struct {
	SessionID       string    `json:"session_id"`
	FirstAt         time.Time `json:"first_at"`
	LastAt          time.Time `json:"last_at"`
	Traces          int       `json:"traces"`
	Requests        int       `json:"requests"`
	CostState       string    `json:"cost_state"`
	CostUSD         *string   `json:"cost_usd,omitempty"`
	Tokens          *int64    `json:"tokens,omitempty"`
	EndUser         string    `json:"end_user,omitempty"`
	ParentSessionID string    `json:"parent_session_id,omitempty"`
	FirstTraceID    string    `json:"first_trace_id,omitempty"`
	Agents          []string  `json:"agents"`
}

// ReadSpan returns one span of a trace in the authorized teams.
func (s *Store) ReadSpan(ctx context.Context, traceID, spanID string, teams []string) (SpanRow, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+spanSelectColumns+` FROM (
 SELECT `+spanColumnNames+` FROM gateway_spans WHERE trace_id=$1 AND span_id=$3 AND `+spanTeamScope+`
 UNION ALL SELECT `+spanColumnNames+` FROM gateway_spans_retained WHERE trace_id=$1 AND span_id=$3 AND `+spanTeamScope+`) s ORDER BY written_at LIMIT 1`, traceID, teams, spanID)
	if err != nil {
		return SpanRow{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return SpanRow{}, err
		}
		return SpanRow{}, pgx.ErrNoRows
	}
	return scanSpan(rows)
}

// TraceOfRequest finds the trace of a request ID among the authorized
// teams' request spans (the latest one of a reused request ID).
func (s *Store) TraceOfRequest(ctx context.Context, requestID string, teams []string) (traceID, spanID string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT trace_id,span_id FROM (
 SELECT trace_id,span_id,started_at FROM gateway_spans WHERE request_id=$1 AND kind='request' AND `+spanTeamScope+`
 UNION ALL SELECT trace_id,span_id,started_at FROM gateway_spans_retained WHERE request_id=$1 AND kind='request' AND `+spanTeamScope+`) s ORDER BY started_at DESC LIMIT 1`, requestID, teams).Scan(&traceID, &spanID)
	return traceID, spanID, err
}

// RequestAnchor is a request log row a trace read falls back on when the
// span store holds no spans for it: the request's trace, its time and the
// request ID (the durable anchor, never sampled or dropped by retention).
type RequestAnchor struct {
	RequestID  string
	TraceID    string
	OccurredAt time.Time
	// Status and Attempts say whether a keep_always rule would have kept
	// the request (an error, a fallback) whatever the sample.
	Status, Attempts int
	// ErrorCode is the gateway's own problem code, which tells a 5xx that
	// is not a failure (a cache-only miss) from one that is.
	ErrorCode string
	// GuardrailBlocked: a guardrail blocked the request.
	GuardrailBlocked bool
}

// RequestAnchorOf reads the latest request log row of a request ID in the
// authorized teams (nil teams: unscoped, empty: nothing).
func (s *Store) RequestAnchorOf(ctx context.Context, requestID string, teams []string) (RequestAnchor, error) {
	a := RequestAnchor{RequestID: requestID}
	err := s.pool.QueryRow(ctx, `SELECT coalesce(trace_id,''),occurred_at,status,coalesce(attempts,0),guardrail_blocked IS NOT NULL,coalesce(error_code,'') FROM gateway_usage_events WHERE request_id=$1 AND `+teamScopeRows("team", "organization_id", "$2")+` ORDER BY occurred_at DESC LIMIT 1`, requestID, teams).Scan(&a.TraceID, &a.OccurredAt, &a.Status, &a.Attempts, &a.GuardrailBlocked, &a.ErrorCode)
	return a, err
}

// TraceAnchorOf reads the latest request log row of a trace ID in the
// authorized teams.
func (s *Store) TraceAnchorOf(ctx context.Context, traceID string, teams []string) (RequestAnchor, error) {
	a := RequestAnchor{TraceID: traceID}
	err := s.pool.QueryRow(ctx, `SELECT coalesce(request_id,''),occurred_at,status,coalesce(attempts,0),guardrail_blocked IS NOT NULL,coalesce(error_code,'') FROM gateway_usage_events WHERE trace_id=$1 AND `+teamScopeRows("team", "organization_id", "$2")+` ORDER BY occurred_at DESC LIMIT 1`, traceID, teams).Scan(&a.RequestID, &a.OccurredAt, &a.Status, &a.Attempts, &a.GuardrailBlocked, &a.ErrorCode)
	return a, err
}

// SpanStoreStatus is the storage side of the span store status.
type SpanStoreStatus struct {
	Partitions       []SpanPartition `json:"partitions"`
	OldestDay        *time.Time      `json:"oldest_day,omitempty"`
	NewestDay        *time.Time      `json:"newest_day,omitempty"`
	EstimatedSpans   int64           `json:"estimated_spans"`
	EstimatedTraces  int64           `json:"estimated_traces"`
	RetainedTraces   int64           `json:"retained_traces"`
	LastWrittenAt    *time.Time      `json:"last_written_at,omitempty"`
	WriteLagSeconds  *float64        `json:"write_lag_seconds,omitempty"`
	SessionSummaries int64           `json:"estimated_sessions"`
	// Unavailable names why the storage could not be read (the analytics
	// store engine during an outage); the writer's counters still answer.
	Unavailable string `json:"unavailable,omitempty"`
}

// SpanStoreState reads partitions, estimates and the latest write.
func (s *Store) SpanStoreState(ctx context.Context) (SpanStoreStatus, error) {
	var out SpanStoreStatus
	parts, err := s.SpanPartitions(ctx)
	if err != nil {
		return out, err
	}
	out.Partitions = parts
	for _, p := range parts {
		out.EstimatedSpans += p.EstimateRows
	}
	if len(parts) > 0 {
		o, n := parts[0].Day, parts[len(parts)-1].Day
		out.OldestDay, out.NewestDay = &o, &n
	}
	// The last write is read among traces begun in the last day (the BRIN on
	// first_at), not over every summary kept: a trace still written to after
	// a day only makes the figure older.
	err = s.pool.QueryRow(ctx, `SELECT greatest((SELECT reltuples FROM pg_class WHERE oid='gateway_trace_summaries'::regclass),0)::bigint,
 greatest((SELECT reltuples FROM pg_class WHERE oid='gateway_session_org_summaries'::regclass),0)::bigint,
 (SELECT count(DISTINCT trace_id) FROM gateway_spans_retained),
 (SELECT max(updated_at) FROM gateway_trace_summaries WHERE first_at > clock_timestamp()-interval '1 day')`).Scan(&out.EstimatedTraces, &out.SessionSummaries, &out.RetainedTraces, &out.LastWrittenAt)
	if err != nil {
		return out, err
	}
	// The write lag is the writer's own measure of its latest batch (the
	// caller fills it): a summary's updated_at also moves on a rebuild and
	// on a later request of a long trace, so it cannot date a write.
	return out, nil
}

// SpanRebuildResult is what a summary rebuild did.
type SpanRebuildResult struct {
	Traces   int64 `json:"traces"`
	Sessions int64 `json:"sessions"`
}

// RebuildSpanSummaries recomputes the trace summaries of every trace with a
// span started in [from, to), and the session summaries of their sessions,
// from the stored spans: the summaries are derived data, and this is their
// definition. One transaction.
func (s *Store) RebuildSpanSummaries(ctx context.Context, from, to time.Time) (SpanRebuildResult, error) {
	var out SpanRebuildResult
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	// The traces of the range, and every trace of a session they touch, so
	// a session summary is rebuilt from all of its traces.
	if _, err = tx.Exec(ctx, `CREATE TEMP TABLE span_rebuild_traces ON COMMIT DROP AS
 WITH ranged AS (SELECT DISTINCT team_id,trace_id FROM gateway_spans WHERE started_at>=$1 AND started_at<$2),
 sessions AS (SELECT DISTINCT s.team_id,s.session_id FROM gateway_spans s JOIN ranged r ON r.team_id=s.team_id AND r.trace_id=s.trace_id WHERE s.kind='request' AND s.session_id IS NOT NULL)
 SELECT team_id,trace_id FROM ranged
 UNION SELECT s.team_id,s.trace_id FROM gateway_spans s JOIN sessions x ON x.team_id=s.team_id AND x.session_id=s.session_id WHERE s.kind='request'`, from, to); err != nil {
		return out, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_trace_summaries t USING span_rebuild_traces k WHERE t.team_id=k.team_id AND t.trace_id=k.trace_id`); err != nil {
		return out, err
	}
	rows, err := tx.Query(ctx, `SELECT `+spanSelectColumns+` FROM gateway_spans s WHERE (s.team_id,s.trace_id) IN (SELECT team_id,trace_id FROM span_rebuild_traces) ORDER BY team_id,trace_id,started_at`)
	if err != nil {
		return out, err
	}
	var spans []SpanRow
	for rows.Next() {
		r, err := scanSpan(rows)
		if err != nil {
			rows.Close()
			return out, err
		}
		spans = append(spans, r)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return out, err
	}
	restoreSummaryFacts(spans)
	sessions := map[[2]string]bool{}
	for _, r := range spans {
		if r.Kind == SpanKindRequest && r.SessionID != "" {
			sessions[[2]string{r.TeamID, r.SessionID}] = true
		}
	}
	for k := range sessions {
		if _, err = tx.Exec(ctx, `DELETE FROM gateway_session_org_summaries WHERE team_id=$1 AND session_id=$2`, k[0], k[1]); err != nil {
			return out, err
		}
	}
	if len(spans) > 0 {
		if err = upsertSpanSummaries(ctx, tx, spans); err != nil {
			return out, err
		}
	}
	out.Traces, out.Sessions = int64(len(traceDeltas(spans))), int64(len(sessions))
	return out, tx.Commit(ctx)
}

// restoreSummaryFacts reads back the summary inputs a stored span keeps in
// its attributes.
func restoreSummaryFacts(spans []SpanRow) {
	for i := range spans {
		r := &spans[i]
		var a struct {
			FellBack     bool   `json:"fell_back"`
			Hit          bool   `json:"hit"`
			Outcome      string `json:"outcome"`
			Sent         *bool  `json:"sent"`
			DroppedSpans int    `json:"dropped_spans"`
			Parent       string `json:"parent_session_id"`
			Agent        string `json:"agent"`
		}
		if len(r.Attributes) > 0 {
			_ = json.Unmarshal(r.Attributes, &a)
		}
		switch r.Kind {
		case SpanKindRequest:
			r.FellBack, r.DroppedSpans, r.ParentSessionID, r.AgentID = a.FellBack, a.DroppedSpans, a.Parent, a.Agent
		case SpanKindCache:
			r.CacheHit = a.Hit
		case SpanKindGuardrail:
			r.GuardrailFlagged = GuardrailFlagged(a.Outcome)
		case SpanKindProviderAttempt:
			r.LLMCall = a.Sent == nil || *a.Sent
		}
	}
}

// GuardrailFlagged reports whether a guardrail outcome flagged the request:
// it blocked or masked, or a monitor would have.
func GuardrailFlagged(outcome string) bool {
	switch outcome {
	case "blocked", "masked", "would_block", "would_mask":
		return true
	}
	return false
}

// eraseSpanSubject removes an erased end user's (or customer member's)
// label from the spans of the given requests (each erasure batch). The
// spans stay: they carry no content.
func eraseSpanSubject(ctx context.Context, tx pgx.Tx, sub endUserSubject, team, subject string, requests []string) error {
	for _, table := range []string{"gateway_spans", "gateway_spans_retained"} {
		if _, err := tx.Exec(ctx, `UPDATE `+table+` SET `+sub.clear+` WHERE team_id=$1 AND request_id=ANY($3::text[]) AND `+sub.match+`=$2`, team, subject, requests); err != nil {
			return err
		}
	}
	return nil
}

// finishSpanErasure runs once, when an erasure job completes: it clears the
// label from every remaining span of the team (a span whose request has no
// usage row included), from the summaries, and logs the erasure for the
// analytics store copy, which keeps spans past the database's retention
// where no row is left to change.
func finishSpanErasure(ctx context.Context, tx pgx.Tx, sub endUserSubject, team, subject string, analyticsEngine bool) error {
	for _, table := range []string{"gateway_spans", "gateway_spans_retained"} {
		if _, err := tx.Exec(ctx, `UPDATE `+table+` SET `+sub.clear+` WHERE team_id=$1 AND `+sub.match+`=$2`, team, subject); err != nil {
			return err
		}
	}
	kind := "end_user"
	if sub.match != "end_user" {
		kind = "customer_member"
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_span_copy_erasures(team_id,subject_kind,subject) SELECT $1,$2,$3 WHERE $4 OR EXISTS(SELECT 1 FROM gateway_span_copy_state WHERE id=1 AND enabled)`, team, kind, subject, analyticsEngine); err != nil {
		return err
	}
	if kind != "end_user" {
		return nil
	}
	for _, q := range []string{
		`UPDATE gateway_trace_summaries SET end_user=NULL WHERE team_id=$1 AND end_user=$2`,
		// '' rather than NULL: the session keeps no end user, and a later
		// batch's end user is not taken in its place (coalesce keeps '').
		`UPDATE gateway_session_org_summaries SET end_user='' WHERE team_id=$1 AND end_user=$2`,
		// The previous release's table (migration 281) holds the label too.
		`UPDATE gateway_session_summaries SET end_user=NULL WHERE team_id=$1 AND end_user=$2`,
	} {
		if _, err := tx.Exec(ctx, q, team, subject); err != nil {
			return err
		}
	}
	return nil
}

// SpanCopyErasure is one erasure the analytics store copy still applies.
type SpanCopyErasure struct {
	Seq         int64
	TeamID      string
	SubjectKind string
	Subject     string
}

// PendingSpanCopyErasures lists the erasures the copy has not applied yet.
func (s *Store) PendingSpanCopyErasures(ctx context.Context, limit int) ([]SpanCopyErasure, error) {
	rows, err := s.pool.Query(ctx, `SELECT seq,team_id,subject_kind,subject FROM gateway_span_copy_erasures ORDER BY seq LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SpanCopyErasure
	for rows.Next() {
		var e SpanCopyErasure
		if err := rows.Scan(&e.Seq, &e.TeamID, &e.SubjectKind, &e.Subject); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// SpanCopyErasureApplied removes an erasure the copy applied.
func (s *Store) SpanCopyErasureApplied(ctx context.Context, seq int64) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM gateway_span_copy_erasures WHERE seq=$1`, seq)
	return err
}

func servedOf(served map[[3]string]SpanRow, r SpanRow) bool {
	_, ok := served[[3]string{r.TeamID, r.TraceID, r.SpanID}]
	return ok
}

// MarkServed notes on an application model span that a gateway request
// span served its call: the ledger's cost is the one any total
// counts. The span's own value stays in its attributes (declared_cost_usd,
// estimated_cost_usd); its cost column is none, so no span sum, chart or
// total adds the call a second time beside the request span.
func MarkServed(row *SpanRow, req SpanRow) {
	row.AppServed = true
	row.CostState, row.CostUSD = "none", nil
	var attrs map[string]any
	if json.Unmarshal(row.Attributes, &attrs) != nil || attrs == nil {
		attrs = map[string]any{}
	}
	attrs["cost_counted"] = "ledger"
	attrs["served_by_request"] = req.SpanID
	if req.CostUSD != nil {
		attrs["ledger_cost_usd"] = *req.CostUSD
	}
	if req.CostState != "" {
		attrs["ledger_cost_state"] = req.CostState
	}
	attrs["cost_note"] = "The gateway served this call: totals count its ledger cost, not this span's"
	row.Attributes, _ = json.Marshal(attrs)
}

// countedAppSpan is a stored application model span whose cost and tokens
// a summary added when it was written: one no gateway request served then
// (cost_counted is not ledger), with something to count.
func countedAppSpan(r SpanRow) bool {
	if r.Kind != SpanKindApp || r.Subkind != "llm" && r.Subkind != "embedding" {
		return false
	}
	if r.CostState == "none" && r.InputTokens == nil && r.OutputTokens == nil {
		return false
	}
	var attrs struct {
		Counted string `json:"cost_counted"`
	}
	_ = json.Unmarshal(r.Attributes, &attrs)
	return attrs.Counted != "ledger"
}

// ServedSpan is a stored application model span a batch's gateway request
// span now serves, the summaries having counted it when it was stored:
// its contribution is taken out with the batch, and the span
// is marked served.
type ServedSpan struct {
	App, Request SpanRow
}

// NewlyServedAppSpans finds the stored spans a batch newly serves: served
// with the batch, not before it, and counted when stored. stored holds the
// application and request spans of the batch's traces as stored.
func NewlyServedAppSpans(stored, batch []SpanRow) []ServedSpan {
	if len(stored) == 0 {
		return nil
	}
	before := ServedAppSpans(stored)
	all := ServedAppSpans(append(append([]SpanRow(nil), stored...), batch...))
	byKey := make(map[[3]string]SpanRow, len(stored))
	for _, r := range stored {
		byKey[[3]string{r.TeamID, r.TraceID, r.SpanID}] = r
	}
	var out []ServedSpan
	for k, req := range all {
		if _, was := before[k]; was {
			continue
		}
		app, ok := byKey[k]
		if !ok || !countedAppSpan(app) {
			continue
		}
		out = append(out, ServedSpan{App: app, Request: req})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].App.SpanID < out[j].App.SpanID })
	return out
}

// ExternalParentTraces are the (team, trace) pairs of a batch's gateway
// request spans whose parent is not in the batch: the calls an
// application span stored apart may have made.
func ExternalParentTraces(rows []SpanRow) [][2]string {
	in := make(map[[3]string]bool, len(rows))
	for _, r := range rows {
		in[[3]string{r.TeamID, r.TraceID, r.SpanID}] = true
	}
	seen := map[[2]string]bool{}
	var out [][2]string
	for _, r := range rows {
		k := [2]string{r.TeamID, r.TraceID}
		if r.Kind == SpanKindRequest && r.ParentSpanID != "" && !in[[3]string{r.TeamID, r.TraceID, r.ParentSpanID}] && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

// applyServed takes the newly served spans' contribution out of their
// trace's delta: the call, its cost and its tokens, once (the request span
// of the same batch adds the ledger's).
func applyServed(deltas []*traceDelta, served []ServedSpan) {
	if len(served) == 0 {
		return
	}
	byTrace := make(map[[2]string]*traceDelta, len(deltas))
	for _, d := range deltas {
		byTrace[[2]string{d.team, d.trace}] = d
	}
	neg := func(p *int64) *int64 {
		if p == nil {
			return nil
		}
		v := -*p
		return &v
	}
	for _, sv := range served {
		d := byTrace[[2]string{sv.App.TeamID, sv.App.TraceID}]
		if d == nil {
			continue
		}
		if d.llm > 0 {
			d.llm--
		}
		if sv.App.CostState == "known" && sv.App.CostUSD != nil {
			d.costs = append(d.costs, "-"+strings.TrimPrefix(*sv.App.CostUSD, "-"))
		}
		d.input, d.output = addInt(d.input, neg(sv.App.InputTokens)), addInt(d.output, neg(sv.App.OutputTokens))
	}
}

// servedRows are the stored spans of served marked served, for the
// batch's traces a bound did not leave out.
func servedRows(served []ServedSpan, accepted func(team, trace string) bool) []SpanRow {
	var out []SpanRow
	for _, sv := range served {
		if accepted(sv.App.TeamID, sv.App.TraceID) {
			r := sv.App
			MarkServed(&r, sv.Request)
			out = append(out, r)
		}
	}
	return out
}

// storedServedCandidates reads the application and request spans of the
// pairs' traces, as stored, for NewlyServedAppSpans.
func storedServedCandidates(ctx context.Context, tx pgx.Tx, pairs [][2]string) ([]SpanRow, error) {
	teams, traces := make([]string, len(pairs)), make([]string, len(pairs))
	for i, p := range pairs {
		teams[i], traces[i] = p[0], p[1]
	}
	rows, err := tx.Query(ctx, `SELECT `+spanSelectColumns+` FROM gateway_spans WHERE (team_id,trace_id) IN (SELECT * FROM unnest($1::text[],$2::text[])) AND kind IN ('app','request')`, teams, traces)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SpanRow
	for rows.Next() {
		r, err := scanSpan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SummarizeTraceDeltasServed is SummarizeTraceDeltas with the newly served
// spans' contribution taken out (the analytics store engine).
func SummarizeTraceDeltasServed(rows []SpanRow, served []ServedSpan) []TraceSummaryDelta {
	return summarizeDeltas(traceDeltasServed(rows, served))
}

func traceDeltasServed(rows []SpanRow, served []ServedSpan) []*traceDelta {
	deltas := traceDeltas(rows)
	applyServed(deltas, served)
	return deltas
}

// ServedRows marks served the stored spans a batch newly serves, for the
// traces accepted says were written (the analytics store engine).
func ServedRows(served []ServedSpan, accepted func(team, trace string) bool) []SpanRow {
	return servedRows(served, accepted)
}

// withoutStoredSpans drops the rows of a batch that are already stored, or
// that repeat an earlier row of the same batch (same team, trace, span and
// start). A stored span is its team's: the IDs and the start are the
// sender's to choose, and another team that sends the same ones keeps its
// own span.
func withoutStoredSpans(ctx context.Context, tx pgx.Tx, rows []SpanRow) ([]SpanRow, error) {
	teams, traces, spans, starts := make([]string, len(rows)), make([]string, len(rows)), make([]string, len(rows)), make([]time.Time, len(rows))
	for i, r := range rows {
		teams[i], traces[i], spans[i], starts[i] = r.TeamID, r.TraceID, r.SpanID, r.StartedAt
	}
	q, err := tx.Query(ctx, `SELECT g.team_id,g.trace_id,g.span_id,g.started_at FROM gateway_spans g
 JOIN unnest($1::text[],$2::text[],$3::timestamptz[],$4::text[]) AS k(t,sp,st,tm) ON g.trace_id=k.t AND g.span_id=k.sp AND g.started_at=k.st AND g.team_id=k.tm`, traces, spans, starts, teams)
	if err != nil {
		return nil, err
	}
	stored := map[string]bool{}
	for q.Next() {
		var tm, t, sp string
		var st time.Time
		if err := q.Scan(&tm, &t, &sp, &st); err != nil {
			q.Close()
			return nil, err
		}
		stored[tm+"\x00"+t+"/"+sp+"/"+st.UTC().Format(time.RFC3339Nano)] = true
	}
	q.Close()
	if err := q.Err(); err != nil {
		return nil, err
	}
	kept := rows[:0:0]
	for _, r := range rows {
		k := r.TeamID + "\x00" + r.TraceID + "/" + r.SpanID + "/" + r.StartedAt.UTC().Format(time.RFC3339Nano)
		if stored[k] {
			continue
		}
		stored[k] = true
		kept = append(kept, r)
	}
	return kept, nil
}
