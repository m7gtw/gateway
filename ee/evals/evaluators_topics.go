package evals

import (
	"context"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// Evaluators targeted at a topic.
//
// A topic term in an evaluator's filter (topic.intent:"Request a Refund")
// says nothing when a span is stored: its unit (a trace or a session) is
// assigned to topics minutes later, by Topics. So such an evaluator is left
// out of the span writer's matching, and its runs are queued here, when a
// live map assigns the unit, as a rule waiting on a topic is:
//
//   - a span evaluator: each span of the unit's traces that its filter
//     matches with the unit's topics, one run per span;
//   - a trace evaluator: each trace of the unit, its filter (with the topic
//     term resolved by the explorer) checked when the run starts;
//   - a session evaluator: the unit's session, likewise.
//
// The runs are due at once: the unit was read by Topics, so it is idle.

// topicEvaluatorTraces bounds the traces of one unit read for its runs.
const topicEvaluatorTraces = 50

// queueTopicEvaluators queues the runs of the team's active evaluators
// whose filter names a topic, for a unit a live map just assigned.
func (s *module) queueTopicEvaluators(ctx context.Context, m store.TopicMap, team, unitID string) {
	st := s.st().evaluatorRuntime.Load()
	if st == nil {
		return
	}
	set := st.live.Load()
	if set == nil {
		return
	}
	var evs []*liveEvaluator
	for _, ev := range set.byTeam[team] {
		if ev.topic {
			evs = append(evs, ev)
		}
	}
	if len(evs) == 0 {
		return
	}
	qctx, cancel := s.BackgroundStoreContext(ctx, 10*time.Second)
	defer cancel()
	facts, err := s.UnitTopicFacts(qctx, m, team, unitID)
	if err != nil {
		s.Log().WarnContext(ctx, "topic_evaluators_not_queued", "team", team, "error", err)
		return
	}
	// The unit's traces, and its session.
	traces, session := []string{}, ""
	if m.Unit == store.TopicUnitTrace {
		traces = append(traces, unitID)
	} else {
		session = unitID
		requests, err := s.Store().TopicUnitRequests(qctx, team, m.Unit, unitID, topicEvaluatorTraces)
		if err != nil {
			s.Log().WarnContext(ctx, "topic_evaluators_not_queued", "team", team, "error", err)
			return
		}
		for _, r := range requests {
			if r.TraceID != "" && !corekit.ContainsString(traces, r.TraceID) {
				traces = append(traces, r.TraceID)
			}
		}
	}
	now := time.Now()
	var jobs []store.EvaluatorJob
	seen := map[string]bool{}
	add := func(ev *liveEvaluator, job store.EvaluatorJob) {
		key := ev.id + "\x00" + job.Target
		if seen[key] || !evaltypes.Sampled(job.Target, ev.salt, ev.def.SampleRate) {
			return
		}
		seen[key] = true
		job.EvaluatorID, job.EvaluatorVersion, job.TeamID, job.Scope, job.Kind, job.DueAt = ev.id, ev.version, ev.team, ev.def.Scope, store.EvaluatorJobLive, now
		jobs = append(jobs, job)
	}
	for _, trace := range traces {
		read, _, err := s.ReadStoredTrace(qctx, trace, []string{team})
		if err != nil || len(read.Spans) == 0 {
			continue
		}
		spans := newSpanQueryFacts(read.Spans)
		for i := range spans {
			spans[i].topics = facts
		}
		for _, ev := range evs {
			switch ev.def.Scope {
			case store.EvaluatorScopeSpan:
				for i := range spans {
					r := spans[i].row
					if r.Kind == store.SpanKindJudge || !originRuns(ev.def.RunsOn, r.Origin) || !querylang.Match(ev.filter, spans[i]) {
						continue
					}
					add(ev, store.EvaluatorJob{Target: store.SpanTarget(r.TraceID, r.SpanID), TraceID: r.TraceID, SpanID: r.SpanID, RequestID: r.RequestID, SessionID: r.SessionID, OrganizationID: r.OrganizationID})
				}
			case store.EvaluatorScopeTrace:
				root := read.Spans[0]
				add(ev, store.EvaluatorJob{Target: trace, TraceID: trace, OrganizationID: root.OrganizationID})
			case store.EvaluatorScopeSession:
				target := session
				if target == "" {
					for _, sp := range read.Spans {
						if sp.SessionID != "" {
							target = sp.SessionID
							break
						}
					}
				}
				if target != "" {
					add(ev, store.EvaluatorJob{Target: target, SessionID: target, OrganizationID: read.Spans[0].OrganizationID})
				}
			}
		}
	}
	if len(jobs) == 0 {
		return
	}
	if _, err := s.Store().QueueEvaluatorJobs(qctx, jobs); err != nil {
		s.Log().WarnContext(ctx, "topic_evaluators_not_queued", "team", team, "runs", len(jobs), "error", err)
	}
}
