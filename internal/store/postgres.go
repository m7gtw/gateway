package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/controlrepo"
	"github.com/m7gtw/gateway/internal/usagemodel"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/querylang"
)

var ErrConflict = controlrepo.ErrConflict
var ErrProviderNotFound = controlrepo.ErrProviderNotFound
var ErrMCPNotFound = controlrepo.ErrMCPNotFound
var ErrModelNotFound = controlrepo.ErrModelNotFound
var ErrModelInUse = controlrepo.ErrModelInUse
var ErrFeatureNotFound = controlrepo.ErrFeatureNotFound

type ProviderOverride = controlrepo.ProviderOverride

type Store struct {
	pool *pgxpool.Pool
	boot Boot
	// progress, when set, hears each migration as it commits (gateway migrate).
	progress func(AppliedMigration)
	// migrationLocks bounds how long one schema step waits for a table lock
	// and how many times it tries (storage.database.migration_lock_*).
	// Zero values use the defaults.
	migrationLocks MigrationLockPolicy
	// attribution caches the parsed body of the latest attribution rule
	// set version.
	attribution attributionCache
	// copyPool is the ClickHouse copy's own connection, opened on
	// first use, so a slow pass never holds a connection the request path
	// waits for.
	copyPool copyPool
	// spanPool is the span writer's own pool (spans.max_connections).
	spanPool spanPool
	// ingestSlots bounds the OTLP uploads holding a trace lock at once,
	// sized from the main pool on first use.
	ingestSlots     chan struct{}
	ingestSlotsOnce sync.Once
	// spanEngineAnalytics: spans live in the analytics store
	// (spans.engine analytics_store), so a completed end-user erasure is
	// logged for it as it is for the span copy.
	spanEngineAnalytics atomic.Bool
}

// Boot is what opening the database took, for the startup log: the first
// connection (including waiting for a database that is still starting), the
// wait for the migration lock another replica may hold, and each migration
// this process applied.
type Boot struct {
	Connect    time.Duration
	LockWait   time.Duration
	SchemaFrom int
	SchemaTo   int
	Migrations time.Duration
	Applied    []AppliedMigration
	// Mode is "apply" when this process could migrate, "verify" when
	// storage.database.auto_migrate false let it only check the schema.
	Mode string
	// RenamedFeatureIDs are the retired flag ids whose stored
	// overrides or approved grants this boot moved to the new id.
	RenamedFeatureIDs []RenamedFeatureID
}

// AppliedMigration is one schema step this process applied.
type AppliedMigration struct {
	Version  int
	Duration time.Duration
}

// Boot reports the timings of OpenConfigured; zero for a store opened otherwise.
func (s *Store) Boot() Boot {
	if s == nil {
		return Boot{}
	}
	return s.boot
}

func (s *Store) Close() {
	if s != nil {
		s.copyPool.close()
		s.spanPool.close()
		s.pool.Close()
	}
}

// v88: quota counters of past windows are pruned (PruneQuotaCounters). The
// window index lets the pruner find expired rows without scanning live ones,
// and the partial index finds the open reservations whose counters must
// survive until they settle or reconcile, without scanning the whole ledger.
func migrateQuotaCounterPruning(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=88)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE INDEX IF NOT EXISTS gateway_quota_counters_window_idx ON gateway_quota_counters(window_start);
CREATE INDEX IF NOT EXISTS gateway_quota_reservations_open_idx ON gateway_quota_reservations(id) WHERE state IN('reserved','unknown');
INSERT INTO gateway_schema_migrations(version) VALUES(88)`)
	return e
}

// v85: overrides saved for flags that were since renamed or removed are
// dropped once, so the snapshot loader keeps refusing unknown flags.
func migrateRetiredFeatureOverrides(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=85)`).Scan(&exists); e != nil || exists {
		return e
	}
	rows, err := tx.Query(ctx, `SELECT id FROM gateway_feature_overrides`)
	if err != nil {
		return err
	}
	var retired []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		if !migration85MutableFeature(id) {
			retired = append(retired, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM gateway_feature_overrides WHERE id = ANY($1)`, retired); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO gateway_schema_migrations(version) VALUES(85)`)
	return err
}

type UsageEvent = usagemodel.UsageEvent

// Ping checks the database connection, for health checks.
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

func (s *Store) Record(ctx context.Context, e UsageEvent) error {
	tags, err := usageTagsJSON(e.Tags)
	if err != nil {
		return ErrConflict
	}
	splitInput, splitRead, splitWrite, splitWrite1h := usageTokenSplit(e, nil)
	_, err = s.pool.Exec(ctx, `INSERT INTO gateway_usage_events (occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens,tags,owner_kind,owner_id,end_user,ttfb_ms,session_id,attempts,cache_kind,avoided_input_tokens,avoided_output_tokens,cached_input_tokens,auto_route,auto_route_baseline,timeout_kind,requested_model,service_tier,error_code,guardrail_blocked,attribution_group,attribution_rule,attribution_version,attribution_source,measured_input_tokens,cache_read_tokens,cache_write_tokens,cache_write_1h_tokens,customer_org,customer_team,customer_member,tag_sources,organization_id,feedback_key,origin,helper_kind,parent_request_id,batch_id,auto_route_choice,auto_route_reason,auto_route_transition,prompt_id,prompt_revision,prompt_source,prompt_label,stream_settle,internal_event_id,client) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14::jsonb,NULLIF($15,''),NULLIF($16,''),NULLIF($17,''),$18,NULLIF($19,''),$20,NULLIF($21,''),$22,$23,$24,NULLIF($25,''),NULLIF($26,''),NULLIF($27,''),NULLIF($28,''),NULLIF($29,''),NULLIF($30,''),NULLIF($31,''),NULLIF($32,''),NULLIF($33,''),NULLIF($34,0),NULLIF($35,''),$36,$37,$38,$39,NULLIF($40,''),NULLIF($41,''),NULLIF($42,''),$43::jsonb,NULLIF($44,''),NULLIF($45,''),NULLIF($46,''),NULLIF($47,''),NULLIF($48,''),NULLIF($49,''),NULLIF($50,''),NULLIF($51,''),NULLIF($52,''),NULLIF($53,''),NULLIF($54,0),NULLIF($55,''),NULLIF($56,''),NULLIF($57,''),NULLIF($58,''),NULLIF($59,'')) ON CONFLICT (internal_event_id) DO NOTHING`, e.At, e.RequestID, e.TraceID, e.Principal, e.KeyID, e.Team, e.Operation, e.Model, e.Provider, e.Status, e.DurationMS, e.InputTokens, e.OutputTokens, tags, e.OwnerKind, e.OwnerID, e.EndUser, e.TTFBMS, e.SessionID, e.Attempts, e.CacheKind, e.AvoidedInputTokens, e.AvoidedOutputTokens, e.CachedInputTokens, e.AutoRoute, e.AutoRouteBaseline, e.TimeoutKind, e.RequestedModel, e.ServiceTier, e.ErrorCode, e.GuardrailBlocked, e.AttributionGroup, e.AttributionRule, e.AttributionVersion, e.AttributionSource, splitInput, splitRead, splitWrite, splitWrite1h, e.CustomerOrg, e.CustomerTeam, e.CustomerMember, tagSourcesJSON(e.TagSources), e.Organization, e.FeedbackKey, e.Origin, e.HelperKind, e.ParentRequestID, e.BatchID, e.AutoRouteChoice, e.AutoRouteReason, e.AutoRouteTransition, e.PromptID, e.PromptRevision, e.PromptSource, e.PromptLabel, e.StreamSettle, e.InternalID, e.Client)
	return err
}

type Filter struct {
	Tags         map[string]string
	TagDimension string
	From         time.Time
	To           time.Time
	Principal    string
	Model        string
	Team         string
	Provider     string
	KeyID        string
	Operation    string
	EndUser      string
	// EndUserBreakdown adds the by_end_user ranking when the flag is on.
	EndUserBreakdown bool
	// RollupReads lets day-granularity reports read complete days from rollups.
	RollupReads bool
	// BudgetCharges adds the budget charge beside the valuation estimate.
	BudgetCharges bool
	// Origin keeps one origin: app also matches rows without
	// one. Empty: every origin.
	Origin string
	// OriginBreakdown adds the by_origin ranking (evaluation_tracing).
	OriginBreakdown bool
	// HelperKind keeps one helper sub-kind; it is set only
	// with Origin helper. Empty: every sub-kind.
	HelperKind string
	// TopRequests, when positive, adds the cost per request and the most
	// expensive requests of the selection to a valuation report
	// (cost_request_insights).
	TopRequests int
}

type LogFilter struct {
	Sort  string
	Order string
	Filter
	RequestID  string
	TraceID    string
	Status     string // all, success, error
	StatusCode int    // 0 means any HTTP status
	OwnerKind  string // optional exact owner filter; requires OwnerID
	OwnerID    string
	SessionID  string // client-declared session; requires session_tracking
	// ClientPrefix is a canonical address or CIDR matched against the
	// separate client source table; PostgreSQL only.
	ClientPrefix string
	// Query is a parsed query of the logs scope, joined to the
	// filters above by AND; its evaluation, text and span terms are
	// already resolved to sets.
	Query  *querylang.Expr
	Limit  int
	Offset int
}

type LogPage struct {
	Items      []UsageEvent `json:"items"`
	HasMore    bool         `json:"has_more"`
	NextOffset int          `json:"next_offset"`
	// ReadStore names the store that answered when analytics_store_request_logs
	// is on; absent otherwise.
	ReadStore *ReadSource `json:"read_store,omitempty"`
}

// logWhere is the predicate of a request log read and its arguments. $14
// and $15 are the page's limit and offset, for the caller's LIMIT clause.
func logWhere(f LogFilter) (string, []any, error) {
	if (f.OwnerKind == "") != (f.OwnerID == "") || (f.OwnerKind != "" && config.ValidateOwnerShape(&config.KeyOwner{Kind: f.OwnerKind, ID: f.OwnerID}) != nil) {
		return "", nil, ErrConflict
	}
	if config.ValidateUsageTags(f.Tags, config.MaxUsageTagFilters) != nil {
		return "", nil, ErrConflict
	}
	tags, _ := usageTagsJSON(f.Tags)
	args := []any{f.From, f.To, f.Principal, f.Model, f.Team, f.RequestID, f.TraceID, f.KeyID, f.Provider, f.Operation, f.Status, f.StatusCode, tags, f.Limit + 1, f.Offset, f.OwnerKind, f.OwnerID, f.EndUser, f.SessionID, f.ClientPrefix, f.Origin}
	query, err := logQueryClause(f.Query, &args)
	if err != nil {
		return "", nil, err
	}
	return `occurred_at >= $1 AND occurred_at < $2
	AND ($3 = '' OR principal = $3) AND ($4 = '' OR model = $4) AND ` + teamPredicate("team", "organization_id", "$5") + `
	AND ($6 = '' OR request_id = $6) AND ($7 = '' OR trace_id = $7) AND ($8 = '' OR key_id = $8)
	AND ($9 = '' OR provider = $9) AND ($10 = '' OR operation = $10)
	AND ($11 = 'all' OR ($11 = 'success' AND NOT ` + failedRow + `) OR ($11 = 'error' AND ` + failedRow + `))
	AND ($12 = 0 OR status = $12) AND ($13::jsonb='{}'::jsonb OR tags @> $13::jsonb)
	AND ($16 = '' OR (owner_kind = $16 AND owner_id = $17)) AND ($18 = '' OR end_user = $18) AND ($19 = '' OR session_id = $19)
	AND ` + clientSourcePredicate("$20") + ` AND ` + originPredicate("origin", "$21") + helperKindClause("helper_kind", f.HelperKind) + query, args, nil
}

// LogFacet counts the rows of a request log filter by the values of one
// field of the logs scope: the most frequent, at most 50.
func (s *Store) LogFacet(ctx context.Context, f LogFilter, field string) ([]FacetCount, error) {
	f.Limit, f.Offset = facetValueLimit-1, 0
	where, args, err := logWhere(f)
	if err != nil {
		return nil, err
	}
	expr, array, err := FacetExpr(querylang.ScopeLogs, field, pgLogDialect(&args))
	if err != nil {
		return nil, err
	}
	out := []FacetCount{}
	source := `(SELECT (` + expr + `)::text AS v FROM gateway_usage_events WHERE ` + where + `) m`
	if array {
		source = `(SELECT x AS v FROM gateway_usage_events, unnest(` + expr + `) AS x WHERE ` + where + `) m`
	}
	rows, err := s.pool.Query(ctx, `SELECT v,count(*) FROM `+source+` WHERE v <> '' GROUP BY 1 ORDER BY 2 DESC,1 LIMIT $14 OFFSET $15`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c FacetCount
		if err := rows.Scan(&c.Value, &c.Count); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListUsage reads persisted metadata only. Stable ordering prevents ties in
// occurred_at from moving unpredictably between pages.
func (s *Store) ListUsage(ctx context.Context, f LogFilter) (LogPage, error) {
	page := LogPage{Items: []UsageEvent{}}
	ordering, err := logOrdering(f.Sort, f.Order)
	if err != nil {
		return page, err
	}
	where, args, err := logWhere(f)
	if err != nil {
		return page, err
	}
	rows, err := s.pool.Query(ctx, `SELECT occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens,tags,coalesce(owner_kind,''),coalesce(owner_id,''),coalesce(end_user,''),ttfb_ms,coalesce(session_id,''),attempts,coalesce(timeout_kind,''),coalesce(requested_model,''),coalesce(service_tier,''),coalesce(error_code,''),coalesce(guardrail_blocked,''),coalesce(organization_id,''),coalesce(origin,''),coalesce(helper_kind,''),coalesce(parent_request_id,''),coalesce(batch_id,''),coalesce(prompt_id,''),coalesce(prompt_revision,0),coalesce(prompt_source,''),coalesce(prompt_label,''),coalesce(stream_settle,''),model_parts
	FROM gateway_usage_events
	WHERE `+where+`
	ORDER BY `+ordering+` LIMIT $14 OFFSET $15`, args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var e UsageEvent
		if err := rows.Scan(&e.At, &e.RequestID, &e.TraceID, &e.Principal, &e.KeyID, &e.Team, &e.Operation, &e.Model, &e.Provider, &e.Status, &e.DurationMS, &e.InputTokens, &e.OutputTokens, &e.Tags, &e.OwnerKind, &e.OwnerID, &e.EndUser, &e.TTFBMS, &e.SessionID, &e.Attempts, &e.TimeoutKind, &e.RequestedModel, &e.ServiceTier, &e.ErrorCode, &e.GuardrailBlocked, &e.Organization, &e.Origin, &e.HelperKind, &e.ParentRequestID, &e.BatchID, &e.PromptID, &e.PromptRevision, &e.PromptSource, &e.PromptLabel, &e.StreamSettle, &e.ModelParts); err != nil {
			return page, err
		}
		if len(page.Items) == f.Limit {
			page.HasMore = true
			break
		}
		page.Items = append(page.Items, e)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if page.HasMore && f.Offset+len(page.Items) <= 10000 {
		page.NextOffset = f.Offset + len(page.Items)
	} else {
		page.HasMore = false
	}
	return page, nil
}

type Summary = usagemodel.Summary

type Point struct {
	Time             time.Time `json:"time"`
	Requests         int64     `json:"requests"`
	Errors           int64     `json:"errors"`
	InputTokens      int64     `json:"input_tokens"`
	OutputTokens     int64     `json:"output_tokens"`
	Success          int64     `json:"success"`
	TokenReports     int64     `json:"token_reports"`
	AverageLatencyMS float64   `json:"average_latency_ms"`
	P95LatencyMS     float64   `json:"p95_latency_ms"`
	// P95Unavailable is set when complete days came from rollups, where a
	// percentile cannot be merged; the value is then absent, never estimated.
	P95Unavailable bool `json:"p95_unavailable,omitempty"`
	// Calls counts every row, as Summary.Calls does.
	Calls int64 `json:"calls"`
}

type Breakdown struct {
	Name             string  `json:"name"`
	Requests         int64   `json:"requests"`
	Errors           int64   `json:"errors"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	Success          int64   `json:"success"`
	TokenReports     int64   `json:"token_reports"`
	AverageLatencyMS float64 `json:"average_latency_ms"`
	P95LatencyMS     float64 `json:"p95_latency_ms"`
	// P95Unavailable is set when complete days came from rollups, where a
	// percentile cannot be merged; the value is then absent, never estimated.
	P95Unavailable bool `json:"p95_unavailable,omitempty"`
	// Calls counts every row, as Summary.Calls does.
	Calls int64 `json:"calls"`
}

type Report struct {
	TagDimension        string      `json:"tag_dimension,omitempty"`
	ByTag               []Breakdown `json:"by_tag,omitempty"`
	BucketSeconds       int         `json:"bucket_seconds"`
	DimensionLimit      int         `json:"dimension_limit"`
	TruncatedDimensions []string    `json:"truncated_dimensions"`
	From                time.Time   `json:"from"`
	To                  time.Time   `json:"to"`
	Summary             Summary     `json:"summary"`
	PreviousSummary     *Summary    `json:"previous_summary,omitempty"`
	Timeline            []Point     `json:"timeline"`
	ByModel             []Breakdown `json:"by_model"`
	ByProvider          []Breakdown `json:"by_provider"`
	ByPrincipal         []Breakdown `json:"by_principal"`
	ByTeam              []Breakdown `json:"by_team"`
	ByKey               []Breakdown `json:"by_key"`
	ByOperation         []Breakdown `json:"by_operation"`
	ByEndUser           []Breakdown `json:"by_end_user,omitempty"`
	ByStatus            []Breakdown `json:"by_status,omitempty"`
	// ByOrigin splits the calls by origin (evaluation_tracing): every row
	// of an origin, helper calls and fallback attempts included, so its
	// requests are calls; ByHelperKind splits the helper calls by sub-kind.
	ByOrigin     []Breakdown  `json:"by_origin,omitempty"`
	ByHelperKind []Breakdown  `json:"by_helper_kind,omitempty"`
	Recent       []UsageEvent `json:"recent"`
	// RollupCoverage names the complete days answered from rollups.
	RollupCoverage *RollupCoverage `json:"rollup_coverage,omitempty"`
	// ReadStore names the store that answered when a ClickHouse purpose
	// is on; absent otherwise.
	ReadStore *ReadSource `json:"read_store,omitempty"`
}

// ReadSource is the store that answered a read and, for PostgreSQL, why
// the ClickHouse copy was not used.
type ReadSource struct {
	Source         string   `json:"source"`
	FallbackReason string   `json:"fallback_reason,omitempty"`
	LagSeconds     *float64 `json:"lag_seconds,omitempty"`
}

// Request returns the latest event for a client-provided request ID. Callers
// should use TraceID as the disambiguator if clients reuse the same ID.
func (s *Store) Request(ctx context.Context, requestID string) (UsageEvent, error) {
	var e UsageEvent
	err := s.pool.QueryRow(ctx, `SELECT occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens,tags,coalesce(owner_kind,''),coalesce(owner_id,''),coalesce(end_user,''),ttfb_ms,coalesce(session_id,''),attempts,coalesce(timeout_kind,''),coalesce(requested_model,''),coalesce(service_tier,''),coalesce(error_code,''),coalesce(guardrail_blocked,''),coalesce(origin,''),coalesce(helper_kind,''),coalesce(parent_request_id,''),coalesce(batch_id,''),coalesce(prompt_id,''),coalesce(prompt_revision,0),coalesce(prompt_source,''),coalesce(prompt_label,''),coalesce(stream_settle,''),model_parts FROM gateway_usage_events WHERE request_id=$1 ORDER BY occurred_at DESC,id DESC LIMIT 1`, requestID).Scan(&e.At, &e.RequestID, &e.TraceID, &e.Principal, &e.KeyID, &e.Team, &e.Operation, &e.Model, &e.Provider, &e.Status, &e.DurationMS, &e.InputTokens, &e.OutputTokens, &e.Tags, &e.OwnerKind, &e.OwnerID, &e.EndUser, &e.TTFBMS, &e.SessionID, &e.Attempts, &e.TimeoutKind, &e.RequestedModel, &e.ServiceTier, &e.ErrorCode, &e.GuardrailBlocked, &e.Origin, &e.HelperKind, &e.ParentRequestID, &e.BatchID, &e.PromptID, &e.PromptRevision, &e.PromptSource, &e.PromptLabel, &e.StreamSettle, &e.ModelParts)
	return e, err
}

// RequestInTeams applies the membership boundary inside the SQL lookup. A
// reused request ID in another team cannot shadow an authorized event. Of
// each team, only the events recorded in its current organization.
func (s *Store) RequestInTeams(ctx context.Context, requestID string, teamIDs []string) (UsageEvent, error) {
	var e UsageEvent
	err := s.pool.QueryRow(ctx, `SELECT occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens,tags,coalesce(owner_kind,''),coalesce(owner_id,''),coalesce(end_user,''),ttfb_ms,coalesce(session_id,''),attempts,coalesce(timeout_kind,''),coalesce(requested_model,''),coalesce(service_tier,''),coalesce(error_code,''),coalesce(guardrail_blocked,''),coalesce(origin,''),coalesce(helper_kind,''),coalesce(parent_request_id,''),coalesce(batch_id,''),coalesce(prompt_id,''),coalesce(prompt_revision,0),coalesce(prompt_source,''),coalesce(prompt_label,''),coalesce(stream_settle,''),model_parts FROM gateway_usage_events WHERE request_id=$1 AND `+teamRows("team", "organization_id", "$2")+` ORDER BY occurred_at DESC,id DESC LIMIT 1`, requestID, teamIDs).Scan(&e.At, &e.RequestID, &e.TraceID, &e.Principal, &e.KeyID, &e.Team, &e.Operation, &e.Model, &e.Provider, &e.Status, &e.DurationMS, &e.InputTokens, &e.OutputTokens, &e.Tags, &e.OwnerKind, &e.OwnerID, &e.EndUser, &e.TTFBMS, &e.SessionID, &e.Attempts, &e.TimeoutKind, &e.RequestedModel, &e.ServiceTier, &e.ErrorCode, &e.GuardrailBlocked, &e.Origin, &e.HelperKind, &e.ParentRequestID, &e.BatchID, &e.PromptID, &e.PromptRevision, &e.PromptSource, &e.PromptLabel, &e.StreamSettle, &e.ModelParts)
	return e, err
}

type ControlSnapshot = controlrepo.Snapshot

func (s *Store) ControlSnapshot(ctx context.Context) (ControlSnapshot, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return ControlSnapshot{}, err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&version); err != nil {
		return ControlSnapshot{}, err
	}
	rows, err := tx.Query(ctx, `SELECT id, body FROM gateway_model_overrides`)
	if err != nil {
		return ControlSnapshot{}, err
	}
	defer rows.Close()
	models := map[string]config.Model{}
	for rows.Next() {
		var id string
		var raw []byte
		var model config.Model
		if err := rows.Scan(&id, &raw); err != nil {
			return ControlSnapshot{}, err
		}
		if err := json.Unmarshal(raw, &model); err != nil {
			return ControlSnapshot{}, err
		}
		if model.ID != id {
			return ControlSnapshot{}, fmt.Errorf("model override ID mismatch: %s", id)
		}
		models[id] = model
	}
	if err := rows.Err(); err != nil {
		return ControlSnapshot{}, err
	}
	rows.Close()
	rows, err = tx.Query(ctx, `SELECT id,body,secret FROM gateway_provider_overrides`)
	if err != nil {
		return ControlSnapshot{}, err
	}
	providers := map[string]ProviderOverride{}
	for rows.Next() {
		var id string
		var raw, secret []byte
		var p config.Provider
		if err := rows.Scan(&id, &raw, &secret); err != nil {
			rows.Close()
			return ControlSnapshot{}, err
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			rows.Close()
			return ControlSnapshot{}, err
		}
		if p.ID != id {
			rows.Close()
			return ControlSnapshot{}, fmt.Errorf("provider override ID mismatch: %s", id)
		}
		providers[id] = ProviderOverride{Provider: p, Secret: secret}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return ControlSnapshot{}, err
	}
	rows.Close()
	rows, err = tx.Query(ctx, `SELECT provider_id,credential_id,secret FROM gateway_provider_credentials ORDER BY provider_id,credential_id`)
	if err != nil {
		return ControlSnapshot{}, err
	}
	for rows.Next() {
		var providerID, credentialID string
		var cipher []byte
		if err = rows.Scan(&providerID, &credentialID, &cipher); err != nil {
			rows.Close()
			return ControlSnapshot{}, err
		}
		item, ok := providers[providerID]
		if !ok || !item.Provider.HasCredentialPool() || len(item.CredentialSecrets) >= config.MaxProviderCredentials {
			rows.Close()
			return ControlSnapshot{}, fmt.Errorf("invalid provider credential rows")
		}
		known := false
		for _, entry := range item.Provider.Credentials {
			if entry.ID == credentialID {
				known = true
				break
			}
		}
		if !known || len(cipher) == 0 {
			rows.Close()
			return ControlSnapshot{}, fmt.Errorf("invalid provider credential row")
		}
		if item.CredentialSecrets == nil {
			item.CredentialSecrets = map[string][]byte{}
		}
		item.CredentialSecrets[credentialID] = cipher
		providers[providerID] = item
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return ControlSnapshot{}, err
	}
	rows.Close()
	rows, err = tx.Query(ctx, `SELECT id,body FROM gateway_mcp_overrides`)
	if err != nil {
		return ControlSnapshot{}, err
	}
	mcp := map[string]config.MCPServer{}
	for rows.Next() {
		var id string
		var raw []byte
		var server config.MCPServer
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return ControlSnapshot{}, err
		}
		if err := json.Unmarshal(raw, &server); err != nil {
			rows.Close()
			return ControlSnapshot{}, err
		}
		if server.ID != id {
			rows.Close()
			return ControlSnapshot{}, fmt.Errorf("MCP override ID mismatch: %s", id)
		}
		mcp[id] = server
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return ControlSnapshot{}, err
	}
	rows.Close()
	rows, err = tx.Query(ctx, `SELECT id,enabled FROM gateway_feature_overrides`)
	if err != nil {
		return ControlSnapshot{}, err
	}
	features := map[string]bool{}
	for rows.Next() {
		var id string
		var enabled bool
		if err := rows.Scan(&id, &enabled); err != nil {
			rows.Close()
			return ControlSnapshot{}, err
		}
		if !config.RuntimeMutableFeature(id) {
			rows.Close()
			return ControlSnapshot{}, unsupportedFeatureOverrideError(id)
		}
		features[id] = enabled
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return ControlSnapshot{}, err
	}
	rows.Close()
	rows, err = tx.Query(ctx, `SELECT id,body FROM gateway_rate_policy_overrides`)
	if err != nil {
		return ControlSnapshot{}, err
	}
	ratePolicies := map[string]config.RatePolicy{}
	for rows.Next() {
		var id string
		var raw []byte
		var policy config.RatePolicy
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return ControlSnapshot{}, err
		}
		if err := json.Unmarshal(raw, &policy); err != nil {
			rows.Close()
			return ControlSnapshot{}, err
		}
		if policy.ID != id {
			rows.Close()
			return ControlSnapshot{}, fmt.Errorf("rate policy override ID mismatch: %s", id)
		}
		ratePolicies[id] = policy
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return ControlSnapshot{}, err
	}
	rows.Close()
	priceBook, err := priceBookOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	usageTags, err := usageTagPolicyOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	catalogArchive, err := catalogArchiveSnapshot(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	bootSettings, err := bootSettingsOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	logDestinationPolicy, err := logDestinationPolicyOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	realtimePolicy, err := realtimePolicyOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	askAI, err := askAISettingsOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	loggingLevel, err := loggingOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	streamClocks, err := streamClocksOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	resiliency, err := resiliencyOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	licenseCipher, err := licenseOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	costAdjustments, err := costAdjustmentsOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	cacheBackend, err := cacheBackendOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	accessGroups, err := accessGroupOverrides(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	branding, err := brandingOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	localInference, err := localInferenceOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	alertChannels, err := alertChannelOverrides(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	guardrails, err := guardrailOverrides(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	agents, err := agentOverrides(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	policies, err := guardrailPolicyOverrides(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	panicked, err := panicState(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	modelRegistry, err := modelRegistryOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	modelRankings, err := modelRankingsOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	spanStore, err := spanStoreOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	otlpIngest, err := otlpIngestOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	samlSettings, err := samlSettingsOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	federatedMFA, err := federatedMFASnapshot(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	namedOIDC, err := oidcProviderSnapshot(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	keySecurity, err := keySecurityOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	managedKeyCache, err := managedKeyCacheOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	localMFA, err := localMFAOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	publicHub, err := publicHubOverride(ctx, tx)
	if err != nil {
		return ControlSnapshot{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ControlSnapshot{}, err
	}
	return ControlSnapshot{FederatedMFA: federatedMFA, OIDCProviders: namedOIDC, KeySecurity: keySecurity, ManagedKeyCache: managedKeyCache, LocalMFA: localMFA, PublicHub: publicHub, SAML: samlSettings, ModelRegistry: modelRegistry, ModelRankings: modelRankings, SpanStore: spanStore, OTLPIngest: otlpIngest, BootSettings: bootSettings, LogDestinationPolicy: logDestinationPolicy, RealtimePolicy: realtimePolicy, AskAI: askAI, LoggingLevel: loggingLevel, LicenseCiphertext: licenseCipher, CostAdjustments: costAdjustments, Version: version, Models: models, Providers: providers, MCP: mcp, Features: features, RatePolicies: ratePolicies, PriceBook: priceBook, CatalogArchive: catalogArchive, Resiliency: resiliency, StreamClocks: streamClocks, UsageTags: usageTags, CacheBackend: cacheBackend, AccessGroups: accessGroups, Branding: branding, LocalInference: localInference, AlertChannels: alertChannels, Guardrails: guardrails, Policies: policies, Agents: agents, Panic: panicked}, nil
}

func (s *Store) SetFeatureOverride(ctx context.Context, id string, enabled *bool, expectedVersion int64, requestID string) (int64, error) {
	if !config.RuntimeMutableFeature(id) {
		return 0, fmt.Errorf("feature %q cannot be changed at runtime", id)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	candidate, grantChecked := ctx.Value(featureGrantCandidateKey{}).(featureGrantCandidate)
	if grantChecked {
		if err = entitlementLock(ctx, tx); err != nil {
			return 0, err
		}
	}
	var version int64
	if err := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, err
	}
	if version != expectedVersion {
		return version, ErrConflict
	}
	if grantChecked {
		if err = checkEntitlementGrant(ctx, tx, candidate.before, candidate.after); err != nil {
			return version, err
		}
		if candidate.base != nil {
			if err = approveEntitlementBaseInTx(ctx, tx, *candidate.base, requestID, candidate.features); err != nil {
				return version, err
			}
		}
	}

	action := "feature.revert"
	if enabled == nil {
		result, err := tx.Exec(ctx, `DELETE FROM gateway_feature_overrides WHERE id=$1`, id)
		if err != nil {
			return 0, err
		}
		if result.RowsAffected() == 0 {
			return 0, ErrFeatureNotFound
		}
	} else {
		action = "feature.set"
		if _, err := tx.Exec(ctx, `INSERT INTO gateway_feature_overrides (id,enabled) VALUES ($1,$2) ON CONFLICT (id) DO UPDATE SET enabled=EXCLUDED.enabled,updated_at=now()`, id, *enabled); err != nil {
			return 0, err
		}
	}
	if id == "oidc_providers" || id == "oidc_login" || id == "oidc_group_policy" || id == "oidc_backchannel_logout" {
		if _, err := tx.Exec(ctx, `UPDATE gateway_named_oidc_generations SET generation=nextval('gateway_named_oidc_generation'),changed_at=clock_timestamp()`); err != nil {
			return 0, err
		}
	}
	if id == "google_oidc_login" || id == "microsoft_oidc_login" {
		if err = advanceNamedOIDCVendorGenerations(ctx, tx, id); err != nil {
			return 0, err
		}
	}
	if id == "federated_mfa" {
		if err = advanceFederatedMFAFlag(ctx, tx); err != nil {
			return 0, err
		}
	}
	if id == "saml_login" {
		if _, err := tx.Exec(ctx, `UPDATE gateway_saml_auth_state SET generation=generation+1 WHERE id=1`); err != nil {
			return 0, err
		}
	}
	version++
	if _, err := tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit (action,target_id,actor,request_id,version) VALUES ($1,$2,$3,$4,$5)`, action, id, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return version, nil
}

func (s *Store) UpsertProvider(ctx context.Context, provider config.Provider, ciphertext []byte, expectedVersion int64, requestID string) (int64, error) {
	return s.upsertProviderCredentials(ctx, provider, ciphertext, nil, expectedVersion, requestID)
}

func (s *Store) DeleteProviderOverride(ctx context.Context, id string, expectedVersion int64, requestID string) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err = lockProviderMutationActor(ctx, tx); err != nil {
		return 0, err
	}
	var version int64
	if err := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, err
	}
	if version != expectedVersion {
		return version, ErrConflict
	}
	var body []byte
	if err := tx.QueryRow(ctx, `SELECT body FROM gateway_provider_overrides WHERE id=$1 FOR UPDATE`, id).Scan(&body); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return version, ErrProviderNotFound
		}
		return 0, err
	}
	var previous config.Provider
	if json.Unmarshal(body, &previous) != nil {
		return 0, fmt.Errorf("invalid existing provider metadata")
	}
	if err := checkQuotaProviderDeletion(ctx, tx, id); err != nil {
		return version, err
	}
	if err := checkProviderPoolMutation(ctx, tx, &previous, nil); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_provider_overrides WHERE id=$1`, id)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() == 0 {
		return version, ErrProviderNotFound
	}
	version++
	if _, err := tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit (action,target_id,actor,request_id,version) VALUES ('provider.delete',$1,$2,$3,$4)`, id, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return version, nil
}

func (s *Store) UpsertMCP(ctx context.Context, server config.MCPServer, expectedVersion int64, requestID string) (int64, error) {
	body, err := json.Marshal(server)
	if err != nil {
		return 0, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, err
	}
	if version != expectedVersion {
		return version, ErrConflict
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_mcp_overrides (id,body) VALUES ($1,$2) ON CONFLICT (id) DO UPDATE SET body=EXCLUDED.body,updated_at=now()`, server.ID, body); err != nil {
		return 0, err
	}
	version++
	if _, err := tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit (action,target_id,actor,request_id,version) VALUES ('mcp.upsert',$1,$2,$3,$4)`, server.ID, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return version, nil
}

func (s *Store) DeleteMCPOverride(ctx context.Context, id string, expectedVersion int64, requestID string) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, err
	}
	if version != expectedVersion {
		return version, ErrConflict
	}
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_mcp_overrides WHERE id=$1`, id)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() == 0 {
		return version, ErrMCPNotFound
	}
	version++
	if _, err := tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit (action,target_id,actor,request_id,version) VALUES ('mcp.delete',$1,$2,$3,$4)`, id, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return version, nil
}

func (s *Store) UpsertModel(ctx context.Context, model config.Model, expectedVersion int64, requestID string) (int64, error) {
	body, err := json.Marshal(model)
	if err != nil {
		return 0, err
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err := lockTargetConditionMutation(ctx, tx); err != nil {
		return 0, err
	}
	var version int64
	if err := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, err
	}
	if version != expectedVersion {
		return version, ErrConflict
	}
	if err := checkTargetConditionMutation(ctx, tx, version); err != nil {
		return version, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_model_overrides (id,body,updated_at) VALUES ($1,$2,now()) ON CONFLICT (id) DO UPDATE SET body=EXCLUDED.body,updated_at=now()`, model.ID, body); err != nil {
		return 0, err
	}
	version++
	if _, err := tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	// A versioned save (routing_versions) records the model as an
	// immutable routing version in the same transaction.
	if w := RoutingVersionOf(ctx); w != nil {
		if err := recordRoutingVersion(ctx, tx, w, model, body, version, requestID); err != nil {
			return 0, err
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit (action,target_id,actor,request_id,version) VALUES ($1,$2,$3,$4,$5)`, routingAuditAction(ctx), model.ID, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return version, nil
}

func (s *Store) DeleteModelOverride(ctx context.Context, id string, expectedVersion int64, removeAlias bool, requestID string) (int64, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err := lockTargetConditionMutation(ctx, tx); err != nil {
		return 0, err
	}
	var version int64
	if err := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, err
	}
	if version != expectedVersion {
		return version, ErrConflict
	}
	if err := checkTargetConditionMutation(ctx, tx, version); err != nil {
		return version, err
	}
	if removeAlias {
		var inUse bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_managed_keys WHERE deleted_at IS NULL AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now()) AND $1 = ANY(allowed_models))`, id).Scan(&inUse); err != nil {
			return 0, err
		}
		if inUse {
			return version, ErrModelInUse
		}
	}
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_model_overrides WHERE id=$1`, id)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() == 0 {
		return version, ErrModelNotFound
	}
	version++
	if _, err := tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit (action,target_id,actor,request_id,version) VALUES ('model.delete',$1,$2,$3,$4)`, id, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return version, nil
}
