package config

import (
	"strings"
	"testing"
	"time"
)

func TestCronSchedule(t *testing.T) {
	at := func(v string) time.Time {
		parsed, err := time.Parse(time.RFC3339, v)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	for _, tc := range []struct{ expr, after, want string }{
		{"* * * * *", "2026-11-24T10:00:30Z", "2026-11-24T10:01:00Z"},
		{"*/15 * * * *", "2026-11-24T10:14:59Z", "2026-11-24T10:15:00Z"},
		{"*/15 * * * *", "2026-11-24T10:45:00Z", "2026-11-24T11:00:00Z"},
		{"5 * * * *", "2026-11-24T10:05:00Z", "2026-11-24T11:05:00Z"},
		{"0 6 * * *", "2026-11-24T06:00:00Z", "2026-11-25T06:00:00Z"},
		{"0 6 * * 1-5", "2026-11-27T07:00:00Z", "2026-11-30T06:00:00Z"},
		{"30 9 1 * *", "2026-11-24T00:00:00Z", "2026-12-01T09:30:00Z"},
		{"0 0 29 2 *", "2026-11-24T00:00:00Z", "2028-02-29T00:00:00Z"},
		{"0 12 * * 7", "2026-11-24T00:00:00Z", "2026-11-29T12:00:00Z"},
		{"0 12 * * 0", "2026-11-24T00:00:00Z", "2026-11-29T12:00:00Z"},
		{"0 0 13 * 5", "2026-11-24T00:00:00Z", "2026-11-27T00:00:00Z"},
		{"10,40 8-9 * 12 *", "2026-11-24T00:00:00Z", "2026-12-01T08:10:00Z"},
		{"0 23 31 12 *", "2026-12-31T23:00:00Z", "2027-12-31T23:00:00Z"},
		{"0 3 * * *", "2026-11-24T13:00:00+05:30", "2026-11-25T03:00:00Z"},
	} {
		c, err := ParseCron(tc.expr)
		if err != nil {
			t.Fatal(tc.expr, err)
		}
		got, ok := c.Next(at(tc.after))
		if !ok || !got.Equal(at(tc.want)) {
			t.Fatalf("%q after %s: got %s (%v), want %s", tc.expr, tc.after, got.Format(time.RFC3339), ok, tc.want)
		}
	}
	for _, expr := range []string{"", "* * * *", "* * * * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8", "*/0 * * * *", "5-1 * * * *", "a * * * *", "1,,2 * * * *", "@daily"} {
		if _, err := ParseCron(expr); err == nil {
			t.Fatal("accepted", expr)
		}
	}
	never, err := ParseCron("0 0 30 2 *")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := never.Next(at("2026-11-24T00:00:00Z")); ok {
		t.Fatal("February 30 has a next run")
	}
}

func validAlertRule() AlertRule {
	return AlertRule{ID: "errors", Name: "Errors", Scope: AlertScopeTeam, TeamID: "payments", Mode: AlertModeScheduled, Signal: AlertSignalRequests,
		Filters: []AlertRuleFilter{{Field: "status", Op: "gte", Values: []string{"500"}}}, Metric: "count", Operator: "gte", Threshold: 10, Window: "5m", Every: "1m", Severity: "critical", Cooldown: "15m", Channels: []string{"oncall"}}
}

func TestAlertRuleValidation(t *testing.T) {
	if err := validAlertRule().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*AlertRule){
		"id":                      func(r *AlertRule) { r.ID = "Bad ID" },
		"name":                    func(r *AlertRule) { r.Name = "" },
		"name control":            func(r *AlertRule) { r.Name = "a\nb" },
		"description":             func(r *AlertRule) { r.Description = strings.Repeat("x", 501) },
		"scope":                   func(r *AlertRule) { r.Scope = "tenant" },
		"team scope without team": func(r *AlertRule) { r.TeamID = "" },
		"team scope with org":     func(r *AlertRule) { r.OrganizationID = "acme" },
		"global with team":        func(r *AlertRule) { r.Scope = AlertScopeGlobal },
		"org without org":         func(r *AlertRule) { r.Scope, r.TeamID = AlertScopeOrganization, "" },
		"mode":                    func(r *AlertRule) { r.Mode = "sometimes" },
		"signal":                  func(r *AlertRule) { r.Signal = "metrics" },
		"metric":                  func(r *AlertRule) { r.Metric = "happiness" },
		"span metric":             func(r *AlertRule) { r.Signal, r.Filters, r.Metric = AlertSignalSpans, nil, "spend_usd" },
		"operator":                func(r *AlertRule) { r.Operator = "eq" },
		"threshold":               func(r *AlertRule) { r.Threshold = -1 },
		"rate above one":          func(r *AlertRule) { r.Metric, r.Threshold = "error_rate", 5 },
		"window":                  func(r *AlertRule) { r.Window = "10s" },
		"window too long":         func(r *AlertRule) { r.Window = "1000h" },
		"every":                   func(r *AlertRule) { r.Every = "1s" },
		"schedule and every":      func(r *AlertRule) { r.Schedule = "* * * * *" },
		"schedule":                func(r *AlertRule) { r.Every, r.Schedule = "", "every day" },
		"cooldown":                func(r *AlertRule) { r.Cooldown = "1s" },
		"severity":                func(r *AlertRule) { r.Severity = "fatal" },
		"channel":                 func(r *AlertRule) { r.Channels = []string{"Bad"} },
		"repeated channel":        func(r *AlertRule) { r.Channels = []string{"a", "a"} },
		"schedule never runs":     func(r *AlertRule) { r.Every, r.Schedule = "", "0 0 30 2 *" },
		"always true":             func(r *AlertRule) { r.Metric, r.Threshold = "error_count", 0 },
		"always true by default":  func(r *AlertRule) { r.Metric, r.Operator, r.Threshold = "p95_latency_ms", "", 0 },
		"too many channels":       func(r *AlertRule) { r.Channels = []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"} },
		"filter field":            func(r *AlertRule) { r.Filters = []AlertRuleFilter{{Field: "prompt", Values: []string{"x"}}} },
		"span field on requests":  func(r *AlertRule) { r.Filters = []AlertRuleFilter{{Field: "kind", Values: []string{"request"}}} },
		"filter op":               func(r *AlertRule) { r.Filters[0].Op = "like" },
		"filter no values":        func(r *AlertRule) { r.Filters[0].Values = nil },
		"ordered on text":         func(r *AlertRule) { r.Filters = []AlertRuleFilter{{Field: "model", Op: "gt", Values: []string{"a"}}} },
		"ordered two values":      func(r *AlertRule) { r.Filters[0].Values = []string{"500", "502"} },
		"numeric text":            func(r *AlertRule) { r.Filters[0].Values = []string{"5xx"} },
		"value with quote":        func(r *AlertRule) { r.Filters = []AlertRuleFilter{{Field: "model", Values: []string{"a' OR 1=1"}}} },
		"group by":                func(r *AlertRule) { r.GroupBy = "duration_ms" },
		"group by unknown":        func(r *AlertRule) { r.GroupBy = "prompt" },
		"spike field on a rule":   func(r *AlertRule) { r.Multiplier = 3 },
		"deprecated on a rule":    func(r *AlertRule) { r.DeprecatedModels = []AlertDeprecatedModel{{Model: "m"}} },
		"realtime with metric":    func(r *AlertRule) { r.Mode = AlertModeRealtime },
		"realtime without filter": func(r *AlertRule) {
			*r = AlertRule{ID: "x", Name: "x", Scope: AlertScopeGlobal, Mode: AlertModeRealtime, Signal: AlertSignalRequests}
		},
		"builtin unknown": func(r *AlertRule) { *r = AlertRule{ID: "x", Name: "x", Scope: AlertScopeGlobal, Builtin: "magic"} },
		"builtin with metric": func(r *AlertRule) {
			*r = AlertRule{ID: "x", Name: "x", Scope: AlertScopeGlobal, Builtin: "spend_spike", Metric: "count"}
		},
		"builtin realtime": func(r *AlertRule) {
			*r = AlertRule{ID: "x", Name: "x", Scope: AlertScopeGlobal, Builtin: "spend_spike", Mode: AlertModeRealtime}
		},
		"builtin multiplier": func(r *AlertRule) {
			*r = AlertRule{ID: "x", Name: "x", Scope: AlertScopeGlobal, Builtin: "spend_spike", Multiplier: 1}
		},
		"builtin baseline": func(r *AlertRule) {
			*r = AlertRule{ID: "x", Name: "x", Scope: AlertScopeGlobal, Builtin: "spend_spike", BaselineDays: 60}
		},
		"spike with models": func(r *AlertRule) {
			*r = AlertRule{ID: "x", Name: "x", Scope: AlertScopeGlobal, Builtin: "spend_spike", DeprecatedModels: []AlertDeprecatedModel{{Model: "m"}}}
		},
		"deprecated multiplier": func(r *AlertRule) {
			*r = AlertRule{ID: "x", Name: "x", Scope: AlertScopeGlobal, Builtin: AlertBuiltinDeprecated, Multiplier: 2}
		},
		"deprecated date": func(r *AlertRule) {
			*r = AlertRule{ID: "x", Name: "x", Scope: AlertScopeGlobal, Builtin: AlertBuiltinDeprecated, DeprecatedModels: []AlertDeprecatedModel{{Model: "m", Date: "soon"}}}
		},
		"deprecated repeat": func(r *AlertRule) {
			*r = AlertRule{ID: "x", Name: "x", Scope: AlertScopeGlobal, Builtin: AlertBuiltinDeprecated, DeprecatedModels: []AlertDeprecatedModel{{Model: "m"}, {Model: "m"}}}
		},
	} {
		r := validAlertRule()
		change(&r)
		if err := r.Validate(); err == nil {
			t.Fatal("accepted", name)
		}
	}
	for name, r := range map[string]AlertRule{
		"realtime":      {ID: "rt", Name: "Blocked", Scope: AlertScopeGlobal, Mode: AlertModeRealtime, Signal: AlertSignalRequests, Filters: []AlertRuleFilter{{Field: "error_code", Values: []string{"guardrail_blocked"}}, {Field: "team", Op: "neq", Values: []string{"sandbox"}}}},
		"span rule":     {ID: "sp", Name: "Slow tools", Scope: AlertScopeOrganization, OrganizationID: "acme", Mode: AlertModeScheduled, Signal: AlertSignalSpans, Filters: []AlertRuleFilter{{Field: "kind", Values: []string{"tool"}}}, Metric: "p95_latency_ms", Operator: "gt", Threshold: 2000, MinSamples: 20, Window: "15m", Schedule: "*/5 * * * *", GroupBy: "name"},
		"any match":     {ID: "any", Name: "Any 5xx", Scope: AlertScopeGlobal, Mode: AlertModeScheduled, Signal: AlertSignalRequests, Filters: []AlertRuleFilter{{Field: "status_class", Values: []string{"5xx"}}}},
		"no traffic":    {ID: "quiet", Name: "No traffic", Scope: AlertScopeTeam, TeamID: "payments", Mode: AlertModeScheduled, Signal: AlertSignalRequests, Metric: "count", Operator: "lte", Threshold: 0, Window: "1h"},
		"spike":         {ID: "spend", Name: "Spend", Scope: AlertScopeGlobal, Builtin: "spend_spike", Multiplier: 2, MinimumIncrease: 10, BaselineDays: 14, GroupBy: "team", Channels: []string{"finance"}},
		"spike default": {ID: "lat", Name: "Latency", Scope: AlertScopeTeam, TeamID: "payments", Builtin: "latency_spike"},
		"deprecated":    {ID: "dep", Name: "Deprecated", Scope: AlertScopeGlobal, Builtin: AlertBuiltinDeprecated, DeprecatedModels: []AlertDeprecatedModel{{Model: "gpt-4-0613", Date: "2026-12-01"}, {Model: "vendor/old-model"}}},
	} {
		if err := r.Validate(); err != nil {
			t.Fatal(name, err)
		}
	}
}

func TestAlertRuleApplied(t *testing.T) {
	any := AlertRule{ID: "any", Name: "Any", Scope: AlertScopeGlobal, Mode: AlertModeScheduled, Signal: AlertSignalRequests}.Applied()
	if any.Metric != "count" || any.Operator != "gte" || any.Threshold != 1 || any.WindowD != DefaultAlertRuleWindow || any.EveryD != DefaultAlertRuleEvery || any.CooldownD != DefaultAlertRuleCooldown || any.Severity != "warning" || any.Cron != nil {
		t.Fatalf("%+v", any)
	}
	quiet := AlertRule{ID: "q", Name: "Q", Scope: AlertScopeGlobal, Mode: AlertModeScheduled, Signal: AlertSignalRequests, Operator: "lte"}.Applied()
	if quiet.Threshold != 0 || quiet.Operator != "lte" {
		t.Fatal("a no-traffic rule keeps its zero threshold", quiet.Threshold, quiet.Operator)
	}
	spend := AlertRule{ID: "s", Name: "S", Scope: AlertScopeGlobal, Builtin: "spend_spike"}.Applied()
	if spend.Mode != AlertModeScheduled || spend.Signal != AlertSignalRequests || spend.Metric != "spend_usd" || spend.Multiplier != 3 || spend.MinimumIncrease != 50 || spend.BaselineDays != 7 || spend.Cron == nil || spend.CooldownD != 24*time.Hour || spend.WindowD != 24*time.Hour {
		t.Fatalf("%+v", spend)
	}
	tuned := AlertRule{ID: "s", Name: "S", Scope: AlertScopeGlobal, Builtin: "error_rate_spike", Multiplier: 2, Every: "10m", Severity: "info", Cooldown: "1h"}.Applied()
	if tuned.Multiplier != 2 || tuned.Cron != nil || tuned.EveryD != 10*time.Minute || tuned.Severity != "info" || tuned.CooldownD != time.Hour || tuned.MinSamples != 100 {
		t.Fatalf("%+v", tuned)
	}
	deprecated := AlertRule{ID: "d", Name: "D", Scope: AlertScopeGlobal, Builtin: AlertBuiltinDeprecated}.Applied()
	if deprecated.WindowD != 30*24*time.Hour || deprecated.Metric != "count" || deprecated.Schedule != "0 6 * * *" {
		t.Fatalf("%+v", deprecated)
	}
	cron := AlertRule{ID: "c", Name: "C", Scope: AlertScopeGlobal, Mode: AlertModeScheduled, Signal: AlertSignalRequests, Schedule: "0 * * * *"}.Applied()
	at := time.Date(2026, 11, 24, 10, 20, 0, 0, time.UTC)
	if next := cron.NextRun(at); !next.Equal(time.Date(2026, 11, 24, 11, 0, 0, 0, time.UTC)) {
		t.Fatal(next)
	}
	if next := any.NextRun(at); !next.Equal(at.Add(time.Minute)) {
		t.Fatal(next)
	}
	// Every built-in validates and applies with its defaults.
	for _, b := range AlertBuiltinRules {
		r := AlertRule{ID: "b", Name: b.Name, Scope: AlertScopeGlobal, Builtin: b.ID}
		if err := r.Validate(); err != nil {
			t.Fatal(b.ID, err)
		}
		if a := r.Applied(); a.Cron == nil || a.Severity != b.Severity {
			t.Fatal(b.ID, a)
		}
	}
}

func TestAlertRulesConfig(t *testing.T) {
	base := func() *Config {
		return &Config{Features: map[string]bool{"alert_channels": true, "alert_rules": true}, Alerting: AlertingConfig{
			Channels: []AlertChannel{{ID: "oncall", Name: "On-call", Kind: "slack", URLEnv: "ONCALL_URL", Events: []string{AlertRuleEvent}, RuleTeams: []string{"payments"}, RuleOrganizations: []string{"acme"}}, {ID: "budget", Name: "Budget", Kind: "slack", URLEnv: "BUDGET_URL", Events: []string{"quota_budget_threshold"}}},
			Rules:    AlertRulesConfig{Tick: "10s", Items: []AlertRule{validAlertRule()}},
		}}
	}
	if err := base().validateAlerting(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Config){
		"tick":                      func(c *Config) { c.Alerting.Rules.Tick = "1s" },
		"duplicate rule":            func(c *Config) { c.Alerting.Rules.Items = append(c.Alerting.Rules.Items, validAlertRule()) },
		"unknown channel":           func(c *Config) { c.Alerting.Rules.Items[0].Channels = []string{"nope"} },
		"channel without the event": func(c *Config) { c.Alerting.Rules.Items[0].Channels = []string{"budget"} },
		"invalid rule":              func(c *Config) { c.Alerting.Rules.Items[0].Metric = "nope" },
		"channel of another team": func(c *Config) {
			c.Alerting.Channels[0].RuleTeams, c.Alerting.Channels[0].RuleOrganizations = []string{"search"}, nil
		},
		"channel of another org": func(c *Config) {
			c.Alerting.Rules.Items[0].Scope, c.Alerting.Rules.Items[0].TeamID, c.Alerting.Rules.Items[0].OrganizationID = AlertScopeOrganization, "", "globex"
		},
		"owners without the event": func(c *Config) { c.Alerting.Channels[1].RuleTeams = []string{"payments"} },
		"invalid owner":            func(c *Config) { c.Alerting.Channels[0].RuleTeams = []string{"Bad Team"} },
		"repeated owner":           func(c *Config) { c.Alerting.Channels[0].RuleOrganizations = []string{"acme", "acme"} },
	} {
		c := base()
		change(c)
		if err := c.validateAlerting(); err == nil {
			t.Fatal("accepted", name)
		}
	}
	// A global rule takes any channel with the event; "gt 0" is a real
	// condition.
	open := base()
	open.Alerting.Rules.Items[0].Scope, open.Alerting.Rules.Items[0].TeamID = AlertScopeGlobal, ""
	open.Alerting.Rules.Items[0].Metric, open.Alerting.Rules.Items[0].Operator, open.Alerting.Rules.Items[0].Threshold = "error_rate", "gt", 0
	open.Alerting.Channels[0].RuleTeams, open.Alerting.Channels[0].RuleOrganizations = nil, nil
	if err := open.validateAlerting(); err != nil {
		t.Fatal(err)
	}
	if (AlertRulesConfig{}).AppliedTick() != DefaultAlertRuleTick {
		t.Fatal("default tick")
	}
}
