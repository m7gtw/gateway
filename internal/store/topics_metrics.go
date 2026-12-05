package store

import (
	"context"
	"time"
)

// Per-topic figures: what a gateway knows about a topic's units
// without any instrumentation, read from the trace summaries and the spans
// joined to the assignments. This file is the database engine's read; the
// analytics store has its own (clickhousestore/topics.go) over the mirror
// of the assignments.

// TopicMetric is the figures of one topic's units in a window. TopicID is
// empty for the units assigned to no topic.
type TopicMetric struct {
	TopicID string `json:"topic_id"`
	// Units are the distinct units, Traces the trace rows read (equal for
	// a map of traces).
	Units  int64 `json:"units"`
	Traces int64 `json:"traces"`
	// CostUSD is the valued cost of the units; nil when no trace of the
	// topic has a known amount. Unknown is never zero.
	CostUSD       *string `json:"cost_usd,omitempty"`
	DurationP50US int64   `json:"duration_p50_us"`
	DurationP95US int64   `json:"duration_p95_us"`
	// Errors counts the traces with a span in error.
	Errors       int64 `json:"errors"`
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	// EvalPassed and EvalFailed count evaluation results of the units.
	EvalPassed int64 `json:"eval_passed"`
	EvalFailed int64 `json:"eval_failed"`
}

// TopicDeployment is the figures of one model deployment inside a topic.
type TopicDeployment struct {
	Model         string  `json:"model"`
	Provider      string  `json:"provider"`
	Requests      int64   `json:"requests"`
	CostUSD       *string `json:"cost_usd,omitempty"`
	AvgCostUSD    *string `json:"avg_cost_usd,omitempty"`
	DurationP95US int64   `json:"duration_p95_us"`
	Errors        int64   `json:"errors"`
}

// TopicMetricsQuery selects the units of one map and facet in a window.
type TopicMetricsQuery struct {
	Map      TopicMap
	Facet    string
	From, To time.Time
	// Teams bounds the rows to the reader's teams (nil: every team of the
	// map).
	Teams []string
	// TopicID narrows a deployment read to one topic.
	TopicID string
}

func topicUnitColumn(unit string) string {
	if unit == TopicUnitTrace {
		return "s.trace_id"
	}
	return "s.session_id"
}

// topicAssignmentScope is a reader scope (the text[] parameter p, NULL for
// every team) over assignment rows, which carry the organization of the map
// they were made for: a team's rows, an organization's
// (store.OrganizationScope) or one team's rows of one organization
// (store.OrganizationTeamScope).
func topicAssignmentScope(alias, p string) string {
	return `(` + p + `::text[] IS NULL OR ` + alias + `team_id=ANY(` + p + `::text[]) OR ('org:'||` + alias + `organization_id)=ANY(` + p + `::text[]) OR ('org:'||` + alias + `organization_id||'/'||` + alias + `team_id)=ANY(` + p + `::text[]))`
}

// TopicMetrics computes the figures of each topic of a map's facet from
// the trace summaries of its assigned units. The duration of a trace is
// its last span's end minus its first span's start, as in the explorer, so
// a topic's p95 equals the explorer's for the same filter.
func (s *Store) TopicMetrics(ctx context.Context, q TopicMetricsQuery) ([]TopicMetric, error) {
	if q.Teams != nil && len(q.Teams) == 0 {
		return []TopicMetric{}, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT topic_id,count(DISTINCT (team_id,unit_id)),count(*),sum(cost_usd)::text,
 coalesce(percentile_disc(0.5) WITHIN GROUP (ORDER BY d),0)::bigint,coalesce(percentile_disc(0.95) WITHIN GROUP (ORDER BY d),0)::bigint,
 count(*) FILTER (WHERE errors>0),coalesce(sum(input_tokens),0)::bigint,coalesce(sum(output_tokens),0)::bigint,coalesce(sum(eval_passed),0)::bigint,coalesce(sum(eval_failed),0)::bigint
FROM (SELECT a.topic_id,a.team_id,a.unit_id,s.cost_usd,(extract(epoch FROM s.last_at - s.first_at) * 1000000) AS d,s.errors,s.input_tokens,s.output_tokens,s.eval_passed,s.eval_failed
 FROM gateway_topic_assignments a JOIN gateway_trace_summaries s ON s.team_id=a.team_id AND `+topicUnitColumn(q.Map.Unit)+`=a.unit_id
 WHERE a.map_id=$1 AND a.facet=$2 AND s.first_at>=$3 AND s.first_at<$4 AND `+topicAssignmentScope("a.", "$5")+`
  AND (`+noOrganization("s.organization_id")+` OR s.organization_id=a.organization_id)) x GROUP BY topic_id`, q.Map.ID, q.Facet, q.From, q.To, q.Teams)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TopicMetric{}
	for rows.Next() {
		var m TopicMetric
		if err := rows.Scan(&m.TopicID, &m.Units, &m.Traces, &m.CostUSD, &m.DurationP50US, &m.DurationP95US, &m.Errors, &m.InputTokens, &m.OutputTokens, &m.EvalPassed, &m.EvalFailed); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// TopicDeployments computes, for one topic, the requests, cost and p95 of
// each model deployment (the alias and the provider that served it), from
// the request spans of the topic's units. The gateway's own helper and
// evaluation calls are left out.
func (s *Store) TopicDeployments(ctx context.Context, q TopicMetricsQuery) ([]TopicDeployment, error) {
	if q.Teams != nil && len(q.Teams) == 0 {
		return []TopicDeployment{}, nil
	}
	// Driven from the topic's assignments: each unit's request spans are
	// read by the span table's own key (trace) or its session index.
	rows, err := s.pool.Query(ctx, `SELECT coalesce(s.model,''),coalesce(s.provider,''),count(*),sum(s.cost_usd)::text,avg(s.cost_usd)::text,coalesce(percentile_disc(0.95) WITHIN GROUP (ORDER BY s.duration_us),0)::bigint,count(*) FILTER (WHERE s.status='error')
FROM gateway_topic_assignments a JOIN gateway_spans s ON s.team_id=a.team_id AND `+topicUnitColumn(q.Map.Unit)+`=a.unit_id AND s.kind='request'
WHERE a.map_id=$1 AND a.facet=$2 AND a.topic_id=$6 AND s.origin NOT IN ('helper','evaluation') AND s.started_at>=$3 AND s.started_at<$4 AND `+topicAssignmentScope("a.", "$5")+`
 AND (`+noOrganization("s.organization_id")+` OR s.organization_id=a.organization_id)
GROUP BY 1,2 ORDER BY 3 DESC,1,2 LIMIT 50`, q.Map.ID, q.Facet, q.From, q.To.Add(RelatedWindow), q.Teams, q.TopicID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TopicDeployment{}
	for rows.Next() {
		var d TopicDeployment
		if err := rows.Scan(&d.Model, &d.Provider, &d.Requests, &d.CostUSD, &d.AvgCostUSD, &d.DurationP95US, &d.Errors); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// TopicTrendPoint is a topic's units of one day.
type TopicTrendPoint struct {
	Day   time.Time `json:"day"`
	Units int64     `json:"units"`
}

// TopicTrend counts a topic's units per UTC day of their start.
func (s *Store) TopicTrend(ctx context.Context, mapID, facet, topicID string, from, to time.Time) ([]TopicTrendPoint, error) {
	rows, err := s.pool.Query(ctx, `SELECT date_trunc('day',unit_start AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',count(*) FROM gateway_topic_assignments WHERE map_id=$1 AND facet=$2 AND topic_id=$3 AND unit_start>=$4 AND unit_start<$5 GROUP BY 1 ORDER BY 1`, mapID, facet, topicID, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TopicTrendPoint{}
	for rows.Next() {
		var p TopicTrendPoint
		if err := rows.Scan(&p.Day, &p.Units); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// TopicLabelShares counts a map's assigned units of a fixed-label facet by
// label in a window: the share of Negative sentiment a finding reads.
func (s *Store) TopicLabelShares(ctx context.Context, mapID, facet string, from, to time.Time) (map[string]int64, error) {
	rows, err := s.pool.Query(ctx, `SELECT t.label,count(*) FROM gateway_topic_assignments a JOIN gateway_topics t ON t.id=a.topic_id WHERE a.map_id=$1 AND a.facet=$2 AND a.unit_start>=$3 AND a.unit_start<$4 AND t.label<>'' GROUP BY t.label`, mapID, facet, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var label string
		var n int64
		if err := rows.Scan(&label, &n); err != nil {
			return nil, err
		}
		out[label] = n
	}
	return out, rows.Err()
}

// TopicUnitCountsByWindow counts each topic's units of a map and facet
// whose start is in the window, from the assignments alone (no span read).
func (s *Store) TopicUnitCountsByWindow(ctx context.Context, mapID, facet string, from, to time.Time) (map[string]int64, error) {
	rows, err := s.pool.Query(ctx, `SELECT topic_id,count(*) FROM gateway_topic_assignments WHERE map_id=$1 AND facet=$2 AND unit_start>=$3 AND unit_start<$4 GROUP BY topic_id`, mapID, facet, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var n int64
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}
