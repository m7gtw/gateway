package config

import "fmt"

// ReviewConfig is the YAML block `review`: the defaults of new
// review queues and the bounds and pace of the automations that fill
// queues and datasets. Unset numbers take their defaults; the block is
// read at startup.
type ReviewConfig struct {
	// AnnotatorsPerItem is how many people review each item of a new
	// queue that does not say (review_multi_annotator).
	AnnotatorsPerItem int `yaml:"annotators_per_item" json:"annotators_per_item,omitempty"`
	// LockTimeoutSeconds is how long a reviewer keeps an opened item in a
	// new queue that does not say.
	LockTimeoutSeconds int                     `yaml:"lock_timeout_seconds" json:"lock_timeout_seconds,omitempty"`
	Automations        ReviewAutomationsConfig `yaml:"automations" json:"automations"`
}

// ReviewAutomationsConfig is `review.automations` (review_automations).
type ReviewAutomationsConfig struct {
	// IntervalSeconds is the time between two sweeps of one automation.
	IntervalSeconds int `yaml:"interval_seconds" json:"interval_seconds,omitempty"`
	// LookbackSeconds is how far behind its last sweep an automation looks
	// again, so that a trace judged minutes after it ended is still found.
	LookbackSeconds int `yaml:"lookback_seconds" json:"lookback_seconds,omitempty"`
	// SampleRate, MaxItems and DailyCap are the values of a new automation
	// that does not say. DailyCap is a pointer so that an explicit 0 (no
	// daily cap) is not read as "omitted".
	SampleRate float64 `yaml:"sample_rate" json:"sample_rate,omitempty"`
	MaxItems   int     `yaml:"max_items" json:"max_items,omitempty"`
	DailyCap   *int    `yaml:"daily_cap" json:"daily_cap,omitempty"`
	// PerTeam bounds the automations one team keeps.
	PerTeam int `yaml:"per_team" json:"per_team,omitempty"`
	// MaxMatchesPerSweep bounds what one sweep of one automation reads.
	MaxMatchesPerSweep int `yaml:"max_matches_per_sweep" json:"max_matches_per_sweep,omitempty"`
}

// Defaults and bounds of the review block.
const (
	ReviewDefaultAnnotatorsPerItem      = 1
	ReviewMaxAnnotatorsPerItem          = 10
	ReviewDefaultLockTimeoutSeconds     = 600
	ReviewMinLockTimeoutSeconds         = 60
	ReviewMaxLockTimeoutSeconds         = 86400
	ReviewDefaultAutomationInterval     = 30
	ReviewMinAutomationInterval         = 5
	ReviewMaxAutomationInterval         = 3600
	ReviewDefaultAutomationLookback     = 1800
	ReviewMinAutomationLookback         = 60
	ReviewMaxAutomationLookback         = 86400
	ReviewDefaultAutomationSampleRate   = 1.0
	ReviewDefaultAutomationMaxItems     = 1000
	ReviewMaxAutomationMaxItems         = 100000
	ReviewDefaultAutomationDailyCap     = 0
	ReviewDefaultAutomationsPerTeam     = 20
	ReviewMaxAutomationsPerTeam         = 200
	ReviewDefaultAutomationSweepMatches = 200
	ReviewMaxAutomationSweepMatches     = 5000
)

// DefaultAnnotators is the effective number of reviewers of a new queue.
func (c ReviewConfig) DefaultAnnotators() int {
	if c.AnnotatorsPerItem == 0 {
		return ReviewDefaultAnnotatorsPerItem
	}
	return c.AnnotatorsPerItem
}

// DefaultLockTimeout is the effective lock timeout of a new queue, seconds.
func (c ReviewConfig) DefaultLockTimeout() int {
	if c.LockTimeoutSeconds == 0 {
		return ReviewDefaultLockTimeoutSeconds
	}
	return c.LockTimeoutSeconds
}

// Interval is the effective time between sweeps, seconds.
func (c ReviewAutomationsConfig) Interval() int {
	if c.IntervalSeconds == 0 {
		return ReviewDefaultAutomationInterval
	}
	return c.IntervalSeconds
}

// Lookback is the effective lookback, seconds.
func (c ReviewAutomationsConfig) Lookback() int {
	if c.LookbackSeconds == 0 {
		return ReviewDefaultAutomationLookback
	}
	return c.LookbackSeconds
}

// DefaultSampleRate is the sample rate of a new automation.
func (c ReviewAutomationsConfig) DefaultSampleRate() float64 {
	if c.SampleRate == 0 {
		return ReviewDefaultAutomationSampleRate
	}
	return c.SampleRate
}

// DefaultMaxItems is the cap of a new automation.
func (c ReviewAutomationsConfig) DefaultMaxItems() int {
	if c.MaxItems == 0 {
		return ReviewDefaultAutomationMaxItems
	}
	return c.MaxItems
}

// DefaultDailyCap is the daily cap of a new automation; 0 is none.
func (c ReviewAutomationsConfig) DefaultDailyCap() int {
	if c.DailyCap == nil {
		return ReviewDefaultAutomationDailyCap
	}
	return *c.DailyCap
}

// TeamLimit is the effective number of automations one team keeps.
func (c ReviewAutomationsConfig) TeamLimit() int {
	if c.PerTeam == 0 {
		return ReviewDefaultAutomationsPerTeam
	}
	return c.PerTeam
}

// SweepMatches is the effective bound of one sweep.
func (c ReviewAutomationsConfig) SweepMatches() int {
	if c.MaxMatchesPerSweep == 0 {
		return ReviewDefaultAutomationSweepMatches
	}
	return c.MaxMatchesPerSweep
}

// Validate refuses a value outside its bounds.
func (c ReviewConfig) Validate() error {
	if n := c.AnnotatorsPerItem; n != 0 && (n < 1 || n > ReviewMaxAnnotatorsPerItem) {
		return fmt.Errorf("review.annotators_per_item must be 1 to %d", ReviewMaxAnnotatorsPerItem)
	}
	if n := c.LockTimeoutSeconds; n != 0 && (n < ReviewMinLockTimeoutSeconds || n > ReviewMaxLockTimeoutSeconds) {
		return fmt.Errorf("review.lock_timeout_seconds must be %d to %d", ReviewMinLockTimeoutSeconds, ReviewMaxLockTimeoutSeconds)
	}
	a := c.Automations
	if n := a.IntervalSeconds; n != 0 && (n < ReviewMinAutomationInterval || n > ReviewMaxAutomationInterval) {
		return fmt.Errorf("review.automations.interval_seconds must be %d to %d", ReviewMinAutomationInterval, ReviewMaxAutomationInterval)
	}
	if n := a.LookbackSeconds; n != 0 && (n < ReviewMinAutomationLookback || n > ReviewMaxAutomationLookback) {
		return fmt.Errorf("review.automations.lookback_seconds must be %d to %d", ReviewMinAutomationLookback, ReviewMaxAutomationLookback)
	}
	if r := a.SampleRate; r != 0 && (r < 0 || r > 1) {
		return fmt.Errorf("review.automations.sample_rate must be above 0 and at most 1")
	}
	if n := a.MaxItems; n != 0 && (n < 1 || n > ReviewMaxAutomationMaxItems) {
		return fmt.Errorf("review.automations.max_items must be 1 to %d", ReviewMaxAutomationMaxItems)
	}
	if n := a.DailyCap; n != nil && (*n < 0 || *n > ReviewMaxAutomationMaxItems) {
		return fmt.Errorf("review.automations.daily_cap must be 0 to %d", ReviewMaxAutomationMaxItems)
	}
	if n := a.PerTeam; n != 0 && (n < 1 || n > ReviewMaxAutomationsPerTeam) {
		return fmt.Errorf("review.automations.per_team must be 1 to %d", ReviewMaxAutomationsPerTeam)
	}
	if n := a.MaxMatchesPerSweep; n != 0 && (n < 1 || n > ReviewMaxAutomationSweepMatches) {
		return fmt.Errorf("review.automations.max_matches_per_sweep must be 1 to %d", ReviewMaxAutomationSweepMatches)
	}
	return nil
}
