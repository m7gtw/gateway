package telemetry

import (
	"fmt"
	"io"
	"net/http"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var durationBuckets = [...]float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120}

type requestSeries struct {
	Count uint64
	Sum   float64
	Bins  [len(durationBuckets)]uint64
}

// Metrics uses only configured route/provider/model labels; never user IDs or payloads.
type Metrics struct {
	mu       sync.Mutex
	requests map[string]*requestSeries
	attempts map[string]uint64
	// guardrails and alerts are labeled only by configured IDs (bounded by
	// the 32-entry config limits) and a fixed outcome.
	guardrails map[string]uint64
	alerts     map[string]uint64
	mcpHealth  map[string]uint64
	// mcpProtocol counts negotiated MCP revisions by side, version and
	// fallback reason, all fixed values.
	mcpProtocol map[string]uint64
	// mcpScheduled counts background MCP checks by fixed outcome.
	mcpScheduled map[string]uint64
	// mcpApps counts MCP Apps resource operations by operation and fixed
	// outcome.
	mcpApps map[string]uint64
	// gatewayTools counts the calls of the gateway's own MCP tools by tool
	// (a fixed catalog) and fixed outcome.
	gatewayTools map[string]uint64
	// artifactViews counts artifact viewer openings by access and fixed
	// outcome; artifactObjects holds the object store's pending, failed
	// and orphaned objects once the artifacts module reported them.
	artifactViews   map[string]uint64
	artifactObjects *[3]int64
	// alertRules and alertScans count the alerts of alert rules and their
	// scheduled scans; every label is a fixed word.
	alertRules map[string]uint64
	alertScans map[string]uint64
	// wouldLimit counts requests past an observe-mode rate policy by its
	// configured ID.
	wouldLimit map[string]uint64
	// quotaRefusals counts quota refusals by dimension and reason; both
	// are fixed words.
	quotaRefusals map[string]uint64
	// topicUnits counts the units Topics assigned by facet, topic and
	// origin, and topicFits the fits by outcome. The topic label
	// is a topic's name only for the largest topics the operator opted in
	// to (topics.metric_topic_labels), else a fixed word.
	topicUnits map[string]uint64
	topicFits  map[string]uint64
	// semanticCache is labeled by configured alias and a fixed result.
	semanticCache map[string]uint64
	// semanticSavedTokens (alias and token type), semanticSavedCost and
	// semanticSavedMS (alias) add what chat cache hits saved. The latency
	// is kept in whole milliseconds, as the hits record it, so the series
	// is exactly their sum.
	semanticSavedTokens map[string]uint64
	semanticSavedCost   map[string]float64
	semanticSavedMS     map[string]uint64
	// The exact cache's lookups and stores by fixed result and
	// reason, and the shared cache backend's calls by fixed operation and
	// result. No alias, key or backend address label.
	exactLookups   map[string]uint64
	exactStores    map[string]uint64
	cacheBackendOp map[string]*cacheOpSeries
	exactBackend   func() string
	// adminBearer counts rejected admin Bearer calls by a fixed reason.
	adminBearer map[string]uint64
	// consoleLogin counts rejected console token sign-ins by a fixed
	// reason; consoleLockouts counts the lockouts that started.
	consoleLogin    map[string]uint64
	consoleLockouts uint64
	inflight        int64
	// Inference series. Every label is a configured provider ID, a
	// configured model ID or a fixed word; the gateway maps any other value
	// to OverflowLabel before recording (bounded by configuration), and each
	// family additionally holds at most MaxSeriesPerFamily label sets, so a
	// configuration that churns over time cannot grow them without bound.
	tokens  map[string]uint64
	costUSD map[string]float64
	// inference counts finished inference requests by provider, model,
	// streaming and outcome (features.inference_request_metrics).
	inference map[string]*requestSeries
	// pricingCoverage counts answered model calls by provider, model and
	// pricing coverage status (features.pricing_coverage).
	pricingCoverage map[string]uint64
	firstToken      map[string]*requestSeries
	providerLatency map[string]*requestSeries
	fallbacks       map[string]uint64
	// Provider failures by a fixed class and the usage writes that
	// failed, the inputs of the provider error-rate and usage alerts.
	providerErrors     map[string]uint64
	usageWriteFailures uint64
	// deferredDrops counts the records the deferred writer gave up on, by
	// record class and reason (DeferredRecords x DeferredDropReasons, every
	// series present from the start at 0).
	deferredDrops   map[string]uint64
	breakers        func() []BreakerSample
	metricsExport   *MetricsExporter
	admission       func() (int, int64, map[string]uint64)
	streamAdmission func() (int, int64, uint64)
	logs            *Exporter
	traces          *Tracer
}

func NewMetrics() *Metrics {
	deferredDrops := make(map[string]uint64, len(DeferredRecords)*len(DeferredDropReasons))
	for _, record := range DeferredRecords {
		for _, reason := range DeferredDropReasons {
			deferredDrops[record+"\x00"+reason] = 0
		}
	}
	return &Metrics{deferredDrops: deferredDrops, requests: map[string]*requestSeries{}, attempts: map[string]uint64{}, guardrails: map[string]uint64{}, alerts: map[string]uint64{}, mcpHealth: map[string]uint64{}, mcpProtocol: map[string]uint64{}, mcpScheduled: map[string]uint64{}, mcpApps: map[string]uint64{}, gatewayTools: map[string]uint64{}, artifactViews: map[string]uint64{}, alertRules: map[string]uint64{}, alertScans: map[string]uint64{}, topicUnits: map[string]uint64{}, wouldLimit: map[string]uint64{}, quotaRefusals: map[string]uint64{}, topicFits: map[string]uint64{}, semanticCache: map[string]uint64{}, semanticSavedTokens: map[string]uint64{}, semanticSavedCost: map[string]float64{}, semanticSavedMS: map[string]uint64{}, exactLookups: map[string]uint64{}, exactStores: map[string]uint64{}, cacheBackendOp: map[string]*cacheOpSeries{}, adminBearer: map[string]uint64{}, consoleLogin: map[string]uint64{}, tokens: map[string]uint64{}, costUSD: map[string]float64{}, inference: map[string]*requestSeries{}, pricingCoverage: map[string]uint64{}, firstToken: map[string]*requestSeries{}, providerLatency: map[string]*requestSeries{}, fallbacks: map[string]uint64{}, providerErrors: map[string]uint64{}}
}

// MaxSeriesPerFamily caps the label sets of each family. Past it, a new
// label set is recorded under OverflowLabel for every configured-name label,
// so the series count stays bounded even when the configuration changes
// many times during the life of the process.
const MaxSeriesPerFamily = 2048

// OverflowLabel stands for a provider or model that is not in the current
// configuration, or for any label set past MaxSeriesPerFamily.
const OverflowLabel = "other"

// boundedKey returns key, or overflow when the family is full and key is
// new. Callers hold m.mu.
func boundedKey[V any](family map[string]V, key, overflow string) string {
	if _, ok := family[key]; ok || len(family) < MaxSeriesPerFamily {
		return key
	}
	return overflow
}

// The fixed token types of gateway_tokens_total.
// cached is the input the provider read from its prompt cache,
// cache_write what it wrote to it, reasoning the output spent reasoning
// (part of output when the provider counts it there).
const (
	TokenInput      = "input"
	TokenOutput     = "output"
	TokenCached     = "cached"
	TokenCacheWrite = "cache_write"
	TokenReasoning  = "reasoning"
)

// Tokens adds provider-reported tokens of one type (input, output, cached,
// cache_write, reasoning)
// for a configured provider and model. Unknown counts are not recorded.
func (m *Metrics) Tokens(provider, model, kind string, n int64) {
	if n <= 0 {
		return
	}
	m.mu.Lock()
	key := boundedKey(m.tokens, provider+"\x00"+model+"\x00"+kind, OverflowLabel+"\x00"+OverflowLabel+"\x00"+kind)
	m.tokens[key] += uint64(n) // #nosec G115 -- n is positive
	m.mu.Unlock()
}

// Cost adds an exactly valued request cost in USD. Callers pass only a known
// valuation: an unknown cost is never counted, not even as zero.
func (m *Metrics) Cost(provider, model string, usd float64) {
	m.CostBySource(provider, model, "", usd)
}

// The fixed values of the price_source label of gateway_cost_usd_total
// (features.cost_price_source_label): a price an automatic catalog
// published, a price_book entry where no automatic price existed, and a
// price_book entry that replaced an available automatic price.
const (
	PriceSourceCatalog           = "catalog"
	PriceSourcePriceBook         = "price_book"
	PriceSourcePriceBookOverride = "price_book_override"
)

// CostBySource is Cost with the price source of the valuation; an empty
// source leaves the price_source label out, as before the flag.
func (m *Metrics) CostBySource(provider, model, source string, usd float64) {
	if usd < 0 {
		return
	}
	switch source {
	case "", PriceSourceCatalog, PriceSourcePriceBook, PriceSourcePriceBookOverride:
	default:
		source = OverflowLabel
	}
	m.mu.Lock()
	key := boundedKey(m.costUSD, provider+"\x00"+model+"\x00"+source, OverflowLabel+"\x00"+OverflowLabel+"\x00"+source)
	m.costUSD[key] += usd
	m.mu.Unlock()
}

// The fixed values of the status label of gateway_pricing_coverage_total
// (features.pricing_coverage): the statuses of usagerepo.PricingCoverage.
var pricingStatuses = map[string]bool{"complete": true, "partial": true, "inconsistent": true, "unavailable": true, "covered": true}

// PricingCoverage counts one answered model call by configured provider
// and model and whether its cost could be computed. It never carries the
// cost: coverage describes the reported cost, it does not change it.
func (m *Metrics) PricingCoverage(provider, model, status string) {
	if !pricingStatuses[status] {
		return
	}
	m.mu.Lock()
	m.pricingCoverage[boundedKey(m.pricingCoverage, provider+"\x00"+model+"\x00"+status, OverflowLabel+"\x00"+OverflowLabel+"\x00"+status)]++
	m.mu.Unlock()
}

// The fixed values of the outcome label of gateway_inference_requests_total
// (features.inference_request_metrics): an answer delivered whole, a
// failure (an error status or an answer cut short), and a request the
// client gave up on, which is not an error of the gateway or the provider.
const (
	OutcomeOK       = "ok"
	OutcomeError    = "error"
	OutcomeCanceled = "canceled"
)

// InferenceRequest counts one finished inference request by configured
// provider and model, streaming or not, and its outcome, and observes its
// end-to-end duration.
func (m *Metrics) InferenceRequest(provider, model string, streaming bool, outcome string, elapsed time.Duration) {
	switch outcome {
	case OutcomeOK, OutcomeError, OutcomeCanceled:
	default:
		return
	}
	stream := "false"
	if streaming {
		stream = "true"
	}
	m.mu.Lock()
	observe(m.inference, boundedKey(m.inference, provider+"\x00"+model+"\x00"+stream+"\x00"+outcome, OverflowLabel+"\x00"+OverflowLabel+"\x00"+stream+"\x00"+outcome), elapsed)
	m.mu.Unlock()
}

// FirstToken observes the time from request start to the first streamed
// body byte the client received.
func (m *Metrics) FirstToken(provider, model string, elapsed time.Duration) {
	m.mu.Lock()
	observe(m.firstToken, boundedKey(m.firstToken, provider+"\x00"+model, OverflowLabel+"\x00"+OverflowLabel), elapsed)
	m.mu.Unlock()
}

// The fixed kinds of gateway_fallbacks_total.
const (
	FallbackTarget        = "target"
	FallbackContextWindow = "context_window"
	FallbackContentPolicy = "content_policy"
)

// Fallback counts moves to a fallback by the configured model they left and
// a fixed kind: target (another target of the same model), context_window
// or content_policy (a semantic fallback dispatched).
func (m *Metrics) Fallback(model, kind string, n int) {
	if n <= 0 {
		return
	}
	m.mu.Lock()
	key := boundedKey(m.fallbacks, model+"\x00"+kind, OverflowLabel+"\x00"+kind)
	m.fallbacks[key] += uint64(n) // #nosec G115 -- n is positive
	m.mu.Unlock()
}

// BreakerSample is the number of circuit-breaker destinations of one
// configured provider and upstream model in one state (closed, open,
// half_open), read at collection time.
type BreakerSample struct {
	Provider, Model, State string
	Destinations           int
}

// SetCircuitBreakers registers the breaker snapshot read at collection.
func (m *Metrics) SetCircuitBreakers(snapshot func() []BreakerSample) {
	m.mu.Lock()
	m.breakers = snapshot
	m.mu.Unlock()
}

// SetMetricsExporter registers the OTLP metrics exporter whose drops are
// reported with the other signals.
func (m *Metrics) SetMetricsExporter(e *MetricsExporter) {
	m.mu.Lock()
	m.metricsExport = e
	m.mu.Unlock()
}

func observe(family map[string]*requestSeries, key string, elapsed time.Duration) {
	s := family[key]
	if s == nil {
		s = &requestSeries{}
		family[key] = s
	}
	s.Count++
	seconds := elapsed.Seconds()
	s.Sum += seconds
	for i, bound := range durationBuckets {
		if seconds <= bound {
			s.Bins[i]++
		}
	}
}

// RateLimitWouldLimit counts one request an observe-mode rate policy
// admitted past its limit, by the configured policy ID.
func (m *Metrics) RateLimitWouldLimit(policy string) {
	m.mu.Lock()
	m.wouldLimit[boundedKey(m.wouldLimit, policy, OverflowLabel)]++
	m.mu.Unlock()
}

// QuotaRefusal counts one request a quota policy refused, by the refusing
// dimension (tokens, tokens_day, day ... lifetime) and reason:
// quota_exceeded (it does not fit now) or quota_request_exceeds_limit (its
// reservation alone is larger than the whole limit).
func (m *Metrics) QuotaRefusal(dimension, reason string) {
	m.mu.Lock()
	m.quotaRefusals[boundedKey(m.quotaRefusals, dimension+"\x00"+reason, OverflowLabel+"\x00"+OverflowLabel)]++
	m.mu.Unlock()
}

// SemanticCache counts chat cache lookups by alias and result
// (exact_hit, semantic_hit, miss, bypass, error, store).
func (m *Metrics) SemanticCache(model, result string) {
	m.mu.Lock()
	m.semanticCache[model+"\x00"+result]++
	m.mu.Unlock()
}

// SemanticCacheSaved adds what one chat cache hit saved, by alias: the
// tokens, provider cost and time of the call that produced the stored
// answer, as recorded with it (cache_hit_savings). A nil value is unknown
// and adds nothing, not even a zero; none of it is spend, so
// gateway_cost_usd_total never includes it.
func (m *Metrics) SemanticCacheSaved(model string, inputTokens, outputTokens *int64, costUSD *float64, latencyMS *int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if inputTokens != nil && *inputTokens >= 0 {
		m.semanticSavedTokens[model+"\x00input"] += uint64(*inputTokens)
	}
	if outputTokens != nil && *outputTokens >= 0 {
		m.semanticSavedTokens[model+"\x00output"] += uint64(*outputTokens)
	}
	if costUSD != nil && *costUSD >= 0 {
		m.semanticSavedCost[model] += *costUSD
	}
	if latencyMS != nil && *latencyMS >= 0 {
		m.semanticSavedMS[model] += uint64(*latencyMS)
	}
}

// cacheOpBuckets are the upper bounds, in seconds, of the cache backend
// call histogram: a Redis or Memcached call in the same region takes well
// under a millisecond, far below the request histogram's first bucket.
var cacheOpBuckets = [...]float64{0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5}

type cacheOpSeries struct {
	Count uint64
	Sum   float64
	Bins  [len(cacheOpBuckets)]uint64
}

// ExactCacheLookup counts one exact-cache lookup of an embeddings or
// moderations request: result hit, miss or bypass, with a fixed reason
// ("none" for a hit or a miss; the metrics reference lists the others).
func (m *Metrics) ExactCacheLookup(result, reason string) {
	m.mu.Lock()
	m.exactLookups[result+"\x00"+reason]++
	m.mu.Unlock()
}

// ExactCacheStore counts what became of a miss's answer: stored, skipped
// (with the fixed reason it was not kept) or failed (the backend refused
// the write).
func (m *Metrics) ExactCacheStore(result, reason string) {
	m.mu.Lock()
	m.exactStores[result+"\x00"+reason]++
	m.mu.Unlock()
}

// CacheBackendOperation records one call to the shared cache backend by
// fixed operation (validate, generation, purge, get, set) and its result.
func (m *Metrics) CacheBackendOperation(operation string, d time.Duration, failed bool) {
	result := "ok"
	if failed {
		result = "error"
	}
	seconds := d.Seconds()
	m.mu.Lock()
	key := operation + "\x00" + result
	series := m.cacheBackendOp[key]
	if series == nil {
		series = &cacheOpSeries{}
		m.cacheBackendOp[key] = series
	}
	series.Count++
	series.Sum += seconds
	for i, bound := range cacheOpBuckets {
		if seconds <= bound {
			series.Bins[i]++
		}
	}
	m.mu.Unlock()
}

// SetExactCacheBackend reports, at each scrape, which exact cache serves:
// memory, distributed, or "" (the cache is off or cannot serve).
func (m *Metrics) SetExactCacheBackend(fn func() string) {
	m.mu.Lock()
	m.exactBackend = fn
	m.mu.Unlock()
}

// AdminBearerFailure counts a rejected admin Bearer call by reason:
// invalid, too_short or rate_limited.
func (m *Metrics) AdminBearerFailure(reason string) {
	m.mu.Lock()
	m.adminBearer[reason]++
	m.mu.Unlock()
}

// ConsoleLoginRejected counts a refused console token sign-in by
// reason: invalid (wrong token) or locked_out (refused during a lockout,
// right or wrong token alike).
func (m *Metrics) ConsoleLoginRejected(reason string) {
	m.mu.Lock()
	m.consoleLogin[reason]++
	m.mu.Unlock()
}

// ConsoleLoginLockout counts a client address entering a lockout.
func (m *Metrics) ConsoleLoginLockout() {
	m.mu.Lock()
	m.consoleLockouts++
	m.mu.Unlock()
}

func (m *Metrics) SetExporters(logs *Exporter, traces *Tracer) {
	m.mu.Lock()
	m.logs, m.traces = logs, traces
	m.mu.Unlock()
}

// SetAdmission registers the inference admission gate so its
// occupancy and rejections are scraped with the rest.
func (m *Metrics) SetAdmission(snapshot func() (int, int64, map[string]uint64)) {
	m.mu.Lock()
	m.admission = snapshot
	m.mu.Unlock()
}

// SetStreamAdmission registers only the applied detached relay room.
func (m *Metrics) SetStreamAdmission(snapshot func() (int, int64, uint64)) {
	m.mu.Lock()
	m.streamAdmission = snapshot
	m.mu.Unlock()
}

func (m *Metrics) StartRequest() { m.mu.Lock(); m.inflight++; m.mu.Unlock() }

func (m *Metrics) EndRequest(method, route string, status int, elapsed time.Duration) {
	if route == "" {
		route = "unmatched"
	}
	key := method + "\x00" + route + "\x00" + strconv.Itoa(status)
	m.mu.Lock()
	m.inflight--
	observe(m.requests, key, elapsed)
	m.mu.Unlock()
}

// Attempt counts one provider attempt and observes its latency: from the
// send until response headers arrived or the transport failed.
func (m *Metrics) Attempt(provider, model, result string, elapsed time.Duration) {
	m.mu.Lock()
	m.attempts[provider+"\x00"+model+"\x00"+result]++
	observe(m.providerLatency, boundedKey(m.providerLatency, provider+"\x00"+model+"\x00"+result, OverflowLabel+"\x00"+OverflowLabel+"\x00"+result), elapsed)
	m.mu.Unlock()
}

// The fixed classes of gateway_provider_errors_total.
const (
	ProviderErrorTransport = "transport"
	ProviderErrorInvalid   = "invalid_response"
	ProviderErrorStatus5xx = "status_5xx"
	ProviderErrorStatus429 = "status_429"
	// ProviderErrorStream is an answer that started and whose stream the
	// provider then broke before its end. The attempt itself was
	// already counted as a response.
	ProviderErrorStream = "stream_interrupted"
)

// ProviderError counts one failed provider attempt. class is one of
// the ProviderError* words; an empty class (a client cancellation, an
// administrator stop or a successful answer) counts nothing.
func (m *Metrics) ProviderError(provider, model, class string) {
	if class == "" {
		return
	}
	m.mu.Lock()
	m.providerErrors[boundedKey(m.providerErrors, provider+"\x00"+model+"\x00"+class, OverflowLabel+"\x00"+OverflowLabel+"\x00"+class)]++
	m.mu.Unlock()
}

// UsageWriteFailure counts one usage record the gateway could not persist.
func (m *Metrics) UsageWriteFailure() {
	m.mu.Lock()
	m.usageWriteFailures++
	m.mu.Unlock()
}

// The record classes of the deferred writer, which retries the usage
// records and execution audit records whose first write failed.
const (
	DeferredUsage          = "usage"
	DeferredCodeModeAudit  = "code_mode_audit"
	DeferredExtensionAudit = "extension_audit"
)

// Why the deferred writer gave a record up: its queue was full (a record
// without a charge, the oldest first), it kept failing past the retry
// window (a record without a charge), the database refused it for good
// and nothing of it could be kept (rejected), the database refused the
// full usage record for good and the request was kept with an unknown
// cost (refused_kept: an accounting-only row, or its durable receipt), or
// the gateway stopped before the database took it.
const (
	DropQueueFull   = "queue_full"
	DropRetryWindow = "retry_window"
	DropRejected    = "rejected"
	DropRefusedKept = "refused_kept"
	DropShutdown    = "shutdown"
)

// DeferredRecords and DeferredDropReasons are the label values of
// gateway_deferred_writes_dropped_total, every pair exported from the
// start so a rate or an alert reads 0 rather than no data.
var (
	DeferredRecords     = []string{DeferredUsage, DeferredCodeModeAudit, DeferredExtensionAudit}
	DeferredDropReasons = []string{DropQueueFull, DropRetryWindow, DropRejected, DropRefusedKept, DropShutdown}
)

// DeferredWriteDropped counts one record the deferred writer gave up on.
// record and reason are the fixed words above; any other pair is ignored.
func (m *Metrics) DeferredWriteDropped(record, reason string) {
	key := record + "\x00" + reason
	m.mu.Lock()
	if _, ok := m.deferredDrops[key]; ok {
		m.deferredDrops[key]++
	}
	m.mu.Unlock()
}

// ProviderTotals are the cumulative attempt counters of one provider, summed
// over its models. Attempts leaves out client cancellations and
// administrator stops, which say nothing about the provider. Latency holds
// the cumulative bucket counts of answered attempts (result "response"),
// bounded by LatencyBuckets, and LatencyCount their total.
type ProviderTotals struct {
	Attempts, Errors uint64
	Latency          [len(durationBuckets)]uint64
	LatencyCount     uint64
}

// OperationalSnapshot is the cumulative state the operational alert monitor
// compares between two evaluations.
type OperationalSnapshot struct {
	Providers          map[string]ProviderTotals
	UsageWriteFailures uint64
	// Dropped holds gateway_otel_dropped_total by signal, for the exporters
	// that are running.
	Dropped map[string]uint64
}

// LatencyBuckets returns the upper bounds, in seconds, of the duration
// histograms.
func LatencyBuckets() []float64 { return durationBuckets[:] }

// Operational copies the counters the operational alerts read.
func (m *Metrics) Operational() OperationalSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := OperationalSnapshot{Providers: map[string]ProviderTotals{}, UsageWriteFailures: m.usageWriteFailures, Dropped: map[string]uint64{}}
	for key, n := range m.attempts {
		p := strings.Split(key, "\x00")
		if p[2] == "client_cancelled" || p[2] == "gateway_panic" {
			continue
		}
		t := out.Providers[p[0]]
		t.Attempts += n
		out.Providers[p[0]] = t
	}
	for key, n := range m.providerErrors {
		p := strings.Split(key, "\x00")
		t := out.Providers[p[0]]
		t.Errors += n
		out.Providers[p[0]] = t
	}
	for key, series := range m.providerLatency {
		p := strings.Split(key, "\x00")
		if p[2] != "response" {
			continue
		}
		t := out.Providers[p[0]]
		for i := range series.Bins {
			t.Latency[i] += series.Bins[i]
		}
		t.LatencyCount += series.Count
		out.Providers[p[0]] = t
	}
	if m.logs != nil {
		out.Dropped["logs"] = m.logs.Dropped()
	}
	if m.traces != nil {
		out.Dropped["traces"] = m.traces.Dropped()
	}
	if m.metricsExport != nil {
		out.Dropped["metrics"] = m.metricsExport.Dropped()
	}
	return out
}

// Guardrail counts findings by guardrail ID and outcome (masked or blocked).
func (m *Metrics) Guardrail(id, outcome string, findings int) {
	m.mu.Lock()
	m.guardrails[id+"\x00"+outcome] += uint64(findings) // #nosec G115 -- findings count is non-negative
	m.mu.Unlock()
}

// MCPHealth counts explicit health checks by server ID and outcome
// (reachable or an error class).
func (m *Metrics) MCPHealth(server, outcome string) {
	m.mu.Lock()
	m.mcpHealth[server+"\x00"+outcome]++
	m.mu.Unlock()
}

// MCPProtocol counts one negotiated MCP revision: side is upstream or
// ingress, fallback is empty or the fixed reason an auto session used
// 2025-11-25.
func (m *Metrics) MCPProtocol(side, version, fallback string) {
	if fallback == "" {
		fallback = "none"
	}
	m.mu.Lock()
	m.mcpProtocol[side+"\x00"+version+"\x00"+fallback]++
	m.mu.Unlock()
}

// MCPScheduled counts one background MCP check outcome: reachable, drift,
// lost_lease or a fixed error class.
func (m *Metrics) MCPScheduled(outcome string) {
	m.mu.Lock()
	m.mcpScheduled[outcome]++
	m.mu.Unlock()
}

// MCPAppResource counts one MCP Apps resource operation: operation is list
// or read, outcome is served or the fixed reason it was not (not_found, a
// content-policy refusal, guardrail_blocked, upstream_failed, auth_required,
// cancelled, header_mismatch, refused). Neither the server nor the resource
// is a label.
func (m *Metrics) MCPAppResource(operation, outcome string) {
	m.mu.Lock()
	m.mcpApps[operation+"\x00"+outcome]++
	m.mu.Unlock()
}

// MCPGatewayTool counts one call of a tool the gateway serves itself on
// the MCP ingress (management_mcp): tool is a name of the fixed catalog,
// outcome ok, proposed, refused (the route refused the user), failed,
// invalid_arguments or rate_limited. No key, user or team is a label.
func (m *Metrics) MCPGatewayTool(tool, outcome string) {
	m.mu.Lock()
	m.gatewayTools[tool+"\x00"+outcome]++
	m.mu.Unlock()
}

// ArtifactView counts one opening of the artifact viewer (artifacts): access
// is signed_in or public, outcome served, not_found, signed_out,
// rate_limited or unavailable. No page, user or address is a label.
func (m *Metrics) ArtifactView(access, outcome string) {
	m.mu.Lock()
	m.artifactViews[access+"\x00"+outcome]++
	m.mu.Unlock()
}

// ArtifactObjects sets the objects the artifacts' object store still has
// to delete (pending), those whose deletion failed at least once, and those
// left in a store the gateway no longer configures (orphaned).
func (m *Metrics) ArtifactObjects(pending, failed, orphaned int64) {
	m.mu.Lock()
	m.artifactObjects = &[3]int64{pending, failed, orphaned}
	m.mu.Unlock()
}

// AlertRuleAlert counts one alert transition of the alert rules:
// opened, repeated (an occurrence added to an active alert), notified,
// acknowledged, resolved or dropped (a match that could not be queued), by
// severity, scope (global, organization or team) and source (rule, or the
// name another raiser gave). Rule, team and organization IDs are never
// labels.
func (m *Metrics) AlertRuleAlert(transition, severity, scope, source string) {
	m.mu.Lock()
	m.alertRules[transition+"\x00"+severity+"\x00"+scope+"\x00"+source]++
	m.mu.Unlock()
}

// TopicUnits counts units assigned by Topics. facet is a facet key; topic
// is "assigned" or "outlier", or a topic's name when the operator opted in
// to topic labels and the topic is among the largest of its facet; origin
// is initial (a fit) or online. Past MaxSeriesPerFamily a new label set is
// counted under OverflowLabel.
func (m *Metrics) TopicUnits(facet, topic, origin string, n int) {
	if n <= 0 {
		return
	}
	m.mu.Lock()
	key := facet + "\x00" + topic + "\x00" + origin
	if _, ok := m.topicUnits[key]; !ok && len(m.topicUnits) >= MaxSeriesPerFamily {
		key = OverflowLabel + "\x00" + OverflowLabel + "\x00" + origin
	}
	m.topicUnits[key] += uint64(n)
	m.mu.Unlock()
}

// TopicFit counts one fit of a map by kind and status.
func (m *Metrics) TopicFit(kind, status string) {
	m.mu.Lock()
	m.topicFits[kind+"\x00"+status]++
	m.mu.Unlock()
}

// AlertRuleScan counts one scheduled scan by outcome: ok, firing, no_data,
// error or lost_lease.
func (m *Metrics) AlertRuleScan(outcome string) {
	m.mu.Lock()
	m.alertScans[outcome]++
	m.mu.Unlock()
}

// AlertDelivery counts delivery attempts by channel ID and outcome
// (delivered, retry or failed).
func (m *Metrics) AlertDelivery(channel, outcome string) {
	m.mu.Lock()
	m.alerts[channel+"\x00"+outcome]++
	m.mu.Unlock()
}

func (m *Metrics) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	m.Write(w)
}

func writeHistogram(w io.Writer, name string, family map[string]*requestSeries, labelNames ...string) {
	for _, key := range sortedKeys(family) {
		p, s := strings.Split(key, "\x00"), family[key]
		parts := make([]string, len(labelNames))
		for i, n := range labelNames {
			parts[i] = fmt.Sprintf("%s=%q", n, p[i])
		}
		labels := strings.Join(parts, ",")
		for i, bound := range durationBuckets {
			fmt.Fprintf(w, "%s_bucket{%s,le=%q} %d\n", name, labels, strconv.FormatFloat(bound, 'f', -1, 64), s.Bins[i])
		}
		fmt.Fprintf(w, "%s_bucket{%s,le=\"+Inf\"} %d\n", name, labels, s.Count)
		fmt.Fprintf(w, "%s_sum{%s} %g\n", name, labels, s.Sum)
		fmt.Fprintf(w, "%s_count{%s} %d\n", name, labels, s.Count)
	}
}

// Write renders the process's series in the Prometheus text format: the
// text /metrics serves and the OTLP metrics exporter translates.
func (m *Metrics) Write(w io.Writer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	fmt.Fprintln(w, "# HELP gateway_http_requests_total Completed HTTP requests.")
	fmt.Fprintln(w, "# TYPE gateway_http_requests_total counter")
	keys := sortedKeys(m.requests)
	for _, key := range keys {
		p := strings.Split(key, "\x00")
		fmt.Fprintf(w, "gateway_http_requests_total{method=%q,route=%q,status=%q} %d\n", p[0], p[1], p[2], m.requests[key].Count)
	}
	fmt.Fprintln(w, "# HELP gateway_http_request_duration_seconds End-to-end request duration.")
	fmt.Fprintln(w, "# TYPE gateway_http_request_duration_seconds histogram")
	writeHistogram(w, "gateway_http_request_duration_seconds", m.requests, "method", "route", "status")
	fmt.Fprintln(w, "# HELP gateway_upstream_attempts_total Provider attempts by result.")
	fmt.Fprintln(w, "# TYPE gateway_upstream_attempts_total counter")
	for _, key := range sortedKeys(m.attempts) {
		p := strings.Split(key, "\x00")
		fmt.Fprintf(w, "gateway_upstream_attempts_total{provider=%q,model=%q,result=%q} %d\n", p[0], p[1], p[2], m.attempts[key])
	}
	fmt.Fprintln(w, "# HELP gateway_provider_latency_seconds Provider attempt latency, from the send until response headers or a transport failure.")
	fmt.Fprintln(w, "# TYPE gateway_provider_latency_seconds histogram")
	writeHistogram(w, "gateway_provider_latency_seconds", m.providerLatency, "provider", "model", "result")
	fmt.Fprintln(w, "# HELP gateway_provider_errors_total Failed provider attempts by class: transport (connection or timeout), invalid_response, status_5xx, status_429, stream_interrupted (an answer that started and was cut before its end).")
	fmt.Fprintln(w, "# TYPE gateway_provider_errors_total counter")
	for _, key := range sortedKeys(m.providerErrors) {
		p := strings.Split(key, "\x00")
		fmt.Fprintf(w, "gateway_provider_errors_total{provider=%q,model=%q,class=%q} %d\n", p[0], p[1], p[2], m.providerErrors[key])
	}
	fmt.Fprintln(w, "# HELP gateway_usage_write_failures_total Usage records the gateway could not persist: the request was served, its usage row is missing.")
	fmt.Fprintln(w, "# TYPE gateway_usage_write_failures_total counter")
	fmt.Fprintf(w, "gateway_usage_write_failures_total %d\n", m.usageWriteFailures)
	fmt.Fprintln(w, "# HELP gateway_deferred_writes_dropped_total Records the gateway gave up writing after their first write failed, by record (usage, code_mode_audit, extension_audit) and reason (queue_full, retry_window, rejected, refused_kept, shutdown). A usage record that carries a charge is never dropped for queue_full or retry_window; one the database refuses for good is kept with an unknown cost (refused_kept) when it can be.")
	fmt.Fprintln(w, "# TYPE gateway_deferred_writes_dropped_total counter")
	for _, key := range sortedKeys(m.deferredDrops) {
		p := strings.Split(key, "\x00")
		fmt.Fprintf(w, "gateway_deferred_writes_dropped_total{record=%q,reason=%q} %d\n", p[0], p[1], m.deferredDrops[key])
	}
	fmt.Fprintln(w, "# HELP gateway_tokens_total Provider-reported tokens by configured provider, configured model and type (input, output, cached, cache_write, reasoning).")
	fmt.Fprintln(w, "# TYPE gateway_tokens_total counter")
	for _, key := range sortedKeys(m.tokens) {
		p := strings.Split(key, "\x00")
		fmt.Fprintf(w, "gateway_tokens_total{provider=%q,model=%q,type=%q} %d\n", p[0], p[1], p[2], m.tokens[key])
	}
	fmt.Fprintln(w, "# HELP gateway_cost_usd_total Exactly valued request cost in USD; unknown costs are not counted.")
	fmt.Fprintln(w, "# TYPE gateway_cost_usd_total counter")
	for _, key := range sortedKeys(m.costUSD) {
		p := strings.Split(key, "\x00")
		if p[2] != "" {
			fmt.Fprintf(w, "gateway_cost_usd_total{provider=%q,model=%q,price_source=%q} %s\n", p[0], p[1], p[2], strconv.FormatFloat(m.costUSD[key], 'g', -1, 64))
			continue
		}
		fmt.Fprintf(w, "gateway_cost_usd_total{provider=%q,model=%q} %s\n", p[0], p[1], strconv.FormatFloat(m.costUSD[key], 'g', -1, 64))
	}
	if len(m.pricingCoverage) > 0 {
		fmt.Fprintln(w, "# HELP gateway_pricing_coverage_total Answered model calls by configured provider and model and whether their cost could be computed: complete (known, a valid zero included), partial (final usage or a cached-token price missing), inconsistent (counters that do not add up or are negative), unavailable (no price applies).")
		fmt.Fprintln(w, "# TYPE gateway_pricing_coverage_total counter")
		for _, key := range sortedKeys(m.pricingCoverage) {
			p := strings.Split(key, "\x00")
			fmt.Fprintf(w, "gateway_pricing_coverage_total{provider=%q,model=%q,status=%q} %d\n", p[0], p[1], p[2], m.pricingCoverage[key])
		}
	}
	if len(m.inference) > 0 {
		fmt.Fprintln(w, "# HELP gateway_inference_requests_total Finished inference requests by configured provider and model, streaming (true, false) and outcome (ok, error, canceled: the client gave up, not an error).")
		fmt.Fprintln(w, "# TYPE gateway_inference_requests_total counter")
		for _, key := range sortedKeys(m.inference) {
			p := strings.Split(key, "\x00")
			fmt.Fprintf(w, "gateway_inference_requests_total{provider=%q,model=%q,streaming=%q,outcome=%q} %d\n", p[0], p[1], p[2], p[3], m.inference[key].Count)
		}
		fmt.Fprintln(w, "# HELP gateway_inference_request_duration_seconds End-to-end duration of finished inference requests by provider, model, streaming and outcome.")
		fmt.Fprintln(w, "# TYPE gateway_inference_request_duration_seconds histogram")
		writeHistogram(w, "gateway_inference_request_duration_seconds", m.inference, "provider", "model", "streaming", "outcome")
	}
	fmt.Fprintln(w, "# HELP gateway_time_to_first_token_seconds Streamed answers: time from request start to the first body byte the client received.")
	fmt.Fprintln(w, "# TYPE gateway_time_to_first_token_seconds histogram")
	writeHistogram(w, "gateway_time_to_first_token_seconds", m.firstToken, "provider", "model")
	fmt.Fprintln(w, "# HELP gateway_fallbacks_total Moves to a fallback by configured model and kind (target, context_window, content_policy).")
	fmt.Fprintln(w, "# TYPE gateway_fallbacks_total counter")
	for _, key := range sortedKeys(m.fallbacks) {
		p := strings.Split(key, "\x00")
		fmt.Fprintf(w, "gateway_fallbacks_total{model=%q,kind=%q} %d\n", p[0], p[1], m.fallbacks[key])
	}
	if m.breakers != nil {
		samples := m.breakers()
		sort.Slice(samples, func(i, j int) bool {
			a, b := samples[i], samples[j]
			return a.Provider+"\x00"+a.Model+"\x00"+a.State < b.Provider+"\x00"+b.Model+"\x00"+b.State
		})
		fmt.Fprintln(w, "# HELP gateway_circuit_breaker_state Circuit-breaker destinations of this process by configured provider, upstream model and state (closed, open, half_open).")
		fmt.Fprintln(w, "# TYPE gateway_circuit_breaker_state gauge")
		for _, b := range samples {
			fmt.Fprintf(w, "gateway_circuit_breaker_state{provider=%q,model=%q,state=%q} %d\n", b.Provider, b.Model, b.State, b.Destinations)
		}
	}
	if len(m.wouldLimit) > 0 {
		fmt.Fprintln(w, "# HELP gateway_rate_limit_would_limit_total Requests an observe-mode rate policy admitted past its limit, by policy.")
		fmt.Fprintln(w, "# TYPE gateway_rate_limit_would_limit_total counter")
		for _, key := range sortedKeys(m.wouldLimit) {
			fmt.Fprintf(w, "gateway_rate_limit_would_limit_total{policy=%q} %d\n", key, m.wouldLimit[key])
		}
	}
	if len(m.quotaRefusals) > 0 {
		fmt.Fprintln(w, "# HELP gateway_quota_refusals_total Requests a quota policy refused, by dimension and reason: quota_exceeded (does not fit the window now; retry after it resets) or quota_request_exceeds_limit (the reservation alone is larger than the whole limit; never admitted).")
		fmt.Fprintln(w, "# TYPE gateway_quota_refusals_total counter")
		for _, key := range sortedKeys(m.quotaRefusals) {
			p := strings.Split(key, "\x00")
			fmt.Fprintf(w, "gateway_quota_refusals_total{dimension=%q,reason=%q} %d\n", p[0], p[1], m.quotaRefusals[key])
		}
	}
	fmt.Fprintln(w, "# HELP gateway_guardrail_findings_total Guardrail findings by guardrail and outcome.")
	fmt.Fprintln(w, "# TYPE gateway_guardrail_findings_total counter")
	for _, key := range sortedKeys(m.guardrails) {
		p := strings.Split(key, "\x00")
		fmt.Fprintf(w, "gateway_guardrail_findings_total{guardrail=%q,outcome=%q} %d\n", p[0], p[1], m.guardrails[key])
	}
	fmt.Fprintln(w, "# HELP gateway_semantic_cache_total Chat cache lookups and stores by alias and result.")
	fmt.Fprintln(w, "# TYPE gateway_semantic_cache_total counter")
	for _, key := range sortedKeys(m.semanticCache) {
		p := strings.Split(key, "\x00")
		fmt.Fprintf(w, "gateway_semantic_cache_total{model=%q,result=%q} %d\n", p[0], p[1], m.semanticCache[key])
	}
	// The saving families appear with their first series: without
	// cache_hit_savings the exposition is what it was.
	if len(m.semanticSavedTokens) > 0 {
		fmt.Fprintln(w, "# HELP gateway_semantic_cache_saved_tokens_total Tokens of the calls whose stored answers chat cache hits replayed, by alias and type (input, output).")
		fmt.Fprintln(w, "# TYPE gateway_semantic_cache_saved_tokens_total counter")
		for _, key := range sortedKeys(m.semanticSavedTokens) {
			p := strings.Split(key, "\x00")
			fmt.Fprintf(w, "gateway_semantic_cache_saved_tokens_total{model=%q,type=%q} %d\n", p[0], p[1], m.semanticSavedTokens[key])
		}
	}
	if len(m.semanticSavedCost) > 0 {
		fmt.Fprintln(w, "# HELP gateway_semantic_cache_saved_cost_usd_total Provider cost, as valued when they ran, of the calls whose stored answers chat cache hits replayed, by alias; hits with an unknown saving add nothing.")
		fmt.Fprintln(w, "# TYPE gateway_semantic_cache_saved_cost_usd_total counter")
		for _, key := range sortedKeys(m.semanticSavedCost) {
			fmt.Fprintf(w, "gateway_semantic_cache_saved_cost_usd_total{model=%q} %s\n", key, strconv.FormatFloat(m.semanticSavedCost[key], 'g', -1, 64))
		}
	}
	if len(m.semanticSavedMS) > 0 {
		fmt.Fprintln(w, "# HELP gateway_semantic_cache_saved_latency_seconds_total Time chat cache hits spared, by alias: the stored call's time to complete minus the hit's own.")
		fmt.Fprintln(w, "# TYPE gateway_semantic_cache_saved_latency_seconds_total counter")
		for _, key := range sortedKeys(m.semanticSavedMS) {
			fmt.Fprintf(w, "gateway_semantic_cache_saved_latency_seconds_total{model=%q} %s\n", key, strconv.FormatFloat(float64(m.semanticSavedMS[key])/1000, 'g', -1, 64))
		}
	}
	fmt.Fprintln(w, "# HELP gateway_exact_cache_lookups_total Exact-cache lookups of embeddings and moderations requests by result (hit, miss, bypass) and reason.")
	fmt.Fprintln(w, "# TYPE gateway_exact_cache_lookups_total counter")
	for _, key := range sortedKeys(m.exactLookups) {
		p := strings.Split(key, "\x00")
		fmt.Fprintf(w, "gateway_exact_cache_lookups_total{result=%q,reason=%q} %d\n", p[0], p[1], m.exactLookups[key])
	}
	fmt.Fprintln(w, "# HELP gateway_exact_cache_stores_total What became of each exact-cache miss's answer: stored, skipped (by reason) or failed.")
	fmt.Fprintln(w, "# TYPE gateway_exact_cache_stores_total counter")
	for _, key := range sortedKeys(m.exactStores) {
		p := strings.Split(key, "\x00")
		fmt.Fprintf(w, "gateway_exact_cache_stores_total{result=%q,reason=%q} %d\n", p[0], p[1], m.exactStores[key])
	}
	fmt.Fprintln(w, "# HELP gateway_cache_backend_operation_duration_seconds Calls to the shared cache backend by operation and result (ok, error).")
	fmt.Fprintln(w, "# TYPE gateway_cache_backend_operation_duration_seconds histogram")
	for _, key := range sortedKeys(m.cacheBackendOp) {
		p, series := strings.Split(key, "\x00"), m.cacheBackendOp[key]
		labels := fmt.Sprintf("operation=%q,result=%q", p[0], p[1])
		for i, bound := range cacheOpBuckets {
			fmt.Fprintf(w, "gateway_cache_backend_operation_duration_seconds_bucket{%s,le=%q} %d\n", labels, strconv.FormatFloat(bound, 'f', -1, 64), series.Bins[i])
		}
		fmt.Fprintf(w, "gateway_cache_backend_operation_duration_seconds_bucket{%s,le=\"+Inf\"} %d\n", labels, series.Count)
		fmt.Fprintf(w, "gateway_cache_backend_operation_duration_seconds_sum{%s} %g\n", labels, series.Sum)
		fmt.Fprintf(w, "gateway_cache_backend_operation_duration_seconds_count{%s} %d\n", labels, series.Count)
	}
	fmt.Fprintln(w, "# HELP gateway_cache_backend_errors_total Failed calls to the shared cache backend by operation.")
	fmt.Fprintln(w, "# TYPE gateway_cache_backend_errors_total counter")
	for _, key := range sortedKeys(m.cacheBackendOp) {
		if p := strings.Split(key, "\x00"); p[1] == "error" {
			fmt.Fprintf(w, "gateway_cache_backend_errors_total{operation=%q} %d\n", p[0], m.cacheBackendOp[key].Count)
		}
	}
	if m.exactBackend != nil {
		active := m.exactBackend()
		fmt.Fprintln(w, "# HELP gateway_exact_cache_backend The exact cache that serves: 1 for memory (per process) or distributed (shared backend), 0 for the other; both 0 when it is off or cannot serve.")
		fmt.Fprintln(w, "# TYPE gateway_exact_cache_backend gauge")
		for _, backend := range []string{"distributed", "memory"} {
			value := 0
			if active == backend {
				value = 1
			}
			fmt.Fprintf(w, "gateway_exact_cache_backend{backend=%q} %d\n", backend, value)
		}
	}
	fmt.Fprintln(w, "# HELP gateway_alert_deliveries_total Alert delivery attempts by channel and outcome.")
	fmt.Fprintln(w, "# TYPE gateway_alert_deliveries_total counter")
	for _, key := range sortedKeys(m.alerts) {
		p := strings.Split(key, "\x00")
		fmt.Fprintf(w, "gateway_alert_deliveries_total{channel=%q,outcome=%q} %d\n", p[0], p[1], m.alerts[key])
	}
	fmt.Fprintln(w, "# HELP gateway_admin_bearer_failures_total Rejected admin API Bearer calls by reason.")
	fmt.Fprintln(w, "# TYPE gateway_admin_bearer_failures_total counter")
	for _, key := range sortedKeys(m.adminBearer) {
		fmt.Fprintf(w, "gateway_admin_bearer_failures_total{reason=%q} %d\n", key, m.adminBearer[key])
	}
	fmt.Fprintln(w, "# HELP gateway_console_login_rejections_total Refused console token sign-ins by reason.")
	fmt.Fprintln(w, "# TYPE gateway_console_login_rejections_total counter")
	for _, key := range sortedKeys(m.consoleLogin) {
		fmt.Fprintf(w, "gateway_console_login_rejections_total{reason=%q} %d\n", key, m.consoleLogin[key])
	}
	fmt.Fprintln(w, "# HELP gateway_console_login_lockouts_total Client addresses locked out of console token sign-in.")
	fmt.Fprintln(w, "# TYPE gateway_console_login_lockouts_total counter")
	fmt.Fprintf(w, "gateway_console_login_lockouts_total %d\n", m.consoleLockouts)
	fmt.Fprintln(w, "# HELP gateway_mcp_health_checks_total Explicit MCP health checks by server and outcome.")
	fmt.Fprintln(w, "# TYPE gateway_mcp_health_checks_total counter")
	for _, key := range sortedKeys(m.mcpHealth) {
		p := strings.Split(key, "\x00")
		fmt.Fprintf(w, "gateway_mcp_health_checks_total{server=%q,outcome=%q} %d\n", p[0], p[1], m.mcpHealth[key])
	}
	fmt.Fprintln(w, "# HELP gateway_mcp_protocol_negotiations_total Negotiated MCP protocol revisions by side, version and fallback reason.")
	fmt.Fprintln(w, "# TYPE gateway_mcp_protocol_negotiations_total counter")
	for _, key := range sortedKeys(m.mcpProtocol) {
		p := strings.Split(key, "\x00")
		fmt.Fprintf(w, "gateway_mcp_protocol_negotiations_total{side=%q,version=%q,fallback=%q} %d\n", p[0], p[1], p[2], m.mcpProtocol[key])
	}
	fmt.Fprintln(w, "# HELP gateway_mcp_scheduled_checks_total Background MCP health and discovery checks by outcome.")
	fmt.Fprintln(w, "# TYPE gateway_mcp_scheduled_checks_total counter")
	for _, key := range sortedKeys(m.mcpScheduled) {
		fmt.Fprintf(w, "gateway_mcp_scheduled_checks_total{outcome=%q} %d\n", key, m.mcpScheduled[key])
	}
	fmt.Fprintln(w, "# HELP gateway_mcp_app_resources_total MCP Apps resource operations by operation and outcome.")
	fmt.Fprintln(w, "# TYPE gateway_mcp_app_resources_total counter")
	for _, key := range sortedKeys(m.mcpApps) {
		p := strings.SplitN(key, "\x00", 2)
		fmt.Fprintf(w, "gateway_mcp_app_resources_total{operation=%q,outcome=%q} %d\n", p[0], p[1], m.mcpApps[key])
	}
	fmt.Fprintln(w, "# HELP gateway_mcp_gateway_tool_calls_total Calls of the gateway's own MCP tools by tool and outcome.")
	fmt.Fprintln(w, "# TYPE gateway_mcp_gateway_tool_calls_total counter")
	for _, key := range sortedKeys(m.gatewayTools) {
		p := strings.SplitN(key, "\x00", 2)
		fmt.Fprintf(w, "gateway_mcp_gateway_tool_calls_total{tool=%q,outcome=%q} %d\n", p[0], p[1], m.gatewayTools[key])
	}
	fmt.Fprintln(w, "# HELP gateway_artifact_views_total Openings of the artifact viewer by access and outcome.")
	fmt.Fprintln(w, "# TYPE gateway_artifact_views_total counter")
	for _, key := range sortedKeys(m.artifactViews) {
		p := strings.SplitN(key, "\x00", 2)
		fmt.Fprintf(w, "gateway_artifact_views_total{access=%q,outcome=%q} %d\n", p[0], p[1], m.artifactViews[key])
	}
	if m.artifactObjects != nil {
		fmt.Fprintln(w, "# HELP gateway_artifact_pending_objects Objects the artifacts' object store still has to delete, those whose deletion failed, and those orphaned in a store the gateway no longer configures.")
		fmt.Fprintln(w, "# TYPE gateway_artifact_pending_objects gauge")
		fmt.Fprintf(w, "gateway_artifact_pending_objects{state=\"pending\"} %d\n", m.artifactObjects[0])
		fmt.Fprintf(w, "gateway_artifact_pending_objects{state=\"failed\"} %d\n", m.artifactObjects[1])
		fmt.Fprintf(w, "gateway_artifact_pending_objects{state=\"orphaned\"} %d\n", m.artifactObjects[2])
	}
	fmt.Fprintln(w, "# HELP gateway_alert_rule_alerts_total Alert transitions of the alert rules by transition, severity, scope and source.")
	fmt.Fprintln(w, "# TYPE gateway_alert_rule_alerts_total counter")
	for _, key := range sortedKeys(m.alertRules) {
		p := strings.Split(key, "\x00")
		fmt.Fprintf(w, "gateway_alert_rule_alerts_total{transition=%q,severity=%q,scope=%q,source=%q} %d\n", p[0], p[1], p[2], p[3], m.alertRules[key])
	}
	fmt.Fprintln(w, "# HELP gateway_alert_rule_scans_total Scheduled alert rule scans by outcome.")
	fmt.Fprintln(w, "# TYPE gateway_alert_rule_scans_total counter")
	for _, key := range sortedKeys(m.alertScans) {
		fmt.Fprintf(w, "gateway_alert_rule_scans_total{outcome=%q} %d\n", key, m.alertScans[key])
	}
	fmt.Fprintln(w, "# HELP gateway_topics_units_total Units assigned by Topics by facet, topic and origin.")
	fmt.Fprintln(w, "# TYPE gateway_topics_units_total counter")
	for _, key := range sortedKeys(m.topicUnits) {
		p := strings.Split(key, "\x00")
		fmt.Fprintf(w, "gateway_topics_units_total{facet=%q,topic=%q,origin=%q} %d\n", p[0], p[1], p[2], m.topicUnits[key])
	}
	fmt.Fprintln(w, "# HELP gateway_topics_fits_total Fits of Topics maps by kind and status.")
	fmt.Fprintln(w, "# TYPE gateway_topics_fits_total counter")
	for _, key := range sortedKeys(m.topicFits) {
		p := strings.Split(key, "\x00")
		fmt.Fprintf(w, "gateway_topics_fits_total{kind=%q,status=%q} %d\n", p[0], p[1], m.topicFits[key])
	}
	fmt.Fprintln(w, "# HELP gateway_http_inflight Current HTTP requests.")
	fmt.Fprintln(w, "# TYPE gateway_http_inflight gauge")
	fmt.Fprintf(w, "gateway_http_inflight %d\n", m.inflight)
	if m.admission != nil {
		used, bytes, rejected := m.admission()
		fmt.Fprintln(w, "# HELP gateway_inference_inflight Inference requests holding an admission slot.")
		fmt.Fprintln(w, "# TYPE gateway_inference_inflight gauge")
		fmt.Fprintf(w, "gateway_inference_inflight %d\n", used)
		fmt.Fprintln(w, "# HELP gateway_inference_buffered_bytes Request body bytes reserved by admitted inference requests.")
		fmt.Fprintln(w, "# TYPE gateway_inference_buffered_bytes gauge")
		fmt.Fprintf(w, "gateway_inference_buffered_bytes %d\n", bytes)
		fmt.Fprintln(w, "# HELP gateway_inference_rejections_total Inference requests answered 503 overloaded, by exhausted resource.")
		fmt.Fprintln(w, "# TYPE gateway_inference_rejections_total counter")
		for _, reason := range []string{"memory", "slots"} {
			fmt.Fprintf(w, "gateway_inference_rejections_total{reason=%q} %d\n", reason, rejected[reason])
		}
	}
	if m.streamAdmission != nil {
		count, bytes, kept := m.streamAdmission()
		fmt.Fprintln(w, "# HELP gateway_relay_streams Detached relays currently holding relay room.")
		fmt.Fprintln(w, "# TYPE gateway_relay_streams gauge")
		fmt.Fprintf(w, "gateway_relay_streams %d\n", count)
		fmt.Fprintln(w, "# HELP gateway_relay_buffered_bytes Logical bytes reserved by detached relays.")
		fmt.Fprintln(w, "# TYPE gateway_relay_buffered_bytes gauge")
		fmt.Fprintf(w, "gateway_relay_buffered_bytes %d\n", bytes)
		fmt.Fprintln(w, "# HELP gateway_relay_kept_inference_slot_total Relays retaining generation slots because relay room is full.")
		fmt.Fprintln(w, "# TYPE gateway_relay_kept_inference_slot_total counter")
		fmt.Fprintf(w, "gateway_relay_kept_inference_slot_total %d\n", kept)
	}
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	fmt.Fprintln(w, "# HELP gateway_go_heap_bytes Current Go heap allocation.")
	fmt.Fprintln(w, "# TYPE gateway_go_heap_bytes gauge")
	fmt.Fprintf(w, "gateway_go_heap_bytes %d\n", mem.HeapAlloc)
	fmt.Fprintln(w, "# HELP gateway_go_goroutines Current Go goroutine count.")
	fmt.Fprintln(w, "# TYPE gateway_go_goroutines gauge")
	fmt.Fprintf(w, "gateway_go_goroutines %d\n", runtime.NumGoroutine())
	fmt.Fprintln(w, "# HELP gateway_otel_dropped_total Telemetry records dropped because the export queue filled, the receiver was unreachable or it rejected a batch.")
	fmt.Fprintln(w, "# TYPE gateway_otel_dropped_total counter")
	if m.logs != nil {
		fmt.Fprintf(w, "gateway_otel_dropped_total{signal=\"logs\"} %d\n", m.logs.Dropped())
	}
	if m.traces != nil {
		fmt.Fprintf(w, "gateway_otel_dropped_total{signal=\"traces\"} %d\n", m.traces.Dropped())
	}
	if m.metricsExport != nil {
		fmt.Fprintf(w, "gateway_otel_dropped_total{signal=\"metrics\"} %d\n", m.metricsExport.Dropped())
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
