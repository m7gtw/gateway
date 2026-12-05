package evals

import (
	"context"
	"errors"
	"math/big"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Evaluation results in the analytics query (with
// evaluation_metrics on). GET /api/admin/analytics/query answers over
// evaluation results instead of requests when it names an evaluation
// metric or dimension: the same parameters, authorization and team scope,
// with every usage dimension read from the judged request, so "pass rate
// by model, by route, by key, by tag" is one query. The counts come from
// both result engines and are added before any rate is divided; a series
// has every bucket of its range, the empty ones with zero counts and no
// rate.

// evaluationQueryUnits documents each column of an evaluation answer.
var evaluationQueryUnits = map[string]string{
	"bucket":             "start of the bucket in the query's time zone, ISO 8601 with its offset",
	"evaluations":        "results with status ok",
	"evaluation_pass":    "results with status ok and assessment pass",
	"evaluation_fail":    "results with status ok and assessment fail",
	"pass_rate":          "pass / (pass + fail), a fraction from 0 to 1; null when no result has a pass or fail assessment",
	"mean_score":         "mean of the numeric values, on the evaluator's own scale; null without a numeric result",
	"feedback_count":     "results with status ok and source feedback",
	"judge_cost_usd":     "US dollars, an exact decimal string: the judge costs the ledger knows",
	"evaluation_errors":  "results with status error",
	"evaluation_skipped": "results with status skipped",
}

// evaluationFillMax bounds the cells zero-filling may add.
const evaluationFillMax = 5000

// evaluationMetricValue is one metric of a group's counts.
func evaluationMetricValue(metric string, g store.EvaluationCounts) any {
	switch metric {
	case "evaluations":
		return g.Results
	case "evaluation_pass":
		return g.Pass
	case "evaluation_fail":
		return g.Fail
	case "pass_rate":
		if n := g.Pass + g.Fail; n > 0 {
			return float64(g.Pass) / float64(n)
		}
		return nil
	case "mean_score":
		if g.Scored > 0 {
			return g.ScoreSum / float64(g.Scored)
		}
		return nil
	case "feedback_count":
		return g.Feedback
	case "judge_cost_usd":
		if g.JudgeCostUSD == "" {
			return "0"
		}
		return g.JudgeCostUSD
	case "evaluation_errors":
		return g.Errors
	case "evaluation_skipped":
		return g.Skipped
	}
	return nil
}

// evaluationOrderValue is a metric as a number to order by; ok is false
// for a missing rate, which orders last.
func evaluationOrderValue(metric string, g store.EvaluationCounts) (float64, bool) {
	switch v := evaluationMetricValue(metric, g).(type) {
	case int64:
		return float64(v), true
	case float64:
		return v, true
	case string:
		if r, ok := new(big.Rat).SetString(v); ok {
			f, _ := r.Float64()
			return f, true
		}
	}
	return 0, false
}

// evaluationAnalytics answers a query over evaluation results.
func (s *module) evaluationAnalytics(w http.ResponseWriter, r *http.Request, uq store.UsageQuery, echo map[string]any) {
	loc, err := time.LoadLocation(uq.TimeZone)
	if err != nil {
		s.Problem(w, 400, "invalid_timezone", "timezone must be an IANA time zone the gateway knows, such as UTC or America/Sao_Paulo")
		return
	}
	// The results of experiment runs stay out of production figures
	// unless the query asks about the origin itself.
	// or about a run.
	experiments := corekit.ContainsString(uq.GroupBy, "origin") || len(uq.Filters["origin"]) > 0 ||
		corekit.ContainsString(uq.GroupBy, "experiment_run") || len(uq.Filters["experiment_run"]) > 0 || corekit.ContainsString(uq.NonEmpty, "experiment_run")
	q := store.EvaluationQuery{From: uq.From, To: uq.To, GroupBy: uq.GroupBy, TagGroups: uq.TagGroups, Bucket: uq.Bucket, TimeZone: uq.TimeZone, Filters: uq.Filters, TagFilters: uq.TagFilters,
		NonEmpty: uq.NonEmpty, ScopeTeams: uq.ScopeTeams, Experiments: experiments, Limit: store.EvaluationQueryMaxGroups, Timeout: uq.Timeout}
	groups, readStore, err := s.EvaluationGroups(r.Context(), q)
	var unavailable *evaltypes.CopyReadError
	switch {
	case errors.Is(err, store.ErrInvalidTimeZone):
		s.Problem(w, 400, "invalid_timezone", "timezone must be an IANA time zone the database knows, such as UTC or America/Sao_Paulo")
		return
	case errors.Is(err, clickhousestore.ErrEvaluationDimension):
		s.Problem(w, 400, "invalid_group_by", "A dimension of this query is not kept by the analytics store, which holds these evaluation results (cache_kind, auto_route and customer_team are read from the database's request log only)")
		return
	case errors.Is(err, store.ErrConflict):
		s.Problem(w, 400, "invalid_query", "The query is not valid")
		return
	case errors.Is(err, clickhousestore.ErrUsageFallbackTooLarge):
		s.Problem(w, 422, "query_too_costly", "These results judged more requests than the request log is read for while analytics_store_usage is off; narrow the range or filters, or turn the usage copy on")
		return
	case errors.Is(err, context.DeadlineExceeded) || corekit.IsStatementTimeout(err):
		s.Problem(w, 422, "query_too_costly", "The query ran past its time limit; narrow the range, filters or grouping")
		return
	case errors.As(err, &unavailable):
		s.FailAs(w, r, "evaluation_results_unavailable", 503, "analytics_store_unavailable", "The analytics store holding evaluation results is unavailable", err)
		return
	case err != nil:
		s.FailAs(w, r, "analytics_query_failed", 503, "storage_unavailable", "Analytics temporarily unavailable", err)
		return
	}
	metrics := append([]string{}, uq.Metrics...)
	// A rate or a mean is read beside the count it stands on: a sampled
	// evaluator's rate over 12 results is not one over 12,000.
	if (corekit.ContainsString(metrics, "pass_rate") || corekit.ContainsString(metrics, "mean_score")) && !corekit.ContainsString(metrics, "evaluations") {
		metrics = append(metrics, "evaluations")
	}
	nKeys := len(uq.GroupBy) + len(uq.TagGroups)
	filled := false
	if uq.Bucket != "" && (uq.OrderBy == "" || uq.OrderBy == "bucket") {
		// Every bucket of the range for every group seen.
		buckets := []time.Time{}
		for at := evaltypes.BucketStart(uq.From, uq.Bucket, loc); at.Before(uq.To) && len(buckets) <= evaluationFillMax; at = evaltypes.NextBucket(at, uq.Bucket, loc) {
			buckets = append(buckets, at.UTC())
		}
		combos, seen, have := [][]string{}, map[string]bool{}, map[string]bool{}
		for _, g := range groups {
			key := strings.Join(g.Keys, "\x00")
			if !seen[key] {
				seen[key] = true
				combos = append(combos, g.Keys)
			}
			have[g.Bucket.Format(time.RFC3339)+"\x00"+key] = true
		}
		if len(combos) == 0 && nKeys == 0 {
			combos = [][]string{{}}
		}
		if len(groups) < store.EvaluationQueryMaxGroups && len(buckets)*len(combos) <= evaluationFillMax {
			for _, at := range buckets {
				for _, keys := range combos {
					if !have[at.Format(time.RFC3339)+"\x00"+strings.Join(keys, "\x00")] {
						groups = append(groups, store.EvaluationGroup{Bucket: at, Keys: keys, EvaluationCounts: store.EvaluationCounts{JudgeCostUSD: "0"}})
					}
				}
			}
			filled = true
		}
	}
	orderBy, descending := uq.OrderBy, uq.Descending
	if orderBy == "" {
		if uq.Bucket != "" {
			orderBy, descending = "bucket", false
		} else {
			orderBy, descending = uq.Metrics[0], true
		}
	}
	keyIndex := -1
	for i, d := range append(append([]string{}, uq.GroupBy...), corekit.PrefixAll("tag:", uq.TagGroups)...) {
		if d == orderBy {
			keyIndex = i
		}
	}
	sort.SliceStable(groups, func(i, j int) bool {
		a, b := groups[i], groups[j]
		less, equal := false, true
		switch {
		case orderBy == "bucket":
			less, equal = a.Bucket.Before(b.Bucket), a.Bucket.Equal(b.Bucket)
		case keyIndex >= 0:
			less, equal = a.Keys[keyIndex] < b.Keys[keyIndex], a.Keys[keyIndex] == b.Keys[keyIndex]
		default:
			x, xok := evaluationOrderValue(orderBy, a.EvaluationCounts)
			y, yok := evaluationOrderValue(orderBy, b.EvaluationCounts)
			// A missing rate orders last, whichever the direction.
			if xok != yok {
				return xok
			}
			less, equal = x < y, x == y
		}
		if !equal {
			return less != descending
		}
		if !a.Bucket.Equal(b.Bucket) {
			return a.Bucket.Before(b.Bucket)
		}
		return strings.Join(a.Keys, "\x00") < strings.Join(b.Keys, "\x00")
	})
	total := len(groups)
	truncated := total > uq.Limit || total >= store.EvaluationQueryMaxGroups
	if total > uq.Limit {
		groups = groups[:uq.Limit]
	}
	columns := []string{}
	if uq.Bucket != "" {
		columns = append(columns, "bucket")
	}
	columns = append(append(columns, uq.GroupBy...), corekit.PrefixAll("tag:", uq.TagGroups)...)
	columns = append(columns, metrics...)
	rows := make([][]any, 0, len(groups))
	incomplete := int64(0)
	for _, g := range groups {
		row := make([]any, 0, len(columns))
		if uq.Bucket != "" {
			row = append(row, g.Bucket.In(loc).Format(evaltypes.BucketLabel))
		}
		for _, k := range g.Keys {
			row = append(row, k)
		}
		for _, m := range metrics {
			row = append(row, evaluationMetricValue(m, g.EvaluationCounts))
		}
		incomplete += g.JudgeCostIncomplete
		rows = append(rows, row)
	}
	units := map[string]string{}
	for _, c := range columns {
		if u, ok := evaluationQueryUnits[c]; ok {
			units[c] = u
		}
	}
	out := map[string]any{
		"query": echo, "columns": columns, "rows": rows, "total_groups": total, "truncated": truncated, "source": "evaluation_results", "read_store": readStore,
		"units": units, "zero_filled": filled,
		"note": "Counts are of results with status ok, written in the range, experiment results left out unless origin is grouped or filtered; a withdrawn result is not counted. Usage dimensions are those of the judged request and are empty for a result whose request has no log row.",
	}
	if corekit.ContainsString(metrics, "judge_cost_usd") {
		out["currency"] = "USD"
		out["judge_cost_incomplete"] = incomplete
		out["cost_note"] = "judge_cost_usd sums the judge costs the ledger knows; judge_cost_incomplete counts runs whose cost is partial or unknown and are not counted as zero"
	}
	corekit.WriteManagedJSON(w, 200, out)
}
