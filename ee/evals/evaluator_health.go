package evals

import (
	"context"
	"math/big"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Evaluator health and cost (evaluation_tracing): computed on
// read from the evaluation results, the evaluator's status and the
// ledger; nothing is stored.
//
//   - blocked: the worker paused the evaluator (its judge was refused, its
//     definition stopped being valid, its daily cost ceiling was reached).
//     Nothing is judged until someone fixes the cause and resumes it.
//   - degraded: in the last 24 hours at least evaluatorDegradedRate of the
//     judged results ended as an error.
//   - ok: otherwise.

const (
	evaluatorHealthWindow = 24 * time.Hour
	evaluatorCostWindow   = 7 * 24 * time.Hour
)

// healthOf folds an evaluator's counts into its state.
func healthOf(counts store.EvaluatorResultCounts) evaltypes.EvaluatorHealth {
	h := evaltypes.EvaluatorHealth{State: "ok", WindowHours: int(evaluatorHealthWindow / time.Hour), CostWindowDays: int(evaluatorCostWindow / (24 * time.Hour)),
		Results: counts.WindowOK, Errors: counts.WindowErrors, Skipped: counts.WindowSkipped, Results7d: counts.OK, Errors7d: counts.Errors, Skipped7d: counts.Skipped, LastResultAt: counts.LastAt}
	if h.LastResultAt != nil {
		at := h.LastResultAt.UTC()
		h.LastResultAt = &at
	}
	if judged := counts.WindowOK + counts.WindowErrors; judged > 0 {
		rate := float64(counts.WindowErrors) / float64(judged)
		h.ErrorRate = &rate
		if counts.WindowErrors > 0 && rate >= evaltypes.EvaluatorDegradedRate {
			h.State, h.Reason = "degraded", "judge_errors"
		}
	}
	return h
}

// costPerResult divides a known amount by the judged results, exactly.
func costPerResult(usd string, results int64) string {
	amount, ok := new(big.Rat).SetString(usd)
	if !ok || results <= 0 {
		return ""
	}
	out := new(big.Rat).Quo(amount, new(big.Rat).SetInt64(results)).FloatString(12)
	return strings.TrimRight(strings.TrimRight(out, "0"), ".")
}

// evaluatorCounts reads the result counts from the database and, with the
// analytics store engine, from the results it holds.
func (s *module) evaluatorCounts(ctx context.Context, all bool, teams, ids []string, now time.Time) (map[string]store.EvaluatorResultCounts, error) {
	since, window := now.Add(-evaluatorCostWindow), now.Add(-evaluatorHealthWindow)
	counts, err := s.Store().EvaluatorResultCounts(ctx, all, teams, ids, since, window)
	if err != nil || !s.Base().Spans.AnalyticsStoreEngine() {
		return counts, err
	}
	ch, err := s.resultSinkFor(ctx, scopedTeams(all, teams))
	if err != nil {
		return nil, err
	}
	var scoped []string
	if !all {
		scoped = append([]string{}, teams...)
	}
	more, err := ch.EvaluatorCounts(ctx, scoped, ids, since, window)
	if err != nil {
		return nil, &evaltypes.CopyReadError{Err: err}
	}
	for id, c := range more {
		counts[id] = counts[id].Add(c)
	}
	return counts, nil
}

// evaluatorsHealth is the health of the given evaluators for a reader
// whose teams have evaluation_tracing; costs only when costShown.
func (s *module) evaluatorsHealth(ctx context.Context, all bool, teams []string, evaluators []store.EvalEvaluator, costShown bool) (map[string]evaltypes.EvaluatorHealth, error) {
	ids := make([]string, 0, len(evaluators))
	for _, ev := range evaluators {
		ids = append(ids, ev.ID)
	}
	out := map[string]evaltypes.EvaluatorHealth{}
	if len(ids) == 0 {
		return out, nil
	}
	now := time.Now()
	counts, err := s.evaluatorCounts(ctx, all, teams, ids, now)
	if err != nil {
		return nil, err
	}
	costs := map[string]store.JudgeRunCost{}
	if costShown {
		if costs, err = s.Store().EvaluatorLedgerCosts(ctx, ids, now.Add(-evaluatorCostWindow)); err != nil {
			return nil, err
		}
	}
	for _, ev := range evaluators {
		id := ev.ID
		h := healthOf(counts[id])
		// An evaluator the worker paused by itself (its judge
		// was refused, its definition stopped being valid, its daily cost
		// ceiling was reached) is blocked, with why.
		if ev.Status == store.EvaluatorPaused && ev.UpdatedBy == "worker" {
			h.State, h.Reason = "blocked", ev.PausedReason
		}
		if costShown {
			// No judge request in the window costs nothing, unless the
			// evaluator calls a model and judged in the window: then the
			// ledger rows of its calls are missing (usage writes off or
			// failed) and the cost is unknown, never zero.
			cost := store.LedgerCost{State: "known", KnownUSD: "0"}
			if judged := int(min(h.Results7d+h.Errors7d, 1<<31)); s.evaluatorType(ev) != "code" && judged > 0 { // #nosec G115 -- bounded
				// Each judged result made at least one call, none valued.
				cost = store.LedgerCost{State: "unknown", KnownUSD: "0", Requests: judged, UnvaluedRequests: judged}
			}
			if c, ok := costs[id]; ok {
				cost, h.InputTokens7d, h.OutputTokens7d = c.LedgerCost, c.InputTokens, c.OutputTokens
				// Only a complete amount divides into a cost per result.
				if c.State == "known" {
					h.CostPerResultUSD = costPerResult(c.KnownUSD, h.Results7d+h.Errors7d)
				}
			}
			h.Cost7d = &cost
		}
		out[id] = h
	}
	return out, nil
}

// alertEvaluatorHealth records evaluator_health_changed for subscribed
// channels when a judge run leaves the evaluator blocked or degraded
// (one alert per evaluator, state and hour). The detail names the team,
// the evaluator and the reason code; never content.
func (s *module) alertEvaluatorHealth(ctx context.Context, c *config.Config, ev store.EvalEvaluator, state, reason string) {
	if !c.Features["alert_channels"] || !evaltypes.TracingOn(c) {
		return
	}
	// Nothing is counted or looked up unless a channel wants the event.
	subscribed := false
	for _, ch := range c.Alerting.Channels {
		for _, e := range ch.Events {
			subscribed = subscribed || (!ch.Disabled && e == "evaluator_health_changed")
		}
	}
	// One alert per evaluator, state and hour: a run of failures (a large
	// experiment while the provider is down) counts nothing more once this
	// replica has alerted; the outbox still deduplicates across replicas.
	key, now := ev.ID+":"+state, time.Now()
	if at, ok := s.st().healthAlerted.Load(key); ok && at.(time.Time).Truncate(time.Hour).Equal(now.Truncate(time.Hour)) {
		return
	}
	// A count that found the evaluator not degraded is not repeated for a
	// minute: every failure of a run would otherwise count again.
	if at, ok := s.st().healthAlerted.Load(key + ":checked"); ok && now.Sub(at.(time.Time)) < time.Minute {
		return
	}
	if !subscribed || !s.teamTracingOn(ctx, ev.TeamID) {
		return
	}
	if state == "degraded" {
		counts, err := s.evaluatorCounts(ctx, false, []string{ev.TeamID}, []string{ev.ID}, time.Now())
		if err != nil || healthOf(counts[ev.ID]).State != "degraded" {
			s.st().healthAlerted.Store(key+":checked", now)
			return
		}
	}
	s.st().healthAlerted.Store(key, now)
	s.RecordAlertEvent(c, "evaluator_health_changed", ev.ID+":"+state, map[string]string{"evaluator_id": ev.ID, "evaluator": ev.Name, "team": ev.TeamID, "state": state, "reason": sanitizeResultError(reason)}, time.Hour)
}
