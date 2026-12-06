package gateway

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/usagerepo"
	"math/big"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Optimization opportunities. Measured effects of the gateway
// cache, provider prompt caching and auto-routing are valued with exact
// approved rates: the rates captured in an immutable baseline when one is
// given, otherwise the current approved rates (labelled). Each request is
// priced with the rules that value a single request
// (usagerepo.SelectTokenPrices and TokenPrices.Value): the service tier the
// provider reported, the long-context tier for a request above the
// threshold, and cache reads and writes at their own prices. Each request
// belongs to exactly one effect class (a gateway cache hit made no provider
// call; a served request splits into the routing difference at full price
// plus the net prompt-cache difference on the served model), so no saving
// is counted twice. Recommendations are advisory: nothing here changes a
// policy, and no figure is a guaranteed or causal saving.

const (
	optimizationMinSample        = 50
	optimizationPromptCacheInput = 1024
)

type optimizationEffect struct {
	Effect       string `json:"effect"`
	State        string `json:"state"` // measured, not_measured
	Requests     int64  `json:"requests"`
	EstimatedUSD string `json:"estimated_usd"`
	UnpricedRows int64  `json:"unpriced_requests"`
	// The prompt-cache effect only: the read savings and the write premium
	// whose difference is EstimatedUSD, and the requests left out because
	// their cache writes are unknown while the rate prices writes.
	GrossSavingsUSD   *string `json:"gross_savings_usd,omitempty"`
	WritePremiumUSD   *string `json:"write_premium_usd,omitempty"`
	CacheWriteUnknown *int64  `json:"cache_write_unknown_requests,omitempty"`
	Basis             string  `json:"basis"`
	Notes             string  `json:"notes,omitempty"`
	saved             big.Rat `json:"-"`
}

type optimizationModel struct {
	Model            string  `json:"model"`
	State            string  `json:"state"` // comparable, insufficient_sample, workload_changed, unpriced, no_baseline
	BaselineRequests int64   `json:"baseline_requests"`
	WindowRequests   int64   `json:"window_requests"`
	BaselineInputPer string  `json:"baseline_input_tokens_per_request,omitempty"`
	WindowInputPer   string  `json:"window_input_tokens_per_request,omitempty"`
	BaselineCostPer  *string `json:"baseline_estimated_usd_per_request,omitempty"`
	WindowCostPer    *string `json:"window_estimated_usd_per_request,omitempty"`
	RateRevision     string  `json:"rate_revision,omitempty"`
	Reconciled       string  `json:"reconciled"`
}

type optimizationRecommendation struct {
	Kind          string   `json:"kind"`
	Model         string   `json:"model"`
	Confidence    string   `json:"confidence"`
	Sample        int64    `json:"sample_requests"`
	CeilingUSD    string   `json:"ceiling_usd"`
	Basis         string   `json:"basis"`
	Prerequisites []string `json:"prerequisites"`
	Caveats       []string `json:"caveats"`
}

func optimizationUSD(r *big.Rat) string { return trimRat(r.FloatString(12)) }

func trimRat(v string) string {
	if strings.Contains(v, ".") {
		v = strings.TrimRight(strings.TrimRight(v, "0"), ".")
	}
	if v == "-0" || v == "" {
		return "0"
	}
	return v
}

// approvedRates resolves each model alias to its exact approved rate.
func (s *Server) approvedRates(ctx context.Context, c *config.Config, models []string) (map[string]config.QuotaRate, error) {
	catalog, err := s.store.QuotaCatalog(ctx, c.Quotas)
	if err != nil {
		return nil, err
	}
	out := map[string]config.QuotaRate{}
	for _, alias := range models {
		m, _ := c.ResolveModel(alias)
		if m == nil || len(m.Targets) != 1 {
			continue
		}
		var provider *config.Provider
		for i := range c.Providers {
			if c.Providers[i].ID == m.Targets[0].Provider {
				provider = &c.Providers[i]
			}
		}
		if provider == nil {
			continue
		}
		connection := config.QuotaConnection(*provider)
		for _, r := range catalog.Rates {
			if r.ProviderID == provider.ID && r.Model == m.Targets[0].Model && r.Connection == connection && r.Unit == "" {
				out[alias] = r
				break
			}
		}
	}
	return out, nil
}

// optimizationThresholds are the long-context thresholds of the rates, the
// SQL bucket bounds that keep each aggregated row in one price set. An
// approved rate's service tiers share its threshold.
func optimizationThresholds(rates map[string]config.QuotaRate) map[string]int64 {
	out := map[string]int64{}
	for alias, r := range rates {
		if r.LongContext != nil {
			out[alias] = r.LongContext.ThresholdTokens
		}
	}
	return out
}

// optimizationRows reads the window's rows bucketed by the rates'
// thresholds. rates nil resolves the current approved rates of the models
// the window holds, read first without thresholds; when none has a
// long-context tier that first read is already the answer.
func (s *Server) optimizationRows(ctx context.Context, c *config.Config, team string, from, to time.Time, rates map[string]config.QuotaRate) ([]store.OptimizationRow, bool, map[string]config.QuotaRate, error) {
	if rates == nil {
		rows, truncated, err := s.store.OptimizationRows(ctx, team, from, to, nil)
		if err != nil {
			return nil, false, nil, err
		}
		if rates, err = s.approvedRates(ctx, c, optimizationModels(rows)); err != nil {
			return nil, false, nil, err
		}
		if len(optimizationThresholds(rates)) == 0 {
			return rows, truncated, rates, nil
		}
	}
	rows, truncated, err := s.store.OptimizationRows(ctx, team, from, to, optimizationThresholds(rates))
	return rows, truncated, rates, err
}

// optimizationPricer prices rows at frozen approved rates with the rules of
// request valuation. legacy marks rows of a baseline body captured before
// version 2, which recorded no tier, long-context side or cache writes:
// they are valued only at a rate that prices none of those, and are
// otherwise unpriced rather than assumed standard. A legacy row's tier is
// assumed standard at such a rate, as the release that captured it did.
type optimizationPricer struct {
	rates  map[string]config.QuotaRate
	legacy bool
}

// prices is the price set of a row; sideUnknown says the row's side of the
// long-context threshold is not proven, so it has none.
func (p optimizationPricer) prices(model, tier string, long, sideUnknown bool) (usagerepo.TokenPrices, bool) {
	rate, ok := p.rates[model]
	if !ok || sideUnknown {
		return usagerepo.TokenPrices{}, false
	}
	if p.legacy && (len(rate.ServiceTiers) > 0 || rate.LongContext != nil || rate.CacheWriteUSDPerMillion != "" || rate.CacheWrite1hUSDPerMillion != "") {
		return usagerepo.TokenPrices{}, false
	}
	prices, reason := usagerepo.SelectTokenPrices(usagerepo.ApprovedRateSnapshot(rate), tier, long)
	return prices, reason == ""
}

// value is the exact cost of c at prices, false when a category is unpriced.
func value(prices usagerepo.TokenPrices, c usagerepo.TokenCounts) (*big.Rat, bool) {
	v, reason := prices.Value(c)
	return v, reason == ""
}

// difference is value(a) - value(b), false when either is unpriced.
func difference(prices usagerepo.TokenPrices, a, b usagerepo.TokenCounts) (*big.Rat, bool) {
	x, okA := value(prices, a)
	y, okB := value(prices, b)
	if !okA || !okB {
		return nil, false
	}
	return x.Sub(x, y), true
}

// promptCacheEffect is a served row's net prompt-cache effect at prices:
// the read savings, cached tokens × (input − cache-read price), minus the
// write premium, writes × (write − input price), for the five-minute and
// one-hour writes alike.
func promptCacheEffect(prices usagerepo.TokenPrices, r store.OptimizationRow) (gross, premium *big.Rat, ok bool) {
	gross, premium = new(big.Rat), new(big.Rat)
	if r.CachedInput > 0 {
		if gross, ok = difference(prices, usagerepo.TokenCounts{Input: r.CachedInput}, usagerepo.TokenCounts{Input: r.CachedInput, CacheRead: r.CachedInput}); !ok {
			return nil, nil, false
		}
	}
	if writes := r.CacheWrite + r.CacheWrite1h; writes > 0 {
		if premium, ok = difference(prices, usagerepo.TokenCounts{Input: writes, CacheWrite: r.CacheWrite, CacheWrite1h: r.CacheWrite1h}, usagerepo.TokenCounts{Input: writes}); !ok {
			return nil, nil, false
		}
	}
	return gross, premium, true
}

// inconsistent says a row reports more cache tokens than input: some
// dialects report input without its cache reads, and without the measured
// split the categories are then not provable.
func inconsistent(r store.OptimizationRow) bool {
	return r.CachedInput+r.CacheWrite+r.CacheWrite1h > r.InputTokens
}

func (s *Server) optimizationReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["optimization_insights"] {
		problem(w, 404, "feature_disabled", "Optimization insights are disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Optimization insights require PostgreSQL", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

func optimizationWindow(w http.ResponseWriter, r *http.Request) (time.Time, time.Time, string, bool) {
	q := r.URL.Query()
	now := time.Now().UTC()
	from, to := now.AddDate(0, 0, -30), now
	for name, target := range map[string]*time.Time{"from": &from, "to": &to} {
		if v := q.Get(name); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				problem(w, 400, "invalid_range", "from and to must be RFC 3339 times")
				return from, to, "", false
			}
			*target = t.UTC()
		}
	}
	team := q.Get("team")
	if !from.Before(to) || to.Sub(from) > 92*24*time.Hour || team != "" && !config.ValidTeamID(team) {
		problem(w, 400, "invalid_range", "from must precede to by at most 92 days; team must be a team id")
		return from, to, "", false
	}
	return from, to, team, true
}

func (s *Server) createOptimizationBaseline(w http.ResponseWriter, r *http.Request) {
	if !s.optimizationReady(w, r, true) {
		return
	}
	var in struct {
		Name string    `json:"name"`
		Team string    `json:"team"`
		From time.Time `json:"from"`
		To   time.Time `json:"to"`
	}
	if !decodeAdminJSON(w, r, &in, 4096) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 120 || !in.From.Before(in.To) || in.To.Sub(in.From) > 92*24*time.Hour || in.Team != "" && !config.ValidTeamID(in.Team) {
		problem(w, 400, "invalid_baseline", "name (1-120), from before to within 92 days, and an optional team id are required")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 15*time.Second)
	defer cancel()
	rows, truncated, rates, err := s.optimizationRows(ctx, s.current(r), in.Team, in.From, in.To, nil)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Usage or approved rates unavailable", err)
		return
	}
	// The body keeps the rates of the models it holds, as it always did.
	frozen := map[string]config.QuotaRate{}
	for _, m := range optimizationModels(rows) {
		if rate, ok := rates[m]; ok {
			frozen[m] = rate
		}
	}
	b, err := s.store.CreateOptimizationBaseline(ctx, in.Name, in.Team, in.From, in.To, store.OptimizationBaselineBody{Rows: rows, Rates: frozen, Truncated: truncated, Version: store.OptimizationBodyVersion}, requestIDOf(r))
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Baseline write failed", err)
		return
	}
	w.WriteHeader(201)
	adminJSONResponse(w, b)
}

func (s *Server) listOptimizationBaselines(w http.ResponseWriter, r *http.Request) {
	if !s.optimizationReady(w, r, false) {
		return
	}
	items, err := s.store.OptimizationBaselines(r.Context())
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Baselines unavailable", err)
		return
	}
	adminJSONResponse(w, map[string]any{"items": items})
}

func optimizationModels(rows ...[]store.OptimizationRow) []string {
	seen := map[string]bool{}
	var out []string
	for _, list := range rows {
		for _, r := range list {
			for _, m := range []string{r.Model, r.RouteBaseline} {
				if m != "" && !seen[m] {
					seen[m] = true
					out = append(out, m)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// optimizationEffects values the measured effects of rows with pricer.
func optimizationEffects(rows []store.OptimizationRow, pricer optimizationPricer, basis string) []optimizationEffect {
	cache := optimizationEffect{Effect: "gateway_cache", State: "measured", Basis: basis, Notes: "Answers served by the exact or semantic cache made no provider call; valued as the stored answer's tokens at the model's rate, in the service tier and long-context tier those tokens fall in."}
	var writeUnknown int64
	gross, premium := new(big.Rat), new(big.Rat)
	prompt := optimizationEffect{Effect: "provider_prompt_cache", State: "measured", Basis: basis, Notes: "Provider-reported cache reads and writes on served requests, net: the reads valued at the input price minus the cache-read price, less the premium the five-minute and one-hour writes cost over the input price, in the request's service tier and long-context tier."}
	routing := optimizationEffect{Effect: "auto_routing", State: "measured", Basis: basis, Notes: "Served requests of a routed alias, valued as the full-price difference between the most expensive candidate and the served model, each in the request's service tier and its own long-context tier; quality is not measured."}
	for _, r := range rows {
		if r.CacheKind != "" {
			cache.Requests += r.Requests
			cache.UnpricedRows += r.AvoidedUnknown
			prices, priced := pricer.prices(r.Model, r.ServiceTier, r.LongContext, r.LongContextUnknown)
			if c, ok := value(prices, usagerepo.TokenCounts{Input: r.AvoidedInput, Output: r.AvoidedOutput}); priced && ok {
				cache.saved.Add(&cache.saved, c)
			} else {
				cache.UnpricedRows += r.Requests - r.AvoidedUnknown
			}
			continue
		}
		prices, priced := pricer.prices(r.Model, r.ServiceTier, r.LongContext, r.LongContextUnknown)
		active := r.CachedInput > 0 || r.CacheWrite > 0 || r.CacheWrite1h > 0
		switch {
		case priced && r.CacheWriteUnknown > 0 && prices.PricesCacheWrites():
			// Whether these requests wrote to the cache is unknown, and a
			// write would cost more than input: never assumed zero.
			writeUnknown += r.CacheWriteUnknown
			if active {
				prompt.Requests += r.Requests
			}
		case !active:
		case inconsistent(r) || !priced:
			prompt.Requests += r.Requests
			prompt.UnpricedRows += r.Requests
		default:
			prompt.Requests += r.Requests
			g, p, ok := promptCacheEffect(prices, r)
			if !ok {
				prompt.UnpricedRows += r.Requests
				break
			}
			gross.Add(gross, g)
			premium.Add(premium, p)
		}
		if r.AutoRoute != "" && r.RouteBaseline != "" && r.RouteBaseline != r.Model {
			routing.Requests += r.Requests
			full := usagerepo.TokenCounts{Input: r.InputTokens, Output: r.OutputTokens}
			candidatePrices, candidatePriced := pricer.prices(r.RouteBaseline, r.ServiceTier, r.RouteBaselineLongContext, r.RouteBaselineLongContextUnknown)
			served, okServed := value(prices, full)
			candidate, okCandidate := value(candidatePrices, full)
			if priced && candidatePriced && okServed && okCandidate {
				routing.saved.Add(&routing.saved, new(big.Rat).Sub(candidate, served))
			} else {
				routing.UnpricedRows += r.Requests
			}
		}
	}
	prompt.saved.Sub(gross, premium)
	g, p := optimizationUSD(gross), optimizationUSD(premium)
	prompt.GrossSavingsUSD, prompt.WritePremiumUSD, prompt.CacheWriteUnknown = &g, &p, &writeUnknown
	out := []optimizationEffect{}
	for _, e := range []*optimizationEffect{&cache, &prompt, &routing} {
		e.EstimatedUSD = optimizationUSD(&e.saved)
		out = append(out, *e)
	}
	out = append(out,
		optimizationEffect{Effect: "prompt_compression", State: "not_measured", EstimatedUSD: "0", Basis: basis, Notes: "The bytes a compression removed are returned to the client but not recorded per request, so no effect is claimed."},
		optimizationEffect{Effect: "reasoning_control", State: "not_measured", EstimatedUSD: "0", Basis: basis, Notes: "Reasoning tokens avoided by an effort limit are not observable; no effect is claimed."})
	return out
}

type modelTotals struct {
	requests, served, input, output, cached, unknown int64
	inconsistent                                     bool
	cost                                             big.Rat
	unpriced                                         bool
	// ceiling is the prompt-cache recommendation's bound: every plain input
	// token valued at the cache-read price; ceilingOK says every row had
	// the prices for it.
	ceiling   big.Rat
	ceilingOK bool
}

func totalsByModel(rows []store.OptimizationRow, pricer optimizationPricer) map[string]*modelTotals {
	out := map[string]*modelTotals{}
	for _, r := range rows {
		t := out[r.Model]
		if t == nil {
			t = &modelTotals{ceilingOK: true}
			out[r.Model] = t
		}
		t.requests += r.Requests
		t.unknown += r.TokensUnknown
		if r.CacheKind != "" {
			continue
		}
		t.served += r.Requests
		t.input += r.InputTokens
		t.output += r.OutputTokens
		t.cached += r.CachedInput
		if inconsistent(r) {
			t.inconsistent, t.ceilingOK = true, false
			continue
		}
		prices, ok := pricer.prices(r.Model, r.ServiceTier, r.LongContext, r.LongContextUnknown)
		if !ok {
			t.unpriced, t.ceilingOK = true, false
			continue
		}
		plain := r.InputTokens - r.CachedInput - r.CacheWrite - r.CacheWrite1h
		if c, ok := difference(prices, usagerepo.TokenCounts{Input: plain}, usagerepo.TokenCounts{Input: plain, CacheRead: plain}); ok {
			t.ceiling.Add(&t.ceiling, c)
		} else {
			t.ceilingOK = false
		}
		if r.CacheWriteUnknown > 0 && prices.PricesCacheWrites() {
			// Unknown writes would lower the cost per request without a
			// real saving, like unknown token counts.
			t.unknown += r.CacheWriteUnknown
			continue
		}
		c, ok := value(prices, usagerepo.TokenCounts{Input: r.InputTokens, Output: r.OutputTokens, CacheRead: r.CachedInput, CacheWrite: r.CacheWrite, CacheWrite1h: r.CacheWrite1h})
		if !ok {
			t.unpriced = true
			continue
		}
		t.cost.Add(&t.cost, c)
	}
	return out
}

func perRequest(total *big.Rat, n int64) string {
	if n == 0 {
		return "0"
	}
	return optimizationUSD(new(big.Rat).Quo(total, new(big.Rat).SetInt64(n)))
}

func perRequestTokens(tokens, n int64) string {
	if n == 0 {
		return "0"
	}
	return trimRat(new(big.Rat).SetFrac64(tokens, n).FloatString(2))
}

// changed reports a mean that moved by more than half.
func changed(a, an, b, bn int64) bool {
	if an == 0 || bn == 0 {
		return true
	}
	x, y := new(big.Rat).SetFrac64(a, an), new(big.Rat).SetFrac64(b, bn)
	if x.Sign() == 0 {
		return y.Sign() != 0
	}
	ratio := new(big.Rat).Quo(y, x)
	return ratio.Cmp(big.NewRat(3, 2)) > 0 || ratio.Cmp(big.NewRat(1, 2)) < 0
}

func (s *Server) optimizationReport(w http.ResponseWriter, r *http.Request) {
	if !s.optimizationReady(w, r, false) {
		return
	}
	from, to, team, ok := optimizationWindow(w, r)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 15*time.Second)
	defer cancel()
	var baseline *store.OptimizationBaseline
	if id := r.URL.Query().Get("baseline_id"); id != "" {
		b, err := s.store.OptimizationBaseline(ctx, id)
		if errors.Is(err, store.ErrOptimizationBaselineNotFound) {
			problem(w, 404, "baseline_not_found", "No such optimization baseline")
			return
		}
		if err != nil {
			s.fail(w, r, 503, "storage_unavailable", "Baseline unavailable", err)
			return
		}
		if b.Team != team {
			problem(w, 400, "baseline_scope_mismatch", "The window's team filter must equal the baseline's")
			return
		}
		if from.Before(b.To) && b.From.Before(to) {
			problem(w, 400, "window_overlaps_baseline", "The window must not overlap the baseline's window: the same requests would be compared with themselves")
			return
		}
		baseline = &b
	}
	basis := "current approved rates (no baseline selected)"
	var frozen map[string]config.QuotaRate
	if baseline != nil {
		frozen, basis = baseline.Body.Rates, "approved rates captured in baseline "+baseline.ID
		if frozen == nil {
			frozen = map[string]config.QuotaRate{}
		}
	}
	rows, truncated, rates, err := s.optimizationRows(ctx, s.current(r), team, from, to, frozen)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Usage or approved rates unavailable", err)
		return
	}
	pricer := optimizationPricer{rates: rates}
	window := totalsByModel(rows, pricer)
	var base map[string]*modelTotals
	if baseline != nil {
		base = totalsByModel(baseline.Body.Rows, optimizationPricer{rates: rates, legacy: baseline.Body.Version < store.OptimizationBodyVersion})
	}
	names := map[string]bool{}
	for m := range window {
		names[m] = true
	}
	for m := range base {
		names[m] = true
	}
	models := []optimizationModel{}
	recommendations := []optimizationRecommendation{}
	for m := range names {
		wt, bt := window[m], base[m]
		if wt == nil {
			wt = &modelTotals{}
		}
		row := optimizationModel{Model: m, WindowRequests: wt.requests, WindowInputPer: perRequestTokens(wt.input, wt.served), Reconciled: "not_reconciled: provider reports are organization-wide, not per model"}
		if rate, ok := rates[m]; ok {
			row.RateRevision = rate.Revision
		}
		switch {
		case baseline == nil:
			row.State = "no_baseline"
		case bt == nil || bt.served < optimizationMinSample || wt.served < optimizationMinSample:
			row.State = "insufficient_sample"
		case truncated || baseline.Body.Truncated:
			row.State = "truncated"
		case bt.unknown > 0 || wt.unknown > 0 || bt.inconsistent || wt.inconsistent:
			// Requests without a token count, or with unknown cache writes,
			// would lower the means and the cost per request without any
			// real saving.
			row.State = "incomplete"
		case bt.unpriced || wt.unpriced:
			row.State = "unpriced"
		case changed(bt.input, bt.served, wt.input, wt.served) || changed(bt.output, bt.served, wt.output, wt.served):
			row.State = "workload_changed"
		default:
			row.State = "comparable"
		}
		if bt != nil {
			row.BaselineRequests, row.BaselineInputPer = bt.requests, perRequestTokens(bt.input, bt.served)
		}
		if row.State == "comparable" {
			bc, wc := perRequest(&bt.cost, bt.requests), perRequest(&wt.cost, wt.requests)
			row.BaselineCostPer, row.WindowCostPer = &bc, &wc
		}
		models = append(models, row)
		if wt.ceilingOK && wt.served >= optimizationMinSample && wt.input >= optimizationPromptCacheInput*wt.served && wt.cached*10 < wt.input {
			// Only input not already read from or written to the cache can
			// still become a cache read, so the ceiling never overlaps the
			// measured effect.
			confidence := "low"
			if wt.served >= 4*optimizationMinSample {
				confidence = "medium"
			}
			recommendations = append(recommendations, optimizationRecommendation{Kind: "prompt_cache_underused", Model: m, Confidence: confidence, Sample: wt.served, CeilingUSD: optimizationUSD(&wt.ceiling), Basis: basis, Prerequisites: []string{"a stable prompt prefix long enough for the provider to cache", "provider prompt caching enabled for this model"}, Caveats: []string{"ceiling if every input token were a cache read, in each request's service tier and long-context tier; the realistic share depends on how much of each prompt repeats", "the cache writes that fill the cache cost more than plain input and are not subtracted", "no policy is changed by this recommendation"}})
		}
	}
	sort.Slice(models, func(i, j int) bool { return models[i].Model < models[j].Model })
	sort.Slice(recommendations, func(i, j int) bool { return recommendations[i].Model < recommendations[j].Model })
	out := map[string]any{
		"from": from, "to": to, "team": team, "basis": basis, "truncated": truncated,
		"effects": optimizationEffects(rows, pricer, basis), "models": models, "recommendations": recommendations,
		"applies_changes": false,
		"note":            "Estimates from approved rates, priced per request as request valuation prices it (the service tier the provider reported, the long-context tier above its threshold, cache reads and five-minute and one-hour cache writes at their own prices), not provider charges or guaranteed savings; each request counts in one effect class. Compare provider charges in financial reconciliation.",
	}
	if baseline != nil {
		version := baseline.Body.Version
		if version == 0 {
			version = 1
		}
		out["baseline"] = map[string]any{"id": baseline.ID, "name": baseline.Name, "from": baseline.From, "to": baseline.To, "fingerprint": baseline.Fingerprint, "truncated": baseline.Body.Truncated, "body_version": version}
	}
	adminJSONResponse(w, out)
}
