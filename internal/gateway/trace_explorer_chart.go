package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// The explorer's figures and chart: the percentiles, cost and
// tokens of a query's rows, and one metric over time by one breakdown.
// Both follow the list's authorization and query; cost is a metric only
// for a reader who sees cost.

func (s *Server) explorerStats(ctx context.Context, q store.TraceQuery) (store.TraceStats, error) {
	if !s.base.Spans.AnalyticsStoreEngine() {
		return s.store.Stats(ctx, q)
	}
	ch, err := s.engineSpansFor(ctx, q.Teams)
	if err != nil {
		return store.TraceStats{}, err
	}
	out, err := ch.Stats(ctx, q)
	if err != nil && !errors.Is(err, store.ErrTraceQuery) {
		return out, &copyReadError{Err: err}
	}
	return out, err
}

func (s *Server) explorerChart(ctx context.Context, q store.TraceQuery, metric, by string) ([]store.ChartCell, error) {
	if !s.base.Spans.AnalyticsStoreEngine() {
		return s.store.Chart(ctx, q, metric, by)
	}
	ch, err := s.engineSpansFor(ctx, q.Teams)
	if err != nil {
		return nil, err
	}
	out, err := ch.Chart(ctx, q, metric, by)
	if err != nil && !errors.Is(err, store.ErrTraceQuery) {
		return nil, &copyReadError{Err: err}
	}
	return out, err
}

// traceChart answers one metric of the query's rows over time (series)
// and in all (their totals, the top list), by one breakdown: at most the
// eight largest groups, the rest as "other".
func (s *Server) traceChart(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.explorerReady(w, r)
	if !ok {
		return
	}
	eq, ok := s.explorerRequest(w, r, session, teams)
	if !ok {
		return
	}
	v := r.URL.Query()
	metric, by := v.Get("metric"), v.Get("by")
	if metric == "" {
		metric = "count"
	}
	if by == "" {
		by = "none"
	}
	if !corekit.ContainsString(store.ChartMetrics, metric) || !corekit.ContainsString(store.ChartGroups, by) {
		problem(w, 400, "invalid_request", "metric is one of "+strings.Join(store.ChartMetrics, ", ")+"; by is one of "+strings.Join(store.ChartGroups, ", "))
		return
	}
	if metric == "cost" && !eq.vis.Cost {
		problem(w, 400, "invalid_request", "cost is not a metric you can read here; metric is one of count, errors, duration, tokens")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	cells, err := s.explorerChart(ctx, eq.query, metric, by)
	if err != nil {
		s.explorerFailure(w, r, err)
		return
	}
	unit := map[string]string{"count": "rows", "errors": "rows", "duration": "microseconds", "tokens": "tokens", "cost": "usd"}[metric]
	corekit.WriteJSON(w, 200, map[string]any{"scope": eq.query.Scope, "from": eq.query.From, "to": eq.query.To, "query": eq.raw, "metric": metric, "by": by, "unit": unit,
		"step_seconds": int64(store.HistogramStep(eq.query.From, eq.query.To) / time.Second), "series": store.FoldChart(cells, metric, 8), "metrics": chartMetricsFor(eq.vis), "groups": store.ChartGroups})
}

func chartMetricsFor(vis queryVisibility) []string {
	out := []string{}
	for _, m := range store.ChartMetrics {
		if m != "cost" || vis.Cost {
			out = append(out, m)
		}
	}
	return out
}

// rowComments fills the comment count of each row's request, for a
// reader of evaluations.
func (s *Server) rowComments(r *http.Request, session adminSession, teams []string, requests []string) map[[2]string]int {
	teams, ok := s.resultReaderTeams(r, session, teams)
	if !ok || len(requests) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	counts, err := s.store.RequestCommentCounts(ctx, teams, uniqueStrings(requests))
	if err != nil {
		s.log.WarnContext(r.Context(), "trace_explorer_comments_unavailable", "request_id", requestIDOf(r), "error", err)
		return nil
	}
	return counts
}

// traceQueues lists the review queues the trace's requests are in, for a
// reader of evaluations with the explorer on.
func (s *Server) traceQueues(r *http.Request, session adminSession, teams []string, spans []store.SpanRow) []store.RequestQueue {
	if !s.current(r).Features[traceExplorerFlag] || !s.current(r).Features["evals"] {
		return nil
	}
	teams, ok := s.resultReaderTeams(r, session, teams)
	if !ok {
		return nil
	}
	requests := []string{}
	for _, sp := range spans {
		if sp.Kind == store.SpanKindRequest && sp.RequestID != "" {
			requests = append(requests, sp.RequestID)
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	// Only the teams of the trace's own spans, within the reader's.
	ownTeams := []string{}
	for _, team := range spanTeams(spans) {
		if teams == nil || corekit.ContainsString(teams, team) {
			ownTeams = append(ownTeams, team)
		}
	}
	queues, err := s.store.RequestQueues(ctx, ownTeams, uniqueStrings(requests))
	if err != nil {
		s.log.WarnContext(r.Context(), "trace_queues_unavailable", "request_id", requestIDOf(r), "error", err)
		return nil
	}
	// A queue of another team's request with the same ID is not this
	// trace's: keep the queues of the spans' own teams.
	own := map[[2]string]bool{}
	for _, sp := range spans {
		own[[2]string{sp.TeamID, sp.RequestID}] = true
	}
	kept := queues[:0]
	for _, q := range queues {
		if own[[2]string{q.TeamID, q.RequestID}] {
			kept = append(kept, q)
		}
	}
	return kept
}
