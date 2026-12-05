package evals

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Experiment comparison and score analytics: several runs side by side against a
// baseline, and the distribution and trend of one score.

// scoreTally counts, for one score name, how a run moved against a baseline.
// Numeric and boolean scores compare by value (higher is better); labels
// only change. Missing counts baseline scores the run lacks (a failed item or
// judge), so a run cannot look unchanged by producing no scores.
type scoreTally struct {
	Improved  int `json:"improved"`
	Regressed int `json:"regressed"`
	Unchanged int `json:"unchanged"`
	Changed   int `json:"changed"`
	Missing   int `json:"missing,omitempty"`
}

// scoreDelta compares one score with its baseline: the numeric delta when
// both have values, and whether a label changed.
func scoreDelta(now, before store.EvalScore) (*float64, bool) {
	if now.Value != nil && before.Value != nil {
		d := *now.Value - *before.Value
		return &d, false
	}
	return nil, now.StringVal != before.StringVal
}

func (t *scoreTally) add(delta *float64, changed bool) {
	switch {
	case delta != nil && *delta > 1e-9:
		t.Improved++
	case delta != nil && *delta < -1e-9:
		t.Regressed++
	case changed:
		t.Changed++
	default:
		t.Unchanged++
	}
}

func scoresByItem(items []store.EvalRunItem) map[string]map[string]store.EvalScore {
	out := map[string]map[string]store.EvalScore{}
	for _, it := range items {
		out[it.ItemID] = map[string]store.EvalScore{}
		for _, sc := range it.Scores {
			out[it.ItemID][sc.Name] = sc
		}
	}
	return out
}

type runScoreAggregate struct {
	DataType     string           `json:"data_type"`
	Count        int              `json:"count"`
	Avg          *float64         `json:"avg,omitempty"`
	Distribution map[string]int64 `json:"distribution,omitempty"`
	// Passed and Assessed count the ok results assessed pass, and pass or
	// fail: the evaluator's pass rate in the score matrix.
	Passed   int `json:"passed,omitempty"`
	Assessed int `json:"assessed,omitempty"`
}

type comparedRun struct {
	store.EvalRun
	Completed int                          `json:"completed"`
	Pending   int                          `json:"pending"`
	P50       *int64                       `json:"p50_latency_ms,omitempty"`
	P95       *int64                       `json:"p95_latency_ms,omitempty"`
	Scores    map[string]runScoreAggregate `json:"scores"`
	VsBase    map[string]*scoreTally       `json:"vs_baseline,omitempty"`
	// AvgDelta is, per score with an average in both runs, this run's
	// average minus the baseline's, both over all of the run's items (not
	// the filtered page). Absent on the baseline.
	AvgDelta map[string]float64 `json:"avg_delta,omitempty"`
}

type comparedCell struct {
	Status    string `json:"status"`
	Output    string `json:"output,omitempty"`
	Error     string `json:"error,omitempty"`
	LatencyMS int64  `json:"latency_ms"`
	RequestID string `json:"request_id,omitempty"`
	// TraceID and SpanID are the item's trace and request span in a
	// traced run.
	TraceID string `json:"trace_id,omitempty"`
	SpanID  string `json:"span_id,omitempty"`
	// The item's model call usage, and the ledger cost of that call and its
	// judge calls under the run detail's rule.
	InputTokens  int64                      `json:"input_tokens"`
	OutputTokens int64                      `json:"output_tokens"`
	Cost         *store.LedgerCost          `json:"cost,omitempty"`
	TaskCost     *store.LedgerCost          `json:"task_cost,omitempty"`
	JudgeCost    *store.LedgerCost          `json:"judge_cost,omitempty"`
	Scores       map[string]store.EvalScore `json:"scores"`
	Delta        map[string]*float64        `json:"delta,omitempty"`
}

type comparedItem struct {
	ItemID      string                  `json:"item_id"`
	Input       json.RawMessage         `json:"input"`
	Expected    json.RawMessage         `json:"expected_output,omitempty"`
	ItemDiffers bool                    `json:"item_differs"`
	Regressed   bool                    `json:"regressed"`
	Changed     bool                    `json:"changed"`
	Runs        map[string]comparedCell `json:"runs"`
}

// percentile of sorted latencies, nearest rank.
func percentile(sorted []int64, p float64) *int64 {
	if len(sorted) == 0 {
		return nil
	}
	i := int(p*float64(len(sorted))+0.999999) - 1
	if i < 0 {
		i = 0
	}
	if i >= len(sorted) {
		i = len(sorted) - 1
	}
	v := sorted[i]
	return &v
}

func aggregateRun(run store.EvalRun, items []store.EvalRunItem) comparedRun {
	out := comparedRun{EvalRun: run, Scores: map[string]runScoreAggregate{}}
	latencies := []int64{}
	sums := map[string]float64{}
	numeric := map[string]int{}
	for _, it := range items {
		switch it.Status {
		case "completed":
			out.Completed++
			latencies = append(latencies, it.LatencyMS)
		case "pending":
			out.Pending++
		}
		for _, sc := range it.Scores {
			if sc.DataType == "correction" {
				continue
			}
			a := out.Scores[sc.Name]
			a.DataType = sc.DataType
			a.Count++
			if sc.Value != nil {
				sums[sc.Name] += *sc.Value
				numeric[sc.Name]++
			} else if sc.StringVal != "" {
				if a.Distribution == nil {
					a.Distribution = map[string]int64{}
				}
				a.Distribution[sc.StringVal]++
			}
			if sc.Status == "ok" && (sc.Assessment == "pass" || sc.Assessment == "fail") {
				a.Assessed++
				if sc.Assessment == "pass" {
					a.Passed++
				}
			}
			out.Scores[sc.Name] = a
		}
	}
	for name, n := range numeric {
		a := out.Scores[name]
		avg := sums[name] / float64(n)
		a.Avg = &avg
		out.Scores[name] = a
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	out.P50, out.P95 = percentile(latencies, 0.5), percentile(latencies, 0.95)
	return out
}

const maxComparedRuns = 5

// compareExperiments puts 2-5 runs of one dataset side by side. The first
// run (or ?baseline=) is the baseline; items are paginated after the
// regression/change filter, so a filtered page is never silently short.
func (s *module) compareExperiments(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	ids := []string{}
	for _, id := range strings.Split(q.Get("runs"), ",") {
		if id = strings.TrimSpace(id); id != "" && !corekit.ContainsString(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) < 2 || len(ids) > maxComparedRuns {
		s.Problem(w, 400, "invalid_request", "runs takes 2-5 distinct run IDs separated by commas")
		return
	}
	baseline := q.Get("baseline")
	if baseline == "" {
		baseline = ids[0]
	}
	if !corekit.ContainsString(ids, baseline) {
		s.Problem(w, 400, "invalid_request", "baseline must be one of the compared runs")
		return
	}
	filter := q.Get("filter")
	if filter == "" {
		filter = "all"
	}
	if filter != "all" && filter != "regressed" && filter != "changed" {
		s.Problem(w, 400, "invalid_request", "filter must be all, regressed or changed")
		return
	}
	byScore, err := parseCompareScoreFilter(q)
	if err != nil {
		s.Problem(w, 400, "invalid_request", err.Error())
		return
	}
	limit, offset := 100, 0
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 500 {
			s.Problem(w, 400, "invalid_request", "limit must be 1-500")
			return
		}
		limit = n
	}
	if raw := q.Get("offset"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			s.Problem(w, 400, "invalid_request", "offset must be zero or more")
			return
		}
		offset = n
	}
	runs := make([]store.EvalRun, len(ids))
	items := make([][]store.EvalRunItem, len(ids))
	for i, id := range ids {
		run, err := s.Store().GetRun(r.Context(), id, scope.All, scope.Teams)
		if err != nil {
			// A run outside the session is "not found", like any other run.
			s.EvalProblem(w, r, err)
			return
		}
		if i > 0 && run.DatasetID != runs[0].DatasetID {
			s.Problem(w, 400, "invalid_request", "runs must use the same dataset")
			return
		}
		runs[i] = run
		if items[i], err = s.Store().RunItems(r.Context(), run.ID); err != nil {
			s.EvalProblem(w, r, err)
			return
		}
		s.hideRunItemJudgeFields(r, session, items[i])
	}
	if byScore != nil && byScore.run != "" && !corekit.ContainsString(ids, byScore.run) {
		s.Problem(w, 400, "invalid_request", "score_run must be one of the compared runs")
		return
	}
	// Cost follows the run detail: usage_valuation and analytics:read, and a
	// failed ledger read drops the cost, not the comparison.
	var runCosts map[string]store.LedgerCost
	var itemCosts map[string]map[string]store.LedgerCost
	if s.EvalCostVisibleTo(r, session) {
		var cerr error
		if runCosts, itemCosts, cerr = s.Store().EvalLedgerCosts(r.Context(), ids); cerr != nil {
			s.Log().Warn("eval_run_cost_unavailable", "error", cerr)
			runCosts, itemCosts = nil, nil
		} else {
			// The task and judge parts.
			ptrs, byRun := make([]*store.EvalRun, len(runs)), map[string][]store.EvalRunItem{}
			for i := range runs {
				ptrs[i] = &runs[i]
				byRun[runs[i].ID] = items[i]
			}
			s.attachCostSplit(r, ptrs, byRun)
		}
	}
	baseIndex := 0
	for i, run := range runs {
		if run.ID == baseline {
			baseIndex = i
		}
	}
	baseScores := scoresByItem(items[baseIndex])
	baseStatus := map[string]string{}
	for _, it := range items[baseIndex] {
		baseStatus[it.ItemID] = it.Status
	}
	summaries := make([]comparedRun, len(runs))
	rows := map[string]*comparedItem{}
	order := []string{}
	for i, run := range runs {
		summaries[i] = aggregateRun(run, items[i])
		if c, ok := runCosts[run.ID]; ok {
			summaries[i].Cost = &c
		}
		if i != baseIndex {
			summaries[i].VsBase = map[string]*scoreTally{}
		}
		for _, it := range items[i] {
			row := rows[it.ItemID]
			if row == nil {
				row = &comparedItem{ItemID: it.ItemID, Input: it.Input, Expected: it.Expected, Runs: map[string]comparedCell{}}
				rows[it.ItemID] = row
				order = append(order, it.ItemID)
			} else if !bytes.Equal(row.Input, it.Input) || !bytes.Equal(row.Expected, it.Expected) {
				// The runs read different versions of this item.
				row.ItemDiffers = true
			}
			cell := comparedCell{Status: it.Status, Output: it.Output, Error: it.Error, LatencyMS: it.LatencyMS, RequestID: it.RequestID, TraceID: it.TraceID, SpanID: it.SpanID, InputTokens: it.InputTokens, OutputTokens: it.OutputTokens, Scores: map[string]store.EvalScore{}}
			if c, ok := itemCosts[run.ID][it.ItemID]; ok {
				cell.Cost = &c
				cell.TaskCost, cell.JudgeCost = it.TaskCost, it.JudgeCost
			}
			for _, sc := range it.Scores {
				cell.Scores[sc.Name] = sc
			}
			if i != baseIndex {
				if bs, ok := baseStatus[it.ItemID]; ok && bs != it.Status {
					row.Changed = true
					// A baseline answer that now fails is a regression.
					if bs == "completed" && it.Status == "failed" {
						row.Regressed = true
					}
				}
				cell.Delta = map[string]*float64{}
				tally := func(name string) *scoreTally {
					t := summaries[i].VsBase[name]
					if t == nil {
						t = &scoreTally{}
						summaries[i].VsBase[name] = t
					}
					return t
				}
				for name, base := range baseScores[it.ItemID] {
					if _, ok := cell.Scores[name]; !ok && base.DataType != "correction" {
						tally(name).Missing++
						row.Changed = true
					}
				}
				for name, sc := range cell.Scores {
					old, ok := baseScores[it.ItemID][name]
					// A reviewer's correction is not a score that moves.
					if !ok || sc.DataType == "correction" {
						continue
					}
					delta, changed := scoreDelta(sc, old)
					tally(name).add(delta, changed)
					if delta != nil {
						cell.Delta[name] = delta
						if *delta < -1e-9 {
							row.Regressed = true
						}
						if *delta > 1e-9 || *delta < -1e-9 {
							row.Changed = true
						}
					}
					if changed {
						row.Changed = true
					}
				}
			}
			row.Runs[run.ID] = cell
		}
	}
	// Each run's average against the baseline's, over all items.
	base := summaries[baseIndex]
	for i := range summaries {
		if i == baseIndex {
			continue
		}
		for name, a := range summaries[i].Scores {
			if b, ok := base.Scores[name]; ok && a.Avg != nil && b.Avg != nil {
				if summaries[i].AvgDelta == nil {
					summaries[i].AvgDelta = map[string]float64{}
				}
				summaries[i].AvgDelta[name] = *a.Avg - *b.Avg
			}
		}
	}
	sort.Strings(order)
	// Runs are comparable item by item only when they read the same items:
	// run instants always differ, so the items themselves are compared.
	sameItems := true
	filtered := []comparedItem{}
	for _, id := range order {
		row := rows[id]
		if row.ItemDiffers || len(row.Runs) != len(runs) {
			sameItems = false
		}
		if filter == "regressed" && !row.Regressed || filter == "changed" && !row.Changed {
			continue
		}
		if byScore != nil && !byScore.matchRow(row) {
			continue
		}
		filtered = append(filtered, *row)
	}
	page := []comparedItem{}
	if offset < len(filtered) {
		page = filtered[offset:min(offset+limit, len(filtered))]
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{
		"baseline": baseline, "runs": summaries, "same_items": sameItems,
		"filter": filter, "score_filter": byScore.view(), "total_items": len(filtered), "offset": offset, "limit": limit, "items": page,
		"charts": buildComparisonCharts(runs, items),
	})
}

// compareScoreFilter keeps the compared items whose score passes a
// condition: score=<name>, score_op (eq, ne, gt, gte, lt, lte)
// and score_value, in one run (score_run) or in any compared run. Numbers
// and booleans (true/false, stored as 1/0) take every operator; labels and
// text only eq and ne. An item without that score in a run does not match
// there, for ne too. Corrections are reviewers' answers, not scores, and
// never match.
type compareScoreFilter struct {
	name, op, raw, run string
	number             *float64
}

var compareScoreOps = []string{"eq", "ne", "gt", "gte", "lt", "lte"}

func parseCompareScoreFilter(q url.Values) (*compareScoreFilter, error) {
	name := strings.TrimSpace(q.Get("score"))
	op, value, run := q.Get("score_op"), q.Get("score_value"), strings.TrimSpace(q.Get("score_run"))
	if name == "" {
		if op != "" || value != "" || run != "" {
			return nil, errors.New("score_op, score_value and score_run need score")
		}
		return nil, nil
	}
	if !corekit.ValidName(name, 80) {
		return nil, errors.New("score must be a score name of at most 80 characters")
	}
	if op == "" {
		op = "eq"
	}
	if !corekit.ContainsString(compareScoreOps, op) {
		return nil, errors.New("score_op must be one of " + strings.Join(compareScoreOps, ", "))
	}
	if value == "" || len(value) > 200 {
		return nil, errors.New("score_value is required, at most 200 characters")
	}
	f := &compareScoreFilter{name: name, op: op, raw: value, run: run}
	switch strings.ToLower(value) {
	case "true":
		one := 1.0
		f.number = &one
	case "false":
		zero := 0.0
		f.number = &zero
	default:
		if n, err := strconv.ParseFloat(value, 64); err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
			f.number = &n
		}
	}
	if f.number == nil && op != "eq" && op != "ne" {
		return nil, errors.New("score_op " + op + " needs a number or true/false in score_value")
	}
	return f, nil
}

func (f *compareScoreFilter) match(sc store.EvalScore) bool {
	if sc.DataType == "correction" {
		return false
	}
	if sc.Value != nil {
		if f.number == nil {
			return false
		}
		d := *sc.Value - *f.number
		switch f.op {
		case "eq":
			return math.Abs(d) < 1e-9
		case "ne":
			return math.Abs(d) >= 1e-9
		case "gt":
			return d > 1e-9
		case "gte":
			return d > -1e-9
		case "lt":
			return d < -1e-9
		default:
			return d < 1e-9
		}
	}
	switch f.op {
	case "eq":
		return sc.StringVal == f.raw
	case "ne":
		return sc.StringVal != f.raw
	}
	return false
}

func (f *compareScoreFilter) matchRow(row *comparedItem) bool {
	for runID, cell := range row.Runs {
		if f.run != "" && runID != f.run {
			continue
		}
		if sc, ok := cell.Scores[f.name]; ok && f.match(sc) {
			return true
		}
	}
	return false
}

// view echoes the filter in the response; nil when there is none.
func (f *compareScoreFilter) view() map[string]string {
	if f == nil {
		return nil
	}
	out := map[string]string{"score": f.name, "op": f.op, "value": f.raw}
	if f.run != "" {
		out["run"] = f.run
	}
	return out
}

// scoreAnalytics returns the statistics, distribution and trend of one score
// of a team. Score names belong to a team, so the team is required.
func (s *module) scoreAnalytics(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	f := store.ScoreAnalyticsFilter{Team: q.Get("team_id"), Name: q.Get("name"), DataType: q.Get("data_type"), TargetType: q.Get("target_type"), Source: q.Get("source"), Interval: q.Get("interval")}
	var admitted bool
	if f.Organization, admitted = s.ScopeRecordedIn(scope, session, f.Team); !admitted {
		s.Problem(w, 404, "not_found", "Not found")
		return
	}
	if f.Team == "" || !corekit.ValidName(f.Name, 80) {
		s.Problem(w, 400, "invalid_request", "team_id and name are required")
		return
	}
	for _, check := range []struct {
		value   string
		allowed []string
		field   string
	}{
		{f.DataType, []string{"numeric", "boolean", "categorical", "text"}, "data_type"},
		{f.TargetType, []string{"request", "session", "run_item"}, "target_type"},
		{f.Source, []string{"api", "eval", "annotation", "llm", "code", "human", "feedback"}, "source"},
		{f.Interval, []string{"hour", "day", "week"}, "interval"},
	} {
		if check.value != "" && !corekit.ContainsString(check.allowed, check.value) {
			s.Problem(w, 400, "invalid_request", check.field+" must be one of "+strings.Join(check.allowed, ", "))
			return
		}
	}
	for _, p := range []struct {
		raw  string
		dest *time.Time
	}{{q.Get("from"), &f.From}, {q.Get("to"), &f.To}} {
		if p.raw == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, p.raw)
		if err != nil {
			s.Problem(w, 400, "invalid_request", "from and to must be RFC 3339")
			return
		}
		*p.dest = t
	}
	// Explicit periods are checked here; defaults come from the database
	// clock in the store.
	if !f.From.IsZero() && !f.To.IsZero() {
		d := f.To.Sub(f.From)
		if d <= 0 || d > 400*24*time.Hour {
			s.Problem(w, 400, "invalid_request", "the period must be positive and at most 400 days")
			return
		}
		interval := f.Interval
		if interval == "" {
			interval = store.AnalyticsInterval(d)
		}
		if store.IntervalBuckets(d, interval) > 500 {
			s.Problem(w, 400, "invalid_request", "the trend would have more than 500 buckets; choose a longer interval")
			return
		}
	} else if !f.From.IsZero() || !f.To.IsZero() {
		s.Problem(w, 400, "invalid_request", "from and to go together")
		return
	} else if f.Interval == "hour" {
		// The default period is 30 days: 721 hourly buckets.
		s.Problem(w, 400, "invalid_request", "the trend would have more than 500 buckets; choose a longer interval")
		return
	}
	var out store.ScoreAnalytics
	var err error
	if evaltypes.ResultsOn(s.Config(r)) && s.Base().Spans.AnalyticsStoreEngine() {
		out, err = s.engineScoreAnalytics(r.Context(), f)
	} else {
		out, err = s.Store().ScoreAnalytics(r.Context(), f)
	}
	switch {
	case errors.Is(err, store.ErrEvalMixedTypes):
		s.Problem(w, 400, "mixed_data_types", "This score has values of several data types ("+strings.Join(sortedKeys(out.DataTypes), ", ")+"); choose data_type")
	case err != nil:
		s.resultInputProblem(w, r, err)
	default:
		corekit.WriteManagedJSON(w, 200, out)
	}
}

func sortedKeys(m map[string]int64) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
