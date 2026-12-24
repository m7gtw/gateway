package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Savings and auto-router usage per key. Dollars use the current
// automatic price of each alias, read at report time, so every amount is an
// estimate; an alias without a price counts tokens and stays out of the sums.

type aliasRate struct {
	Input, Output float64 // USD per million tokens
	CacheRead     *float64
	Known         bool
}

func (s *Server) rateOf(c *config.Config, alias string, items map[string]resolvedPrice, input *int64) aliasRate {
	m, _ := c.ResolveModel(alias)
	if m == nil || len(m.Targets) == 0 {
		return aliasRate{}
	}
	item, ok := items[priceKey(m.Targets[0].Provider, m.Targets[0].Model)]
	if !ok || item.Status != "available" || item.Stale {
		return aliasRate{}
	}
	raw := item.textPriceEvidence()
	var snapshot store.RateSnapshot
	if catalogTextPrices(item.Source, raw, &snapshot) != "" {
		return aliasRate{}
	}
	if snapshot.LongContext != nil {
		// Aggregated token totals cannot identify each request's tier.
		if input == nil {
			return aliasRate{}
		}
		if snapshot.AboveLongContext(*input) {
			prices, reason := snapshot.TokenPricesForInput(*input)
			in, okIn := perMillion(prices.Input)
			out, okOut := perMillion(prices.Output)
			return aliasRate{Input: in, Output: out, Known: reason == "" && okIn && okOut}
		}
	}
	in, okIn := perMillion(item.InputPerMillion)
	out, okOut := perMillion(item.OutputPerMillion)
	if !okIn || !okOut {
		return aliasRate{}
	}
	cacheRead := cacheReadPerMillion(raw)
	if item.Source == "catalog_review" {
		// Only the approved text rates are reviewed.
		cacheRead = nil
	}
	return aliasRate{Input: in, Output: out, CacheRead: cacheRead, Known: true}
}

// reportPrices resolves today's prices for a report, through the catalog
// cache, as the pricing page does: the route price cache refreshes in the
// background and may not have arrived yet.
func (s *Server) reportPrices(ctx context.Context, c *config.Config) map[string]resolvedPrice {
	feeds := map[string]pricingFeed{}
	if c.Features["automatic_price_catalog"] {
		feeds = s.pricingFeeds(ctx, c)
	}
	return itemsFrom(resolvePrices(c, feeds, time.Now()))
}

// cacheReadPerMillion reads the published prompt-cache read price in the
// three catalog shapes: OpenRouter (input_cache_read, per token), the cost
// map (cache_read_input_token_cost, per token) and models.dev (cache_read, per
// million).
func cacheReadPerMillion(raw json.RawMessage) *float64 {
	var prices map[string]json.RawMessage
	if json.Unmarshal(raw, &prices) != nil {
		return nil
	}
	number := func(v json.RawMessage) (float64, bool) {
		var f float64
		if json.Unmarshal(v, &f) == nil {
			return f, f >= 0
		}
		var text string
		if json.Unmarshal(v, &text) == nil {
			f, err := strconv.ParseFloat(text, 64)
			return f, err == nil && f >= 0
		}
		return 0, false
	}
	for key, scale := range map[string]float64{"input_cache_read": 1e6, "cache_read_input_token_cost": 1e6, "cache_read": 1} {
		if f, ok := number(prices[key]); ok {
			v := f * scale
			return &v
		}
	}
	return nil
}

func cost(tokens int64, perMillion float64) float64 { return float64(tokens) * perMillion / 1e6 }

type savingsBucket struct {
	Requests     int64   `json:"requests"`
	Tokens       int64   `json:"tokens"`
	SavedUSD     float64 `json:"saved_usd"`
	UnpricedRows int64   `json:"unpriced_requests"`
}

type savingsDay struct {
	Day           string        `json:"day"`
	GatewayCache  savingsBucket `json:"gateway_cache"`
	PromptCaching savingsBucket `json:"prompt_caching"`
	AutoRouter    savingsBucket `json:"auto_router"`
}

type keySavings struct {
	KeyID         string        `json:"key_id"`
	From          time.Time     `json:"from"`
	To            time.Time     `json:"to"`
	TotalUSD      float64       `json:"total_saved_usd"`
	GatewayCache  savingsBucket `json:"gateway_cache"`
	PromptCaching savingsBucket `json:"prompt_caching"`
	AutoRouter    savingsBucket `json:"auto_router"`
	Days          []savingsDay  `json:"days"`
	Note          string        `json:"note"`
}

func addBucket(total, day *savingsBucket, requests, tokens int64, saved float64, priced bool) {
	for _, b := range []*savingsBucket{total, day} {
		b.Requests += requests
		b.Tokens += tokens
		if priced {
			b.SavedUSD += saved
		} else {
			b.UnpricedRows += requests
		}
	}
}

// buildSavings folds the per-day rows into the three drivers.
func (s *Server) buildSavings(c *config.Config, items map[string]resolvedPrice, keyID string, from, to time.Time, rows []store.SavingsRow) keySavings {
	out := keySavings{KeyID: keyID, From: from, To: to, Days: []savingsDay{}, Note: "Estimates at current model prices. Dollar totals cover groups with a published price and a determinable tier."}
	days := map[string]*savingsDay{}
	for _, r := range rows {
		key := r.Day.Format("2006-01-02")
		d := days[key]
		if d == nil {
			d = &savingsDay{Day: key}
			days[key] = d
		}
		rate := s.rateOf(c, r.Model, items, nil)
		if r.CacheKind != "" {
			saved := cost(r.AvoidedInputTokens, rate.Input) + cost(r.AvoidedOutputTokens, rate.Output)
			addBucket(&out.GatewayCache, &d.GatewayCache, r.Requests, r.AvoidedInputTokens+r.AvoidedOutputTokens, saved, rate.Known)
		}
		if r.CachedInputTokens > 0 {
			priced := rate.Known && rate.CacheRead != nil
			saved := 0.0
			if priced {
				saved = cost(r.CachedInputTokens, math.Max(rate.Input-*rate.CacheRead, 0))
			}
			addBucket(&out.PromptCaching, &d.PromptCaching, r.Requests, r.CachedInputTokens, saved, priced)
		}
		if r.AutoRoute != "" && r.CacheKind == "" {
			base := s.rateOf(c, r.Baseline, items, nil)
			priced := rate.Known && base.Known
			saved := 0.0
			if priced {
				actual := cost(r.InputTokens, rate.Input) + cost(r.OutputTokens, rate.Output)
				saved = cost(r.InputTokens, base.Input) + cost(r.OutputTokens, base.Output) - actual
			}
			addBucket(&out.AutoRouter, &d.AutoRouter, r.Requests, r.InputTokens+r.OutputTokens, saved, priced)
		}
	}
	for _, d := range days {
		out.Days = append(out.Days, *d)
	}
	sort.Slice(out.Days, func(i, j int) bool { return out.Days[i].Day < out.Days[j].Day })
	out.TotalUSD = out.GatewayCache.SavedUSD + out.PromptCaching.SavedUSD + out.AutoRouter.SavedUSD
	return out
}

// keyReport checks a savings report request: the same gates as the key
// detail, plus analytics:read, since the report carries spend.
func (s *Server) keyReport(w http.ResponseWriter, r *http.Request) (id, team string, from, to time.Time, ok bool) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.identityEnabled(w, r, "identity_details", false) {
		return "", "", time.Time{}, time.Time{}, false
	}
	c := s.current(r)
	if !c.Features["identity_inventory"] || !c.Features["identity_management"] || !c.Features["usage_analytics"] {
		problem(w, 404, "feature_disabled", "Key reports are disabled")
		return "", "", time.Time{}, time.Time{}, false
	}
	session, _ := s.readSession(r)
	permissions := effectiveConsolePermissions(session)
	if !permissions["keys:read"] || !permissions["analytics:read"] {
		problem(w, 403, "forbidden", "Key reports need keys:read and analytics:read")
		return "", "", time.Time{}, time.Time{}, false
	}
	id = r.PathValue("id")
	if !corekit.SafeIdentityID.MatchString(id) {
		problem(w, 400, "invalid_identity", "Invalid identity ID")
		return "", "", time.Time{}, time.Time{}, false
	}
	from, to, err := parseIdentityDetailRange(r)
	if err != nil {
		problem(w, 400, "invalid_range", "Use from and to together within 90 days")
		return "", "", time.Time{}, time.Time{}, false
	}
	scope := readerScope(session)
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	// A key outside the reader's teams reads as missing, as in the detail.
	snap, err := s.store.IdentityDetail(ctx, store.IdentityDetailRead{Kind: "keys", ID: id, TeamIDs: scope, From: from, To: to})
	if err != nil {
		if errors.Is(err, store.ErrIdentityNotFound) {
			problem(w, 404, "identity_not_found", "Identity not found")
		} else {
			s.fail(w, r, 503, "storage_unavailable", "Key report unavailable", err)
		}
		return "", "", time.Time{}, time.Time{}, false
	}
	// The rows of the report: every row of the key for a gateway-wide
	// reader; for a reader of the key's team, the team's rows of its
	// current organization; for an organization administrator whose
	// organization the team left, what the team recorded there.
	if scope != nil && snap.Team != nil {
		team = snap.Team.ID
		if snap.Team.Status == "left" {
			team = store.RecordedTeamFilter(session.OrganizationID, snap.Team.ID)
		}
	}
	return id, team, from, to, true
}

func (s *Server) keySavings(w http.ResponseWriter, r *http.Request) {
	id, team, from, to, ok := s.keyReport(w, r)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	rows, err := s.store.KeySavings(ctx, id, team, from, to)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Key report unavailable", err)
		return
	}
	prices, cancelPrices := s.adminStoreContext(r.Context(), 6*time.Second)
	defer cancelPrices()
	c := s.current(r)
	corekit.WriteJSON(w, 200, s.buildSavings(c, s.reportPrices(prices, c), id, from, to, rows))
}

func (s *Server) keyAutoRouteUsage(w http.ResponseWriter, r *http.Request) {
	id, team, from, to, ok := s.keyReport(w, r)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	turns, truncated, err := s.store.KeyRoutedTurns(ctx, id, team, from, to)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Key report unavailable", err)
		return
	}
	prices, cancelPrices := s.adminStoreContext(r.Context(), 6*time.Second)
	defer cancelPrices()
	c := s.current(r)
	corekit.WriteJSON(w, 200, map[string]any{"key_id": id, "from": from, "to": to, "truncated": truncated, "routers": s.buildRouterUsage(c, s.reportPrices(prices, c), turns), "note": "Baseline is the most expensive model the key could use for each turn, at today's automatic price. Cache buckets count only turns whose provider reported prompt-cache counters."})
}

// --- auto-router usage ---

type cacheBucket struct {
	Turns   int64   `json:"turns"`
	Hits    int64   `json:"hits"`
	HitRate float64 `json:"hit_rate"`
}

type routedTarget struct {
	Model string `json:"model"`
	Turns int64  `json:"turns"`
}

type routerUsage struct {
	AutoRoute       string         `json:"auto_route"`
	Turns           int64          `json:"turns"`
	Sessions        int64          `json:"sessions"`
	AvgTurns        float64        `json:"avg_turns_per_session"`
	AvgSessionSecs  float64        `json:"avg_session_seconds"`
	AvgTokens       float64        `json:"avg_tokens_per_session"`
	ActualUSD       float64        `json:"actual_usd"`
	BaselineUSD     float64        `json:"baseline_usd"`
	SavedUSD        float64        `json:"saved_usd"`
	SavedPerSession float64        `json:"saved_usd_per_session"`
	PricedTurns     int64          `json:"priced_turns"`
	Targets         []routedTarget `json:"targets"`
	CacheTurns      int64          `json:"cache_measured_turns"`
	CacheHitRate    float64        `json:"cache_hit_rate"`
	SameModel       cacheBucket    `json:"same_model"`
	FirstVisit      cacheBucket    `json:"first_visit"`
	ReturnVisit     cacheBucket    `json:"return_to_model"`
}

// buildRouterUsage groups turns by routed alias and by session. A turn
// without a session ID is a session of its own. The cache buckets: same model as the previous turn of the session, a model the
// session has not used yet (its first turn included), or a return to one it
// used earlier. Only turns whose provider reported cache counters are
// measured.
func (s *Server) buildRouterUsage(c *config.Config, items map[string]resolvedPrice, turns []store.RoutedTurn) []routerUsage {
	type session struct {
		first, last time.Time
		tokens      int64
		models      map[string]bool
		previous    string
	}
	byRoute := map[string]*routerUsage{}
	sessions := map[string]map[string]*session{}
	targets := map[string]map[string]int64{}
	order := []string{}
	for i, t := range turns {
		u := byRoute[t.AutoRoute]
		if u == nil {
			u = &routerUsage{AutoRoute: t.AutoRoute, Targets: []routedTarget{}}
			byRoute[t.AutoRoute], sessions[t.AutoRoute], targets[t.AutoRoute] = u, map[string]*session{}, map[string]int64{}
			order = append(order, t.AutoRoute)
		}
		u.Turns++
		targets[t.AutoRoute][t.Model]++
		id := t.SessionID
		if id == "" {
			id = "\x00" + strconv.Itoa(i)
		}
		sess := sessions[t.AutoRoute][id]
		bucket := &u.FirstVisit
		if sess == nil {
			sess = &session{first: t.At, models: map[string]bool{}}
			sessions[t.AutoRoute][id] = sess
		} else if sess.previous == t.Model {
			bucket = &u.SameModel
		} else if sess.models[t.Model] {
			bucket = &u.ReturnVisit
		}
		sess.last, sess.previous, sess.models[t.Model] = t.At, t.Model, true
		sess.tokens += t.InputTokens + t.OutputTokens
		if t.CachedInputTokens != nil {
			bucket.Turns++
			u.CacheTurns++
			if *t.CachedInputTokens > 0 {
				bucket.Hits++
				u.CacheHitRate++
			}
		}
		var input *int64
		if t.InputTokens > 0 {
			// The query also returns zero for an unreported input count.
			input = &t.InputTokens
		}
		rate, base := s.rateOf(c, t.Model, items, input), s.rateOf(c, t.Baseline, items, input)
		if rate.Known && base.Known {
			actual := cost(t.InputTokens, rate.Input) + cost(t.OutputTokens, rate.Output)
			baseline := cost(t.InputTokens, base.Input) + cost(t.OutputTokens, base.Output)
			u.PricedTurns++
			u.ActualUSD += actual
			u.BaselineUSD += baseline
		}
	}
	out := []routerUsage{}
	for _, name := range order {
		u := byRoute[name]
		u.Sessions = int64(len(sessions[name]))
		var secs float64
		var tokens int64
		for _, sess := range sessions[name] {
			secs += sess.last.Sub(sess.first).Seconds()
			tokens += sess.tokens
		}
		u.AvgTurns = float64(u.Turns) / float64(u.Sessions)
		u.AvgSessionSecs = secs / float64(u.Sessions)
		u.AvgTokens = float64(tokens) / float64(u.Sessions)
		u.SavedUSD = u.BaselineUSD - u.ActualUSD
		u.SavedPerSession = u.SavedUSD / float64(u.Sessions)
		if u.CacheTurns > 0 {
			u.CacheHitRate /= float64(u.CacheTurns)
		}
		for _, b := range []*cacheBucket{&u.SameModel, &u.FirstVisit, &u.ReturnVisit} {
			if b.Turns > 0 {
				b.HitRate = float64(b.Hits) / float64(b.Turns)
			}
		}
		for model, n := range targets[name] {
			u.Targets = append(u.Targets, routedTarget{Model: model, Turns: n})
		}
		sort.Slice(u.Targets, func(i, j int) bool {
			return u.Targets[i].Turns > u.Targets[j].Turns || u.Targets[i].Turns == u.Targets[j].Turns && u.Targets[i].Model < u.Targets[j].Model
		})
		out = append(out, *u)
	}
	return out
}

// gatewaySavings is the cost optimization panel: what the
// gateway cache, provider prompt caching and the auto-router saved across
// every key the reader may see, by day, with the keys that saved most.
func (s *Server) gatewaySavings(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	session, _ := s.readSession(r)
	team, ok := scopedTeam(w, session, r.URL.Query().Get("team"))
	if !ok {
		return
	}
	c := s.current(r)
	if !c.Features["usage_analytics"] || !c.Features["cost_optimization"] {
		problem(w, 404, "feature_disabled", "The cost optimization panel is disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Analytics storage unavailable", errNoStorage)
		return
	}
	// The range parser accepts only from and to; team was read above.
	window := r.Clone(r.Context())
	q := window.URL.Query()
	q.Del("team")
	window.URL.RawQuery = q.Encode()
	from, to, err := parseIdentityDetailRange(window)
	if err != nil {
		problem(w, 400, "invalid_range", "Use from and to together within 90 days")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	report, err := s.store.GatewaySavings(ctx, team, from, to)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Savings unavailable", err)
		return
	}
	prices, cancelPrices := s.adminStoreContext(r.Context(), 6*time.Second)
	defer cancelPrices()
	items := s.reportPrices(prices, c)
	total := s.buildSavings(c, items, "", from, to, report.Days)
	byKey := map[string][]store.SavingsRow{}
	for _, row := range report.Keys {
		byKey[row.KeyID] = append(byKey[row.KeyID], row)
	}
	keys := make([]keySavings, 0, len(byKey))
	for id, list := range byKey {
		k := s.buildSavings(c, items, id, from, to, list)
		k.Days, k.Note = nil, ""
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].TotalUSD != keys[j].TotalUSD {
			return keys[i].TotalUSD > keys[j].TotalUSD
		}
		return keys[i].KeyID < keys[j].KeyID
	})
	if len(keys) > 10 {
		keys = keys[:10]
	}
	// truncated says a storage bound cut rows, so the figures are a lower
	// bound; a partial report is never presented as complete.
	corekit.WriteJSON(w, 200, map[string]any{"total": total, "keys": keys, "team": team, "truncated": report.Truncated})
}
