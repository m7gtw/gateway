package gateway

import (
	"github.com/m7gtw/gateway/internal/corekit"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// The prompt-caching view: how much of each
// alias's, model's, key's or team's prompt the provider served from its
// cache, over the requests whose measurement split the valuation proved.
// Low and regressing groups are flagged; uncached
// tokens and the savings they could have had are priced per model, never
// with a rate blended across models. Behind cost_optimization, like the
// savings panel; scoped like the usage query it reads.

type promptCacheDay struct {
	Day       string   `json:"day"`
	Prompt    int64    `json:"prompt_tokens"`
	CacheRead int64    `json:"cache_read_tokens"`
	HitRate   *float64 `json:"hit_rate"`
}

type promptCacheGroup struct {
	Group           string           `json:"group"`
	Prompt          int64            `json:"prompt_tokens"`
	CacheRead       int64            `json:"cache_read_tokens"`
	CacheWrite      int64            `json:"cache_write_tokens"`
	Uncached        int64            `json:"uncached_prompt_tokens"`
	Measured        int64            `json:"measured_requests"`
	Requests        int64            `json:"requests"`
	HitRate         *float64         `json:"hit_rate"`
	DeltaPoints     *float64         `json:"delta_points"`
	Low             bool             `json:"low"`
	Regression      bool             `json:"regression"`
	New             bool             `json:"new"`
	Flagged         bool             `json:"flagged"`
	MissedUSD       *float64         `json:"missed_savings_usd"`
	MissedUnpriced  int64            `json:"missed_unpriced_tokens"`
	ActiveDays      int              `json:"active_days"`
	Days            []promptCacheDay `json:"days"`
	firstDay, lastD string
}

type promptCacheRules struct {
	Low, Regression float64 // ratios: 0.2 is 20% and 20 points
	MinPrompt       int64
}

// promptCacheCell is one (group, model, day) row of the usage query.
type promptCacheCell struct {
	group, model, day                       string
	prompt, read, write, measured, requests int64
}

// promptCachePrice is a model's input and cache-read price, USD per million.
type promptCachePrice struct {
	input, cacheRead float64
	known            bool
}

func buildPromptCacheView(cells []promptCacheCell, days []string, rules promptCacheRules, price func(model string) promptCachePrice) []*promptCacheGroup {
	groups := map[string]*promptCacheGroup{}
	perDay := map[string]map[string]*promptCacheDay{}
	for _, c := range cells {
		g := groups[c.group]
		if g == nil {
			g = &promptCacheGroup{Group: c.group}
			groups[c.group], perDay[c.group] = g, map[string]*promptCacheDay{}
		}
		g.Requests += c.requests
		if c.measured == 0 || c.prompt <= 0 {
			continue
		}
		g.Prompt, g.CacheRead, g.CacheWrite, g.Measured = g.Prompt+c.prompt, g.CacheRead+c.read, g.CacheWrite+c.write, g.Measured+c.measured
		uncached := c.prompt - c.read - c.write
		if uncached < 0 {
			uncached = 0
		}
		g.Uncached += uncached
		// Missed savings: an upper bound, the uncached tokens at this
		// model's own input price less its cache-read price.
		if p := price(c.model); p.known && p.input > p.cacheRead {
			v := float64(uncached) * (p.input - p.cacheRead) / 1e6
			if g.MissedUSD == nil {
				g.MissedUSD = new(float64)
			}
			*g.MissedUSD += v
		} else if uncached > 0 {
			g.MissedUnpriced += uncached
		}
		d := perDay[c.group][c.day]
		if d == nil {
			d = &promptCacheDay{Day: c.day}
			perDay[c.group][c.day] = d
		}
		d.Prompt, d.CacheRead = d.Prompt+c.prompt, d.CacheRead+c.read
	}
	latest := map[string]bool{}
	for i := len(days) - 3; i < len(days); i++ {
		if i >= 0 {
			latest[days[i]] = true
		}
	}
	out := []*promptCacheGroup{}
	for name, g := range groups {
		for _, day := range days {
			if d := perDay[name][day]; d != nil {
				d.HitRate = cacheRatio(d.CacheRead, d.Prompt)
				g.Days = append(g.Days, *d)
			}
		}
		g.ActiveDays = len(g.Days)
		if g.ActiveDays > 0 {
			g.firstDay, g.lastD = g.Days[0].Day, g.Days[len(g.Days)-1].Day
		}
		g.HitRate = cacheRatio(g.CacheRead, g.Prompt)
		g.New = len(days) >= 6 && g.ActiveDays > 0 && g.ActiveDays <= 3 && latest[g.firstDay]
		if !g.New && len(days) >= 4 {
			cut := days[len(days)/2]
			var ep, er, rp, rr int64
			for _, d := range g.Days {
				if d.Day < cut {
					ep, er = ep+d.Prompt, er+d.CacheRead
				} else {
					rp, rr = rp+d.Prompt, rr+d.CacheRead
				}
			}
			// Both halves need volume: a model idle in one half has no
			// trend to compare.
			if ep >= rules.MinPrompt && rp >= rules.MinPrompt {
				v := math.Round((float64(rr)/float64(rp)-float64(er)/float64(ep))*1e4) / 1e4
				g.DeltaPoints = &v
				g.Regression = -v >= rules.Regression
			}
		}
		g.Low = g.HitRate != nil && g.Prompt >= rules.MinPrompt && *g.HitRate < rules.Low
		g.Flagged = g.Low || g.Regression
		if g.MissedUSD != nil {
			v := math.Round(*g.MissedUSD*1e6) / 1e6
			g.MissedUSD = &v
		}
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Flagged != b.Flagged {
			return a.Flagged
		}
		return a.Uncached > b.Uncached || a.Uncached == b.Uncached && a.Group < b.Group
	})
	return out
}

func cacheRatio(n, d int64) *float64 {
	if d <= 0 {
		return nil
	}
	v := math.Round(float64(n)/float64(d)*1e4) / 1e4
	return &v
}

var promptCacheDimensions = map[string]bool{"model": true, "requested_model": true, "key_id": true, "team": true}

func (s *Server) promptCacheView(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	c := s.current(r)
	if !c.Features["usage_analytics"] || !c.Features["cost_optimization"] {
		problem(w, 404, "feature_disabled", "The cost optimization panel is disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Analytics storage unavailable", errNoStorage)
		return
	}
	q := r.URL.Query()
	dim := q.Get("group_by")
	if dim == "" {
		dim = "model"
	}
	if !promptCacheDimensions[dim] {
		problem(w, 400, "invalid_group_by", "group_by is model, requested_model, key_id or team")
		return
	}
	rules := promptCacheRules{Low: 0.2, Regression: 0.2, MinPrompt: 10000}
	for name, dst := range map[string]*float64{"low_hit_rate": &rules.Low, "regression_points": &rules.Regression} {
		if v := q.Get(name); v != "" {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil || math.IsNaN(f) || f <= 0 || f > 1 {
				problem(w, 400, "invalid_"+name, name+" is a ratio above 0 and at most 1 (0.2 is 20%)")
				return
			}
			*dst = f
		}
	}
	if v := q.Get("min_prompt_tokens"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 || n > 1e12 {
			problem(w, 400, "invalid_min_prompt_tokens", "min_prompt_tokens is a whole number from 0 to 1e12")
			return
		}
		rules.MinPrompt = n
	}
	// The same query, scope and permissions as GET /api/v1/admin/analytics/query.
	uq := url.Values{"bucket": {"day"}, "metrics": {"prompt_tokens,cache_read_tokens,cache_write_tokens,prompt_token_reports,calls"}, "limit": {"500"}}
	group := dim
	if dim != "model" {
		group = dim + ",model"
	}
	uq.Set("group_by", group)
	for _, k := range []string{"from", "to", "timezone", "team"} {
		if v := q.Get(k); v != "" {
			uq.Set(k, v)
		}
	}
	inner := r.Clone(r.Context())
	inner.URL.RawQuery = uq.Encode()
	session, _ := s.readSession(r)
	req, ok := parseUsageQuery(w, inner, c, session)
	if !ok {
		return
	}
	res, err := s.store.UsageQuery(r.Context(), req.query)
	if !s.usageQueryAnswered(w, r, err) {
		return
	}
	col := map[string]int{}
	for i, name := range res.Columns {
		col[name] = i
	}
	text := func(row []any, name string) string {
		if i, ok := col[name]; ok && row[i] != nil {
			if s, ok := row[i].(string); ok {
				return s
			}
		}
		return ""
	}
	num := func(row []any, name string) int64 {
		if i, ok := col[name]; ok {
			if n, ok := row[i].(int64); ok {
				return n
			}
		}
		return 0
	}
	cells := []promptCacheCell{}
	daySet := map[string]bool{}
	for _, row := range res.Rows {
		day := text(row, "bucket")
		if len(day) >= 10 {
			day = day[:10]
		}
		daySet[day] = true
		cells = append(cells, promptCacheCell{group: text(row, dim), model: text(row, "model"), day: day, prompt: num(row, "prompt_tokens"), read: num(row, "cache_read_tokens"), write: num(row, "cache_write_tokens"), measured: num(row, "prompt_token_reports"), requests: num(row, "calls")})
	}
	days := make([]string, 0, len(daySet))
	for d := range daySet {
		days = append(days, d)
	}
	sort.Strings(days)
	items := s.reportPrices(r.Context(), c)
	cache := map[string]promptCachePrice{}
	price := func(model string) promptCachePrice {
		if p, ok := cache[model]; ok {
			return p
		}
		rate := s.rateOf(c, model, items, nil)
		p := promptCachePrice{input: rate.Input, known: rate.Known && rate.CacheRead != nil}
		if p.known {
			p.cacheRead = *rate.CacheRead
		}
		cache[model] = p
		return p
	}
	groups := buildPromptCacheView(cells, days, rules, price)
	var prompt, read, write, uncached, measured, requests, unpriced int64
	var missed *float64
	flagged, regressions := 0, 0
	for _, g := range groups {
		prompt, read, write, uncached, measured, requests, unpriced = prompt+g.Prompt, read+g.CacheRead, write+g.CacheWrite, uncached+g.Uncached, measured+g.Measured, requests+g.Requests, unpriced+g.MissedUnpriced
		if g.MissedUSD != nil {
			if missed == nil {
				missed = new(float64)
			}
			*missed += *g.MissedUSD
		}
		if g.Flagged {
			flagged++
		}
		if g.Regression {
			regressions++
		}
	}
	if missed != nil {
		v := math.Round(*missed*1e6) / 1e6
		missed = &v
	}
	corekit.WriteJSON(w, 200, map[string]any{
		"group_by": dim, "query": req.Echo, "truncated": res.Truncated,
		"rules": map[string]any{"low_hit_rate": rules.Low, "regression_points": rules.Regression, "min_prompt_tokens": rules.MinPrompt},
		"summary": map[string]any{"prompt_tokens": prompt, "cache_read_tokens": read, "cache_write_tokens": write, "uncached_prompt_tokens": uncached,
			"hit_rate": cacheRatio(read, prompt), "measured_requests": measured, "requests": requests, "groups": len(groups), "flagged": flagged, "regressions": regressions,
			"missed_savings_usd": missed, "missed_unpriced_tokens": unpriced},
		"groups": groups,
		"note": strings.Join([]string{
			"hit_rate is cache reads over the whole prompt (cache included) of the requests whose measurement split the valuation proved; the others are counted in requests, not in the rates.",
			"missed_savings_usd is an upper bound: uncached tokens at each model's input price less its cache-read price; models without both prices are in missed_unpriced_tokens, never priced at zero.",
		}, " "),
	})
}
