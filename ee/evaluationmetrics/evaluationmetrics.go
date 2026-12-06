// Package evaluationmetrics is the Enterprise evaluation series of /metrics
// and of the OTLP metrics push (evaluation_metrics), under the m7gtw
// Enterprise License: what counts a newly written result and what
// renders the series.
package evaluationmetrics

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Evaluation metrics (flag evaluation_metrics, operator). With
// the flag on, the replica that first writes an evaluation result counts
// it in the series of internal/telemetry/evaluation_metrics.go, so each
// result is counted once across replicas; /metrics and the OTLP metrics
// push carry the same series. A replay of a result's ID and an edit are
// not counted again: the counters say what was judged, and the analytics
// query, which reads the rows, says what the results are now.
//
// The labels follow https://m7gtw.com/docs/features/evaluation-metrics/. The evaluated model is
// limited to configured aliases, like every other series; the evaluation
// name, the categorical value and the optional team are bounded by the
// evaluation.metrics block. No request, trace, session, key or end user is
// ever a label.

type module struct{ h eehooks.EvaluationMetricsHost }

// state is what the series keep per gateway between results and scrapes.
type state struct {
	meta    evaluationMetaCache
	pending evaluationPending
}

var states sync.Map // eehooks.EvaluationMetricsHost -> *state

func (m *module) st() *state {
	if v, ok := states.Load(m.h); ok {
		return v.(*state)
	}
	v, _ := states.LoadOrStore(m.h, &state{})
	return v.(*state)
}

func init() {
	eehooks.ObserveEvaluationResult = func(ctx context.Context, h eehooks.EvaluationMetricsHost, r store.EvalScore) {
		(&module{h: h}).observeResult(ctx, r)
	}
	eehooks.WriteEvaluationMetrics = func(ctx context.Context, h eehooks.EvaluationMetricsHost, w io.Writer, c *config.Config) {
		(&module{h: h}).writeEvaluationMetrics(ctx, w, c)
	}
}

// evaluatorOutput is what the series read of an evaluator's output
// definition.
type evaluatorOutput struct {
	DataType   string   `json:"data_type"`
	Min        *float64 `json:"min,omitempty"`
	Max        *float64 `json:"max,omitempty"`
	Categories []string `json:"categories,omitempty"`
}

// evaluationMeta is what the metrics need to know about the evaluator (or
// the score config) behind a result.
type evaluationMeta struct {
	min, max   *float64
	declared   int
	current    int64
	judgeModel string
	at         time.Time
}

// evaluationMetaTTL is how long the evaluator behind a name is remembered:
// a published version or a changed range shows in the labels within it.
const evaluationMetaTTL = 30 * time.Second

// evaluationMetaMax bounds the remembered evaluators.
const evaluationMetaMax = 4096

type evaluationMetaCache struct {
	mu sync.Mutex
	m  map[string]evaluationMeta
}

func (c *evaluationMetaCache) get(key string, now time.Time) (evaluationMeta, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[key]
	return v, ok && now.Sub(v.at) < evaluationMetaTTL
}

func (c *evaluationMetaCache) put(key string, v evaluationMeta) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) >= evaluationMetaMax {
		c.m = map[string]evaluationMeta{}
	}
	c.m[key] = v
}

// evaluationMetaOf reads the evaluator of a result, or the score config of
// its name when no evaluator produced it. A failed read leaves the meta
// empty: the result is still counted, without a normalised score.
func (m *module) evaluationMetaOf(ctx context.Context, r store.EvalScore) evaluationMeta {
	key := r.TeamID + "\x00" + r.EvaluatorID + "\x00" + r.Name
	now := time.Now()
	if v, ok := m.st().meta.get(key, now); ok {
		return v
	}
	meta := evaluationMeta{at: now}
	ctx, cancel := m.h.BackgroundStoreContext(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	found, failed := false, false
	if r.EvaluatorID != "" {
		evs, err := m.h.Store().EvaluatorsByID(ctx, []string{r.EvaluatorID})
		failed = err != nil
		if err == nil {
			// An evaluator of another team is never read for this result.
			if ev, ok := evs[r.EvaluatorID]; ok && ev.TeamID == r.TeamID {
				var out evaluatorOutput
				_ = json.Unmarshal(ev.Output, &out)
				meta.min, meta.max, meta.declared, meta.current, meta.judgeModel = out.Min, out.Max, len(out.Categories), ev.Version, ev.JudgeModel
				if out.DataType == "boolean" {
					meta.declared = 2
				}
				found = true
			}
		}
	}
	if !found {
		cfg, err := m.h.Store().ScoreConfigByName(ctx, r.TeamID, r.Name)
		if err == nil {
			meta.min, meta.max, meta.declared = cfg.Min, cfg.Max, len(cfg.Categories)
		} else if !errors.Is(err, store.ErrIdentityNotFound) {
			failed = true
		}
	}
	// A failed read is not remembered: the next result asks again.
	if !failed {
		m.st().meta.put(key, meta)
	}
	return meta
}

// resultMetricType is a result's metric type, also for a row written
// before the column existed.
func resultMetricType(r store.EvalScore) string {
	if r.MetricType != "" {
		return r.MetricType
	}
	if r.DataType == "numeric" {
		return "score"
	}
	return r.DataType
}

// resultValueLabel is the label of a boolean or categorical result.
func resultValueLabel(r store.EvalScore) string {
	if r.StringVal != "" {
		return r.StringVal
	}
	if r.Value != nil && resultMetricType(r) == "boolean" {
		return strconv.FormatBool(*r.Value == 1)
	}
	return ""
}

// observeResult counts a newly written result in the evaluation series.
func (m *module) observeResult(ctx context.Context, r store.EvalScore) {
	c := m.h.Running()
	series := m.h.EvaluationSeries()
	if !r.Inserted || series == nil || m.h.Store() == nil || !m.h.EvaluationMetricsOn(c) {
		return
	}
	meta := m.evaluationMetaOf(ctx, r)
	sample := telemetry.EvaluationSample{
		Evaluation: r.Name, Team: r.TeamID, Assessment: r.Assessment, Source: r.Source, MetricType: resultMetricType(r), Scope: r.Scope,
		Value: resultValueLabel(r), DeclaredValues: meta.declared, Current: meta.current, Status: r.Status, Reason: r.StatusReason,
		Experiment: r.Origin == "experiment" || r.RunID != "", JudgeCostUSD: -1,
	}
	if r.EvaluatorVersion != nil {
		sample.Version = *r.EvaluatorVersion
	}
	if r.Model != "" {
		sample.Model = m.h.MetricModel(c, r.Model)
	}
	// A judge cost whose evaluator is not known (deleted, or unread) is
	// still spend: it is counted under the judge model "unknown".
	sample.JudgeModel = "unknown"
	if meta.judgeModel != "" {
		sample.JudgeModel = m.h.MetricModel(c, meta.judgeModel)
	}
	// A partial cost is the part the ledger knows; unknown adds nothing.
	if r.JudgeCostUSD != nil && r.JudgeCostState != "unknown" {
		if usd, err := strconv.ParseFloat(*r.JudgeCostUSD, 64); err == nil && usd >= 0 {
			sample.JudgeCostUSD = usd
		}
	}
	if r.Value != nil && sample.MetricType == "score" && meta.min != nil && meta.max != nil && *meta.max > *meta.min {
		v := (*r.Value - *meta.min) / (*meta.max - *meta.min)
		sample.Score = &v
	}
	limits := c.Evaluation.Metrics
	series.Observe(sample, telemetry.EvaluationLimits{Evaluations: limits.Evaluations(), Teams: limits.Teams(), ValueLabels: limits.ValueLabels(), TeamLabel: limits.TeamLabel})
}

// evaluationPendingTTL is how long the pending count is reused between
// scrapes.
const evaluationPendingTTL = 10 * time.Second

type evaluationPending struct {
	mu    sync.Mutex
	at    time.Time
	count int64
	known bool
}

// writeEvaluationMetrics renders the evaluation series. The pending gauge
// is read from the database at most every evaluationPendingTTL; a failed
// read leaves it out.
func (m *module) writeEvaluationMetrics(ctx context.Context, w io.Writer, c *config.Config) {
	series := m.h.EvaluationSeries()
	if series == nil || !m.h.EvaluationMetricsOn(c) {
		return
	}
	var pending map[string]int64
	if m.h.Store() != nil {
		p := &m.st().pending
		p.mu.Lock()
		if time.Since(p.at) >= evaluationPendingTTL {
			opts := c.Storage.Database.Normalized()
			rctx, cancel := context.WithTimeout(ctx, opts.Duration(opts.AcquireTimeout))
			n, err := m.h.Store().PendingEvaluationJobs(rctx)
			cancel()
			p.at, p.count, p.known = time.Now(), n, err == nil
		}
		if p.known {
			// Evaluation jobs judge a request: its span.
			pending = map[string]int64{"span": p.count}
		}
		p.mu.Unlock()
	}
	series.Write(w, pending)
}
