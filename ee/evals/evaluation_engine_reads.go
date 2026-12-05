package evals

import (
	"context"
	"math"
	"sort"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Figures of the Evals menu over both engines: with the
// analytics store engine part of a team's results live there, so score
// analytics, agreement and the rule log read both engines and compute in
// the gateway, exactly, from a bounded number of rows.

// maxEngineFigureRows bounds the rows one figure reads per engine.
const maxEngineFigureRows = 100000

// bothEngineRows reads a team's counted rows of name from both engines.
func (s *module) bothEngineRows(ctx context.Context, team, organization, name string, from, to time.Time) ([]store.EvalScore, bool, error) {
	rows, err := s.Store().ScoreValueRows(ctx, team, organization, name, from, to, maxEngineFigureRows+1)
	if err != nil {
		return nil, false, err
	}
	ch, err := s.resultSinkFor(ctx, []string{team})
	if err != nil {
		return nil, false, err
	}
	more, err := ch.ValueRows(ctx, team, organization, name, from, to, maxEngineFigureRows+1)
	if err != nil {
		return nil, false, &evaltypes.CopyReadError{Err: err}
	}
	over := len(rows) > maxEngineFigureRows || len(more) > maxEngineFigureRows
	return append(rows, more...), over, nil
}

// engineScoreAnalytics is store.ScoreAnalytics over both engines.
func (s *module) engineScoreAnalytics(ctx context.Context, f store.ScoreAnalyticsFilter) (store.ScoreAnalytics, error) {
	out := store.ScoreAnalytics{Name: f.Name, TeamID: f.Team, DataTypes: map[string]int64{}, BySource: map[string]int64{}, Trend: []store.ScoreBucket{}, From: f.From, To: f.To}
	if out.To.IsZero() {
		out.To = time.Now().UTC()
	}
	if out.From.IsZero() {
		out.From = out.To.Add(-30 * 24 * time.Hour)
	}
	if !out.From.Before(out.To) {
		return out, store.ErrEvalInvalid
	}
	out.Interval = f.Interval
	if out.Interval == "" {
		out.Interval = store.AnalyticsInterval(out.To.Sub(out.From))
	}
	all, over, err := s.bothEngineRows(ctx, f.Team, f.Organization, f.Name, out.From, out.To)
	if err != nil {
		return out, err
	}
	if over {
		return out, invalid("this period holds more than 100000 results of the score; choose a shorter period")
	}
	rows := all[:0:0]
	for _, r := range all {
		if f.TargetType != "" && r.TargetType != f.TargetType || f.Source != "" && !corekit.ContainsString(sourceFilter(f.Source), r.Source) {
			continue
		}
		out.DataTypes[r.DataType]++
		rows = append(rows, r)
	}
	switch {
	case f.DataType != "":
		out.DataType = f.DataType
	case len(out.DataTypes) > 1:
		return out, store.ErrEvalMixedTypes
	default:
		for dt := range out.DataTypes {
			out.DataType = dt
		}
	}
	kept := rows[:0:0]
	for _, r := range rows {
		if r.DataType == out.DataType {
			kept = append(kept, r)
		}
	}
	var sum, sq float64
	var n, trues int64
	labels := map[string]int64{}
	for _, r := range kept {
		out.Count++
		out.BySource[r.Source]++
		if r.StringVal != "" {
			labels[r.StringVal]++
		}
		if r.Value == nil {
			continue
		}
		v := *r.Value
		n++
		sum += v
		sq += v * v
		if v == 1 {
			trues++
		}
		if out.Min == nil || v < *out.Min {
			out.Min = ptrFloat(v)
		}
		if out.Max == nil || v > *out.Max {
			out.Max = ptrFloat(v)
		}
	}
	if n > 0 {
		out.Mean = ptrFloat(sum / float64(n))
	}
	if n > 1 {
		out.Std = ptrFloat(math.Sqrt(math.Max(0, (sq-sum*sum/float64(n))/float64(n-1))))
	}
	switch out.DataType {
	case "numeric":
		if n > 0 {
			out.Histogram = valueHistogram(kept, *out.Min, *out.Max)
		}
	case "boolean":
		out.Categories = []store.ScoreLabelCount{{Label: "true", Count: trues}, {Label: "false", Count: out.Count - trues}}
	case "categorical":
		for l, c := range labels {
			out.Categories = append(out.Categories, store.ScoreLabelCount{Label: l, Count: c})
		}
		sort.Slice(out.Categories, func(i, j int) bool {
			if out.Categories[i].Count != out.Categories[j].Count {
				return out.Categories[i].Count > out.Categories[j].Count
			}
			return out.Categories[i].Label < out.Categories[j].Label
		})
		if len(out.Categories) > 50 {
			out.Categories = out.Categories[:50]
		}
	}
	if len(out.Categories) > 0 && out.Categories[0].Count > 0 {
		mode := out.Categories[0]
		for _, c := range out.Categories {
			if c.Count > mode.Count {
				mode = c
			}
		}
		out.Mode = mode.Label
	}
	if out.DataType != "numeric" && out.DataType != "boolean" {
		out.Mean, out.Std, out.Min, out.Max = nil, nil, nil, nil
	}
	out.Trend = trendOf(kept, out.From, out.To, out.Interval)
	return out, nil
}

func ptrFloat(v float64) *float64 { return &v }

// valueHistogram counts values in ten equal bins between lo and hi, the
// maximum in the last bin (PostgreSQL's width_bucket, as the store does).
func valueHistogram(rows []store.EvalScore, lo, hi float64) []store.ScoreBin {
	if lo == hi {
		var c int64
		for _, r := range rows {
			if r.Value != nil {
				c++
			}
		}
		return []store.ScoreBin{{Lower: lo, Upper: hi, Count: c}}
	}
	out := make([]store.ScoreBin, 10)
	width := (hi - lo) / 10
	for i := range out {
		out[i] = store.ScoreBin{Lower: lo + float64(i)*width, Upper: lo + float64(i+1)*width}
	}
	out[9].Upper = hi
	for _, r := range rows {
		if r.Value == nil {
			continue
		}
		b := int(math.Floor((*r.Value - lo) / (hi - lo) * 10))
		out[min(max(b, 0), 9)].Count++
	}
	return out
}

// truncTo truncates to the start of an hour, a day or an ISO week (UTC).
func truncTo(t time.Time, interval string) time.Time {
	t = t.UTC()
	switch interval {
	case "hour":
		return t.Truncate(time.Hour)
	case "week":
		d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		return d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7))
	}
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// trendOf is the zero-filled series of counts and averages per bucket.
func trendOf(rows []store.EvalScore, from, to time.Time, interval string) []store.ScoreBucket {
	step := map[string]time.Duration{"hour": time.Hour, "day": 24 * time.Hour, "week": 7 * 24 * time.Hour}[interval]
	out := []store.ScoreBucket{}
	if step == 0 {
		return out
	}
	index := map[time.Time]int{}
	sums := []float64{}
	nums := []int64{}
	for at := truncTo(from, interval); at.Before(to); at = at.Add(step) {
		index[at] = len(out)
		out = append(out, store.ScoreBucket{At: at})
		sums, nums = append(sums, 0), append(nums, 0)
	}
	for _, r := range rows {
		i, ok := index[truncTo(r.CreatedAt, interval)]
		if !ok {
			continue
		}
		out[i].Count++
		if r.Value != nil {
			sums[i] += *r.Value
			nums[i]++
		}
	}
	for i := range out {
		if nums[i] > 0 {
			out[i].Avg = ptrFloat(sums[i] / float64(nums[i]))
		}
	}
	return out
}

// engineScorePairs is store.ScorePairs over both engines.
func (s *module) engineScorePairs(ctx context.Context, team, organization, a, b string) ([][2]store.EvalScore, error) {
	xs, _, err := s.bothEngineRows(ctx, team, organization, a, time.Time{}, time.Time{})
	if err != nil {
		return nil, err
	}
	ys, _, err := s.bothEngineRows(ctx, team, organization, b, time.Time{}, time.Time{})
	if err != nil {
		return nil, err
	}
	byTarget := map[[2]string][]store.EvalScore{}
	for _, y := range ys {
		k := [2]string{y.TargetType, y.TargetID}
		byTarget[k] = append(byTarget[k], y)
	}
	out := [][2]store.EvalScore{}
	for _, x := range xs {
		for _, y := range byTarget[[2]string{x.TargetType, x.TargetID}] {
			if len(out) == 10000 {
				return out, nil
			}
			out = append(out, [2]store.EvalScore{x, y})
		}
	}
	return out, nil
}
