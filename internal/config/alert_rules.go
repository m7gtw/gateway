package config

import (
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/querylang"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Alert rules (features.alert_rules). A rule matches critical
// conditions in the request log or the stored spans. A realtime rule is
// checked against each request or span as it is recorded; a scheduled rule
// runs a bounded scan over a time window, on a cron schedule or a fixed
// interval, on one replica at a time. A match opens an alert (or adds to the
// open one of the same rule and group), which the Alerts screen lists and
// the rule's channels deliver.

// AlertRuleEvent is the alert-channel event of a rule's alert. A channel
// subscribes to it to become selectable by rules; a rule delivers only to
// the channels it names, never to every subscriber.
const AlertRuleEvent = "alert_rule"

// AlertRulesConfig is alerting.alert_rules.
type AlertRulesConfig struct {
	// Tick is how often each replica looks for due scheduled rules and
	// refreshes its realtime rules. Empty is DefaultAlertRuleTick.
	Tick string `yaml:"tick" json:"tick,omitempty"`
	// Items are the rules declared in YAML; the console shows them read-only.
	Items []AlertRule `yaml:"items" json:"items,omitempty"`
}

// Bounds of alerting.alert_rules.
const (
	DefaultAlertRuleTick     = 30 * time.Second
	MinAlertRuleTick         = 5 * time.Second
	MaxAlertRuleTick         = 5 * time.Minute
	MaxAlertRules            = 200
	MaxAlertRuleFilters      = 10
	MaxAlertRuleFilterValues = 20
	MaxAlertRuleChannels     = 8
	DefaultAlertRuleWindow   = 5 * time.Minute
	MinAlertRuleWindow       = time.Minute
	MaxAlertRuleWindow       = 31 * 24 * time.Hour
	DefaultAlertRuleEvery    = time.Minute
	MinAlertRuleEvery        = 30 * time.Second
	MaxAlertRuleEvery        = 24 * time.Hour
	DefaultAlertRuleCooldown = 15 * time.Minute
	MinAlertRuleCooldown     = time.Minute
	MaxAlertRuleCooldown     = 7 * 24 * time.Hour
	MaxAlertRuleDeprecated   = 100
)

// AppliedTick returns the effective scheduler tick.
func (a AlertRulesConfig) AppliedTick() time.Duration {
	return operationalDuration(a.Tick, DefaultAlertRuleTick)
}

// AlertRuleFilter narrows a rule to rows whose field compares to the values:
// eq and neq take up to MaxAlertRuleFilterValues values (any of / none of);
// gt, gte, lt and lte take one number and apply to numeric fields.
type AlertRuleFilter struct {
	Field  string   `yaml:"field" json:"field"`
	Op     string   `yaml:"op" json:"op,omitempty"`
	Values []string `yaml:"values" json:"values"`
}

// AlertDeprecatedModel is one model the operator declares deprecated, for
// the deprecated_model_traffic built-in rule.
type AlertDeprecatedModel struct {
	Model string `yaml:"model" json:"model"`
	// Date is the published deprecation date (YYYY-MM-DD), shown in the
	// alert; empty when the provider published none.
	Date string `yaml:"date" json:"date,omitempty"`
}

// AlertRule is one rule, from YAML or stored by the API and console.
type AlertRule struct {
	ID          string `yaml:"id" json:"id"`
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description" json:"description,omitempty"`
	// Scope is global (every team; gateway administrators only),
	// organization (the teams of OrganizationID) or team (TeamID).
	Scope          string `yaml:"scope" json:"scope"`
	OrganizationID string `yaml:"organization_id" json:"organization_id,omitempty"`
	TeamID         string `yaml:"team_id" json:"team_id,omitempty"`
	Disabled       bool   `yaml:"disabled" json:"disabled"`
	// Mode is realtime (each recorded request or span is matched as it
	// arrives; filters only) or scheduled (a scan over Window).
	Mode string `yaml:"mode" json:"mode"`
	// Signal is requests (the request log) or spans (the span store).
	Signal  string            `yaml:"signal" json:"signal"`
	Filters []AlertRuleFilter `yaml:"filters" json:"filters,omitempty"`
	// Query narrows a scheduled rule with the query language
	// (trace_query), beside the filters: the logs scope for the requests
	// signal, the spans scope for the spans signal. A monitor reads no
	// captured content, so a text term is refused.
	Query string `yaml:"query" json:"query,omitempty"`
	// Metric, Operator and Threshold are the scheduled condition: the rule
	// fires when the metric over the window compares true. Empty is
	// count gte 1 (any match).
	Metric    string  `yaml:"metric" json:"metric,omitempty"`
	Operator  string  `yaml:"operator" json:"operator,omitempty"`
	Threshold float64 `yaml:"threshold" json:"threshold"`
	// MinSamples is the number of matching rows a rate or latency metric
	// needs before it is judged; below it the scan reports no data.
	MinSamples int    `yaml:"min_samples" json:"min_samples,omitempty"`
	Window     string `yaml:"window" json:"window,omitempty"`
	// GroupBy evaluates the condition per value of one field (for example
	// model or team) and opens one alert per value.
	GroupBy string `yaml:"group_by" json:"group_by,omitempty"`
	// Schedule is a five-field cron expression in UTC; Every is a fixed
	// interval. A scheduled rule sets at most one; neither is every minute.
	Schedule string `yaml:"schedule" json:"schedule,omitempty"`
	Every    string `yaml:"every" json:"every,omitempty"`
	Severity string `yaml:"severity" json:"severity,omitempty"`
	// Cooldown is the minimum time between two notifications of the same
	// rule and group; matches in between only add to the open alert.
	Cooldown string   `yaml:"cooldown" json:"cooldown,omitempty"`
	Channels []string `yaml:"channels" json:"channels,omitempty"`
	// Builtin names a built-in rule (AlertBuiltinRules); its condition is
	// fixed and tuned by the fields below, and Mode is always scheduled.
	Builtin string `yaml:"builtin" json:"builtin,omitempty"`
	// Multiplier and MinimumIncrease tune a spike rule: it fires when the
	// last 24 hours reach Multiplier times the daily average of the
	// BaselineDays before them and exceed it by MinimumIncrease. Zero is
	// the built-in's default.
	Multiplier      float64 `yaml:"multiplier" json:"multiplier,omitempty"`
	MinimumIncrease float64 `yaml:"minimum_increase" json:"minimum_increase,omitempty"`
	BaselineDays    int     `yaml:"baseline_days" json:"baseline_days,omitempty"`
	// DeprecatedModels are the models deprecated_model_traffic watches,
	// next to the ones the model registry publishes as deprecated.
	DeprecatedModels []AlertDeprecatedModel `yaml:"deprecated_models" json:"deprecated_models,omitempty"`
	// Source is yaml or console; never read from input.
	Source string `yaml:"-" json:"source,omitempty"`
}

// Rule vocabulary.
const (
	AlertScopeGlobal       = "global"
	AlertScopeOrganization = "organization"
	AlertScopeTeam         = "team"
	AlertModeRealtime      = "realtime"
	AlertModeScheduled     = "scheduled"
	AlertSignalRequests    = "requests"
	AlertSignalSpans       = "spans"
	// AlertSignalPrompts is the prompt events (prompt_events):
	// a realtime rule matches each change of the registry of its own
	// team or organization.
	AlertSignalPrompts = "prompts"
	// AlertSignalExperiments is the finished experiment runs
	// (experiment_traces): a realtime rule matches each experiment_finished
	// event of its own team or organization.
	AlertSignalExperiments = "experiments"
)

// AlertSeverities, lowest first.
var AlertSeverities = []string{"info", "warning", "critical"}

// AlertRuleOperators compare a metric with its threshold.
var AlertRuleOperators = []string{"gt", "gte", "lt", "lte"}

// AlertFilterOps are the filter comparisons.
var AlertFilterOps = []string{"eq", "neq", "gt", "gte", "lt", "lte"}

// AlertField describes one filterable field of a signal.
type AlertField struct {
	Name    string `json:"name"`
	Numeric bool   `json:"numeric"`
	// Group reports whether the field may be a rule's group_by.
	Group bool `json:"group"`
}

// AlertRequestFields are the request log fields a rule may filter on.
var AlertRequestFields = []AlertField{
	{"team", false, true}, {"model", false, true}, {"requested_model", false, true}, {"provider", false, true}, {"operation", false, true},
	{"status", true, true}, {"status_class", false, true}, {"error_code", false, true}, {"origin", false, true}, {"key_id", false, true},
	{"principal", false, true}, {"end_user", false, false}, {"guardrail", false, true}, {"timeout_kind", false, true}, {"service_tier", false, false},
	{"duration_ms", true, false}, {"input_tokens", true, false}, {"output_tokens", true, false}, {"attempts", true, false},
}

// AlertSpanFields are the stored span fields a rule may filter on.
var AlertSpanFields = []AlertField{
	{"team", false, true}, {"kind", false, true}, {"subkind", false, true}, {"name", false, true}, {"origin", false, true}, {"status", false, true},
	{"http_status", true, true}, {"error_code", false, true}, {"model", false, true}, {"provider", false, true}, {"key_id", false, true},
	{"principal", false, true}, {"duration_ms", true, false},
}

// AlertPromptFields are the fields of a prompt event a rule may filter
// on.
var AlertPromptFields = []AlertField{
	{"event", false, true}, {"prompt_id", false, true}, {"team", false, true}, {"path", false, true}, {"label", false, true}, {"revision", true, false},
}

// ExperimentFinishedEvent is recorded once per finished experiment run of a
// team with experiment_traces.
const ExperimentFinishedEvent = "experiment_finished"

// AlertExperimentFields are the fields of an experiment_finished event a
// rule may filter on.
var AlertExperimentFields = []AlertField{
	{"team", false, true}, {"status", false, true}, {"dataset_id", false, true}, {"model", false, true}, {"suite_id", false, true}, {"verdict", false, true},
	{"items", true, false}, {"failed", true, false}, {"duration_ms", true, false},
}

// AlertRequestMetrics and AlertSpanMetrics are the scheduled conditions.
var (
	AlertRequestMetrics = []string{"count", "error_count", "error_rate", "avg_latency_ms", "p50_latency_ms", "p95_latency_ms", "p99_latency_ms", "spend_usd", "total_tokens", "cache_hit_rate", "uncached_prompt_tokens"}
	AlertSpanMetrics    = []string{"count", "error_count", "error_rate", "avg_latency_ms", "p50_latency_ms", "p95_latency_ms", "p99_latency_ms"}
)

// AlertBuiltin is one built-in rule: off until an operator creates a rule
// that names it.
type AlertBuiltin struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	// Metric is the request metric a spike rule compares day over day.
	Metric          string  `json:"metric,omitempty"`
	Multiplier      float64 `json:"multiplier,omitempty"`
	MinimumIncrease float64 `json:"minimum_increase,omitempty"`
	BaselineDays    int     `json:"baseline_days,omitempty"`
	MinSamples      int     `json:"min_samples,omitempty"`
	Schedule        string  `json:"schedule"`
	Cooldown        string  `json:"cooldown"`
	Severity        string  `json:"severity"`
	// Drop makes a spike rule fire on a fall: the last 24 hours at least
	// MinimumIncrease below the baseline (the prompt-cache hit rate).
	Drop bool `json:"drop,omitempty"`
	// Below makes it a floor: the last 24 hours under Below, with no
	// baseline (a low prompt-cache hit rate).
	Below float64 `json:"below,omitempty"`
}

// AlertBuiltinDeprecated is the built-in that reports traffic still going
// to deprecated models.
const AlertBuiltinDeprecated = "deprecated_model_traffic"

// AlertBuiltinRules is the catalog of built-in rules.
var AlertBuiltinRules = []AlertBuiltin{
	{ID: "spend_spike", Name: "Daily spend spike", Description: "Spend of the last 24 hours against the daily average of the baseline days.", Metric: "spend_usd", Multiplier: 3, MinimumIncrease: 50, BaselineDays: 7, Schedule: "5 * * * *", Cooldown: "24h", Severity: "warning"},
	{ID: "traffic_spike", Name: "Daily traffic spike", Description: "Requests of the last 24 hours against the daily average of the baseline days.", Metric: "count", Multiplier: 10, MinimumIncrease: 1000, BaselineDays: 7, Schedule: "5 * * * *", Cooldown: "24h", Severity: "warning"},
	{ID: "latency_spike", Name: "Daily latency spike", Description: "p95 latency of the last 24 hours against the average daily p95 of the baseline days.", Metric: "p95_latency_ms", Multiplier: 3, MinimumIncrease: 500, BaselineDays: 7, MinSamples: 100, Schedule: "5 * * * *", Cooldown: "24h", Severity: "warning"},
	{ID: "error_rate_spike", Name: "Daily error rate spike", Description: "Error rate of the last 24 hours against the average daily error rate of the baseline days.", Metric: "error_rate", Multiplier: 3, MinimumIncrease: 0.05, BaselineDays: 7, MinSamples: 100, Schedule: "5 * * * *", Cooldown: "24h", Severity: "critical"},
	// Prompt caching. The hit rate is the cache reads over the whole
	// prompt (cache included) of the requests whose split is proven.
	{ID: "prompt_cache_hit_drop", Name: "Prompt-cache hit rate drop", Description: "Prompt-cache hit rate of the last 24 hours at least minimum_increase (a ratio, default 0.2: 20 points) below the average daily rate of the baseline days.", Metric: "cache_hit_rate", Drop: true, MinimumIncrease: 0.2, BaselineDays: 7, MinSamples: 50, Schedule: "5 * * * *", Cooldown: "24h", Severity: "warning"},
	{ID: "prompt_cache_low_hit_rate", Name: "Low prompt-cache hit rate", Description: "Prompt-cache hit rate of the last 24 hours under 20%, with at least min_samples requests; for another floor, a scheduled rule on cache_hit_rate.", Metric: "cache_hit_rate", Below: 0.2, MinSamples: 50, Schedule: "5 * * * *", Cooldown: "24h", Severity: "info"},
	{ID: AlertBuiltinDeprecated, Name: "Traffic to deprecated models", Description: "Models declared or published as deprecated that still received requests in the last 30 days, with their daily traffic.", Schedule: "0 6 * * *", Cooldown: "24h", Severity: "warning"},
}

// AlertBuiltinByID finds a built-in rule.
func AlertBuiltinByID(id string) (AlertBuiltin, bool) {
	for _, b := range AlertBuiltinRules {
		if b.ID == id {
			return b, true
		}
	}
	return AlertBuiltin{}, false
}

var (
	alertRuleID          = lazyregexp.New(`^[a-z][a-z0-9_-]{0,63}$`)
	alertRuleFilterValue = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._:/@ -]{0,199}$`)
	alertRuleModel       = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,199}$`)
	alertRuleDate        = lazyregexp.New(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
)

// ValidAlertRuleID reports whether id is a rule identifier.
func ValidAlertRuleID(id string) bool { return alertRuleID.MatchString(id) }

// AlertFields returns the filterable fields of a signal.
func AlertFields(signal string) []AlertField {
	switch signal {
	case AlertSignalSpans:
		return AlertSpanFields
	case AlertSignalPrompts:
		return AlertPromptFields
	case AlertSignalExperiments:
		return AlertExperimentFields
	}
	return AlertRequestFields
}

// AlertMetrics returns the metrics of a signal.
func AlertMetrics(signal string) []string {
	if signal == AlertSignalSpans {
		return AlertSpanMetrics
	}
	return AlertRequestMetrics
}

func alertField(signal, name string) (AlertField, bool) {
	for _, f := range AlertFields(signal) {
		if f.Name == name {
			return f, true
		}
	}
	return AlertField{}, false
}

// AppliedAlertRule is a rule with every default filled in.
type AppliedAlertRule struct {
	AlertRule
	WindowD, EveryD, CooldownD time.Duration
	Cron                       *CronSchedule
}

// Applied fills the defaults of a valid rule.
func (r AlertRule) Applied() AppliedAlertRule {
	a := AppliedAlertRule{AlertRule: r}
	if b, ok := AlertBuiltinByID(r.Builtin); ok {
		a.Mode, a.Signal = AlertModeScheduled, AlertSignalRequests
		if a.Metric = b.Metric; a.Metric == "" {
			a.Metric = "count"
		}
		if a.Multiplier == 0 {
			a.Multiplier = b.Multiplier
		}
		if a.MinimumIncrease == 0 {
			a.MinimumIncrease = b.MinimumIncrease
		}
		if a.BaselineDays == 0 {
			a.BaselineDays = b.BaselineDays
		}
		if a.MinSamples == 0 {
			a.MinSamples = b.MinSamples
		}
		if a.Schedule == "" && a.Every == "" {
			a.Schedule = b.Schedule
		}
		if a.Cooldown == "" {
			a.Cooldown = b.Cooldown
		}
		if a.Severity == "" {
			a.Severity = b.Severity
		}
		a.Window = "24h"
		if r.Builtin == AlertBuiltinDeprecated {
			a.Window = "720h"
		}
	}
	if a.Metric == "" {
		a.Metric = "count"
	}
	if a.Operator == "" {
		a.Operator = "gte"
	}
	if a.Metric == "count" && a.Threshold == 0 && a.Builtin == "" && (a.Operator == "gte" || a.Operator == "gt") {
		// "Any match": a zero threshold on a count would always fire.
		a.Threshold = 1
		a.Operator = "gte"
	}
	if a.Severity == "" {
		a.Severity = "warning"
	}
	a.WindowD = operationalDuration(a.Window, DefaultAlertRuleWindow)
	a.CooldownD = operationalDuration(a.Cooldown, DefaultAlertRuleCooldown)
	a.EveryD = operationalDuration(a.Every, DefaultAlertRuleEvery)
	if a.Schedule != "" {
		if cron, err := ParseCron(a.Schedule); err == nil {
			a.Cron = &cron
		}
	}
	return a
}

// NextRun is the first evaluation of a scheduled rule after t.
func (a AppliedAlertRule) NextRun(t time.Time) time.Time {
	if a.Cron != nil {
		if next, ok := a.Cron.Next(t); ok {
			return next
		}
	}
	return t.Add(a.EveryD)
}

func alertRuleDuration(name, raw string, lo, hi time.Duration) error {
	if raw == "" {
		return nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < lo || d > hi || d%time.Second != 0 {
		return fmt.Errorf("alert rule %s must be a duration of whole seconds from %s to %s", name, lo, hi)
	}
	return nil
}

func alertRuleText(v string, limit int) bool {
	return strings.TrimSpace(v) == v && utf8.RuneCountInString(v) <= limit && strings.IndexFunc(v, unicode.IsControl) < 0
}

// Validate checks one rule in full. It never reads another rule.
func (r AlertRule) Validate() error {
	if !ValidAlertRuleID(r.ID) {
		return fmt.Errorf("alert rule id %q is invalid", r.ID)
	}
	fail := func(format string, args ...any) error {
		return fmt.Errorf("alert rule %s: "+format, append([]any{r.ID}, args...)...)
	}
	if r.Name == "" || !alertRuleText(r.Name, 120) {
		return fail("name must be 1-120 characters")
	}
	if !alertRuleText(r.Description, 500) {
		return fail("description must be at most 500 characters")
	}
	switch r.Scope {
	case AlertScopeGlobal:
		if r.OrganizationID != "" || r.TeamID != "" {
			return fail("a global rule names no organization or team")
		}
	case AlertScopeOrganization:
		if !teamID.MatchString(r.OrganizationID) || r.TeamID != "" {
			return fail("an organization rule needs organization_id and no team_id")
		}
	case AlertScopeTeam:
		if !teamID.MatchString(r.TeamID) || r.OrganizationID != "" {
			return fail("a team rule needs team_id and no organization_id")
		}
	default:
		return fail("scope must be global, organization or team")
	}
	if r.Severity != "" && !slices.Contains(AlertSeverities, r.Severity) {
		return fail("severity must be info, warning or critical")
	}
	if err := alertRuleDuration("cooldown", r.Cooldown, MinAlertRuleCooldown, MaxAlertRuleCooldown); err != nil {
		return fail("%s", strings.TrimPrefix(err.Error(), "alert rule "))
	}
	if len(r.Channels) > MaxAlertRuleChannels {
		return fail("at most %d channels", MaxAlertRuleChannels)
	}
	seen := map[string]bool{}
	for _, ch := range r.Channels {
		if !ValidAlertChannelID(ch) || seen[ch] {
			return fail("channel %q is invalid or repeated", ch)
		}
		seen[ch] = true
	}
	if r.Schedule != "" && r.Every != "" {
		return fail("set schedule or every, not both")
	}
	if r.Schedule != "" {
		cron, err := ParseCron(r.Schedule)
		if err != nil {
			return fail("schedule: %s", err)
		}
		if _, ok := cron.Next(time.Now()); !ok {
			return fail("schedule never runs")
		}
	}
	if err := alertRuleDuration("every", r.Every, MinAlertRuleEvery, MaxAlertRuleEvery); err != nil {
		return fail("%s", strings.TrimPrefix(err.Error(), "alert rule "))
	}
	if r.GroupBy != "" {
		signal := r.Signal
		if r.Builtin != "" {
			signal = AlertSignalRequests
		}
		if f, ok := alertField(signal, r.GroupBy); !ok || !f.Group {
			return fail("group_by %q is not a groupable field", r.GroupBy)
		}
	}
	if err := r.validateFilters(); err != nil {
		return fail("%s", err)
	}
	if r.Query != "" {
		if r.Builtin != "" || r.Mode != AlertModeScheduled {
			return fail("query is for scheduled rules you define; a realtime or built-in rule keeps its filters")
		}
		if _, err := ParseAlertRuleQuery(r.Signal, r.Query); err != nil {
			return fail("query: %s", err)
		}
	}
	if r.Builtin != "" {
		return r.validateBuiltin(fail)
	}
	if r.Multiplier != 0 || r.MinimumIncrease != 0 || r.BaselineDays != 0 || len(r.DeprecatedModels) != 0 {
		return fail("multiplier, minimum_increase, baseline_days and deprecated_models apply only to built-in rules")
	}
	if r.Signal != AlertSignalRequests && r.Signal != AlertSignalSpans && r.Signal != AlertSignalPrompts && r.Signal != AlertSignalExperiments {
		return fail("signal must be requests, spans, prompts or experiments")
	}
	if r.Signal == AlertSignalPrompts && r.Mode != AlertModeRealtime {
		return fail("a prompts rule is realtime: it matches each prompt event as it is recorded")
	}
	if r.Signal == AlertSignalExperiments && r.Mode != AlertModeRealtime {
		return fail("an experiments rule is realtime: it matches each finished run as it is recorded")
	}
	switch r.Mode {
	case AlertModeRealtime:
		if r.Metric != "" || r.Operator != "" || r.Threshold != 0 || r.Window != "" || r.Schedule != "" || r.Every != "" || r.MinSamples != 0 {
			return fail("a realtime rule has filters only; metric, operator, threshold, min_samples, window, schedule and every are for scheduled rules")
		}
		if len(r.Filters) == 0 {
			return fail("a realtime rule needs at least one filter")
		}
	case AlertModeScheduled:
		if r.Metric != "" && !slices.Contains(AlertMetrics(r.Signal), r.Metric) {
			return fail("metric %q is not a %s metric", r.Metric, r.Signal)
		}
		if r.Operator != "" && !slices.Contains(AlertRuleOperators, r.Operator) {
			return fail("operator must be gt, gte, lt or lte")
		}
		if math.IsNaN(r.Threshold) || math.IsInf(r.Threshold, 0) || r.Threshold < 0 || r.Threshold > 1e15 {
			return fail("threshold must be a number from 0 to 1e15")
		}
		if r.Threshold == 0 && r.Metric != "" && r.Metric != "count" && (r.Operator == "" || r.Operator == "gte") {
			return fail("%s gte 0 is always true; set a threshold or use gt", r.Metric)
		}
		if (r.Metric == "error_rate" || r.Metric == "cache_hit_rate") && r.Threshold > 1 {
			return fail("an %s threshold is a ratio from 0 to 1", r.Metric)
		}
		if r.Metric == "cache_hit_rate" && r.Signal != AlertSignalRequests {
			return fail("cache_hit_rate is a request metric")
		}
		if r.MinSamples < 0 || r.MinSamples > 1000000 {
			return fail("min_samples must be from 0 to 1000000")
		}
		if err := alertRuleDuration("window", r.Window, MinAlertRuleWindow, MaxAlertRuleWindow); err != nil {
			return fail("%s", strings.TrimPrefix(err.Error(), "alert rule "))
		}
	default:
		return fail("mode must be realtime or scheduled")
	}
	return nil
}

func (r AlertRule) validateBuiltin(fail func(string, ...any) error) error {
	b, ok := AlertBuiltinByID(r.Builtin)
	if !ok {
		return fail("builtin %q is unknown", r.Builtin)
	}
	if r.Mode != "" && r.Mode != AlertModeScheduled || r.Signal != "" && r.Signal != AlertSignalRequests {
		return fail("a built-in rule is a scheduled rule over requests")
	}
	if r.Metric != "" || r.Operator != "" || r.Threshold != 0 || r.Window != "" {
		return fail("a built-in rule fixes its metric, operator, threshold and window")
	}
	if r.MinSamples < 0 || r.MinSamples > 1000000 {
		return fail("min_samples must be from 0 to 1000000")
	}
	if b.ID == AlertBuiltinDeprecated {
		if r.Multiplier != 0 || r.MinimumIncrease != 0 || r.BaselineDays != 0 || r.MinSamples != 0 || r.GroupBy != "" {
			return fail("deprecated_model_traffic takes deprecated_models only")
		}
		if len(r.DeprecatedModels) > MaxAlertRuleDeprecated {
			return fail("at most %d deprecated_models", MaxAlertRuleDeprecated)
		}
		seen := map[string]bool{}
		for _, m := range r.DeprecatedModels {
			if !alertRuleModel.MatchString(m.Model) || seen[m.Model] {
				return fail("deprecated model %q is invalid or repeated", m.Model)
			}
			seen[m.Model] = true
			if m.Date != "" {
				if _, err := time.Parse("2006-01-02", m.Date); err != nil || !alertRuleDate.MatchString(m.Date) {
					return fail("deprecated model %s: date must be YYYY-MM-DD", m.Model)
				}
			}
		}
		return nil
	}
	if len(r.DeprecatedModels) != 0 {
		return fail("deprecated_models apply only to deprecated_model_traffic")
	}
	if r.Multiplier != 0 && (math.IsNaN(r.Multiplier) || r.Multiplier < 1.1 || r.Multiplier > 1000) {
		return fail("multiplier must be from 1.1 to 1000")
	}
	if math.IsNaN(r.MinimumIncrease) || r.MinimumIncrease < 0 || r.MinimumIncrease > 1e12 {
		return fail("minimum_increase must be from 0 to 1e12")
	}
	if r.BaselineDays != 0 && (r.BaselineDays < 2 || r.BaselineDays > 28) {
		return fail("baseline_days must be from 2 to 28")
	}
	if b.Below > 0 && (r.Multiplier != 0 || r.MinimumIncrease != 0 || r.BaselineDays != 0) {
		return fail("%s takes min_samples and group_by only", b.ID)
	}
	if b.Drop && (r.Multiplier != 0 || r.MinimumIncrease > 1) {
		return fail("%s takes no multiplier, and its minimum_increase is a ratio from 0 to 1", b.ID)
	}
	return nil
}

func (r AlertRule) validateFilters() error {
	if len(r.Filters) > MaxAlertRuleFilters {
		return fmt.Errorf("at most %d filters", MaxAlertRuleFilters)
	}
	signal := r.Signal
	if r.Builtin != "" {
		signal = AlertSignalRequests
	}
	for _, f := range r.Filters {
		field, ok := alertField(signal, f.Field)
		if !ok {
			return fmt.Errorf("filter field %q is not a %s field", f.Field, signal)
		}
		op := f.Op
		if op == "" {
			op = "eq"
		}
		if !slices.Contains(AlertFilterOps, op) {
			return fmt.Errorf("filter %s: op must be eq, neq, gt, gte, lt or lte", f.Field)
		}
		if len(f.Values) == 0 || len(f.Values) > MaxAlertRuleFilterValues {
			return fmt.Errorf("filter %s needs 1-%d values", f.Field, MaxAlertRuleFilterValues)
		}
		ordered := op != "eq" && op != "neq"
		if ordered && (!field.Numeric || len(f.Values) != 1) {
			return fmt.Errorf("filter %s: %s takes one number on a numeric field", f.Field, op)
		}
		for _, v := range f.Values {
			if field.Numeric {
				if n, err := strconv.ParseInt(v, 10, 64); err != nil || n < 0 || n > 1e12 {
					return fmt.Errorf("filter %s: %q is not a whole number", f.Field, v)
				}
			} else if !alertRuleFilterValue.MatchString(v) {
				return fmt.Errorf("filter %s has an invalid value", f.Field)
			}
		}
	}
	return nil
}

func (c *Config) validateAlertRules() error {
	rules := c.Alerting.Rules
	if rules.Tick != "" {
		if d, err := time.ParseDuration(rules.Tick); err != nil || d < MinAlertRuleTick || d > MaxAlertRuleTick {
			return fmt.Errorf("alerting.alert_rules.tick must be a duration from %s to %s", MinAlertRuleTick, MaxAlertRuleTick)
		}
	}
	if len(rules.Items) > MaxAlertRules {
		return fmt.Errorf("alerting.alert_rules.items supports at most %d rules", MaxAlertRules)
	}
	ids := map[string]bool{}
	for _, r := range rules.Items {
		if err := r.Validate(); err != nil {
			return err
		}
		if ids[r.ID] {
			return fmt.Errorf("alert rule IDs must be unique: %s", r.ID)
		}
		ids[r.ID] = true
		for _, id := range r.Channels {
			if !c.alertRuleChannel(id, r) {
				return fmt.Errorf("alert rule %s: channel %s is not declared with the %s event, or is not open to the rule's team or organization (rule_teams, rule_organizations)", r.ID, id, AlertRuleEvent)
			}
		}
	}
	return nil
}

// alertRuleChannel reports whether a YAML rule may name the channel: one
// declared in YAML too, subscribed to the rule event and open to the rule's
// scope. A team's organization is not known to the configuration, so a team
// rule also passes when the channel lists some organization; delivery then
// checks the team's organization as stored.
func (c *Config) alertRuleChannel(id string, r AlertRule) bool {
	for _, ch := range c.Alerting.Channels {
		if ch.ID != id || !slices.Contains(ch.Events, AlertRuleEvent) {
			continue
		}
		switch r.Scope {
		case AlertScopeGlobal:
			return true
		case AlertScopeOrganization:
			return slices.Contains(ch.RuleOrganizations, r.OrganizationID)
		}
		return slices.Contains(ch.RuleTeams, r.TeamID) || len(ch.RuleOrganizations) > 0
	}
	return false
}

// AlertRuleQueryScope is the query language scope of a signal.
func AlertRuleQueryScope(signal string) string {
	if signal == AlertSignalSpans {
		return querylang.ScopeSpans
	}
	return querylang.ScopeLogs
}

// ParseAlertRuleQuery reads a rule's query for its signal. A rule runs
// with no reader: it may name any field, but never captured content, and
// a span rule counts spans by their own fields (no child. or parent.).
func ParseAlertRuleQuery(signal, query string) (*querylang.Expr, error) {
	vis := querylang.Everything
	// Nor a topic: a rule has no reader whose maps would resolve the name;
	// Topics raises its own findings as alerts.
	vis.Text, vis.Topics = false, false
	scope := AlertRuleQueryScope(signal)
	e, err := querylang.Parse(query, querylang.Options{Scope: scope, Vis: vis})
	if err != nil {
		return nil, err
	}
	if scope == querylang.ScopeSpans && e.Has(querylang.KindRelated) {
		return nil, errors.New("child. and parent. terms are not read by a rule; it counts spans by their own fields")
	}
	return e, nil
}
