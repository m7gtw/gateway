package topicsapi

import (
	"context"
	"sort"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// What follows an assignment. A topic is assigned minutes after
// its trace was exported, so it is not a span attribute: it is a log event
// (stdout and OTLP logs) that carries the trace, the facet and the topic,
// a metric sample, and the moment the evaluator rules that name a topic
// are read.

// topicMetricLabel is the topic label of a unit's metric sample: the
// topic's name only when the operator opted in (metric_topic_labels) and
// the topic is among the largest of its facet; else a fixed word.
func topicMetricLabel(set config.AppliedTopics, published []store.Topic, facet, topicID string) string {
	if topicID == "" {
		return "outlier"
	}
	if set.MetricTopicLabels <= 0 {
		return "assigned"
	}
	var of []store.Topic
	for _, t := range published {
		if t.Facet == facet && t.Kind != store.TopicKindGroup {
			of = append(of, t)
		}
	}
	sort.SliceStable(of, func(i, j int) bool { return of[i].MemberCount > of[j].MemberCount })
	for i, t := range of {
		if i >= set.MetricTopicLabels {
			break
		}
		if t.ID == topicID {
			return t.Name
		}
	}
	return "other"
}

// noteTopicAssignments records new assignments: one metric sample and one
// topic_assigned log line each, and the evaluator rules waiting on a topic.
func (s *module) noteTopicAssignments(ctx context.Context, c *config.Config, m store.TopicMap, published []store.Topic, rows []store.TopicAssignment, origin string) {
	if len(rows) == 0 {
		return
	}
	set := s.workerTopicSettings(ctx).Applied
	names := map[string]string{}
	for _, t := range published {
		names[t.ID] = t.Name
	}
	units := map[[2]string]bool{}
	for _, a := range rows {
		s.CountTopicUnits(a.Facet, topicMetricLabel(set, published, a.Facet, a.TopicID), origin, 1)
		units[[2]string{a.TeamID, a.UnitID}] = true
		// One line per assignment while the map is live traffic; a fit's
		// first placement of a whole cohort is summarised by topics_fit.
		if origin != "online" {
			continue
		}
		// The topic by its ID only: a name is written by a model from the
		// units' content, so it stays behind topics:read in the API.
		attrs := []any{"map_id", m.ID, "facet", a.Facet, "topic_id", a.TopicID, "outlier", a.TopicID == "", "origin", origin, "unit_type", a.UnitType, "team", a.TeamID}
		if a.OrganizationID != "" {
			attrs = append(attrs, "organization", a.OrganizationID)
		}
		if a.UnitType == store.TopicUnitTrace {
			attrs = append(attrs, "trace_id", a.UnitID)
		} else {
			attrs = append(attrs, "session_id", a.UnitID)
		}
		s.Log().InfoContext(ctx, "topic_assigned", attrs...)
	}
	if m.Kind != store.TopicMapLive || !c.Features["eval_capture"] {
		return
	}
	for unit := range units {
		// The evaluators targeted at a topic.
		s.QueueTopicEvaluators(ctx, m, unit[0], unit[1])
	}
}

// unitTopicFacts are a unit's topics by facet, in every live map of its
// team and of its organization: what an evaluator's topic term may name.
func (s *module) unitTopicFacts(ctx context.Context, m store.TopicMap, team, unitID string) (map[string]querylang.UnitTopics, error) {
	assigned, err := s.Store().UnitTopics(ctx, team, []string{unitID}, store.TopicVisibility{Teams: []string{team}, Organization: m.OrganizationID})
	if err != nil {
		return nil, err
	}
	facts := map[string]querylang.UnitTopics{}
	for _, t := range assigned[unitID] {
		f := facts[t.Facet]
		if t.Outlier {
			f.Outlier = true
		} else {
			f.Names, f.IDs = append(f.Names, t.TopicName), append(f.IDs, t.TopicID)
		}
		facts[t.Facet] = f
	}
	return facts, nil
}

// topicMapAlert raises the alert of a map that paused itself (the budget,
// a provider refusal), through the alert rules when they are on.
func (s *module) topicMapAlert(ctx context.Context, m store.TopicMap, status, reason string) {
	// An organization map's alert is the organization's, not one team's.
	team, organization := m.TeamID, ""
	if m.Scope == store.TopicScopeOrganization {
		team, organization = "", m.OrganizationID
	}
	set := s.workerTopicSettings(ctx).Applied
	title, monitor := "Topics map paused: "+m.Name, "map_paused"
	if status == store.TopicMapPausedBudget {
		title, monitor = "Topics budget reached", "budget"
	}
	_, err := s.RaiseAlertSignal(ctx, eehooks.AlertSignal{Source: "topics", MonitorID: monitor, Name: "Topics", TeamID: team, OrganizationID: organization, Group: m.ID, Severity: "warning", Title: title,
		Detail: map[string]any{"map_id": m.ID, "map": m.Name, "status": status, "reason": reason, "organization": m.OrganizationID}, Channels: set.Findings.Channels})
	if err != nil && err != eehooks.ErrAlertRulesDisabled {
		s.Log().WarnContext(ctx, "topics_alert_failed", "map", m.ID, "error", err)
	}
}

// findingsTick runs the finding detectors when they are due on this
// replica (topics_findings); see findings.go.
func (s *module) findingsTick(ctx context.Context, c *config.Config, set config.AppliedTopics) {
	if !c.Features[topicsFindingsFlag] || !c.Features["alert_rules"] {
		return
	}
	st := s.st()
	st.mu.Lock()
	due := time.Since(st.findingsAt) >= set.Findings.Interval
	if due {
		st.findingsAt = time.Now()
	}
	st.mu.Unlock()
	if due {
		s.runTopicFindings(ctx, c, set)
	}
}
