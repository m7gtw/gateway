package topicsapi

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/ee/topics"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// Findings (flag topics_findings). Two families, both raised as
// alerts through the alert rules: one alert per root cause (the
// finding's kind and its subject), reopened when it returns, resolved by
// the system when a pass no longer finds it, delivered to the configured
// channels, with its impact and evidence traces. No finding calls a model
// and none reads content.
//
//   - topic findings (source topics) read the assignments and the figures
//     of live maps: a new topic, a topic whose share, spend, p95 or error
//     rate jumped against the previous window, a growing Issues topic,
//     negative sentiment above a share, a falling pass rate;
//   - cost and reliability findings (source insights) read stored spans
//     and need no map: large prompts never served from the provider's
//     prompt cache, large tool results carried into the next call, verbose
//     answers, recurring tool errors, retry loops, and the spend of failed
//     traces.

// topicFindingKinds describes each finding for the API and the console.
var topicFindingKinds = []map[string]string{
	{"kind": "new_topic", "source": "topics", "impact": "units", "summary": "A topic first seen in the window already holds many units."},
	{"kind": "share_spike", "source": "topics", "impact": "units", "summary": "A topic's share of its facet grew against the previous window."},
	{"kind": "spend_spike", "source": "topics", "impact": "spend", "summary": "A topic's spend grew against the previous window."},
	{"kind": "latency_spike", "source": "topics", "impact": "units", "summary": "A topic's p95 duration grew against the previous window."},
	{"kind": "error_spike", "source": "topics", "impact": "units", "summary": "A topic's error rate grew against the previous window."},
	{"kind": "issue_growing", "source": "topics", "impact": "units", "summary": "A topic of the Issues facet holds more units than in the previous window."},
	{"kind": "negative_sentiment", "source": "topics", "impact": "units", "summary": "The share of Negative units of the Sentiment facet is above the threshold."},
	{"kind": "pass_rate_drop", "source": "topics", "impact": "units", "summary": "A topic's evaluation pass rate fell against the previous window."},
	{"kind": "uncached_prompts", "source": "insights", "impact": "recoverable spend", "summary": "Large prompts of a model were sent repeatedly and none was read from the provider's prompt cache."},
	{"kind": "large_tool_results", "source": "insights", "impact": "recoverable spend", "summary": "A tool's results add many input tokens to the call after them."},
	{"kind": "verbose_output", "source": "insights", "impact": "recoverable spend", "summary": "Answers of a model are many times longer than its median."},
	{"kind": "tool_errors", "source": "insights", "impact": "calls", "summary": "Calls of one tool keep failing."},
	{"kind": "retry_loop", "source": "insights", "impact": "calls", "summary": "Traces repeat the same tool call many times in a row."},
	{"kind": "wasted_spend", "source": "insights", "impact": "wasted spend", "summary": "The valued cost of traces that ended in error; each call counted once, a lower bound under sampling."},
}

func (s *module) listTopicFindingKinds(w http.ResponseWriter, r *http.Request) {
	c := s.Config(r)
	if !c.Features[topicsFindingsFlag] && !s.topicsOn(c) {
		s.Problem(w, 404, "feature_disabled", "Topics findings are disabled")
		return
	}
	if !s.RequireSession(w, r, false) {
		return
	}
	set := s.topicSettings(r.Context()).Applied.Findings
	s.JSON(w, 200, map[string]any{"enabled": c.Features[topicsFindingsFlag] && c.Features["alert_rules"], "kinds": topicFindingKinds,
		"thresholds": map[string]any{"interval": set.Interval.String(), "window": set.Window.String(), "min_units": set.MinUnits, "spike_ratio": set.SpikeRatio, "negative_share": set.NegativeShare, "pass_rate_drop": set.PassRateDrop,
			"cache_prefix_tokens": set.CachePrefixTokens, "large_tool_result_tokens": set.LargeToolResultTokens, "verbose_ratio": set.VerboseRatio, "tool_error_min": set.ToolErrorMin, "retry_loop_min": set.RetryLoopMin, "min_impact_usd": set.MinImpactUSD,
			"severity": set.Severity, "channels": set.Channels},
		"alerts": "Findings are alerts with source topics or insights: GET /api/v1/admin/alerts"})
}

// finding is one thing a pass found. team owns it; for an organization
// map, team is "org:<organization>" (store.OrganizationScope) and the
// alert is the organization's, never one of its teams'.
type finding struct {
	source, kind, team string
	// monitor scopes the alert's identity (the kind, and for a topic
	// finding its map); group is the root cause within it.
	monitor, group string
	title          string
	detail         map[string]any
}

// findingsPass collects the findings of one pass and, at its end, raises
// them and resolves the ones that are gone.
type findingsPass struct {
	s     *module
	set   config.AppliedTopicsFindings
	found []finding
	// monitors are every (source, monitor, team) this pass looked at: the
	// alerts of one that found nothing are resolved.
	monitors map[[3]string]bool
}

func (p *findingsPass) looked(source, monitor, team string) {
	p.monitors[[3]string{source, monitor, team}] = true
}

func (p *findingsPass) add(f finding) {
	p.looked(f.source, f.monitor, f.team)
	p.found = append(p.found, f)
}

// findingOwner is the owner part of an alert signal: a team, or an
// organization for the owner "org:<organization>".
func findingOwner(owner string) (team, organization string) {
	if org, ok := strings.CutPrefix(owner, "org:"); ok {
		return "", org
	}
	return owner, ""
}

// findingGroup qualifies a root cause by its owner. Findings of every team
// share one rule per kind (insights:tool_errors), so a group (a model, a
// tool name) is the owner's own: two teams with the same tool raise two
// alerts, and one team's quiet pass resolves only its own.
// A group longer than an alert keeps (256 characters) is cut here, on
// both the raise and the firing list, so the stored key matches.
func findingGroup(owner, group string) string { return truncateAlertText(owner+"/"+group, 256) }

func (p *findingsPass) finish(ctx context.Context) {
	firing := map[[3]string][]string{}
	for _, f := range p.found {
		key := [3]string{f.source, f.monitor, f.team}
		group := findingGroup(f.team, f.group)
		firing[key] = append(firing[key], group)
		f.detail["finding"] = f.kind
		team, organization := findingOwner(f.team)
		if _, err := p.s.RaiseAlertSignal(ctx, eehooks.AlertSignal{Source: f.source, MonitorID: f.monitor, Name: findingName(f.kind), TeamID: team, OrganizationID: organization, Group: group, Severity: p.set.Severity, Title: f.title, Detail: f.detail, Channels: p.set.Channels}); err != nil && ctx.Err() == nil {
			p.s.Log().WarnContext(ctx, "topics_finding_not_raised", "kind", f.kind, "team", team, "organization", organization, "error", err)
		}
	}
	for key := range p.monitors {
		groups := firing[key]
		if groups == nil {
			groups = []string{}
		}
		team, organization := findingOwner(key[2])
		if err := p.s.ResolveAlertSignal(ctx, eehooks.AlertSignal{Source: key[0], MonitorID: key[1], TeamID: team, OrganizationID: organization, GroupPrefix: findingGroup(key[2], "")}, groups); err != nil && ctx.Err() == nil {
			p.s.Log().WarnContext(ctx, "topics_finding_not_resolved", "monitor", key[1], "error", err)
		}
	}
}

func findingName(kind string) string {
	for _, k := range topicFindingKinds {
		if k["kind"] == kind {
			return "Finding: " + kind
		}
	}
	return "Finding"
}

// runTopicFindings is one pass of both families. It returns how many
// findings the pass raised or kept open, and how many monitors it looked
// at.
func (s *module) runTopicFindings(ctx context.Context, c *config.Config, set config.AppliedTopics) (found, monitors int) {
	pass := &findingsPass{s: s, set: set.Findings, monitors: map[[3]string]bool{}}
	to := time.Now()
	from := to.Add(-set.Findings.Window)
	if s.topicsOn(c) {
		maps, err := s.Store().ListTopicMaps(ctx, store.TopicVisibility{All: true})
		if err == nil {
			for _, m := range maps {
				if m.Kind == store.TopicMapLive && m.LastFitAt != nil {
					s.topicMapFindings(ctx, pass, m, from, to)
				}
			}
		}
	}
	teams, err := s.Store().ListTeams(ctx)
	if err == nil {
		for _, team := range teams {
			if ctx.Err() != nil {
				return len(pass.found), len(pass.monitors)
			}
			s.insightFindings(ctx, c, pass, team.ID, from, to)
		}
	}
	pass.finish(ctx)
	return len(pass.found), len(pass.monitors)
}

func ratio(now, before float64) float64 {
	if before <= 0 {
		return math.Inf(1)
	}
	return now / before
}

// topicMapFindings reads one live map's figures in the window and in the
// one before it.
func (s *module) topicMapFindings(ctx context.Context, pass *findingsPass, m store.TopicMap, from, to time.Time) {
	set := pass.set
	// The owner of the map owns its findings: its team, or its
	// organization for an organization map (never one of its teams, which
	// would show the others' topics and samples to that team's readers).
	team := m.TeamID
	if m.Scope == store.TopicScopeOrganization {
		team = store.OrganizationScope(m.OrganizationID)
	} else if m.OrganizationID != "" {
		// A map whose team left the organization it was made in stays
		// there, unworked: its figures are that organization's, and an
		// alert raised for the team would land in its new organization.
		if now, err := s.Store().TeamOrganization(ctx, m.TeamID); err != nil || now != m.OrganizationID {
			if err == nil {
				// What it raised before the move is resolved: looked at,
				// nothing firing.
				for _, kind := range []string{"new_topic", "share_spike", "spend_spike", "latency_spike", "error_spike", "issue_growing", "pass_rate_drop", "negative_sentiment"} {
					pass.looked("topics", kind+":"+m.ID, team)
				}
			}
			return
		}
	}
	access := topicsAccess{read: store.TopicVisibility{All: true}}
	span := to.Sub(from)
	for _, facet := range m.Facets {
		list, err := s.Store().ListTopics(ctx, m.ID, facet, false, false)
		if err != nil {
			continue
		}
		now, err := s.topicMetrics(ctx, access, m, facet, from, to)
		if err != nil {
			continue
		}
		before, err := s.topicMetrics(ctx, access, m, facet, from.Add(-span), from)
		if err != nil {
			continue
		}
		index := func(rows []store.TopicMetric) (map[string]store.TopicMetric, int64) {
			out, total := map[string]store.TopicMetric{}, int64(0)
			for _, r := range rows {
				out[r.TopicID] = r
				if r.TopicID != "" {
					total += r.Units
				}
			}
			return out, total
		}
		cur, curTotal := index(now)
		prev, prevTotal := index(before)
		kinds := []string{"new_topic", "share_spike", "spend_spike", "latency_spike", "error_spike", "issue_growing", "pass_rate_drop"}
		for _, kind := range kinds {
			pass.looked("topics", kind+":"+m.ID, team)
		}
		evidence := func(topicID string) []store.AlertSample {
			rows, err := s.Store().ListTopicAssignments(ctx, store.TopicAssignmentFilter{MapID: m.ID, Facet: facet, TopicID: topicID, Limit: 5})
			if err != nil {
				return nil
			}
			out := []store.AlertSample{}
			for _, a := range rows {
				sample := store.AlertSample{At: a.UnitStart, Team: a.TeamID}
				if a.UnitType == store.TopicUnitTrace {
					sample.TraceID = a.UnitID
				} else {
					sample.Name = a.UnitID
				}
				out = append(out, sample)
			}
			return out
		}
		for _, t := range list {
			c, p := cur[t.ID], prev[t.ID]
			if t.FindingsMuted || t.Kind == store.TopicKindGroup {
				continue
			}
			for _, sig := range topicSignals(set, facet, t, c, p, curTotal, prevTotal, from) {
				detail := map[string]any{"map_id": m.ID, "map": m.Name, "facet": facet, "topic_id": t.ID, "topic": t.Name, "metric": sig.metric, "value": sig.value, "previous": sig.previous, "threshold": set.SpikeRatio, "units": c.Units,
					"window_from": from.UTC().Format(time.RFC3339), "window_to": to.UTC().Format(time.RFC3339), "samples": evidence(t.ID), "query": (&querylang.Expr{Kind: querylang.KindTopic, Topic: querylang.TopicTerm{Mode: querylang.TopicID, Value: t.ID}}).String()}
				if c.CostUSD != nil {
					detail["spend_usd"] = *c.CostUSD
				}
				pass.add(finding{source: "topics", kind: sig.kind, team: team, monitor: sig.kind + ":" + m.ID, group: t.ID, title: sig.title, detail: detail})
			}
		}
		if facet == topics.FacetSentiment && set.NegativeShare > 0 {
			pass.looked("topics", "negative_sentiment:"+m.ID, team)
			labels, err := s.Store().TopicLabelShares(ctx, m.ID, facet, from, to)
			var total int64
			for _, n := range labels {
				total += n
			}
			if err == nil && total >= int64(set.MinUnits) {
				if share := float64(labels["Negative"]) / float64(total); share >= set.NegativeShare {
					pass.add(finding{source: "topics", kind: "negative_sentiment", team: team, monitor: "negative_sentiment:" + m.ID, group: m.ID, title: fmt.Sprintf("Negative sentiment is %.0f%% of %s", 100*share, m.Name),
						detail: map[string]any{"map_id": m.ID, "map": m.Name, "facet": facet, "metric": "negative_share", "value": share, "threshold": set.NegativeShare, "units": labels["Negative"], "window_from": from.UTC().Format(time.RFC3339), "window_to": to.UTC().Format(time.RFC3339)}})
				}
			}
		}
	}
}

// topicSignal is one finding about a topic.
type topicSignal struct {
	kind, title, metric string
	value, previous     float64
}

// topicSignals compares a topic's figures of the window (c) with the
// window before it (p) and returns what changed enough to be a finding.
// A topic under min_units says nothing; spikes need a previous window
// that was itself established, so a topic's first units are a new topic,
// not a spike.
func topicSignals(set config.AppliedTopicsFindings, facet string, t store.Topic, c, p store.TopicMetric, curTotal, prevTotal int64, from time.Time) []topicSignal {
	var out []topicSignal
	if c.Units < int64(set.MinUnits) {
		return nil
	}
	raise := func(kind, title, metric string, value, previous float64) {
		out = append(out, topicSignal{kind, title, metric, value, previous})
	}
	share, prevShare := 0.0, 0.0
	if curTotal > 0 {
		share = float64(c.Units) / float64(curTotal)
	}
	if prevTotal > 0 {
		prevShare = float64(p.Units) / float64(prevTotal)
	}
	established := p.Units >= int64(max(set.MinUnits/2, 1))
	switch {
	case !t.FirstSeenAt.Before(from):
		raise("new_topic", fmt.Sprintf("New topic %q holds %d units", t.Name, c.Units), "units", float64(c.Units), 0)
	case established && ratio(share, prevShare) >= set.SpikeRatio:
		raise("share_spike", fmt.Sprintf("Topic %q grew from %.0f%% to %.0f%% of %s", t.Name, 100*prevShare, 100*share, facet), "share", share, prevShare)
	}
	if facet == topics.FacetIssues && p.Units > 0 && ratio(float64(c.Units), float64(p.Units)) >= set.SpikeRatio {
		raise("issue_growing", fmt.Sprintf("Issue %q grew from %d to %d units", t.Name, p.Units, c.Units), "units", float64(c.Units), float64(p.Units))
	}
	if !established {
		return out
	}
	spend, prevSpend := costOf(c.CostUSD), costOf(p.CostUSD)
	if spend >= set.MinImpactUSD && prevSpend > 0 && ratio(spend, prevSpend) >= set.SpikeRatio {
		raise("spend_spike", fmt.Sprintf("Topic %q spend grew from $%.4f to $%.4f", t.Name, prevSpend, spend), "spend_usd", spend, prevSpend)
	}
	if p.DurationP95US > 0 && ratio(float64(c.DurationP95US), float64(p.DurationP95US)) >= set.SpikeRatio {
		raise("latency_spike", fmt.Sprintf("Topic %q p95 grew from %d ms to %d ms", t.Name, p.DurationP95US/1000, c.DurationP95US/1000), "duration_p95_us", float64(c.DurationP95US), float64(p.DurationP95US))
	}
	rate, prevRate := float64(c.Errors)/float64(max(c.Traces, 1)), float64(p.Errors)/float64(max(p.Traces, 1))
	if c.Errors > 0 && (prevRate == 0 && rate >= 0.1 || prevRate > 0 && ratio(rate, prevRate) >= set.SpikeRatio) {
		raise("error_spike", fmt.Sprintf("Topic %q error rate grew from %.0f%% to %.0f%%", t.Name, 100*prevRate, 100*rate), "error_rate", rate, prevRate)
	}
	judged, prevJudged := c.EvalPassed+c.EvalFailed, p.EvalPassed+p.EvalFailed
	if judged >= int64(set.MinUnits) && prevJudged >= int64(set.MinUnits) && set.PassRateDrop > 0 {
		pr, prevPR := float64(c.EvalPassed)/float64(judged), float64(p.EvalPassed)/float64(prevJudged)
		if prevPR-pr >= set.PassRateDrop {
			raise("pass_rate_drop", fmt.Sprintf("Topic %q pass rate fell from %.0f%% to %.0f%%", t.Name, 100*prevPR, 100*pr), "pass_rate", pr, prevPR)
		}
	}
	return out
}

func costOf(v *string) float64 {
	if v == nil {
		return 0
	}
	f, _ := strconv.ParseFloat(*v, 64)
	return f
}

const (
	// insightSpanPages bounds the spans one team's pass reads, newest
	// first, in pages of 200.
	insightSpanPages = 25
	// insightGroups bounds the findings one detector raises per team.
	insightGroups = 5
)

// insightFindings runs the cost and reliability detectors over one team's
// stored spans of the window, on the engine that holds them. They read
// typed span fields only: tokens, cost, status, kind and names.
func (s *module) insightFindings(ctx context.Context, c *config.Config, pass *findingsPass, team string, from, to time.Time) {
	set := pass.set
	kinds := []string{"uncached_prompts", "large_tool_results", "verbose_output", "tool_errors", "retry_loop", "wasted_spend"}
	q := store.TraceQuery{Scope: store.TraceScopeSpans, Teams: []string{team}, From: from, To: to, Limit: 200, Attributes: true,
		Expr: querylang.Or(querylang.TermExpr(querylang.Term{Field: "span.kind", Op: querylang.TermEq, Value: "request"}), querylang.TermExpr(querylang.Term{Field: "span.kind", Op: querylang.TermEq, Value: "tool"}))}
	var spans []store.SpanRow
	for page := 0; page < insightSpanPages; page++ {
		rows, err := s.ExplorerSpans(ctx, q)
		if err != nil {
			return
		}
		spans = append(spans, rows...)
		if len(rows) < 200 {
			break
		}
		last := rows[len(rows)-1]
		after := store.SpanCursor(last)
		q.After = &after
	}
	if len(spans) == 0 {
		return
	}
	for _, kind := range kinds {
		pass.looked("insights", kind, team)
	}
	window := map[string]any{"window_from": from.UTC().Format(time.RFC3339), "window_to": to.UTC().Format(time.RFC3339), "spans_read": len(spans)}
	for _, f := range spanFindings(set, team, spans, window) {
		pass.add(f)
	}
	// Wasted spend: the valued cost of the traces that ended in error,
	// from the trace summaries (each call counted once).
	failed, err := s.ExplorerStats(ctx, store.TraceQuery{Scope: store.TraceScopeTraces, Teams: []string{team}, From: from, To: to,
		Terms: []store.TraceTerm{{Field: "status", Op: store.TermEq, Value: "error"}, {Field: "origin", Op: store.TermEq, Value: "helper", Negate: true}, {Field: "origin", Op: store.TermEq, Value: "evaluation", Negate: true}}})
	if f, ok := wastedSpendFinding(set, team, failed, window); err == nil && ok {
		pass.add(f)
	}
	_ = c
}

// wastedSpendFinding is the finding of the failed traces' valued cost.
func wastedSpendFinding(set config.AppliedTopicsFindings, team string, failed store.TraceStats, window map[string]any) (finding, bool) {
	if costOf(failed.CostUSD) < set.MinImpactUSD || failed.Rows < int64(max(set.MinUnits/4, 3)) {
		return finding{}, false
	}
	detail := map[string]any{"metric": "wasted_spend_usd", "value": costOf(failed.CostUSD), "threshold": set.MinImpactUSD, "traces": failed.Rows, "impact": "The exact valued cost of the failed traces of the window; a lower bound when spans are sampled.", "query": "status:error"}
	for k, v := range window {
		detail[k] = v
	}
	return finding{source: "insights", kind: "wasted_spend", team: team, monitor: "wasted_spend", group: "failed_traces", title: fmt.Sprintf("$%.4f spent on %d traces that ended in error", costOf(failed.CostUSD), failed.Rows), detail: detail}, true
}

// spanFindings runs the detectors that read a team's request and tool
// spans of the window. It reads typed span fields only and calls nothing.
func spanFindings(set config.AppliedTopicsFindings, team string, spans []store.SpanRow, window map[string]any) []finding {
	var found []finding
	pass := struct{ add func(finding) }{add: func(f finding) { found = append(found, f) }}
	detail := func(extra map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range window {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	sample := func(sp store.SpanRow) store.AlertSample {
		return store.AlertSample{At: sp.StartedAt, RequestID: sp.RequestID, TraceID: sp.TraceID, SpanID: sp.SpanID, Team: sp.TeamID, Name: sp.Name, Model: sp.Model, Provider: sp.Provider, DurationMS: sp.DurationUS / 1000}
	}
	tokens := func(v *int64) int64 {
		if v == nil {
			return 0
		}
		return *v
	}
	toolName := func(sp store.SpanRow) string {
		var attrs map[string]any
		if json.Unmarshal(sp.Attributes, &attrs) == nil {
			if name, _ := attrs["tool"].(string); name != "" {
				return name
			}
		}
		return sp.Name
	}
	app := func(sp store.SpanRow) bool {
		return sp.Kind == store.SpanKindRequest && !corekit.ContainsString(topicExcludedOrigins, sp.Origin) && sp.Model != ""
	}

	// Large prompts of a model, none read from the prompt cache.
	type modelAgg struct {
		calls, cached int
		input         int64
		cost          float64
		outputs       []int64
		samples       []store.AlertSample
	}
	byModel := map[string]*modelAgg{}
	for _, sp := range spans {
		if !app(sp) {
			continue
		}
		a := byModel[sp.Model]
		if a == nil {
			a = &modelAgg{}
			byModel[sp.Model] = a
		}
		if out := tokens(sp.OutputTokens); out > 0 {
			a.outputs = append(a.outputs, out)
		}
		if tokens(sp.InputTokens) < int64(set.CachePrefixTokens) {
			continue
		}
		a.calls++
		a.input += tokens(sp.InputTokens)
		a.cost += costOf(sp.CostUSD)
		if tokens(sp.CacheReadTokens) > 0 {
			a.cached++
		}
		if len(a.samples) < 5 {
			a.samples = append(a.samples, sample(sp))
		}
	}
	models := make([]string, 0, len(byModel))
	for m := range byModel {
		models = append(models, m)
	}
	sort.Slice(models, func(i, j int) bool { return byModel[models[i]].cost > byModel[models[j]].cost })
	raised := 0
	for _, m := range models {
		a := byModel[m]
		if a.calls < set.MinUnits || a.cached > 0 || a.cost < set.MinImpactUSD || raised >= insightGroups {
			continue
		}
		raised++
		pass.add(finding{source: "insights", kind: "uncached_prompts", team: team, monitor: "uncached_prompts", group: m, title: fmt.Sprintf("%d large prompts of %s, none read from the prompt cache", a.calls, m),
			detail: detail(map[string]any{"model": m, "metric": "uncached_calls", "value": a.calls, "threshold": set.MinUnits, "input_tokens": a.input, "spend_usd": a.cost,
				"impact": "Up to the input share of this spend is recoverable when the shared prefix of these prompts is cached by the provider.", "samples": a.samples})})
	}

	// Verbose answers: output tokens many times the model's median.
	raised = 0
	for _, m := range models {
		a := byModel[m]
		if len(a.outputs) < set.MinUnits || raised >= insightGroups {
			continue
		}
		sorted := append([]int64(nil), a.outputs...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
		median := sorted[len(sorted)/2]
		limit := float64(median) * set.VerboseRatio
		var over int
		var excess int64
		var samples []store.AlertSample
		for _, sp := range spans {
			if out := tokens(sp.OutputTokens); app(sp) && sp.Model == m && median > 0 && float64(out) >= limit {
				over++
				excess += out - median
				if len(samples) < 5 {
					samples = append(samples, sample(sp))
				}
			}
		}
		if over >= max(set.MinUnits/4, 3) {
			raised++
			pass.add(finding{source: "insights", kind: "verbose_output", team: team, monitor: "verbose_output", group: m, title: fmt.Sprintf("%d answers of %s are over %.0fx its median length", over, m, set.VerboseRatio),
				detail: detail(map[string]any{"model": m, "metric": "verbose_calls", "value": over, "threshold": set.VerboseRatio, "median_output_tokens": median, "excess_output_tokens": excess, "samples": samples})})
		}
	}

	// Per trace, in time order: tool errors, retry loops, tool results that
	// swell the next call.
	byTrace := map[string][]store.SpanRow{}
	for _, sp := range spans {
		byTrace[sp.TraceID] = append(byTrace[sp.TraceID], sp)
	}
	type toolAgg struct {
		errors, loops, swollen  int
		added                   int64
		errSamples, loopSamples []store.AlertSample
		bigSamples              []store.AlertSample
	}
	tools := map[string]*toolAgg{}
	tool := func(name string) *toolAgg {
		if tools[name] == nil {
			tools[name] = &toolAgg{}
		}
		return tools[name]
	}
	for _, list := range byTrace {
		sort.SliceStable(list, func(i, j int) bool { return list[i].StartedAt.Before(list[j].StartedAt) })
		streak, streakName := 0, ""
		var lastInput int64 = -1
		pendingTool := ""
		var pendingSpan store.SpanRow
		for _, sp := range list {
			switch {
			case sp.Kind == "tool":
				name := toolName(sp)
				a := tool(name)
				if sp.Status == "error" {
					a.errors++
					if len(a.errSamples) < 5 {
						a.errSamples = append(a.errSamples, sample(sp))
					}
				}
				if name == streakName {
					streak++
				} else {
					streak, streakName = 1, name
				}
				if streak == set.RetryLoopMin {
					a.loops++
					if len(a.loopSamples) < 5 {
						a.loopSamples = append(a.loopSamples, sample(sp))
					}
				}
				pendingTool, pendingSpan = name, sp
			case app(sp):
				in := tokens(sp.InputTokens)
				if pendingTool != "" && lastInput >= 0 && in-lastInput >= int64(set.LargeToolResultTokens) {
					a := tool(pendingTool)
					a.swollen++
					a.added += in - lastInput
					if len(a.bigSamples) < 5 {
						a.bigSamples = append(a.bigSamples, sample(pendingSpan))
					}
				}
				lastInput, pendingTool = in, ""
			}
		}
	}
	names := make([]string, 0, len(tools))
	for name := range tools {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		a := tools[name]
		if a.errors >= set.ToolErrorMin {
			pass.add(finding{source: "insights", kind: "tool_errors", team: team, monitor: "tool_errors", group: name, title: fmt.Sprintf("Tool %s failed %d times", name, a.errors),
				detail: detail(map[string]any{"tool": name, "metric": "tool_errors", "value": a.errors, "threshold": set.ToolErrorMin, "samples": a.errSamples})})
		}
		if a.loops > 0 {
			pass.add(finding{source: "insights", kind: "retry_loop", team: team, monitor: "retry_loop", group: name, title: fmt.Sprintf("Tool %s was called %d or more times in a row in %d traces", name, set.RetryLoopMin, a.loops),
				detail: detail(map[string]any{"tool": name, "metric": "retry_loops", "value": a.loops, "threshold": set.RetryLoopMin, "samples": a.loopSamples})})
		}
		if a.swollen >= max(set.MinUnits/4, 3) {
			pass.add(finding{source: "insights", kind: "large_tool_results", team: team, monitor: "large_tool_results", group: name, title: fmt.Sprintf("Results of tool %s added %d input tokens to the calls after them", name, a.added),
				detail: detail(map[string]any{"tool": name, "metric": "added_input_tokens", "value": a.added, "threshold": set.LargeToolResultTokens, "calls": a.swollen, "samples": a.bigSamples})})
		}
	}

	return found
}
