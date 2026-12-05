package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"time"

	"github.com/jackc/pgx/v5"
)

// Optimization baselines: an immutable snapshot of a window's
// usage per model together with the exact approved rates in force when it
// was captured. Later windows are valued at those same rates, so a price
// change never shows up as a saving.

// migrateOptimizationBaselines is part of migration 148.
func migrateOptimizationBaselines(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS gateway_optimization_baselines(
 id TEXT PRIMARY KEY CHECK(id ~ '^ob_[0-9a-f]{24}$'),
 name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 120),
 team TEXT NOT NULL DEFAULT '',
 window_from TIMESTAMPTZ NOT NULL,
 window_to TIMESTAMPTZ NOT NULL CHECK(window_to>window_from),
 body JSONB NOT NULL CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=1048576),
 fingerprint TEXT NOT NULL CHECK(fingerprint ~ '^[0-9a-f]{64}$'),
 actor TEXT NOT NULL,
 request_id TEXT NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
CREATE OR REPLACE FUNCTION gateway_optimization_baselines_immutable() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'optimization baselines are immutable'; END$$;
DROP TRIGGER IF EXISTS gateway_optimization_baselines_immutable ON gateway_optimization_baselines;
CREATE TRIGGER gateway_optimization_baselines_immutable BEFORE UPDATE OR DELETE ON gateway_optimization_baselines FOR EACH ROW EXECUTE FUNCTION gateway_optimization_baselines_immutable();
DROP TRIGGER IF EXISTS gateway_optimization_baselines_no_truncate ON gateway_optimization_baselines;
CREATE TRIGGER gateway_optimization_baselines_no_truncate BEFORE TRUNCATE ON gateway_optimization_baselines FOR EACH STATEMENT EXECUTE FUNCTION gateway_optimization_baselines_immutable()`)
	return err
}

// OptimizationRow aggregates successful usage events of one model by how
// they were served and by the price set that billed them: the service tier
// the provider reported and the side of the long-context threshold each
// request fell on.
type OptimizationRow struct {
	Model         string `json:"model"`
	Provider      string `json:"provider"`
	CacheKind     string `json:"cache_kind,omitempty"`
	AutoRoute     string `json:"auto_route,omitempty"`
	RouteBaseline string `json:"route_baseline,omitempty"`
	Requests      int64  `json:"requests"`
	// InputTokens counts every input token of the served requests: the
	// valuation's measured input when the split is known (cache reads and
	// writes included), otherwise the reported input_tokens.
	InputTokens   int64 `json:"input_tokens"`
	OutputTokens  int64 `json:"output_tokens"`
	CachedInput   int64 `json:"cached_input_tokens"`
	AvoidedInput  int64 `json:"avoided_input_tokens"`
	AvoidedOutput int64 `json:"avoided_output_tokens"`
	// TokensUnknown counts served requests without a reported token
	// count; AvoidedUnknown counts cache hits whose stored answer had no
	// usage, so their avoided tokens are unknown.
	TokensUnknown  int64 `json:"tokens_unknown"`
	AvoidedUnknown int64 `json:"avoided_unknown"`
	// Fields of body version 2 (migration 149). They are omitted when zero,
	// so a baseline captured before keeps the exact body its fingerprint
	// covers; the body's version says whether they were recorded at all.
	//
	// ServiceTier is the tier the provider reported ("" when it named
	// none). LongContext says the requests' input (the avoided input of a
	// cache hit) is above the model's long-context threshold, and
	// RouteBaselineLongContext the same against the routing candidate's
	// threshold. CacheWrite and CacheWrite1h sum the five-minute and
	// one-hour cache writes; CacheWriteUnknown counts served requests whose
	// split is unknown (NULL), so whether they wrote is unknown, never zero.
	ServiceTier              string `json:"service_tier,omitempty"`
	LongContext              bool   `json:"long_context,omitempty"`
	RouteBaselineLongContext bool   `json:"route_baseline_long_context,omitempty"`
	CacheWrite               int64  `json:"cache_write_tokens,omitempty"`
	CacheWrite1h             int64  `json:"cache_write_1h_tokens,omitempty"`
	CacheWriteUnknown        int64  `json:"cache_write_unknown,omitempty"`
	// LongContextUnknown and RouteBaselineLongContextUnknown say the side
	// of the served model's (or the routing candidate's) threshold is
	// unknown: the split is unknown and the threshold lies between the
	// reported input and the reported input plus its cache reads. Such a
	// row is unpriced at a rate with a long-context tier.
	LongContextUnknown              bool `json:"long_context_unknown,omitempty"`
	RouteBaselineLongContextUnknown bool `json:"route_baseline_long_context_unknown,omitempty"`
}

// UnreportedServiceTier is the tier of a request that asked for a service
// tier its answer did not report: no rate prices it, so it stays unpriced.
const UnreportedServiceTier = "(unreported)"

const maxOptimizationRows = 2000

// OptimizationRows reads [from, to) filtered by team before aggregation.
// thresholds maps a model alias to its rate's long-context threshold, so
// each request lands in the price set that billed it while the rows stay
// bounded: one row per model, route, reported tier, threshold side and
// whether the split is known. Every request of a row has the same price
// set, so valuing the row's sums is exact.
func (s *Store) OptimizationRows(ctx context.Context, team string, from, to time.Time, thresholds map[string]int64) ([]OptimizationRow, bool, error) {
	if thresholds == nil {
		thresholds = map[string]int64{}
	}
	limits, err := json.Marshal(thresholds)
	if err != nil {
		return nil, false, err
	}
	// A request that asked for a tier the answer did not report was left
	// unknown by its valuation (service_tier_unreported): its tier is
	// UnreportedServiceTier, which no rate prices, never the standard one.
	// A served request without a known split (before migration 149, or
	// measured by no valuation) reports input_tokens that some dialects
	// count without the cache reads: when the threshold lies between the
	// reported input and the reported input plus its reads, its side of
	// the threshold is unknown.
	rows, err := s.pool.Query(ctx, `WITH e AS (
 SELECT u.model,coalesce(u.provider,'') AS provider,coalesce(u.cache_kind,'') AS cache_kind,coalesce(u.auto_route,'') AS auto_route,coalesce(u.auto_route_baseline,'') AS route_baseline,
  CASE WHEN v.reason='service_tier_unreported' THEN $6 ELSE coalesce(u.service_tier,'') END AS tier,
  coalesce(u.measured_input_tokens,u.input_tokens) AS input_all,u.input_tokens,u.output_tokens,coalesce(u.cache_read_tokens,u.cached_input_tokens) AS read_tokens,coalesce(u.cached_input_tokens,0) AS reported_read,u.cache_write_tokens,u.cache_write_1h_tokens,u.avoided_input_tokens,u.avoided_output_tokens,
  ($4::jsonb->>u.model)::bigint AS limit_model,($4::jsonb->>coalesce(u.auto_route_baseline,''))::bigint AS limit_route
 FROM gateway_usage_events u LEFT JOIN gateway_usage_valuations v ON v.usage_id=u.id
 WHERE u.occurred_at>=$1 AND u.occurred_at<$2 AND ($3='' OR u.team=$3) AND u.status BETWEEN 200 AND 299)
SELECT model,provider,cache_kind,auto_route,route_baseline,tier,
 coalesce(CASE WHEN cache_kind<>'' THEN avoided_input_tokens ELSE input_all END>limit_model,false),
 coalesce(cache_kind='' AND input_all>limit_route,false),
 coalesce(cache_kind='' AND cache_write_tokens IS NULL AND input_tokens<=limit_model AND input_tokens+reported_read>limit_model,false),
 coalesce(cache_kind='' AND cache_write_tokens IS NULL AND input_tokens<=limit_route AND input_tokens+reported_read>limit_route,false),
 cache_kind='' AND cache_write_tokens IS NULL,
 count(*),coalesce(sum(input_all),0),coalesce(sum(output_tokens),0),coalesce(sum(read_tokens),0),coalesce(sum(avoided_input_tokens),0),coalesce(sum(avoided_output_tokens),0),
 count(*) FILTER (WHERE cache_kind='' AND (input_tokens IS NULL OR output_tokens IS NULL)),count(*) FILTER (WHERE cache_kind<>'' AND (avoided_input_tokens IS NULL OR avoided_output_tokens IS NULL)),
 coalesce(sum(cache_write_tokens),0),coalesce(sum(cache_write_1h_tokens),0),count(*) FILTER (WHERE cache_kind='' AND cache_write_tokens IS NULL)
FROM e GROUP BY 1,2,3,4,5,6,7,8,9,10,11 ORDER BY 12 DESC,1,2,3,4,5,6,7,8,9,10,11 LIMIT $5`, from, to, team, string(limits), maxOptimizationRows+1, UnreportedServiceTier)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := []OptimizationRow{}
	truncated := false
	for rows.Next() {
		var r OptimizationRow
		var splitUnknown bool
		if err = rows.Scan(&r.Model, &r.Provider, &r.CacheKind, &r.AutoRoute, &r.RouteBaseline, &r.ServiceTier, &r.LongContext, &r.RouteBaselineLongContext, &r.LongContextUnknown, &r.RouteBaselineLongContextUnknown, &splitUnknown, &r.Requests, &r.InputTokens, &r.OutputTokens, &r.CachedInput, &r.AvoidedInput, &r.AvoidedOutput, &r.TokensUnknown, &r.AvoidedUnknown, &r.CacheWrite, &r.CacheWrite1h, &r.CacheWriteUnknown); err != nil {
			return nil, false, err
		}
		if len(out) == maxOptimizationRows {
			truncated = true
			break
		}
		out = append(out, r)
	}
	return out, truncated, rows.Err()
}

// OptimizationBodyVersion is the body version of a new baseline: 2 records
// each row's service tier, long-context side and cache writes. A body
// without a version, captured before, recorded none of them.
const OptimizationBodyVersion = 2

// OptimizationBaselineBody is the immutable content of a baseline.
type OptimizationBaselineBody struct {
	Rows []OptimizationRow `json:"rows"`
	// Rates maps a model alias to the approved rate that valued it when the
	// baseline was captured; an alias without one is unpriced.
	Rates     map[string]config.QuotaRate `json:"rates"`
	Truncated bool                        `json:"truncated"`
	// Version is omitted for a body captured before version 2, so its
	// canonical form, and the fingerprint over it, stay unchanged.
	Version int `json:"version,omitempty"`
}

type OptimizationBaseline struct {
	ID          string                   `json:"id"`
	Name        string                   `json:"name"`
	Team        string                   `json:"team"`
	From        time.Time                `json:"from"`
	To          time.Time                `json:"to"`
	Body        OptimizationBaselineBody `json:"body"`
	Fingerprint string                   `json:"fingerprint"`
	Actor       string                   `json:"actor"`
	CreatedAt   time.Time                `json:"created_at"`
}

var ErrOptimizationBaselineNotFound = errors.New("optimization baseline not found")

func (s *Store) CreateOptimizationBaseline(ctx context.Context, name, team string, from, to time.Time, body OptimizationBaselineBody, requestID string) (OptimizationBaseline, error) {
	var id [12]byte
	_, _ = rand.Read(id[:])
	raw, err := json.Marshal(body)
	if err != nil {
		return OptimizationBaseline{}, err
	}
	sum := baselineFingerprint(name, team, from.UTC(), to.UTC(), raw)
	b := OptimizationBaseline{ID: "ob_" + hex.EncodeToString(id[:]), Name: name, Team: team, From: from.UTC(), To: to.UTC(), Body: body, Fingerprint: sum, Actor: auditActor(ctx)}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return b, err
	}
	defer tx.Rollback(ctx)
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_optimization_baselines(id,name,team,window_from,window_to,body,fingerprint,actor,request_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING created_at`, b.ID, name, team, b.From, b.To, raw, b.Fingerprint, b.Actor, requestID).Scan(&b.CreatedAt); err != nil {
		return b, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES('optimization.baseline.create',$1,$2,$3,0)`, b.ID, b.Actor, requestID); err != nil {
		return b, err
	}
	return b, tx.Commit(ctx)
}

func (s *Store) OptimizationBaseline(ctx context.Context, id string) (OptimizationBaseline, error) {
	var b OptimizationBaseline
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT id,name,team,window_from,window_to,body,fingerprint,actor,created_at FROM gateway_optimization_baselines WHERE id=$1`, id).Scan(&b.ID, &b.Name, &b.Team, &b.From, &b.To, &raw, &b.Fingerprint, &b.Actor, &b.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrOptimizationBaselineNotFound
	}
	if err != nil {
		return b, err
	}
	if err = json.Unmarshal(raw, &b.Body); err != nil {
		return b, err
	}
	// JSONB normalizes the stored text; the fingerprint is over the
	// canonical marshal of the decoded body, which is deterministic.
	canonical, _ := json.Marshal(b.Body)
	if baselineFingerprint(b.Name, b.Team, b.From.UTC(), b.To.UTC(), canonical) != b.Fingerprint {
		return b, errors.New("optimization baseline fails its fingerprint")
	}
	return b, nil
}

type OptimizationBaselineSummary struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Team        string    `json:"team"`
	From        time.Time `json:"from"`
	To          time.Time `json:"to"`
	Fingerprint string    `json:"fingerprint"`
	CreatedAt   time.Time `json:"created_at"`
}

func (s *Store) OptimizationBaselines(ctx context.Context) ([]OptimizationBaselineSummary, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,name,team,window_from,window_to,fingerprint,created_at FROM gateway_optimization_baselines ORDER BY created_at DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OptimizationBaselineSummary{}
	for rows.Next() {
		var b OptimizationBaselineSummary
		if err = rows.Scan(&b.ID, &b.Name, &b.Team, &b.From, &b.To, &b.Fingerprint, &b.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// baselineFingerprint covers the identity columns as well as the body, so
// no column can change without the fingerprint failing.
func baselineFingerprint(name, team string, from, to time.Time, body []byte) string {
	h := sha256.New()
	h.Write([]byte("optimization-baseline-v1\x00" + name + "\x00" + team + "\x00" + from.Format(time.RFC3339Nano) + "\x00" + to.Format(time.RFC3339Nano) + "\x00"))
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}
