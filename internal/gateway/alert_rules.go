package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// Alert rules (features.alert_rules).
//
// A realtime rule is matched in memory against each request log row as it
// is recorded and against each span as the span writer builds it; a match
// is only offered to a bounded queue, so the request path does no I/O. A
// scheduled rule is a bounded scan over its window: every replica looks for
// due rules each tick, and a rule's database lease lets one replica scan it
// at a time. Both end in store.RaiseAlert, which folds a finding into the
// active alert of its rule and group and notifies at most once per cooldown.
//
// Alerts are part of the gateway's own telemetry: each transition is an
// alert_rule log line (stdout and OTLP) with the rule, the scope and the
// identity hierarchy, and a gateway_alert_rule_alerts_total sample; a match
// keeps the request, trace and span IDs of what matched.

const (
	alertRuleLease       = 2 * time.Minute
	alertRuleScanTimeout = 15 * time.Second
	alertRulesPerTick    = 50
	alertRuleGroups      = 50
	alertRuleFiring      = 20
	alertRuleSamples     = 5
	alertMatchQueue      = 2048
	alertMatchFold       = time.Second
	alertMatchWriteLimit = 5 * time.Second
	// alertScanWriteLimit bounds the writes of one finished scan (up to
	// alertRuleFiring raises, the resolve and the finish).
	alertScanWriteLimit = 20 * time.Second
	// alertRulesPerOwner bounds the scans of one team or organization per
	// tick, so one tenant's rules cannot take every slot.
	alertRulesPerOwner    = 10
	alertResolvedKeep     = 90 * 24 * time.Hour
	alertMaintenanceEvery = time.Hour
)

// alertRuleEngine is the in-memory side of the rules.
type alertRuleEngine struct {
	// realtime is the compiled realtime rule set; nil when the feature is
	// off or no realtime rule exists, so the hooks cost one atomic load.
	realtime atomic.Pointer[alertRuleSet]
	matches  chan alertMatch
	// kick asks the worker to reload the rules now (after a local write).
	kick        chan struct{}
	dropped     atomic.Uint64
	maintenance atomic.Int64
	// now is the clock a backtest ends its range on; a test sets it to
	// place a row a fraction of a second before the backtest runs.
	now func() time.Time
}

func newAlertRuleEngine() *alertRuleEngine {
	return &alertRuleEngine{matches: make(chan alertMatch, alertMatchQueue), kick: make(chan struct{}, 1), now: time.Now}
}

// alertRuleSet is an immutable snapshot of the realtime rules.
type alertRuleSet struct {
	requests, spans []*compiledAlertRule
	// prompts are the rules of the prompt events, compiled only
	// with prompt_events on.
	prompts []*compiledAlertRule
	// experiments are the rules of the finished runs.
	experiments []*compiledAlertRule
}

type compiledAlertRule struct {
	rule config.AppliedAlertRule
	// stored marks a rule of the API and console: its alerts are raised
	// only while the rule still exists.
	stored bool
	// teams restricts the rule to these teams; nil is every team.
	teams      map[string]bool
	filters    []compiledAlertFilter
	mutedUntil time.Time
}

type compiledAlertFilter struct {
	field   string
	op      string
	numeric bool
	text    map[string]bool
	numbers []int64
}

// alertMatch is one realtime match on its way to the alert writer.
type alertMatch struct {
	rule   *compiledAlertRule
	group  string
	sample store.AlertSample
}

func compileAlertRule(r config.AppliedAlertRule, teams []string, mutedUntil time.Time) *compiledAlertRule {
	c := &compiledAlertRule{rule: r, mutedUntil: mutedUntil}
	if teams != nil {
		c.teams = map[string]bool{}
		for _, t := range teams {
			c.teams[t] = true
		}
	}
	fields := map[string]config.AlertField{}
	for _, f := range config.AlertFields(r.Signal) {
		fields[f.Name] = f
	}
	for _, f := range r.Filters {
		cf := compiledAlertFilter{field: f.Field, op: f.Op, numeric: fields[f.Field].Numeric, text: map[string]bool{}}
		if cf.op == "" {
			cf.op = "eq"
		}
		for _, v := range f.Values {
			if cf.numeric {
				n, _ := strconv.ParseInt(v, 10, 64)
				cf.numbers = append(cf.numbers, n)
			} else {
				cf.text[v] = true
			}
		}
		c.filters = append(c.filters, cf)
	}
	return c
}

// matches reports whether every filter accepts the row; get returns a
// field's text and, for a numeric field, its number.
func (c *compiledAlertRule) matches(team string, get func(field string) (string, int64)) bool {
	if c.teams != nil && !c.teams[team] {
		return false
	}
	for _, f := range c.filters {
		text, number := get(f.field)
		ok := false
		switch {
		case !f.numeric:
			ok = f.text[text]
			if f.op == "neq" {
				ok = !ok
			}
		case f.op == "eq":
			ok = slices.Contains(f.numbers, number)
		case f.op == "neq":
			ok = !slices.Contains(f.numbers, number)
		case f.op == "gt":
			ok = number > f.numbers[0]
		case f.op == "gte":
			ok = number >= f.numbers[0]
		case f.op == "lt":
			ok = number < f.numbers[0]
		case f.op == "lte":
			ok = number <= f.numbers[0]
		}
		if !ok {
			return false
		}
	}
	return true
}

func int64Of(v *int64, def int64) int64 {
	if v == nil {
		return def
	}
	return *v
}

// usageAlertField reads a request log field the way the scans do.
func usageAlertField(e *store.UsageEvent, field string) (string, int64) {
	switch field {
	case "team":
		return e.Team, 0
	case "model":
		return e.Model, 0
	case "requested_model":
		if e.RequestedModel != "" {
			return e.RequestedModel, 0
		}
		return e.Model, 0
	case "provider":
		return e.Provider, 0
	case "operation":
		return e.Operation, 0
	case "status":
		return strconv.Itoa(e.Status), int64(e.Status)
	case "status_class":
		return strconv.Itoa(e.Status/100) + "xx", 0
	case "error_code":
		return e.ErrorCode, 0
	case "origin":
		if e.Origin == "" {
			return "app", 0
		}
		return e.Origin, 0
	case "key_id":
		return e.KeyID, 0
	case "principal":
		return e.Principal, 0
	case "end_user":
		return e.EndUser, 0
	case "guardrail":
		return e.GuardrailBlocked, 0
	case "timeout_kind":
		return e.TimeoutKind, 0
	case "service_tier":
		return e.ServiceTier, 0
	case "duration_ms":
		return "", e.DurationMS
	case "input_tokens":
		return "", int64Of(e.InputTokens, 0)
	case "output_tokens":
		return "", int64Of(e.OutputTokens, 0)
	case "attempts":
		if e.Attempts != nil {
			return "", int64(*e.Attempts)
		}
		return "", 1
	}
	return "", 0
}

// spanAlertField reads a span field the way the scans do.
func spanAlertField(r *store.SpanRow, field string) (string, int64) {
	switch field {
	case "team":
		return r.TeamID, 0
	case "kind":
		return r.Kind, 0
	case "subkind":
		return r.Subkind, 0
	case "name":
		return r.Name, 0
	case "origin":
		return r.Origin, 0
	case "status":
		return r.Status, 0
	case "http_status":
		if r.HTTPStatus != nil {
			return strconv.Itoa(*r.HTTPStatus), int64(*r.HTTPStatus)
		}
		return "0", 0
	case "error_code":
		return r.ErrorCode, 0
	case "model":
		return r.Model, 0
	case "provider":
		return r.Provider, 0
	case "key_id":
		return r.KeyID, 0
	case "principal":
		return r.Principal, 0
	case "duration_ms":
		return "", r.DurationUS / 1000
	}
	return "", 0
}

// offer queues a match without blocking; a full queue drops it and counts.
func (s *Server) offerAlertMatch(m alertMatch) {
	select {
	case s.alertRules.matches <- m:
	default:
		s.alertRules.dropped.Add(1)
		s.metrics.AlertRuleAlert("dropped", m.rule.rule.Severity, m.rule.rule.Scope, "rule")
	}
}

// observeAlertUsage matches one recorded request against the realtime
// rules. It runs on the request's own goroutine after the answer: memory
// only, no lock, no I/O.
func (s *Server) observeAlertUsage(e *store.UsageEvent) {
	set := s.alertRules.realtime.Load()
	if set == nil || len(set.requests) == 0 {
		return
	}
	get := func(field string) (string, int64) { return usageAlertField(e, field) }
	for _, rule := range set.requests {
		if !rule.matches(e.Team, get) {
			continue
		}
		group := ""
		if rule.rule.GroupBy != "" {
			group, _ = get(rule.rule.GroupBy)
		}
		s.offerAlertMatch(alertMatch{rule: rule, group: group, sample: store.AlertSample{At: e.At.UTC(), RequestID: e.RequestID, TraceID: e.TraceID, Team: e.Team, Name: e.Operation, Model: e.Model, Provider: e.Provider, Status: e.Status, ErrorCode: e.ErrorCode, DurationMS: e.DurationMS}})
	}
}

// observeAlertSpans matches the rows of one span batch. It runs on the
// span writer's goroutine.
func (s *Server) observeAlertSpans(rows []store.SpanRow) {
	set := s.alertRules.realtime.Load()
	if set == nil || len(set.spans) == 0 {
		return
	}
	for i := range rows {
		row := &rows[i]
		get := func(field string) (string, int64) { return spanAlertField(row, field) }
		for _, rule := range set.spans {
			if !rule.matches(row.TeamID, get) {
				continue
			}
			group := ""
			if rule.rule.GroupBy != "" {
				group, _ = get(rule.rule.GroupBy)
			}
			status := 0
			if row.HTTPStatus != nil {
				status = *row.HTTPStatus
			}
			s.offerAlertMatch(alertMatch{rule: rule, group: group, sample: store.AlertSample{At: row.StartedAt.UTC(), RequestID: row.RequestID, TraceID: row.TraceID, SpanID: row.SpanID, Team: row.TeamID, Name: row.Name, Model: row.Model, Provider: row.Provider, Status: status, ErrorCode: row.ErrorCode, DurationMS: row.DurationUS / 1000}})
		}
	}
}

// effectiveAlertRule is a rule of either source.
type effectiveAlertRule struct {
	config.AlertRule
	Stored *store.StoredAlertRule
}

// effectiveAlertRules lists every rule: the YAML ones, then the stored ones
// whose ID no YAML rule takes.
func (s *Server) effectiveAlertRules(ctx context.Context, c *config.Config) ([]effectiveAlertRule, error) {
	out := []effectiveAlertRule{}
	taken := map[string]bool{}
	for _, r := range c.Alerting.Rules.Items {
		r.Source = "yaml"
		taken[r.ID] = true
		out = append(out, effectiveAlertRule{AlertRule: r})
	}
	stored, err := s.store.ListAlertRules(ctx, store.AlertVisibility{All: true})
	if err != nil {
		return out, err
	}
	for i := range stored {
		if !taken[stored[i].ID] {
			out = append(out, effectiveAlertRule{AlertRule: stored[i].AlertRule, Stored: &stored[i]})
		}
	}
	return out, nil
}

// alertRuleTeams resolves the teams a rule covers: nil for a global rule.
// An organization is resolved from the teams table at each use, so a team
// that joins or leaves is covered from the next scan or refresh.
func (s *Server) alertRuleTeams(ctx context.Context, r config.AlertRule) ([]string, error) {
	switch r.Scope {
	case config.AlertScopeGlobal:
		return nil, nil
	case config.AlertScopeTeam:
		return []string{r.TeamID}, nil
	}
	teams, err := s.store.OrganizationTeams(ctx, r.OrganizationID)
	if err != nil {
		return nil, err
	}
	if teams == nil {
		teams = []string{}
	}
	return teams, nil
}

// alertRuleScope is the rows a rule's scans read, as the three fields of a
// scan: its teams, and with them the organization rule of recorded data.
// A team's rule reads what the team recorded in the
// organization it is in now; an organization's rule reads what was
// recorded in that organization, by any team; a global rule reads all.
func (s *Server) alertRuleScope(ctx context.Context, r config.AlertRule) (store.AlertScan, error) {
	teams, err := s.alertRuleTeams(ctx, r)
	scope := store.AlertScan{Teams: teams}
	if err != nil || teams == nil {
		return scope, err
	}
	if r.Scope == config.AlertScopeOrganization {
		scope.Organization = r.OrganizationID
		return scope, nil
	}
	scope.Current, err = s.store.CurrentOrganizations(ctx, teams)
	return scope, err
}

// alertQueryScope is the reader scope a rule's query terms are resolved
// under: the scan's teams, and for an organization's rule also what was
// recorded in that organization, so a term matches the rows the scan
// itself counts.
func alertQueryScope(q store.AlertScan) []string {
	if q.Teams == nil || q.Organization == "" {
		return q.Teams
	}
	return append(append([]string{}, q.Teams...), store.OrganizationScope(q.Organization))
}

// scopedAlertScan gives a scan the rows of a rule's scope.
func scopedAlertScan(q, scope store.AlertScan) store.AlertScan {
	q.Teams, q.Current, q.Organization = scope.Teams, scope.Current, scope.Organization
	return q
}

// alertRuleChannels returns the channels of a rule that may receive it
// now: delivery on, the channel enabled and subscribed to the rule event,
// and open to the rule's scope (any channel for a global rule; for a team
// or organization rule, one that lists that team or organization, or the
// team's organization).
func (s *Server) alertRuleChannels(ctx context.Context, c *config.Config, r config.AlertRule) []string {
	if !c.Features["alert_channels"] || len(r.Channels) == 0 {
		return nil
	}
	org := r.OrganizationID
	if r.Scope == config.AlertScopeTeam {
		org, _ = s.store.TeamOrganization(ctx, r.TeamID)
	}
	out := []string{}
	for _, id := range r.Channels {
		for _, ch := range c.Alerting.Channels {
			if ch.ID == id && !ch.Disabled && slices.Contains(ch.Events, config.AlertRuleEvent) && alertChannelOpenTo(ch, r.Scope, org, r.TeamID) {
				out = append(out, id)
			}
		}
	}
	return out
}

// alertChannelOpenTo reports whether a channel may carry alerts of a scope.
func alertChannelOpenTo(ch config.AlertChannel, scope, organization, team string) bool {
	switch scope {
	case config.AlertScopeGlobal:
		return true
	case config.AlertScopeTeam:
		return slices.Contains(ch.RuleTeams, team) || organization != "" && slices.Contains(ch.RuleOrganizations, organization)
	}
	return organization != "" && slices.Contains(ch.RuleOrganizations, organization)
}

// StartAlertRules runs the rule worker: the realtime match writer and the
// scheduler. Every replica runs it; scans are leased per rule.
func (s *Server) StartAlertRules(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer corekit.RecoverWorker(s.log, "StartAlertRules")
		defer close(done)
		writer := make(chan struct{})
		go func() {
			defer corekit.RecoverWorker(s.log, "alertMatchWriter")
			defer close(writer)
			s.runAlertMatchWriter(ctx)
		}()
		defer func() { <-writer }()
		for {
			if ctx.Err() != nil {
				return
			}
			tick := config.DefaultAlertRuleTick
			if !s.Panicked() {
				c := s.config.Load()
				tick = c.Alerting.Rules.AppliedTick()
				s.runAlertRules(ctx, c)
			}
			// timeout-policy:local the scheduler's tick between scans, not a bound on any step
			timer := time.NewTimer(tick)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-s.alertRules.kick:
				timer.Stop()
			case <-timer.C:
			}
		}
	}()
	return done
}

// kickAlertRules reloads the rules on this replica now.
func (s *Server) kickAlertRules() {
	select {
	case s.alertRules.kick <- struct{}{}:
	default:
	}
}

// runAlertRules is one tick: reload the realtime rules, scan what is due.
func (s *Server) runAlertRules(ctx context.Context, c *config.Config) {
	if !c.Features["alert_rules"] || s.store == nil {
		s.alertRules.realtime.Store(nil)
		return
	}
	lctx, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
	rules, err := s.effectiveAlertRules(lctx, c)
	if err != nil {
		cancel()
		if ctx.Err() == nil {
			s.log.WarnContext(ctx, "alert_rules_load_failed", "error", err)
		}
		return
	}
	ids := make([]string, 0, len(rules))
	for _, r := range rules {
		ids = append(ids, r.ID)
	}
	states, err := s.store.AlertRuleStates(lctx, ids)
	if err != nil {
		cancel()
		if ctx.Err() == nil {
			s.log.WarnContext(ctx, "alert_rules_load_failed", "error", err)
		}
		return
	}
	set := &alertRuleSet{}
	loaded := true
	for _, r := range rules {
		// A stored body is validated again: the matcher and the scans
		// rely on every invariant of a valid rule.
		if r.Disabled || r.Builtin != "" || r.Mode != config.AlertModeRealtime || r.Validate() != nil {
			continue
		}
		if r.Signal == config.AlertSignalPrompts && !c.Features[config.PromptEventsFlag] || r.Signal == config.AlertSignalExperiments && !evaltypes.ExperimentTracesOn(c) {
			continue
		}
		teams, err := s.alertRuleTeams(lctx, r.AlertRule)
		if err != nil {
			loaded = false
			if ctx.Err() == nil {
				s.log.WarnContext(ctx, "alert_rules_load_failed", "rule_id", r.ID, "error", err)
			}
			break
		}
		var muted time.Time
		if st := states[r.ID]; st.MutedUntil != nil {
			muted = *st.MutedUntil
		}
		compiled := compileAlertRule(r.Applied(), teams, muted)
		compiled.stored = r.Stored != nil
		switch r.Signal {
		case config.AlertSignalSpans:
			set.spans = append(set.spans, compiled)
		case config.AlertSignalPrompts:
			set.prompts = append(set.prompts, compiled)
		case config.AlertSignalExperiments:
			set.experiments = append(set.experiments, compiled)
		default:
			set.requests = append(set.requests, compiled)
		}
	}
	cancel()
	// A partial load keeps the previous set: a rule must not stop
	// matching because one lookup timed out.
	if loaded {
		if len(set.requests)+len(set.spans)+len(set.prompts)+len(set.experiments) == 0 {
			set = nil
		}
		s.alertRules.realtime.Store(set)
	}
	// The rule longest overdue goes first, each owner takes a bounded
	// share of a tick, and a tick's scans stop once they have used the
	// tick itself, so the next reload of the realtime rules is not held
	// back by slow scans.
	due := make([]effectiveAlertRule, 0, len(rules))
	for _, r := range rules {
		if st := states[r.ID]; st.NextDueAt == nil || !st.NextDueAt.After(time.Now().Add(time.Second)) {
			due = append(due, r)
		}
	}
	sort.SliceStable(due, func(i, j int) bool {
		a, b := states[due[i].ID].NextDueAt, states[due[j].ID].NextDueAt
		if a == nil || b == nil {
			return a == nil && b != nil
		}
		return a.Before(*b)
	})
	scanned, started, perOwner := 0, time.Now(), map[string]int{}
	budget := c.Alerting.Rules.AppliedTick()
	for _, r := range due {
		if ctx.Err() != nil || scanned >= alertRulesPerTick || scanned > 0 && time.Since(started) > budget {
			break
		}
		applied := r.Applied()
		if r.Disabled || applied.Mode != config.AlertModeScheduled || r.Validate() != nil {
			continue
		}
		owner := r.Scope + ":" + r.OrganizationID + r.TeamID
		if r.Scope != config.AlertScopeGlobal && perOwner[owner] >= alertRulesPerOwner {
			continue
		}
		st := states[r.ID]
		if st.NextDueAt != nil && st.NextDueAt.After(time.Now().Add(time.Second)) {
			continue
		}
		if applied.Cron != nil && st.NextDueAt == nil {
			// A cron rule first runs at its next slot, not when it is
			// created or edited.
			sctx, cancel := s.backgroundStoreContext(ctx, 2*time.Second)
			_ = s.store.ScheduleAlertRule(sctx, r.ID, applied.NextRun(time.Now()))
			cancel()
			continue
		}
		if s.scanAlertRule(ctx, c, applied, st, r.Stored != nil) {
			scanned++
			perOwner[owner]++
		}
	}
	s.alertRuleMaintenance(ctx, c, rules)
}

// alertRuleMaintenance prunes the state of removed rules and old resolved
// alerts, about once an hour per replica; both statements are idempotent.
func (s *Server) alertRuleMaintenance(ctx context.Context, c *config.Config, rules []effectiveAlertRule) {
	last := s.alertRules.maintenance.Load()
	if now := time.Now().UnixNano(); now-last < int64(alertMaintenanceEvery) || !s.alertRules.maintenance.CompareAndSwap(last, now) {
		return
	}
	mctx, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
	defer cancel()
	keep := []string{}
	for _, r := range rules {
		if r.Stored == nil {
			keep = append(keep, r.ID)
		}
	}
	if err := s.store.PruneAlertRuleState(mctx, keep); err != nil && ctx.Err() == nil {
		s.log.WarnContext(ctx, "alert_rule_maintenance_failed", "step", "state", "error", err)
	}
	if _, err := s.store.PurgeResolvedAlerts(mctx, time.Now().Add(-alertResolvedKeep), 1000); err != nil && ctx.Err() == nil {
		s.log.WarnContext(ctx, "alert_rule_maintenance_failed", "step", "resolved", "error", err)
	}
}

func alertLeaseToken() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// alertScanResult is one scan's findings.
type alertScanResult struct {
	firing    []alertFinding
	value     *float64
	rows      int64
	readStore string
	// complete is false when the scan returned as many groups as it may,
	// or a source it depends on was unavailable: a group missing from it
	// is then not proof that it stopped firing.
	complete bool
	// keep lists every group that meets the condition, including those
	// past the cap of alerts raised per scan: none of them is resolved.
	keep []string
}

// alertFinding is one group that fires.
type alertFinding struct {
	group   string
	value   float64
	rows    int64
	detail  map[string]any
	summary map[string]string
	title   string
}

// scanAlertRule claims, scans and records one scheduled rule. It reports
// whether this replica held the lease.
func (s *Server) scanAlertRule(ctx context.Context, c *config.Config, r config.AppliedAlertRule, st store.AlertRuleState, stored bool) bool {
	token := alertLeaseToken()
	cctx, cancel := s.backgroundStoreContext(ctx, 3*time.Second)
	now, err := s.store.ClaimAlertRule(cctx, r.ID, token, alertRuleLease)
	cancel()
	if err != nil {
		if !errors.Is(err, store.ErrAlertRuleNotDue) && ctx.Err() == nil {
			s.log.WarnContext(ctx, "alert_rule_claim_failed", "rule_id", r.ID, "error", err)
		}
		return false
	}
	started := time.Now()
	sctx, cancel := s.backgroundStoreContext(ctx, alertRuleScanTimeout)
	result, err := s.evaluateAlertRule(sctx, c, r, now)
	cancel()
	scan := store.AlertRuleScan{Outcome: "ok", ReadStore: result.readStore, Value: result.value, Duration: time.Since(started), NextDue: r.NextRun(now)}
	switch {
	case err != nil:
		scan.Outcome, scan.ErrorClass = "error", alertScanErrorClass(err)
		if ctx.Err() == nil {
			s.log.WarnContext(ctx, "alert_rule_scan_failed", "rule_id", r.ID, "scope", r.Scope, "team", r.TeamID, "organization_id", r.OrganizationID, "error_class", scan.ErrorClass, "error", err)
		}
	case len(result.firing) > 0:
		scan.Outcome = "firing"
	case result.value == nil:
		scan.Outcome = "no_data"
	}
	wctx, cancel := s.backgroundStoreContext(context.WithoutCancel(ctx), alertScanWriteLimit)
	defer cancel()
	if err == nil {
		// A scan that outlived its lease writes nothing: another replica
		// may already hold the rule.
		if !s.store.HoldsAlertRuleLease(wctx, r.ID, token) {
			s.metrics.AlertRuleScan("lost_lease")
			return true
		}
		muted := st.MutedUntil != nil && st.MutedUntil.After(now)
		for _, f := range result.firing {
			s.raiseAlert(wctx, c, r.AlertRule, f, 1, muted, r.CooldownD, stored)
		}
		if result.complete {
			resolved, rerr := s.store.ResolveClearedAlerts(wctx, r.ID, result.keep, s.alertRuleChannels(wctx, c, r.AlertRule))
			if rerr != nil {
				s.log.WarnContext(ctx, "alert_resolve_failed", "rule_id", r.ID, "error", rerr)
			}
			for _, a := range resolved {
				s.noteAlert(ctx, "resolved", a, nil)
			}
		}
	}
	if ferr := s.store.FinishAlertRule(wctx, r.ID, token, scan); ferr != nil {
		s.metrics.AlertRuleScan("lost_lease")
		return true
	}
	s.metrics.AlertRuleScan(scan.Outcome)
	return true
}

func alertScanErrorClass(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, errAlertSpanStore):
		return "span_store_disabled"
	case errors.Is(err, errAlertQueryDisabled):
		return "query_disabled"
	case errors.Is(err, errAlertQueryTruncated):
		return "query_truncated"
	case corekit.IsTraceQueryError(err):
		return "invalid_query"
	case errors.Is(err, store.ErrConflict):
		return "invalid_scan"
	}
	return "storage_unavailable"
}

var errAlertSpanStore = errors.New("the span store is off")

// alertScan answers a scan from the engine that holds the signal: spans
// from the analytics store when it is the span engine, requests from the
// analytics store copy while analytics may read it (and the metric is not
// spend), anything else from PostgreSQL. A failed copy read falls back to
// PostgreSQL, as analytics does.
func (s *Server) alertScan(ctx context.Context, c *config.Config, q store.AlertScan) ([]store.AlertScanRow, string, error) {
	if q.Timeout == 0 {
		// timeout-policy:fixed the cost cap of one scan statement, which also ends on the server; the step's configured bound clips it (store.queryTimeout)
		q.Timeout = store.AlertScanTimeout
	}
	if q.Signal == config.AlertSignalSpans {
		if !c.Features["span_store"] {
			return nil, "", errAlertSpanStore
		}
		if s.base.Spans.AnalyticsStoreEngine() {
			if s.analyticsStore == nil {
				return nil, "analytics_store", errNoStorage
			}
			cctx, cancel := context.WithTimeout(ctx, q.Timeout)
			defer cancel()
			rows, err := s.analyticsStore.AlertScan(cctx, q)
			return rows, "analytics_store", err
		}
		rows, err := s.store.AlertScan(ctx, q)
		return rows, "database", err
	}
	if source := s.readSource(ctx, c, "analytics_store_usage"); source != nil && source.Source == "clickhouse" && clickhousestore.AlertScanSupported(q) {
		cctx, cancel := context.WithTimeout(ctx, q.Timeout/2)
		rows, err := s.analyticsStore.AlertScan(cctx, q)
		cancel()
		if err == nil {
			return rows, "analytics_store", nil
		}
		if ctx.Err() != nil {
			return nil, "analytics_store", ctx.Err()
		}
		s.noteReadStoreFailure()
		s.log.WarnContext(ctx, "analytics_store_read_failed", "purpose", "alert_rules", "error_class", clickhousestore.ErrorClass(err))
	}
	rows, err := s.store.AlertScan(ctx, q)
	return rows, "database", err
}

// alertSamples returns the newest rows of a scan from the same engine.
func (s *Server) alertSamples(ctx context.Context, q store.AlertScan, readStore string, limit int) []store.AlertSample {
	var samples []store.AlertSample
	var err error
	if readStore == "analytics_store" && s.analyticsStore != nil {
		samples, err = s.analyticsStore.AlertScanSamples(ctx, q, limit)
	} else {
		samples, err = s.store.AlertScanSamples(ctx, q, limit)
	}
	if err != nil {
		return nil
	}
	return samples
}

func compareAlert(value float64, op string, threshold float64) bool {
	switch op {
	case "gt":
		return value > threshold
	case "lt":
		return value < threshold
	case "lte":
		return value <= threshold
	}
	return value >= threshold
}

func alertNumber(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// alertRuleScan builds the scan of a rule over [from, to).
func alertRuleScan(r config.AppliedAlertRule, scope store.AlertScan, from, to time.Time) store.AlertScan {
	// A "below" rule judges the lowest groups, any other the highest.
	return scopedAlertScan(store.AlertScan{Signal: r.Signal, From: from, To: to, Filters: r.Filters, Metric: r.Metric, GroupBy: r.GroupBy, Limit: alertRuleGroups, Ascending: r.Operator == "lt" || r.Operator == "lte"}, scope)
}

// errAlertQueryTruncated: a span field or an evaluation term of a rule's
// query matched more than its bound in the rule's window.
var errAlertQueryTruncated = errors.New("a term of the rule's query matches more requests or traces than one query holds")

// errAlertQueryDisabled: a rule with a query while trace_query is off. The
// rule is not run without its query: that would count more than it asked.
var errAlertQueryDisabled = errors.New("the rule has a query and trace_query is off")

// alertRuleQuery reads the rule's query into the scan: parsed
// as when the rule was saved, its evaluation terms and, for the requests
// signal, its span fields resolved over the scan's own teams and window.
// A rule has no reader, so it never reads captured content.
func (s *Server) alertRuleQuery(ctx context.Context, c *config.Config, rule config.AlertRule, q *store.AlertScan) error {
	if rule.Query == "" {
		return nil
	}
	if !c.Features[corekit.TraceQueryFlag] {
		return errAlertQueryDisabled
	}
	e, err := config.ParseAlertRuleQuery(rule.Signal, rule.Query)
	if err != nil {
		return err
	}
	if e.Has(querylang.KindRelated) && !c.Features["span_store"] {
		return errAlertSpanStore
	}
	resolved, res, err := s.resolveQuery(ctx, config.AlertRuleQueryScope(rule.Signal), e, queryReader{teams: alertQueryScope(*q), resultTeams: alertQueryScope(*q)}, q.From, q.To)
	if err != nil {
		return err
	}
	// A term that names more requests or traces than one query holds
	// would be counted on a part of them: the scan fails and says so,
	// rather than judging a number that is too low or too high.
	if res.SpanTruncated || res.EvaluationTruncated {
		return errAlertQueryTruncated
	}
	q.Query = resolved
	return nil
}

// alertGroupScan narrows a scan to one group value, for its samples; ok is
// false when the value cannot be a filter (empty or unusual text).
func alertGroupScan(q store.AlertScan, group string) (store.AlertScan, bool) {
	if q.GroupBy == "" {
		return q, true
	}
	narrowed := q
	narrowed.Filters = append(append([]config.AlertRuleFilter{}, q.Filters...), config.AlertRuleFilter{Field: q.GroupBy, Op: "eq", Values: []string{group}})
	narrowed.GroupBy = ""
	return narrowed, narrowed.Validate() == nil
}

func alertRuleTitle(r config.AppliedAlertRule, group string, value float64) string {
	title := r.Name
	if group != "" {
		title += " (" + r.GroupBy + " " + group + ")"
	}
	return fmt.Sprintf("%s: %s %s %s %s over %s", title, r.Metric, alertNumber(value), r.Operator, alertNumber(r.Threshold), r.WindowD)
}

// evaluateAlertRule runs the rule as of now and lists what fires.
func (s *Server) evaluateAlertRule(ctx context.Context, c *config.Config, r config.AppliedAlertRule, now time.Time) (alertScanResult, error) {
	scope, err := s.alertRuleScope(ctx, r.AlertRule)
	if err != nil {
		return alertScanResult{}, err
	}
	if r.Builtin == config.AlertBuiltinDeprecated {
		return s.evaluateDeprecatedModels(ctx, c, r, scope, now)
	}
	if r.Builtin != "" {
		return s.evaluateSpike(ctx, c, r, scope, now)
	}
	q := alertRuleScan(r, scope, now.Add(-r.WindowD), now)
	if err := s.alertRuleQuery(ctx, c, r.AlertRule, &q); err != nil {
		return alertScanResult{}, err
	}
	rows, readStore, err := s.alertScan(ctx, c, q)
	out := alertScanResult{readStore: readStore, complete: len(rows) < alertRuleGroups}
	if err != nil {
		return out, err
	}
	for _, row := range rows {
		out.rows += row.Rows
		if row.Value == nil {
			continue
		}
		if out.value == nil || *row.Value > *out.value {
			v := *row.Value
			out.value = &v
		}
		if r.Metric != "count" && r.Metric != "error_count" && row.Rows < int64(r.MinSamples) {
			continue
		}
		if !compareAlert(*row.Value, r.Operator, r.Threshold) {
			continue
		}
		out.keep = append(out.keep, row.Group)
		if len(out.firing) >= alertRuleFiring {
			continue
		}
		detail := map[string]any{"kind": "scheduled", "signal": r.Signal, "metric": r.Metric, "operator": r.Operator, "threshold": r.Threshold, "value": *row.Value, "rows": row.Rows,
			"window_from": q.From.UTC(), "window_to": q.To.UTC(), "filters": r.Filters, "read_store": readStore}
		if r.Query != "" {
			detail["query"] = r.Query
		}
		if r.GroupBy != "" {
			detail["group_by"], detail["group"] = r.GroupBy, row.Group
		}
		if narrowed, ok := alertGroupScan(q, row.Group); ok {
			if samples := s.alertSamples(ctx, narrowed, readStore, alertRuleSamples); len(samples) > 0 {
				detail["samples"] = samples
			}
		}
		out.firing = append(out.firing, alertFinding{group: row.Group, value: *row.Value, rows: row.Rows, detail: detail, title: alertRuleTitle(r, row.Group, *row.Value),
			summary: map[string]string{"metric": r.Metric, "value": alertNumber(*row.Value), "threshold": alertNumber(r.Threshold), "operator": r.Operator, "window": r.WindowD.String()}})
	}
	return out, nil
}

// evaluateSpike compares the last 24 hours with the daily average of the
// baseline days before them, per group. A group needs two baseline days
// with data; a metric that is unknown on a day (no priced request, no
// request at all for a rate) leaves that day out, never as zero.
func (s *Server) evaluateSpike(ctx context.Context, c *config.Config, r config.AppliedAlertRule, scope store.AlertScan, now time.Time) (alertScanResult, error) {
	days := r.BaselineDays
	from := now.Add(-time.Duration(days+1) * 24 * time.Hour)
	q := scopedAlertScan(store.AlertScan{Signal: config.AlertSignalRequests, From: from, To: now, Filters: r.Filters, Metric: r.Metric, GroupBy: r.GroupBy, BucketSeconds: 86400, Limit: store.AlertScanMaxRows}, scope)
	rows, readStore, err := s.alertScan(ctx, c, q)
	out := alertScanResult{readStore: readStore, complete: len(rows) < store.AlertScanMaxRows}
	if err != nil {
		return out, err
	}
	type series struct {
		values []*float64
		rows   []int64
	}
	groups := map[string]*series{}
	order := []string{}
	for _, row := range rows {
		if row.Bucket < 0 || row.Bucket > int64(days) {
			continue
		}
		g := groups[row.Group]
		if g == nil {
			g = &series{values: make([]*float64, days+1), rows: make([]int64, days+1)}
			groups[row.Group] = g
			order = append(order, row.Group)
		}
		g.values[row.Bucket], g.rows[row.Bucket] = row.Value, row.Rows
		out.rows += row.Rows
	}
	volume := r.Metric == "count" || r.Metric == "spend_usd"
	sort.Strings(order)
	for _, name := range order {
		g := groups[name]
		current := g.values[days]
		if current == nil || g.rows[days] < int64(r.MinSamples) {
			continue
		}
		if out.value == nil || *current > *out.value {
			v := *current
			out.value = &v
		}
		if b, _ := config.AlertBuiltinByID(r.Builtin); b.Below > 0 {
			// A floor: no baseline, the last 24 hours under it.
			if *current >= b.Below {
				continue
			}
			out.keep = append(out.keep, name)
			if len(out.firing) < alertRuleFiring {
				detail := map[string]any{"kind": "floor", "builtin": r.Builtin, "signal": config.AlertSignalRequests, "metric": r.Metric, "value": *current, "below": b.Below, "rows": g.rows[days], "window_from": now.Add(-24 * time.Hour).UTC(), "window_to": now.UTC(), "filters": r.Filters, "read_store": readStore}
				title := r.Name
				if r.GroupBy != "" {
					detail["group_by"], detail["group"] = r.GroupBy, name
					title += " (" + r.GroupBy + " " + name + ")"
				}
				title = fmt.Sprintf("%s: %s %s in the last 24 hours, under %s", title, r.Metric, alertNumber(roundAlert(*current)), alertNumber(b.Below))
				out.firing = append(out.firing, alertFinding{group: name, value: *current, rows: g.rows[days], detail: detail, title: title,
					summary: map[string]string{"metric": r.Metric, "value": alertNumber(roundAlert(*current)), "threshold": alertNumber(b.Below), "operator": "lt", "window": "24h"}})
			}
			continue
		}
		first, known, sum := -1, 0, 0.0
		for i := 0; i < days; i++ {
			if g.values[i] != nil && g.rows[i] > 0 {
				if first < 0 {
					first = i
				}
				known++
				sum += *g.values[i]
			}
		}
		if known < 2 {
			continue
		}
		divisor := float64(known)
		if volume {
			// A day without traffic since the first one with data counts
			// as zero volume.
			divisor = float64(days - first)
		}
		baseline := sum / divisor
		if b, _ := config.AlertBuiltinByID(r.Builtin); b.Drop {
			// A fall: the baseline at least minimum_increase above.
			if baseline-*current < r.MinimumIncrease {
				continue
			}
		} else if *current < r.Multiplier*baseline || *current-baseline < r.MinimumIncrease {
			continue
		}
		out.keep = append(out.keep, name)
		if len(out.firing) >= alertRuleFiring {
			continue
		}
		daily := make([]map[string]any, 0, days+1)
		for i := 0; i <= days; i++ {
			point := map[string]any{"from": from.Add(time.Duration(i) * 24 * time.Hour).UTC(), "rows": g.rows[i]}
			if g.values[i] != nil {
				point["value"] = *g.values[i]
			}
			daily = append(daily, point)
		}
		detail := map[string]any{"kind": "spike", "builtin": r.Builtin, "signal": config.AlertSignalRequests, "metric": r.Metric, "value": *current, "baseline": baseline, "multiplier": r.Multiplier,
			"minimum_increase": r.MinimumIncrease, "baseline_days": days, "rows": g.rows[days], "window_from": now.Add(-24 * time.Hour).UTC(), "window_to": now.UTC(), "filters": r.Filters, "series": daily, "read_store": readStore}
		title := r.Name
		if r.GroupBy != "" {
			detail["group_by"], detail["group"] = r.GroupBy, name
			title += " (" + r.GroupBy + " " + name + ")"
		}
		title = fmt.Sprintf("%s: %s %s in the last 24 hours against a daily baseline of %s", title, r.Metric, alertNumber(roundAlert(*current)), alertNumber(roundAlert(baseline)))
		out.firing = append(out.firing, alertFinding{group: name, value: *current, rows: g.rows[days], detail: detail, title: title,
			summary: map[string]string{"metric": r.Metric, "value": alertNumber(roundAlert(*current)), "baseline": alertNumber(roundAlert(baseline)), "multiplier": alertNumber(r.Multiplier), "window": "24h"}})
	}
	return out, nil
}

func roundAlert(v float64) float64 {
	if v >= 100 || v <= -100 {
		return float64(int64(v + 0.5))
	}
	scaled := float64(int64(v*10000+0.5)) / 10000
	return scaled
}

// alertDeprecatedModel is one watched model.
type alertDeprecatedModel struct {
	model, date, upstream, source string
}

// deprecatedAlertModels lists the gateway models the built-in watches: the
// declared ones (a gateway model ID, or an upstream model name, which
// covers every gateway model that targets it) and, with the model registry
// on, the gateway models whose upstream model a source publishes as
// deprecated. The registry is advisory and may be unreachable: its failure
// is reported, never treated as "nothing is deprecated".
func (s *Server) deprecatedAlertModels(ctx context.Context, c *config.Config, r config.AppliedAlertRule) ([]alertDeprecatedModel, string) {
	out := map[string]alertDeprecatedModel{}
	upstreams := map[string][]string{}
	for _, m := range c.Models {
		for _, t := range m.Targets {
			if t.Model != "" && !slices.Contains(upstreams[t.Model], m.ID) {
				upstreams[t.Model] = append(upstreams[t.Model], m.ID)
			}
		}
	}
	for _, d := range r.DeprecatedModels {
		out[d.Model] = alertDeprecatedModel{model: d.Model, date: d.Date, source: "declared"}
		for _, id := range upstreams[d.Model] {
			if _, taken := out[id]; !taken {
				out[id] = alertDeprecatedModel{model: id, date: d.Date, upstream: d.Model, source: "declared"}
			}
		}
	}
	registry := "off"
	if c.Features["model_registry"] {
		registry = "ok"
		rctx, cancel := context.WithTimeout(ctx, c.ModelRegistry.Timeout())
		snapshot, err := s.cachedRegistrySource(ctx, rctx, "cost_map", c.ModelRegistry.Timeout(), c.ModelRegistry.TTL())
		cancel()
		if err != nil {
			registry = "unavailable"
		} else {
			today := time.Now().UTC().Format("2006-01-02")
			for _, m := range snapshot.Models {
				for _, o := range m.Offers {
					if o.DeprecationDate == "" || len(out) >= config.MaxAlertRuleDeprecated*2 {
						continue
					}
					for _, id := range upstreams[o.ModelID] {
						if _, taken := out[id]; !taken {
							source := "registry_scheduled"
							if o.DeprecationDate <= today {
								source = "registry_date_passed"
							}
							out[id] = alertDeprecatedModel{model: id, date: o.DeprecationDate, upstream: o.ModelID, source: source}
						}
					}
				}
			}
		}
	}
	list := make([]alertDeprecatedModel, 0, len(out))
	for _, d := range out {
		list = append(list, d)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].model < list[j].model })
	return list, registry
}

// evaluateDeprecatedModels reports each watched model that still received
// requests in the last 30 days, with its daily traffic.
func (s *Server) evaluateDeprecatedModels(ctx context.Context, c *config.Config, r config.AppliedAlertRule, scope store.AlertScan, now time.Time) (alertScanResult, error) {
	watched, registry := s.deprecatedAlertModels(ctx, c, r)
	// Without the registry its models are not in the watched list: their
	// alerts stay as they are until a run can see them again.
	out := alertScanResult{readStore: "database", complete: registry != "unavailable"}
	names := make([]string, 0, len(watched))
	for _, d := range watched {
		names = append(names, d.model)
	}
	from := now.Add(-30 * 24 * time.Hour)
	counts, last, err := s.store.DailyRequestCounts(ctx, from, now, names, scope)
	if err != nil {
		return out, err
	}
	zero := 0.0
	out.value = &zero
	for _, d := range watched {
		var total int64
		daily := make([]map[string]any, 0, 31)
		for day := from.UTC().Truncate(24 * time.Hour); !day.After(now.UTC()); day = day.Add(24 * time.Hour) {
			n := counts[d.model][day.Format("2006-01-02")]
			total += n
			daily = append(daily, map[string]any{"day": day.Format("2006-01-02"), "requests": n})
		}
		if total == 0 {
			continue
		}
		out.keep = append(out.keep, d.model)
		if len(out.firing) >= alertRuleFiring*2 {
			continue
		}
		out.rows += total
		if float64(total) > *out.value {
			v := float64(total)
			out.value = &v
		}
		detail := map[string]any{"kind": "deprecated_model", "builtin": r.Builtin, "signal": config.AlertSignalRequests, "metric": "count", "value": total, "rows": total, "group_by": "model", "group": d.model,
			"deprecation_source": d.source, "registry": registry, "window_from": from.UTC(), "window_to": now.UTC(), "last_request_at": last[d.model].UTC(), "series": daily}
		title := fmt.Sprintf("%s: deprecated model %s received %d requests in the last 30 days", r.Name, d.model, total)
		summary := map[string]string{"metric": "count", "value": strconv.FormatInt(total, 10), "window": "720h", "model": d.model}
		if d.date != "" {
			detail["deprecation_date"], summary["deprecation_date"] = d.date, d.date
			title += " (deprecation date " + d.date + ")"
		}
		if d.upstream != "" {
			detail["upstream_model"] = d.upstream
		}
		out.firing = append(out.firing, alertFinding{group: d.model, value: float64(total), rows: total, detail: detail, title: title, summary: summary})
	}
	return out, nil
}

// raiseAlert records one finding of a rule and reports it as telemetry.
func (s *Server) raiseAlert(ctx context.Context, c *config.Config, r config.AlertRule, f alertFinding, occurrences int64, ruleMuted bool, cooldown time.Duration, stored bool) {
	applied := r.Applied()
	in := store.AlertRaise{RuleID: r.ID, RuleName: r.Name, Source: "rule", Scope: r.Scope, OrganizationID: r.OrganizationID, Team: r.TeamID, Group: truncateAlertText(f.group, 256), Severity: applied.Severity,
		Title: truncateAlertText(f.title, 300), Detail: f.detail, Occurrences: occurrences, Cooldown: cooldown, Channels: s.alertRuleChannels(ctx, c, r), RuleMuted: ruleMuted, Summary: f.summary, RequireRule: stored}
	if r.Scope == config.AlertScopeTeam {
		// A team's alert belongs to the organization the team is in now.
		// Without it the alert is not written: recorded with none, it
		// would follow the team to any organization. The rule's next
		// evaluation raises it.
		recorded, err := s.recordedOrganization(ctx, r.TeamID)
		if err != nil {
			s.log.ErrorContext(ctx, "alert_raise_failed", "rule_id", r.ID, "scope", r.Scope, "team", r.TeamID, "organization_id", r.OrganizationID, "error", err)
			return
		}
		in.RecordedOrganization = recorded
	}
	raised, err := s.store.RaiseAlert(ctx, in)
	if errors.Is(err, store.ErrIdentityNotFound) {
		// The rule was deleted while this finding was on its way.
		return
	}
	if err != nil {
		s.log.ErrorContext(ctx, "alert_raise_failed", "rule_id", r.ID, "scope", r.Scope, "team", r.TeamID, "organization_id", r.OrganizationID, "error", err)
		return
	}
	s.noteRaised(ctx, raised, f.detail)
}

func truncateAlertText(v string, limit int) string {
	runes := []rune(v)
	if len(runes) <= limit {
		return v
	}
	return string(runes[:limit])
}

// noteRaised emits the telemetry of a raise: the transitions it made.
func (s *Server) noteRaised(ctx context.Context, raised store.AlertRaised, detail map[string]any) {
	transition := "repeated"
	if raised.Opened {
		transition = "opened"
	}
	s.noteAlert(ctx, transition, raised.Alert, detail)
	if raised.Notified {
		s.metrics.AlertRuleAlert("notified", raised.Alert.Severity, raised.Alert.Scope, raised.Alert.Source)
	}
}

// noteAlert writes one alert transition as a log line (stdout and OTLP)
// and a metric sample. The line carries the identity hierarchy of the
// alert and, when one row matched, its request, trace and span IDs, so the
// alert joins the rest of the telemetry. Repeats are counted, not logged:
// a busy realtime rule would otherwise log once a second per group.
func (s *Server) noteAlert(ctx context.Context, transition string, a store.Alert, detail map[string]any) {
	s.metrics.AlertRuleAlert(transition, a.Severity, a.Scope, a.Source)
	if transition == "repeated" {
		return
	}
	attrs := []any{"transition", transition, "alert_id", a.ID, "rule_id", a.RuleID, "rule", a.RuleName, "source", a.Source, "severity", a.Severity, "scope", a.Scope, "state", a.State, "occurrences", a.Occurrences, "title", a.Title}
	if a.TeamID != "" {
		attrs = append(attrs, "team", a.TeamID)
	}
	if a.OrganizationID != "" {
		attrs = append(attrs, "organization_id", a.OrganizationID)
	}
	if a.Group != "" {
		attrs = append(attrs, "group", a.Group)
	}
	if samples, ok := detail["samples"].([]store.AlertSample); ok && len(samples) > 0 {
		attrs = append(attrs, "matched_request_id", samples[0].RequestID, "matched_trace_id", samples[0].TraceID)
		if samples[0].SpanID != "" {
			attrs = append(attrs, "matched_span_id", samples[0].SpanID)
		}
	}
	if v, ok := detail["value"]; ok {
		attrs = append(attrs, "value", v)
	}
	s.log.WarnContext(ctx, "alert_rule", attrs...)
}

// runAlertMatchWriter folds realtime matches by rule and group for a short
// interval and writes each fold as one raise, so a burst costs one write
// per group and second instead of one per request.
func (s *Server) runAlertMatchWriter(ctx context.Context) {
	type fold struct {
		rule    *compiledAlertRule
		group   string
		count   int64
		samples []store.AlertSample
	}
	pending := map[string]*fold{}
	flush := func() {
		if len(pending) == 0 {
			return
		}
		c := s.config.Load()
		for key, f := range pending {
			delete(pending, key)
			if !c.Features["alert_rules"] || s.store == nil {
				continue
			}
			r := f.rule.rule
			detail := map[string]any{"kind": "realtime", "signal": r.Signal, "metric": "count", "value": f.count, "rows": f.count, "filters": r.Filters, "samples": f.samples,
				"window_from": f.samples[0].At, "window_to": f.samples[len(f.samples)-1].At}
			title := r.Name
			if r.GroupBy != "" {
				detail["group_by"], detail["group"] = r.GroupBy, f.group
				title += " (" + r.GroupBy + " " + f.group + ")"
			}
			wctx, cancel := s.backgroundStoreContext(context.WithoutCancel(ctx), alertMatchWriteLimit)
			s.raiseAlert(wctx, c, r.AlertRule, alertFinding{group: f.group, value: float64(f.count), rows: f.count, detail: detail, title: title + ": matched a " + alertSignalNoun(r.Signal),
				summary: map[string]string{"metric": "count", "value": strconv.FormatInt(f.count, 10), "request_id": f.samples[len(f.samples)-1].RequestID, "trace_id": f.samples[len(f.samples)-1].TraceID}},
				f.count, time.Now().Before(f.rule.mutedUntil), r.CooldownD, f.rule.stored)
			cancel()
		}
	}
	ticker := time.NewTicker(alertMatchFold)
	defer ticker.Stop()
	add := func(m alertMatch) {
		key := m.rule.rule.ID + "\x00" + m.group
		f := pending[key]
		if f == nil {
			f = &fold{rule: m.rule, group: m.group}
			pending[key] = f
		}
		f.count++
		if len(f.samples) >= alertRuleSamples {
			f.samples = f.samples[1:]
		}
		f.samples = append(f.samples, m.sample)
	}
	for {
		select {
		case <-ctx.Done():
			// Matches already queued by the last requests are written.
			for {
				select {
				case m := <-s.alertRules.matches:
					add(m)
					continue
				default:
				}
				break
			}
			flush()
			return
		case m := <-s.alertRules.matches:
			add(m)
		case <-ticker.C:
			flush()
		}
	}
}

func alertSignalNoun(signal string) string {
	switch signal {
	case config.AlertSignalSpans:
		return "span"
	case config.AlertSignalPrompts:
		return "prompt event"
	case config.AlertSignalExperiments:
		return "finished experiment"
	}
	return "request"
}

// AlertSignal is an alert another gateway feature raises through the
// alert rules: it lands on the Alerts
// screen, is acknowledged, resolved and muted there, deduplicates by
// monitor and group, honors the cooldown and is delivered to the given
// channels, exactly as a rule's alert.
type AlertSignal struct {
	// Source names the raising feature in lower snake case, such as
	// evaluation_monitor; it is the alert's source and a metric label.
	Source string
	// MonitorID identifies the raising object within the source (at most
	// 64 characters); Name is what the screen shows.
	MonitorID, Name string
	// TeamID is the owning team: the alert is team-scoped and visible to
	// that team's readers only. OrganizationID instead, with no team,
	// makes it organization-scoped: visible to that organization's
	// readers, for a signal about the organization as a whole.
	TeamID, OrganizationID string
	// Group separates alerts of one monitor (an evaluator, a model); empty
	// is one alert per monitor. GroupPrefix limits a resolution to the
	// groups that start with it.
	Group, GroupPrefix string
	// Severity is info, warning or critical.
	Severity string
	Title    string
	// Detail is bounded metadata: never content. The keys the screen
	// understands are metric, value, threshold, operator, window_from,
	// window_to, group_by, group and samples ([]store.AlertSample).
	Detail map[string]any
	// Cooldown is the minimum time between two notifications; zero is the
	// default of a rule.
	Cooldown time.Duration
	// Channels are alert channel IDs; only those open to the team's rules
	// receive the alert.
	Channels []string
}

var alertSignalSource = func(v string) bool {
	if len(v) == 0 || len(v) > 32 || v[0] < 'a' || v[0] > 'z' {
		return false
	}
	for _, c := range v {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// alertSignalRule is the rule identity of a signal: its source and monitor.
func alertSignalRule(sig AlertSignal) config.AlertRule {
	if sig.TeamID == "" && sig.OrganizationID != "" {
		return config.AlertRule{ID: sig.Source + ":" + sig.MonitorID, Name: sig.Name, Scope: config.AlertScopeOrganization, OrganizationID: sig.OrganizationID, Severity: sig.Severity, Channels: sig.Channels}
	}
	return config.AlertRule{ID: sig.Source + ":" + sig.MonitorID, Name: sig.Name, Scope: config.AlertScopeTeam, TeamID: sig.TeamID, Severity: sig.Severity, Channels: sig.Channels}
}

// RaiseAlertSignal records an alert for another feature. It needs
// features.alert_rules: with the flag off it does nothing and reports
// ErrAlertRulesDisabled, so a caller can tell the alert went nowhere.
func (s *Server) RaiseAlertSignal(ctx context.Context, sig AlertSignal) (store.Alert, error) {
	c := s.config.Load()
	if !c.Features["alert_rules"] || s.store == nil {
		return store.Alert{}, ErrAlertRulesDisabled
	}
	if !alertSignalSource(sig.Source) || sig.Source == "rule" || sig.MonitorID == "" || len(sig.MonitorID) > 64 || sig.Name == "" || sig.Title == "" || !slices.Contains(config.AlertSeverities, sig.Severity) ||
		!(sig.OrganizationID == "" && corekit.SafeIdentityID.MatchString(sig.TeamID)) && !(sig.TeamID == "" && corekit.SafeIdentityID.MatchString(sig.OrganizationID)) {
		return store.Alert{}, errors.New("invalid alert signal")
	}
	if sig.Cooldown <= 0 {
		sig.Cooldown = config.DefaultAlertRuleCooldown
	}
	rule := alertSignalRule(sig)
	recorded := sig.OrganizationID
	if sig.TeamID != "" {
		var err error
		if recorded, err = s.recordedOrganization(ctx, sig.TeamID); err != nil {
			return store.Alert{}, err
		}
	}
	raised, err := s.store.RaiseAlert(ctx, store.AlertRaise{RecordedOrganization: recorded, RuleID: rule.ID, RuleName: truncateAlertText(sig.Name, 200), Source: sig.Source, Scope: rule.Scope, OrganizationID: rule.OrganizationID, Team: sig.TeamID, Group: truncateAlertText(sig.Group, 256),
		Severity: sig.Severity, Title: truncateAlertText(sig.Title, 300), Detail: sig.Detail, Occurrences: 1, Cooldown: sig.Cooldown, Channels: s.alertRuleChannels(ctx, c, rule)})
	if err != nil {
		return store.Alert{}, err
	}
	s.noteRaised(ctx, raised, sig.Detail)
	return raised.Alert, nil
}

// ResolveAlertSignal resolves the active alerts of a monitor whose group
// is not in firing (pass nil to resolve them all), as the system.
func (s *Server) ResolveAlertSignal(ctx context.Context, sig AlertSignal, firing []string) error {
	c := s.config.Load()
	if !c.Features["alert_rules"] || s.store == nil {
		return ErrAlertRulesDisabled
	}
	if !alertSignalSource(sig.Source) || sig.MonitorID == "" {
		return errors.New("invalid alert signal")
	}
	rule := alertSignalRule(sig)
	resolved, err := s.store.ResolveClearedAlertsOf(ctx, rule.ID, sig.GroupPrefix, firing, s.alertRuleChannels(ctx, c, rule))
	for _, a := range resolved {
		s.noteAlert(ctx, "resolved", a, nil)
	}
	return err
}

// ErrAlertRulesDisabled is a signal raised with features.alert_rules off.
var ErrAlertRulesDisabled = errors.New("alert rules are disabled")

// observeAlertExperimentEvent matches a finished run against the realtime
// rules of the experiments signal; a team or organization rule covers only
// its own teams' runs (compiledAlertRule.matches).
func (s *Server) observeAlertExperimentEvent(detail map[string]string) {
	set := s.alertRules.realtime.Load()
	if set == nil || len(set.experiments) == 0 {
		return
	}
	get := func(field string) (string, int64) {
		switch field {
		case "items", "failed", "duration_ms":
			n, _ := strconv.ParseInt(detail[field], 10, 64)
			return "", n
		}
		return detail[field], 0
	}
	name := "experiment " + detail["name"] + " " + detail["status"]
	for _, rule := range set.experiments {
		if !rule.matches(detail["team"], get) {
			continue
		}
		group := ""
		if rule.rule.GroupBy != "" {
			group, _ = get(rule.rule.GroupBy)
		}
		s.offerAlertMatch(alertMatch{rule: rule, group: group, sample: store.AlertSample{At: time.Now().UTC(), RequestID: detail["run_id"], Team: detail["team"], Name: corekit.BoundText(name, 200)}})
	}
}
