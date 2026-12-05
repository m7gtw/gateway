package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

type RetentionPolicy struct {
	RetainDays int    `yaml:"retain_days" json:"retain_days"`
	BatchSize  int    `yaml:"batch_size" json:"batch_size"`
	Interval   string `yaml:"interval" json:"interval"`
}
type MetadataRetentionConfig struct {
	Revision   int64  `yaml:"revision" json:"revision"`
	RetainDays int    `yaml:"retain_days" json:"retain_days"`
	BatchSize  int    `yaml:"batch_size" json:"batch_size"`
	Interval   string `yaml:"interval" json:"interval"`
}

func (p RetentionPolicy) Normalized() RetentionPolicy {
	if p.BatchSize == 0 {
		p.BatchSize = int(applicationPolicies[retentionBatchPolicy].integerDefault)
	}
	if p.Interval == "" {
		p.Interval = applicationPolicies[retentionIntervalPolicy].fallback
	}
	return p
}
func (p RetentionPolicy) Duration() time.Duration {
	v, _ := applicationDuration(retentionIntervalPolicy, p.Normalized().Interval)
	return v
}
func (p RetentionPolicy) Validate() error {
	p = p.Normalized()
	d, err := applicationDuration(retentionIntervalPolicy, p.Interval)
	if !validRetentionDays(p.RetainDays) {
		return fmt.Errorf("metadata retention is 0 (preserve) or 7..3650 days")
	}
	if !validApplicationInteger(retentionBatchPolicy, int64(p.BatchSize)) || err != nil || !validApplicationDuration(retentionIntervalPolicy, d) {
		return fmt.Errorf("metadata retention requires batch 1..1000 and interval 1m..24h")
	}
	return nil
}
func (c MetadataRetentionConfig) Policy() RetentionPolicy {
	return (RetentionPolicy{RetainDays: c.RetainDays, BatchSize: c.BatchSize, Interval: c.Interval}).Normalized()
}
func (c MetadataRetentionConfig) Fingerprint() string {
	raw, _ := json.Marshal(struct {
		Revision int64           `json:"revision"`
		Policy   RetentionPolicy `json:"policy"`
	}{c.Revision, c.Policy()})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func (c MetadataRetentionConfig) Validate() error {
	if c.Revision < 0 || c.Revision > 2147483647 || c.RetainDays > 0 && c.Revision == 0 {
		return fmt.Errorf("active YAML retention requires monotonic revision 1..2147483647")
	}
	return c.Policy().Validate()
}

func (c *Config) ValidateMetadataRetention() error {
	return c.MetadataRetention.Validate()
}
