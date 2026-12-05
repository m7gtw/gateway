package evals

import (
	"context"
	"net/http"

	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Evaluation results as span attributes and events: a trace
// read shows each result as a gen_ai.evaluation.result event on the span
// it judged, with a bounded set of attributes; the OTLP trace exporter
// sends each stored result as a short child span of the judged span
// carrying the same event, so an OpenTelemetry backend joins it by trace
// and span ID. Values that may be content (text results, JSON) never
// become attributes; reasoning never leaves the content store.

const maxTraceResults = 500

// resultReaderTeams narrows a span reader's teams (nil: every team) to the
// teams whose plan includes evaluation results, for a session that may
// read evaluations; ok false shows no results.
func (s *module) resultReaderTeams(r *http.Request, session consolesession.Session, teams []string) ([]string, bool) {
	c := s.Config(r)
	if !evaltypes.ResultsOn(c) || !s.EffectivePermissions(session)["evals:read"] {
		return nil, false
	}
	if teams == nil || !c.Features["feature_plan_entitlements"] {
		return teams, true
	}
	return s.ScopeWithFeature(r, teams, evaltypes.EvaluationResultsFlag), true
}

// resultsFor reads the results of a filter in the reader's teams (nil:
// every team), at most maxTraceResults; nil when results are not shown.
func (s *module) resultsFor(r *http.Request, session consolesession.Session, teams []string, f store.EvaluationFilter) ([]evaltypes.EvaluationView, error) {
	teams, ok := s.resultReaderTeams(r, session, teams)
	if !ok {
		return nil, nil
	}
	f.All, f.Teams, f.Limit = teams == nil, teams, maxTraceResults
	rows, err := s.listResults(r.Context(), f)
	if err != nil {
		return nil, err
	}
	return s.evaluationViews(r, session, rows), nil
}

// exportResult sends a stored result over OTLP as a short internal span,
// a child of the judged span (a trace result is a span of its trace with
// no parent), carrying the result's attributes and its
// gen_ai.evaluation.result event. Session results have no trace and stay
// out of traces; every result is counted by the evaluation metrics. Non-blocking: the exporter drops
// and counts when its queue is full.
func (s *module) exportResult(ctx context.Context, r store.EvalScore) {
	// The metrics count a result once, when it is first written, whether
	// or not it has a trace to export to.
	s.ObserveResult(ctx, r)
	if s.Tracer() == nil || r.TraceID == "" || !evaltypes.ResultsOn(s.Running()) {
		return
	}
	at := r.CreatedAt
	if r.Updated != nil {
		at = *r.Updated
	}
	attrs := evaltypes.ResultAttributes(r)
	identity := &telemetry.Identity{KeyID: r.KeyID, Principal: r.Principal, Team: r.TeamID, Organization: r.OrganizationID}
	s.Tracer().Record(telemetry.Span{
		Context:    telemetry.SpanContext{TraceID: r.TraceID, SpanID: telemetryRandomSpanID(), ParentID: r.SpanID, RequestID: r.RequestID, Identity: identity},
		Name:       "evaluation " + r.Name,
		Kind:       1,
		Started:    at,
		Ended:      at,
		StatusCode: 200,
		RequestID:  r.RequestID,
		Attributes: attrs,
		Events:     []telemetry.SpanEvent{{Name: "gen_ai.evaluation.result", Time: at, Attributes: attrs}},
		Links:      judgeLinks(r),
	})
}

// judgeLinks is the exported result's link to the judge run that produced
// it: the evaluated_by side of the judge span's evaluates link.
func judgeLinks(r store.EvalScore) []telemetry.SpanLink {
	// A judge nested in the trace it judged is a child span of
	// the judged span: no link is needed, and the trace ID names no single
	// judge span.
	if r.JudgeTraceID == r.TraceID {
		return nil
	}
	if span := evaltypes.JudgeSpanID(r.JudgeTraceID); span != "" {
		return []telemetry.SpanLink{{TraceID: r.JudgeTraceID, SpanID: span, Relation: "evaluated_by"}}
	}
	return nil
}

// telemetryRandomSpanID is a new span ID for an exported result span.
func telemetryRandomSpanID() string { return telemetry.NewRoot("").Child().SpanID }
