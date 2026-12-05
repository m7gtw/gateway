package gateway

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// metricNames is the set of configured provider and model IDs of one
// configuration snapshot: the only values the series accept as labels.
type metricNames struct {
	config    *config.Config
	providers map[string]bool
	models    map[string]bool
}

var metricNamesCache struct {
	sync.Mutex
	last *metricNames
}

func metricNamesFor(c *config.Config) *metricNames {
	metricNamesCache.Lock()
	defer metricNamesCache.Unlock()
	if n := metricNamesCache.last; n != nil && n.config == c.Snapshot() {
		return n
	}
	n := &metricNames{config: c.Snapshot(), providers: make(map[string]bool, len(c.Providers)), models: make(map[string]bool, len(c.Models))}
	for i := range c.Providers {
		n.providers[c.Providers[i].ID] = true
	}
	for i := range c.Models {
		n.models[c.Models[i].ID] = true
	}
	metricNamesCache.last = n
	return n
}

// metricProvider and metricModel keep a label to a configured ID. Anything
// else, a client-sent name included, becomes telemetry.OverflowLabel, so the
// label space is bounded by the configuration.
func metricProvider(c *config.Config, id string) string {
	if c != nil && metricNamesFor(c).providers[id] {
		return id
	}
	return telemetry.OverflowLabel
}

func metricModel(c *config.Config, id string) string {
	if c != nil && metricNamesFor(c).models[id] {
		return id
	}
	return telemetry.OverflowLabel
}

// recordInferenceMetrics feeds the series from the finished request's
// usage event, the same measurement the usage ledger records: tokens the
// provider reported, the cost only when its valuation is known, the time to
// the first streamed byte and the moves to another target.
func (s *Server) recordInferenceMetrics(c *config.Config, rec *statusWriter, usage *usageState, event usageEventView, started time.Time) {
	provider, model := metricProvider(c, event.provider), metricModel(c, event.model)
	if event.input != nil {
		s.metrics.Tokens(provider, model, telemetry.TokenInput, *event.input)
	}
	if event.output != nil {
		s.metrics.Tokens(provider, model, telemetry.TokenOutput, *event.output)
	}
	if event.cached != nil {
		s.metrics.Tokens(provider, model, telemetry.TokenCached, *event.cached)
	}
	if usage.cacheWriteTokens != nil {
		s.metrics.Tokens(provider, model, telemetry.TokenCacheWrite, *usage.cacheWriteTokens)
	}
	if usage.reasoningTokens != nil {
		s.metrics.Tokens(provider, model, telemetry.TokenReasoning, *usage.reasoningTokens)
	}
	if amount, known := lastSendCost(c, usage, event.status); known {
		if usd, err := strconv.ParseFloat(amount, 64); err == nil {
			source := ""
			if c.Features["cost_price_source_label"] {
				rate, _, _ := usage.valuationInputs()
				source = metricPriceSource(rate)
			}
			s.metrics.CostBySource(provider, model, source, usd)
		}
	}
	if c.Features["pricing_coverage"] && c.Features["usage_valuation"] && event.status >= 200 && event.status < 300 {
		// Every answered call, by whether its cost could be computed;
		// a failed call has nothing to price.
		s.metrics.PricingCoverage(provider, model, pricingCoverageOf(usage, event.status))
	}
	if c.Features["inference_request_metrics"] {
		s.metrics.InferenceRequest(provider, model, usage.stream, inferenceOutcome(event.status, event.errorCode), time.Since(started))
	}
	// A semantic fallback's answer is relayed whole after the inner call,
	// which observed its own first token: the outer write is not one.
	if usage.stream && !usage.fallbackServed && event.status < 400 && !rec.firstWrite.IsZero() {
		s.metrics.FirstToken(provider, model, rec.firstWrite.Sub(started))
	}
	s.metrics.Fallback(model, telemetry.FallbackTarget, usage.targetSwitches)
}

// usageEventView is the part of the usage event the metrics read.
type usageEventView struct {
	provider, model       string
	status                int
	errorCode             string
	input, output, cached *int64
}

// metricPriceSource is the price_source label of a known valuation: a
// price_book entry (one that replaced an available automatic price is
// price_book_override) or an automatic catalog price.
func metricPriceSource(rate *store.RateSnapshot) string {
	switch {
	case rate == nil:
		return ""
	case rate.Manual && rate.Override:
		return telemetry.PriceSourcePriceBookOverride
	case rate.Manual:
		return telemetry.PriceSourcePriceBook
	}
	return telemetry.PriceSourceCatalog
}

// inferenceOutcome is the outcome label of a finished request: canceled
// when the client went away (499, or an answer it stopped reading), error
// for any other failure or an answer cut short, ok otherwise.
func inferenceOutcome(status int, errorCode string) string {
	switch {
	case status == corekit.StatusClientClosedRequest || errorCode == streamClientClosedCode:
		return telemetry.OutcomeCanceled
	case status >= 400 || errorCode == streamInterruptedCode || errorCode == streamAbortedCode:
		return telemetry.OutcomeError
	}
	return telemetry.OutcomeOK
}

// breakerSamples counts this process's circuit-breaker destinations by
// configured provider, upstream model and state, for collection.
func (s *Server) breakerSamples() []telemetry.BreakerSample {
	b := s.breakers
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if current := s.config.Load(); current != nil {
		b.reconcileLocked(current, s.version.Load())
	}
	counts := map[[3]string]int{}
	now := b.now()
	for _, entry := range b.entries {
		state := "closed"
		if !entry.openUntil.IsZero() {
			state = "open"
			if !now.Before(entry.openUntil) {
				state = "half_open"
			}
		}
		counts[[3]string{entry.provider, entry.model, state}]++
	}
	out := make([]telemetry.BreakerSample, 0, len(counts))
	for k, n := range counts {
		out = append(out, telemetry.BreakerSample{Provider: k[0], Model: k[1], State: k[2], Destinations: n})
	}
	return out
}

// writeBudgetMetrics reports the remaining USD of each configured budget
// policy, labeled by its configured policy ID. Per-end-user policies keep
// one counter per end user and are not reported (their label space is the
// clients'). The value is the shared ledger's, the same on every replica:
// aggregate with max(), never sum(). A failed read emits nothing: an unknown
// remainder is not zero. Each collection reads once, bounded by
// storage.database.acquire_timeout.
func (s *Server) writeBudgetMetrics(ctx context.Context, w io.Writer, c *config.Config) {
	if s.store == nil || !c.Features["budget_limits"] {
		return
	}
	opts := c.Storage.Database.Normalized()
	ctx, cancel := context.WithTimeout(ctx, opts.Duration(opts.AcquireTimeout))
	defer cancel()
	status, err := s.store.QuotaStatus(ctx, c.Quotas, false, true)
	if err != nil {
		return
	}
	type row struct{ id, remaining string }
	rows := []row{}
	// A policy over a subject list has one status item per listed
	// subject: the series shows the tightest of them, once per policy.
	seen := map[string]int{}
	for _, item := range status.Items {
		if item.RemainingUSD == nil || item.Subject == "end_user" {
			continue
		}
		if i, ok := seen[item.ID]; ok {
			prev, e1 := config.QuotaDecimalUnits(rows[i].remaining)
			next, e2 := config.QuotaDecimalUnits(*item.RemainingUSD)
			if e1 == nil && e2 == nil && next < prev {
				rows[i].remaining = *item.RemainingUSD
			}
			continue
		}
		seen[item.ID] = len(rows)
		rows = append(rows, row{item.ID, *item.RemainingUSD})
	}
	if len(rows) == 0 {
		return
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].id < rows[j].id })
	_, _ = fmt.Fprintln(w, "# HELP gateway_budget_remaining_usd Remaining USD of each configured budget policy in its current period, from the shared ledger (aggregate with max, not sum).")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_budget_remaining_usd gauge")
	for _, r := range rows {
		_, _ = fmt.Fprintf(w, "gateway_budget_remaining_usd{policy=%q} %s\n", r.id, r.remaining)
	}
}

// writeMetrics renders every series /metrics serves; the OTLP metrics
// exporter collects the same text.
func (s *Server) writeMetrics(ctx context.Context, w io.Writer) {
	c := s.config.Load()
	s.metrics.Write(w)
	s.writeRoutingMetrics(w)
	s.writeAffinityMetrics(w, c)
	s.writeAutoRouteMetrics(w, c)
	s.writeCanaryMetrics(w, c)
	s.writeRoutingStateMetrics(w, c)
	s.writeConcurrencyMetrics(w, c)
	s.writeDatabaseMetrics(ctx, w)
	s.writeControlSnapshotMetrics(w, c)
	s.writeBudgetMetrics(ctx, w, c)
	writeSecretManagerMetrics(w)
	if c.Features["stored_content_redaction"] {
		s.contentRedaction.write(w)
	}
	if s.requestEvents != nil {
		s.requestEvents.writeMetrics(w)
	}
	s.writeLogQueueMetrics(w)
	if s.spans != nil {
		var b strings.Builder
		s.spans.writeMetrics(&b)
		_, _ = io.WriteString(w, b.String())
	}
	s.writeEvaluationMetrics(ctx, w, c)
	s.writeMonitorMetrics(w, c)
	s.writeLocalInferenceMetrics(w, c)
	// Last: the families a model server names itself follow every series
	// of the gateway's own.
	s.writeProviderMetrics(w, c)
}

// CollectMetrics is the OTLP metrics exporter's collector.
func (s *Server) CollectMetrics(ctx context.Context, w io.Writer) { s.writeMetrics(ctx, w) }

// SetMetricsExporter registers the OTLP metrics exporter for its drop count.
func (s *Server) SetMetricsExporter(e *telemetry.MetricsExporter) { s.metrics.SetMetricsExporter(e) }

func (s *Server) serveMetrics(w http.ResponseWriter, r *http.Request) {
	if !s.current(r).Features["metrics_endpoint"] {
		problem(w, 404, "feature_disabled", "Metrics endpoint is disabled")
		return
	}
	if s.current(r).Features[metricsAuthFlag] && !s.metricsCaller(w, r) {
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	s.writeMetrics(r.Context(), w)
}

// Metrics authentication (metrics_auth). Off by default: /metrics
// answers anyone who can reach it, and the network or the ingress protects
// it. On, it answers only a bearer gateway key, static or managed, that
// holds metricsReadScope (or *). A key, not the shared admin token: the
// scrape credential sits in a Prometheus Secret, and a leaked one then reads
// metrics and nothing else. Only a global administrator grants the scope,
// since the series cover every team and organization.
const (
	metricsAuthFlag  = "metrics_auth"
	metricsReadScope = "metrics:read"
)

// metricsCaller admits the scrape or answers 401 (no or unknown bearer),
// 403 (a key without the scope) or 503 (the key lookup failed, fail closed).
func (s *Server) metricsCaller(w http.ResponseWriter, r *http.Request) bool {
	k, err := s.authenticate(r)
	if err != nil {
		w.Header().Set("Retry-After", "1")
		s.fail(w, r, 503, "identity_unavailable", "Key lookup unavailable; retry the scrape", err)
		return false
	}
	if k == nil {
		w.Header().Set("WWW-Authenticate", `Bearer realm="metrics"`)
		problem(w, 401, "unauthorized", "Metrics require a bearer key with the metrics:read scope")
		return false
	}
	if !hasScope(k, metricsReadScope) {
		problem(w, 403, "scope_forbidden", "This key lacks the metrics:read scope")
		return false
	}
	return true
}
