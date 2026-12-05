package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

// Audit retention (audit_retention) bounds how long the administrative
// audit tables keep rows. The contract has a floor (minimum_days, which no
// shorter setting may cross) and an optional ceiling (maximum_days, which
// forbids preserving forever). Zero values mean the documented defaults;
// retain_days 0 preserves everything.
const (
	AuditRetentionDefaultMinimumDays = 365
	AuditRetentionFloorDays          = 30
	AuditRetentionCeilingDays        = 3650
	AuditRetentionDefaultBatch       = 500
	AuditRetentionMaxBatch           = 5000
	AuditRetentionDefaultInterval    = "1h"
)

type AuditRetentionPolicy struct {
	RetainDays  int    `yaml:"retain_days" json:"retain_days"`
	MinimumDays int    `yaml:"minimum_days" json:"minimum_days"`
	MaximumDays int    `yaml:"maximum_days" json:"maximum_days"`
	BatchSize   int    `yaml:"batch_size" json:"batch_size"`
	Interval    string `yaml:"interval" json:"interval"`
}

type AuditRetentionConfig struct {
	Revision    int64  `yaml:"revision" json:"revision"`
	RetainDays  int    `yaml:"retain_days" json:"retain_days"`
	MinimumDays int    `yaml:"minimum_days" json:"minimum_days"`
	MaximumDays int    `yaml:"maximum_days" json:"maximum_days"`
	BatchSize   int    `yaml:"batch_size" json:"batch_size"`
	Interval    string `yaml:"interval" json:"interval"`
}

func (p AuditRetentionPolicy) Normalized() AuditRetentionPolicy {
	if p.MinimumDays == 0 {
		p.MinimumDays = AuditRetentionDefaultMinimumDays
	}
	if p.BatchSize == 0 {
		p.BatchSize = AuditRetentionDefaultBatch
	}
	if p.Interval == "" {
		p.Interval = AuditRetentionDefaultInterval
	}
	return p
}

func (p AuditRetentionPolicy) Duration() time.Duration {
	d, _ := time.ParseDuration(p.Normalized().Interval)
	return d
}

// Validate checks one policy on its own. Within checks that a console
// override only tightens the YAML contract.
func (p AuditRetentionPolicy) Validate() error {
	p = p.Normalized()
	if p.MinimumDays < AuditRetentionFloorDays || p.MinimumDays > AuditRetentionCeilingDays {
		return fmt.Errorf("audit retention minimum_days must be %d..%d (0 means %d)", AuditRetentionFloorDays, AuditRetentionCeilingDays, AuditRetentionDefaultMinimumDays)
	}
	if p.MaximumDays != 0 && (p.MaximumDays < p.MinimumDays || p.MaximumDays > AuditRetentionCeilingDays) {
		return fmt.Errorf("audit retention maximum_days must be 0 (no ceiling) or minimum_days..%d", AuditRetentionCeilingDays)
	}
	if p.RetainDays < 0 || p.RetainDays == 0 && p.MaximumDays > 0 {
		return fmt.Errorf("audit retention with a maximum_days ceiling cannot preserve forever; set retain_days")
	}
	upper := AuditRetentionCeilingDays
	if p.MaximumDays > 0 {
		upper = p.MaximumDays
	}
	if p.RetainDays > 0 && (p.RetainDays < p.MinimumDays || p.RetainDays > upper) {
		return fmt.Errorf("audit retention retain_days must be 0 (preserve) or between minimum_days and maximum_days (%d..%d)", p.MinimumDays, upper)
	}
	if p.BatchSize < 1 || p.BatchSize > AuditRetentionMaxBatch {
		return fmt.Errorf("audit retention batch_size must be 1..%d", AuditRetentionMaxBatch)
	}
	d, err := time.ParseDuration(p.Interval)
	if err != nil || d < time.Minute || d > 24*time.Hour {
		return fmt.Errorf("audit retention interval must be a duration between 1m and 24h")
	}
	return nil
}

// Within reports whether p keeps the contractual bounds of base: the floor
// can only rise and a ceiling can only fall or appear, never be removed.
func (p AuditRetentionPolicy) Within(base AuditRetentionPolicy) error {
	p, base = p.Normalized(), base.Normalized()
	if p.MinimumDays < base.MinimumDays {
		return fmt.Errorf("audit retention minimum_days cannot go below the YAML contract (%d)", base.MinimumDays)
	}
	if base.MaximumDays > 0 && (p.MaximumDays == 0 || p.MaximumDays > base.MaximumDays) {
		return fmt.Errorf("audit retention maximum_days cannot exceed the YAML contract (%d)", base.MaximumDays)
	}
	return nil
}

func (c AuditRetentionConfig) Policy() AuditRetentionPolicy {
	return AuditRetentionPolicy{RetainDays: c.RetainDays, MinimumDays: c.MinimumDays, MaximumDays: c.MaximumDays, BatchSize: c.BatchSize, Interval: c.Interval}.Normalized()
}

func (c AuditRetentionConfig) Fingerprint() string {
	raw, _ := json.Marshal(struct {
		Revision int64                `json:"revision"`
		Policy   AuditRetentionPolicy `json:"policy"`
	}{c.Revision, c.Policy()})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Validate requires a positive monotonic revision once the YAML deletes
// anything, matching metadata retention, so replicas agree on the base.
func (c AuditRetentionConfig) Validate() error {
	if c.Revision < 0 || c.Revision > 2147483647 || c.RetainDays > 0 && c.Revision == 0 {
		return fmt.Errorf("active YAML audit retention requires monotonic revision 1..2147483647")
	}
	return c.Policy().Validate()
}
