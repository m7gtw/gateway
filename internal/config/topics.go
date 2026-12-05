package config

import (
	"fmt"
	"strings"
	"time"
)

// TopicsConfig is the YAML block `topics` (flag topics): the
// model slots, the bounds and the schedules of Topics. The block is the
// base; the settings API stores a whole replacement that takes effect
// within a worker tick, with no restart. Every unset number or duration
// takes its default, so an operator names the models and nothing else.
type TopicsConfig struct {
	// SummaryModel is the chat alias that writes facet summaries. Required
	// for any facet but Signals.
	SummaryModel string `yaml:"summary_model" json:"summary_model"`
	// EmbeddingModel is the embeddings alias. It and EmbeddingDimensions
	// are locked once summaries are embedded: changing them needs the
	// reset that deletes the stored summaries.
	EmbeddingModel      string `yaml:"embedding_model" json:"embedding_model"`
	EmbeddingDimensions int    `yaml:"embedding_dimensions" json:"embedding_dimensions"`
	// NamingModel is the chat alias that names topics; empty uses
	// SummaryModel, so one chat model serves both by default.
	NamingModel string `yaml:"naming_model" json:"naming_model"`
	// ReadinessIdle is how long after its last span a unit is treated as
	// finished.
	ReadinessIdle string      `yaml:"readiness_idle" json:"readiness_idle"`
	Refit         TopicsRefit `yaml:"refit" json:"refit"`
	// BudgetUSDPerDay bounds the helper spend of one organization per UTC
	// day (of one team, when the gateway has no organizations). When it is
	// reached the organization's maps pause.
	BudgetUSDPerDay *float64 `yaml:"budget_usd_per_day" json:"budget_usd_per_day,omitempty"`
	// MaxInputChars bounds a transcript; a longer one is recorded as
	// input_too_large and never truncated.
	MaxInputChars     int    `yaml:"max_input_chars" json:"max_input_chars"`
	MaxMapsPerTeam    int    `yaml:"max_maps_per_team" json:"max_maps_per_team"`
	MaxTopicsPerFacet int    `yaml:"max_topics_per_facet" json:"max_topics_per_facet"`
	MinTopicMembers   int    `yaml:"min_topic_members" json:"min_topic_members"`
	RetentionDays     int    `yaml:"retention_days" json:"retention_days"`
	FitMaxSummaries   int    `yaml:"fit_max_summaries" json:"fit_max_summaries"`
	SetupBackfill     *int   `yaml:"setup_backfill" json:"setup_backfill,omitempty"`
	SnapshotMaxNew    *int   `yaml:"snapshot_max_new_summaries" json:"snapshot_max_new_summaries,omitempty"`
	RefreshCooldown   string `yaml:"refresh_cooldown" json:"refresh_cooldown"`
	// LabelSplitMin: a label of a fixed-label facet is clustered inside
	// only when it holds at least this many units; 0 never splits.
	LabelSplitMin *int `yaml:"label_split_min" json:"label_split_min,omitempty"`
	// MetricTopicLabels opts in to the topic as a metric label, for the
	// largest N topics of each facet; 0 (the default) emits none.
	MetricTopicLabels int            `yaml:"metric_topic_labels" json:"metric_topic_labels"`
	Worker            TopicsWorker   `yaml:"worker" json:"worker"`
	Findings          TopicsFindings `yaml:"findings" json:"findings"`
}

// TopicsRefit is when a live map is fitted again.
type TopicsRefit struct {
	// Schedule is a five-field cron expression in UTC.
	Schedule string `yaml:"schedule" json:"schedule"`
	// WindowDays is how far back a fit reads.
	WindowDays int `yaml:"window_days" json:"window_days"`
	// MinSummaries is the fewest applicable summaries a standard fit
	// takes; a smaller cohort is fitted in small-sample mode from ten.
	MinSummaries int `yaml:"min_summaries" json:"min_summaries"`
}

// TopicsWorker bounds the background work.
type TopicsWorker struct {
	Interval string `yaml:"interval" json:"interval"`
	// BatchSize is the units one map summarises per tick; Concurrency the
	// summary calls in flight at once.
	BatchSize   int `yaml:"batch_size" json:"batch_size"`
	Concurrency int `yaml:"concurrency" json:"concurrency"`
}

// TopicsFindings holds the thresholds of the topic, cost and reliability
// findings (flag topics_findings), raised as alerts.
type TopicsFindings struct {
	Interval string `yaml:"interval" json:"interval"`
	// Window is the period a finding looks at; it is compared with the
	// period of the same length before it.
	Window string `yaml:"window" json:"window"`
	// MinUnits is the fewest units a topic needs before a finding about
	// it is raised.
	MinUnits int `yaml:"min_units" json:"min_units"`
	// SpikeRatio: a topic's share, spend, p95 or error rate is a finding
	// when it is at least this many times the previous window's.
	SpikeRatio float64 `yaml:"spike_ratio" json:"spike_ratio"`
	// NegativeShare: the share of Negative units of the Sentiment facet
	// above which a finding is raised.
	NegativeShare float64 `yaml:"negative_share" json:"negative_share"`
	// PassRateDrop: a topic's evaluation pass rate falling by at least
	// this much (absolute, 0 to 1) is a finding.
	PassRateDrop float64 `yaml:"pass_rate_drop" json:"pass_rate_drop"`
	// CachePrefixTokens: an identical prompt prefix of at least this many
	// input tokens, repeated and billed uncached, is a caching finding.
	CachePrefixTokens int `yaml:"cache_prefix_tokens" json:"cache_prefix_tokens"`
	// LargeToolResultTokens: input tokens a tool result adds to the call
	// after it, above which it is a finding.
	LargeToolResultTokens int `yaml:"large_tool_result_tokens" json:"large_tool_result_tokens"`
	// VerboseRatio: output tokens at least this many times the median of
	// the same model and operation.
	VerboseRatio float64 `yaml:"verbose_ratio" json:"verbose_ratio"`
	// ToolErrorMin and RetryLoopMin: failed calls of one tool, and
	// consecutive repeated calls of one tool in a trace.
	ToolErrorMin int `yaml:"tool_error_min" json:"tool_error_min"`
	RetryLoopMin int `yaml:"retry_loop_min" json:"retry_loop_min"`
	// MinImpactUSD is the smallest spend a cost finding is raised for.
	MinImpactUSD *float64 `yaml:"min_impact_usd" json:"min_impact_usd,omitempty"`
	// Severity and Channels of the alerts.
	Severity string   `yaml:"severity" json:"severity"`
	Channels []string `yaml:"channels" json:"channels"`
}

// Defaults and bounds of the topics block.
const (
	TopicsDefaultReadinessIdle     = 5 * time.Minute
	TopicsMinReadinessIdle         = time.Minute
	TopicsMaxReadinessIdle         = time.Hour
	TopicsDefaultRefitSchedule     = "0 4 * * *"
	TopicsDefaultWindowDays        = 30
	TopicsMaxWindowDays            = 30
	TopicsDefaultMinSummaries      = 100
	TopicsSmallSampleMinSummaries  = 10
	TopicsDefaultBudgetUSD         = 1.0
	TopicsMaxBudgetUSD             = 100000.0
	TopicsDefaultMaxInputChars     = 200000
	TopicsMinMaxInputChars         = 1000
	TopicsMaxMaxInputChars         = 2000000
	TopicsDefaultMaxMapsPerTeam    = 5
	TopicsMaxMapsPerTeam           = 50
	TopicsDefaultMaxTopicsPerFacet = 50
	TopicsMaxTopicsPerFacet        = 200
	TopicsDefaultMinTopicMembers   = 15
	TopicsMinTopicMembers          = 3
	TopicsMaxMinTopicMembers       = 1000
	TopicsDefaultRetentionDays     = 30
	TopicsMaxRetentionDays         = 365
	TopicsDefaultFitMaxSummaries   = 20000
	TopicsMinFitMaxSummaries       = 100
	TopicsMaxFitMaxSummaries       = 100000
	TopicsDefaultSetupBackfill     = 500
	TopicsMaxSetupBackfill         = 5000
	TopicsDefaultSnapshotMaxNew    = 1000
	TopicsMaxSnapshotMaxNew        = 5000
	TopicsDefaultRefreshCooldown   = 15 * time.Minute
	TopicsDefaultLabelSplitMin     = 200
	TopicsMaxMetricTopicLabels     = 50
	TopicsDefaultWorkerInterval    = 15 * time.Second
	TopicsDefaultWorkerBatch       = 20
	TopicsMaxWorkerBatch           = 500
	TopicsDefaultWorkerConcurrency = 4
	TopicsMaxWorkerConcurrency     = 32
	TopicsMinEmbeddingDimensions   = 64
	TopicsMaxEmbeddingDimensions   = 2048
	TopicsDefaultFindingsInterval  = 15 * time.Minute
	TopicsDefaultFindingsWindow    = 24 * time.Hour
	TopicsDefaultFindingsMinUnits  = 20
	TopicsDefaultSpikeRatio        = 2.0
	TopicsDefaultNegativeShare     = 0.3
	TopicsDefaultPassRateDrop      = 0.2
	TopicsDefaultCachePrefixTokens = 1024
	TopicsDefaultLargeToolTokens   = 4000
	TopicsDefaultVerboseRatio      = 4.0
	TopicsDefaultToolErrorMin      = 5
	TopicsDefaultRetryLoopMin      = 3
	TopicsDefaultMinImpactUSD      = 0.01
)

// AppliedTopics is the block with every default filled in and every
// duration parsed: what the worker and the handlers read.
type AppliedTopics struct {
	SummaryModel, EmbeddingModel, NamingModel string
	EmbeddingDimensions                       int
	ReadinessIdle, RefreshCooldown            time.Duration
	RefitSchedule                             string
	RefitCron                                 CronSchedule
	WindowDays, MinSummaries                  int
	BudgetUSDPerDay                           float64
	MaxInputChars, MaxMapsPerTeam             int
	MaxTopicsPerFacet, MinTopicMembers        int
	RetentionDays, FitMaxSummaries            int
	SetupBackfill, SnapshotMaxNew             int
	LabelSplitMin, MetricTopicLabels          int
	WorkerInterval                            time.Duration
	WorkerBatch, WorkerConcurrency            int
	Findings                                  AppliedTopicsFindings
}

// AppliedTopicsFindings is the findings block with its defaults.
type AppliedTopicsFindings struct {
	Interval, Window                                      time.Duration
	MinUnits                                              int
	SpikeRatio, NegativeShare, PassRateDrop, VerboseRatio float64
	CachePrefixTokens, LargeToolResultTokens              int
	ToolErrorMin, RetryLoopMin                            int
	MinImpactUSD                                          float64
	Severity                                              string
	Channels                                              []string
}

func intOr(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

func intPtrOr(v *int, def int) int {
	if v == nil {
		return def
	}
	return *v
}

func floatOr(v, def float64) float64 {
	if v == 0 {
		return def
	}
	return v
}

// Applied fills in the defaults. It is only called on a validated block.
func (t TopicsConfig) Applied() AppliedTopics {
	a := AppliedTopics{
		SummaryModel: strings.TrimSpace(t.SummaryModel), EmbeddingModel: strings.TrimSpace(t.EmbeddingModel), NamingModel: strings.TrimSpace(t.NamingModel),
		EmbeddingDimensions: t.EmbeddingDimensions,
		ReadinessIdle:       operationalDuration(t.ReadinessIdle, TopicsDefaultReadinessIdle), RefreshCooldown: operationalDuration(t.RefreshCooldown, TopicsDefaultRefreshCooldown),
		RefitSchedule: t.Refit.Schedule, WindowDays: intOr(t.Refit.WindowDays, TopicsDefaultWindowDays), MinSummaries: intOr(t.Refit.MinSummaries, TopicsDefaultMinSummaries),
		BudgetUSDPerDay: TopicsDefaultBudgetUSD,
		MaxInputChars:   intOr(t.MaxInputChars, TopicsDefaultMaxInputChars), MaxMapsPerTeam: intOr(t.MaxMapsPerTeam, TopicsDefaultMaxMapsPerTeam),
		MaxTopicsPerFacet: intOr(t.MaxTopicsPerFacet, TopicsDefaultMaxTopicsPerFacet), MinTopicMembers: intOr(t.MinTopicMembers, TopicsDefaultMinTopicMembers),
		RetentionDays: intOr(t.RetentionDays, TopicsDefaultRetentionDays), FitMaxSummaries: intOr(t.FitMaxSummaries, TopicsDefaultFitMaxSummaries),
		SetupBackfill: intPtrOr(t.SetupBackfill, TopicsDefaultSetupBackfill), SnapshotMaxNew: intPtrOr(t.SnapshotMaxNew, TopicsDefaultSnapshotMaxNew),
		LabelSplitMin: intPtrOr(t.LabelSplitMin, TopicsDefaultLabelSplitMin), MetricTopicLabels: t.MetricTopicLabels,
		WorkerInterval: operationalDuration(t.Worker.Interval, TopicsDefaultWorkerInterval), WorkerBatch: intOr(t.Worker.BatchSize, TopicsDefaultWorkerBatch), WorkerConcurrency: intOr(t.Worker.Concurrency, TopicsDefaultWorkerConcurrency),
	}
	if a.NamingModel == "" {
		a.NamingModel = a.SummaryModel
	}
	if a.RefitSchedule == "" {
		a.RefitSchedule = TopicsDefaultRefitSchedule
	}
	a.RefitCron, _ = ParseCron(a.RefitSchedule)
	if t.BudgetUSDPerDay != nil {
		a.BudgetUSDPerDay = *t.BudgetUSDPerDay
	}
	f := t.Findings
	a.Findings = AppliedTopicsFindings{
		Interval: operationalDuration(f.Interval, TopicsDefaultFindingsInterval), Window: operationalDuration(f.Window, TopicsDefaultFindingsWindow), MinUnits: intOr(f.MinUnits, TopicsDefaultFindingsMinUnits),
		SpikeRatio: floatOr(f.SpikeRatio, TopicsDefaultSpikeRatio), NegativeShare: floatOr(f.NegativeShare, TopicsDefaultNegativeShare), PassRateDrop: floatOr(f.PassRateDrop, TopicsDefaultPassRateDrop), VerboseRatio: floatOr(f.VerboseRatio, TopicsDefaultVerboseRatio),
		CachePrefixTokens: intOr(f.CachePrefixTokens, TopicsDefaultCachePrefixTokens), LargeToolResultTokens: intOr(f.LargeToolResultTokens, TopicsDefaultLargeToolTokens),
		ToolErrorMin: intOr(f.ToolErrorMin, TopicsDefaultToolErrorMin), RetryLoopMin: intOr(f.RetryLoopMin, TopicsDefaultRetryLoopMin),
		MinImpactUSD: TopicsDefaultMinImpactUSD, Severity: f.Severity, Channels: append([]string{}, f.Channels...),
	}
	if f.MinImpactUSD != nil {
		a.Findings.MinImpactUSD = *f.MinImpactUSD
	}
	if a.Findings.Severity == "" {
		a.Findings.Severity = "warning"
	}
	return a
}

func topicsDuration(name, raw string, lo, hi time.Duration) error {
	if raw == "" {
		return nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < lo || d > hi {
		return fmt.Errorf("topics.%s must be a duration from %s to %s", name, lo, hi)
	}
	return nil
}

func topicsInt(name string, v, lo, hi int) error {
	if v != 0 && (v < lo || v > hi) {
		return fmt.Errorf("topics.%s must be %d to %d", name, lo, hi)
	}
	return nil
}

func topicsAlias(name, v string) error {
	if len(v) > 128 || strings.ContainsAny(v, " \t\r\n") {
		return fmt.Errorf("topics.%s must be a model alias of at most 128 characters", name)
	}
	return nil
}

// Validate refuses a value outside its bounds. It does not ask that the
// models be named: a gateway with the flag off, or one that only uses the
// Signals facet, needs none; a map that needs a model says so when it is
// created.
func (t TopicsConfig) Validate() error {
	for name, v := range map[string]string{"summary_model": t.SummaryModel, "embedding_model": t.EmbeddingModel, "naming_model": t.NamingModel} {
		if err := topicsAlias(name, v); err != nil {
			return err
		}
	}
	if d := t.EmbeddingDimensions; d != 0 && (d < TopicsMinEmbeddingDimensions || d > TopicsMaxEmbeddingDimensions) {
		return fmt.Errorf("topics.embedding_dimensions must be 0 (the model's own) or %d to %d", TopicsMinEmbeddingDimensions, TopicsMaxEmbeddingDimensions)
	}
	if err := topicsDuration("readiness_idle", t.ReadinessIdle, TopicsMinReadinessIdle, TopicsMaxReadinessIdle); err != nil {
		return err
	}
	if err := topicsDuration("refresh_cooldown", t.RefreshCooldown, time.Minute, 24*time.Hour); err != nil {
		return err
	}
	if t.Refit.Schedule != "" {
		if _, err := ParseCron(t.Refit.Schedule); err != nil {
			return fmt.Errorf("topics.refit.schedule: %w", err)
		}
	}
	if b := t.BudgetUSDPerDay; b != nil && (*b < 0 || *b > TopicsMaxBudgetUSD) {
		return fmt.Errorf("topics.budget_usd_per_day must be 0 to %.0f", TopicsMaxBudgetUSD)
	}
	checks := []error{
		topicsInt("refit.window_days", t.Refit.WindowDays, 1, TopicsMaxWindowDays),
		topicsInt("refit.min_summaries", t.Refit.MinSummaries, TopicsSmallSampleMinSummaries, TopicsMaxFitMaxSummaries),
		topicsInt("max_input_chars", t.MaxInputChars, TopicsMinMaxInputChars, TopicsMaxMaxInputChars),
		topicsInt("max_maps_per_team", t.MaxMapsPerTeam, 1, TopicsMaxMapsPerTeam),
		topicsInt("max_topics_per_facet", t.MaxTopicsPerFacet, 2, TopicsMaxTopicsPerFacet),
		topicsInt("min_topic_members", t.MinTopicMembers, TopicsMinTopicMembers, TopicsMaxMinTopicMembers),
		topicsInt("retention_days", t.RetentionDays, 1, TopicsMaxRetentionDays),
		topicsInt("fit_max_summaries", t.FitMaxSummaries, TopicsMinFitMaxSummaries, TopicsMaxFitMaxSummaries),
		topicsInt("worker.batch_size", t.Worker.BatchSize, 1, TopicsMaxWorkerBatch),
		topicsInt("worker.concurrency", t.Worker.Concurrency, 1, TopicsMaxWorkerConcurrency),
		topicsDuration("worker.interval", t.Worker.Interval, time.Second, 10*time.Minute),
		topicsDuration("findings.interval", t.Findings.Interval, time.Minute, 24*time.Hour),
		topicsDuration("findings.window", t.Findings.Window, time.Hour, 7*24*time.Hour),
		topicsInt("findings.min_units", t.Findings.MinUnits, 1, 100000),
		topicsInt("findings.cache_prefix_tokens", t.Findings.CachePrefixTokens, 64, 1000000),
		topicsInt("findings.large_tool_result_tokens", t.Findings.LargeToolResultTokens, 64, 1000000),
		topicsInt("findings.tool_error_min", t.Findings.ToolErrorMin, 1, 100000),
		topicsInt("findings.retry_loop_min", t.Findings.RetryLoopMin, 2, 1000),
	}
	for _, err := range checks {
		if err != nil {
			return err
		}
	}
	if n := t.MetricTopicLabels; n < 0 || n > TopicsMaxMetricTopicLabels {
		return fmt.Errorf("topics.metric_topic_labels must be 0 to %d", TopicsMaxMetricTopicLabels)
	}
	for name, p := range map[string]*int{"setup_backfill": t.SetupBackfill, "snapshot_max_new_summaries": t.SnapshotMaxNew, "label_split_min": t.LabelSplitMin} {
		hi := TopicsMaxFitMaxSummaries
		switch name {
		case "setup_backfill":
			hi = TopicsMaxSetupBackfill
		case "snapshot_max_new_summaries":
			hi = TopicsMaxSnapshotMaxNew
		}
		if p != nil && (*p < 0 || *p > hi) {
			return fmt.Errorf("topics.%s must be 0 to %d", name, hi)
		}
	}
	f := t.Findings
	if f.SpikeRatio != 0 && (f.SpikeRatio < 1.1 || f.SpikeRatio > 100) {
		return fmt.Errorf("topics.findings.spike_ratio must be 1.1 to 100")
	}
	if f.VerboseRatio != 0 && (f.VerboseRatio < 1.5 || f.VerboseRatio > 100) {
		return fmt.Errorf("topics.findings.verbose_ratio must be 1.5 to 100")
	}
	if f.NegativeShare < 0 || f.NegativeShare > 1 || f.PassRateDrop < 0 || f.PassRateDrop > 1 {
		return fmt.Errorf("topics.findings.negative_share and pass_rate_drop must be 0 to 1")
	}
	if f.MinImpactUSD != nil && (*f.MinImpactUSD < 0 || *f.MinImpactUSD > TopicsMaxBudgetUSD) {
		return fmt.Errorf("topics.findings.min_impact_usd must be 0 to %.0f", TopicsMaxBudgetUSD)
	}
	if f.Severity != "" && f.Severity != "info" && f.Severity != "warning" && f.Severity != "critical" {
		return fmt.Errorf("topics.findings.severity must be info, warning or critical")
	}
	if len(f.Channels) > 16 {
		return fmt.Errorf("topics.findings.channels accepts at most 16 channels")
	}
	for _, ch := range f.Channels {
		if ch == "" || len(ch) > 128 {
			return fmt.Errorf("topics.findings.channels holds alert channel IDs")
		}
	}
	if a := t.Applied(); a.MinTopicMembers > a.FitMaxSummaries {
		return fmt.Errorf("topics.min_topic_members must not exceed fit_max_summaries")
	}
	return nil
}

// Clone is a deep copy of the block: its pointers and lists are the
// copy's own.
func (t TopicsConfig) Clone() TopicsConfig {
	out := t
	cloneFloat := func(p *float64) *float64 {
		if p == nil {
			return nil
		}
		v := *p
		return &v
	}
	cloneInt := func(p *int) *int {
		if p == nil {
			return nil
		}
		v := *p
		return &v
	}
	out.BudgetUSDPerDay = cloneFloat(t.BudgetUSDPerDay)
	out.SetupBackfill, out.SnapshotMaxNew, out.LabelSplitMin = cloneInt(t.SetupBackfill), cloneInt(t.SnapshotMaxNew), cloneInt(t.LabelSplitMin)
	out.Findings.MinImpactUSD = cloneFloat(t.Findings.MinImpactUSD)
	if t.Findings.Channels != nil {
		out.Findings.Channels = append([]string{}, t.Findings.Channels...)
	}
	return out
}
