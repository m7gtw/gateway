package config

import (
	"strings"
	"testing"
)

func TestMonitorValidateAndDefaults(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	base := Monitor{ID: "m", Name: "Pass rate", TeamID: "payments", Type: MonitorPassRate, Evaluation: "helpfulness", Threshold: 0.8}
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
	a := base.Applied()
	if a.Comparison != "lt" || a.WindowD != DefaultMonitorWindow || a.EveryD != DefaultMonitorEvery || a.MinCount != 1 || a.NoData != MonitorNoDataKeep || a.Severity != "warning" || a.Steps() != 12 {
		t.Fatalf("defaults %+v", a)
	}
	health := Monitor{ID: "h", Name: "Health", TeamID: "payments", Type: MonitorHealth, EvaluatorID: "ev_1"}.Applied()
	if health.WindowD != MonitorHealthWindow || health.Comparison != "gte" || health.Threshold != 1 {
		t.Fatalf("health %+v", health)
	}
	if blocked := (Monitor{ID: "h", Name: "Health", TeamID: "payments", Type: MonitorHealth, EvaluatorID: "ev_1", Value: "blocked"}).Applied(); blocked.Threshold != 2 {
		t.Fatalf("blocked %+v", blocked)
	}
	for why, m := range map[string]Monitor{
		"id":                        {ID: "Bad ID", Name: "n", TeamID: "payments", Type: MonitorPassRate, Evaluation: "e"},
		"team":                      {ID: "m", Name: "n", Type: MonitorPassRate, Evaluation: "e"},
		"type":                      {ID: "m", Name: "n", TeamID: "payments", Type: "latency"},
		"no evaluation":             {ID: "m", Name: "n", TeamID: "payments", Type: MonitorPassRate},
		"rate above 1":              {ID: "m", Name: "n", TeamID: "payments", Type: MonitorPassRate, Evaluation: "e", Threshold: 80},
		"warning on the wrong side": {ID: "m", Name: "n", TeamID: "payments", Type: MonitorPassRate, Evaluation: "e", Threshold: 0.8, WarningThreshold: f(0.7)},
		"warning above for gt":      {ID: "m", Name: "n", TeamID: "payments", Type: MonitorCount, Evaluation: "e", Threshold: 10, WarningThreshold: f(20)},
		"window below every":        {ID: "m", Name: "n", TeamID: "payments", Type: MonitorCount, Evaluation: "e", Threshold: 1, Window: "5m", Every: "10m"},
		"window not a multiple":     {ID: "m", Name: "n", TeamID: "payments", Type: MonitorCount, Evaluation: "e", Threshold: 1, Window: "25m", Every: "10m"},
		"every in seconds":          {ID: "m", Name: "n", TeamID: "payments", Type: MonitorCount, Evaluation: "e", Threshold: 1, Window: "5m", Every: "90s"},
		"window too long":           {ID: "m", Name: "n", TeamID: "payments", Type: MonitorCount, Evaluation: "e", Threshold: 1, Window: "48h"},
		"min_count on a count":      {ID: "m", Name: "n", TeamID: "payments", Type: MonitorCount, Evaluation: "e", Threshold: 1, MinCount: 5},
		"span query without query":  {ID: "m", Name: "n", TeamID: "payments", Type: MonitorSpanQuery, Threshold: 1},
		"span query with child":     {ID: "m", Name: "n", TeamID: "payments", Type: MonitorSpanQuery, Threshold: 1, Query: "child.status:error"},
		"span query bad field":      {ID: "m", Name: "n", TeamID: "payments", Type: MonitorSpanQuery, Threshold: 1, Query: "nope:1"},
		"population outside result": {ID: "m", Name: "n", TeamID: "payments", Type: MonitorPassRate, Evaluation: "e", Threshold: 0.5, Query: "tag.env:prod"},
		"health without evaluator":  {ID: "m", Name: "n", TeamID: "payments", Type: MonitorHealth},
		"health with threshold":     {ID: "m", Name: "n", TeamID: "payments", Type: MonitorHealth, EvaluatorID: "ev", Threshold: 1},
		"health every 7m":           {ID: "m", Name: "n", TeamID: "payments", Type: MonitorHealth, EvaluatorID: "ev", Every: "7m"},
		"renotify too short":        {ID: "m", Name: "n", TeamID: "payments", Type: MonitorCount, Evaluation: "e", Threshold: 1, Renotify: "1m"},
		"no_data":                   {ID: "m", Name: "n", TeamID: "payments", Type: MonitorPassRate, Evaluation: "e", Threshold: 0.5, NoData: "ignore"},
		"duplicate channels":        {ID: "m", Name: "n", TeamID: "payments", Type: MonitorCount, Evaluation: "e", Threshold: 1, Channels: []string{"a", "a"}},
	} {
		if err := m.Validate(); err == nil {
			t.Errorf("%s: accepted", why)
		}
	}
	for _, ok := range []Monitor{
		{ID: "m", Name: "n", TeamID: "payments", Type: MonitorSpanQuery, Threshold: 0, Query: "evaluation.sentiment.value:negative", Window: "5m", Every: "1m"},
		{ID: "m", Name: "n", TeamID: "payments", Type: MonitorSpanQuery, Threshold: 5, Query: "guardrail.blocked:true", Window: "10m", Every: "5m"},
		{ID: "m", Name: "n", TeamID: "payments", Type: MonitorPassRate, Evaluation: "e", Threshold: 0.8, WarningThreshold: f(0.9), Query: "model:chat-default -key:k1", MinCount: 20},
		{ID: "m", Name: "n", TeamID: "payments", Type: MonitorJudgeCost, EvaluatorID: "ev", Threshold: 5, Window: "24h", Every: "1h", Renotify: "6h"},
		{ID: "m", Name: "n", TeamID: "payments", Type: MonitorCount, Evaluation: "tone", Assessment: "any", Value: "bad", Threshold: 3},
	} {
		if err := ok.Validate(); err != nil {
			t.Errorf("%+v: %v", ok, err)
		}
	}
}

func TestEvaluationBlockValidation(t *testing.T) {
	channel := AlertChannel{ID: "oncall", Name: "On-call", Kind: "webhook", URLEnv: "X", Events: []string{MonitorAlertEvent}, RuleTeams: []string{"payments"}}
	item := Monitor{ID: "m", Name: "n", TeamID: "payments", Type: MonitorCount, Evaluation: "e", Threshold: 1, Channels: []string{"oncall"}}
	c := &Config{Features: map[string]bool{}}
	c.Alerting.Channels = []AlertChannel{channel}
	c.Evaluation.Monitors.Items = []Monitor{item}
	if err := c.validateEvaluation(); err != nil {
		t.Fatal(err)
	}
	other := item
	other.ID, other.TeamID = "m2", "other"
	for why, change := range map[string]func(*Config){
		"channel of another team": func(c *Config) { c.Evaluation.Monitors.Items = []Monitor{other} },
		"duplicate id":            func(c *Config) { c.Evaluation.Monitors.Items = []Monitor{item, item} },
		"over the team bound": func(c *Config) {
			second := item
			second.ID = "m3"
			c.Evaluation.Monitors.MaxPerTeam, c.Evaluation.Monitors.Items = 1, []Monitor{item, second}
		},
		"tick":         func(c *Config) { c.Evaluation.Monitors.Tick = "1s" },
		"console url":  func(c *Config) { c.Evaluation.Monitors.ConsoleURL = "http://gateway.example.com" },
		"evaluations":  func(c *Config) { c.Evaluation.Metrics.MaxEvaluations = 5000 },
		"value labels": func(c *Config) { n := 100; c.Evaluation.Metrics.MaxValueLabels = &n },
		"metrics flag": func(c *Config) { c.Features["evaluation_metrics"] = true },
		"monitor flag": func(c *Config) { c.Features["evaluation_monitors"] = true },
	} {
		next := &Config{Features: map[string]bool{}}
		next.Alerting.Channels = []AlertChannel{channel}
		next.Evaluation.Monitors.Items = []Monitor{item}
		change(next)
		if err := next.validateEvaluation(); err == nil {
			t.Errorf("%s: accepted", why)
		}
	}
	if !MonitorChannelOpen(channel, "payments", "", true) || MonitorChannelOpen(channel, "other", "acme", true) {
		t.Error("channel openness")
	}
	org := AlertChannel{ID: "o", Events: []string{MonitorRecoveredEvent}, RuleOrganizations: []string{"acme"}}
	if !MonitorChannelOpen(org, "other", "acme", true) || MonitorChannelOpen(org, "other", "globex", true) || !MonitorChannelOpen(org, "other", "", false) {
		t.Error("organization channel openness")
	}
	if c.Evaluation.Metrics.Evaluations() != 200 || c.Evaluation.Metrics.ValueLabels() != 32 || c.Evaluation.Monitors.PerTeam() != 50 || !strings.HasSuffix(c.Evaluation.Monitors.Backtest().String(), "168h0m0s") {
		t.Error("defaults")
	}
}
