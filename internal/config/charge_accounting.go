package config

import "fmt"

// ChargeAccountingConfig bounds the single charge
// (single_charge_settlement): how the durable usage recovery worker resumes
// receipts whose linked quota reservation stayed open; and the budget
// charge reports (budget_charge_reports): how far a budget
// charge and an estimate may differ and still agree. Boot configuration
// (charge_accounting, restart to change), shown read-only by the API and
// console; zero or empty takes the default.
type ChargeAccountingConfig struct {
	// RecoveryBatch is how many receipts one recovery pass resumes.
	RecoveryBatch int `yaml:"recovery_batch" json:"recovery_batch"`
	// RecoveryGraceSeconds is how long a final receipt waits, unchanged,
	// before the worker resumes its open reservation; a late owner can
	// still commit its own observation and settlement in that time.
	RecoveryGraceSeconds int `yaml:"recovery_grace_seconds" json:"recovery_grace_seconds"`
	// ConsistencyToleranceUSD is the largest difference, in USD, between
	// a request's budget charge and its estimate that the consistency
	// check still counts as agreeing (rounding of the two prices).
	ConsistencyToleranceUSD string `yaml:"consistency_tolerance_usd" json:"consistency_tolerance_usd"`
	// BackgroundPollSeconds is how often the background response worker
	// (quota_background_responses) asks the provider about a
	// background response whose reservation is still open.
	BackgroundPollSeconds int `yaml:"background_poll_seconds" json:"background_poll_seconds"`
	// BackgroundMaxAgeSeconds is how long a background response is tracked:
	// past it, one never observed terminal is held as unknown, for
	// reconciliation, and the worker stops asking.
	BackgroundMaxAgeSeconds int `yaml:"background_max_age_seconds" json:"background_max_age_seconds"`
}

// Effective returns the configuration with its defaults applied.
func (c ChargeAccountingConfig) Effective() ChargeAccountingConfig {
	if c.RecoveryBatch == 0 {
		c.RecoveryBatch = 100
	}
	if c.RecoveryGraceSeconds == 0 {
		c.RecoveryGraceSeconds = 300
	}
	if c.ConsistencyToleranceUSD == "" {
		c.ConsistencyToleranceUSD = "0.000001"
	}
	if c.BackgroundPollSeconds == 0 {
		c.BackgroundPollSeconds = 30
	}
	if c.BackgroundMaxAgeSeconds == 0 {
		c.BackgroundMaxAgeSeconds = 86400
	}
	return c
}

// ConsistencyToleranceUnits is the tolerance in 1e-12 USD.
func (c ChargeAccountingConfig) ConsistencyToleranceUnits() int64 {
	units, err := QuotaDecimalUnits(c.Effective().ConsistencyToleranceUSD)
	if err != nil {
		return 0
	}
	return units
}

// ValidateChargeAccounting checks the charge accounting bounds.
func (c *Config) ValidateChargeAccounting() error {
	e := c.ChargeAccounting.Effective()
	if e.RecoveryBatch < 1 || e.RecoveryBatch > 500 {
		return fmt.Errorf("charge_accounting.recovery_batch must be 1-500")
	}
	if e.RecoveryGraceSeconds < 60 || e.RecoveryGraceSeconds > 86400 {
		return fmt.Errorf("charge_accounting.recovery_grace_seconds must be 60-86400")
	}
	if e.BackgroundPollSeconds < 5 || e.BackgroundPollSeconds > 3600 {
		return fmt.Errorf("charge_accounting.background_poll_seconds must be 5-3600")
	}
	if e.BackgroundMaxAgeSeconds < 600 || e.BackgroundMaxAgeSeconds > 604800 {
		return fmt.Errorf("charge_accounting.background_max_age_seconds must be 600-604800")
	}
	if units, err := QuotaDecimalUnits(e.ConsistencyToleranceUSD); err != nil || units < 0 || units > 1_000_000_000_000 {
		return fmt.Errorf("charge_accounting.consistency_tolerance_usd must be a USD decimal from 0 to 1 with at most six decimal places")
	}
	return nil
}
