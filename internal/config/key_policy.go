package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

const MaxKeyTags = 16
const MaxKeyTagBytes = 64
const MaxKeyDurationSeconds = int64(math.MaxInt64 / int64(time.Second))

var keyDuration = lazyregexp.New(`^(0|[1-9][0-9]*)([smhdw])$`)

func ParseKeyDuration(raw string, zero bool) (time.Duration, error) {
	match := keyDuration.FindStringSubmatch(raw)
	if len(match) != 3 {
		return 0, errors.New("invalid key duration")
	}
	n, e := strconv.ParseInt(match[1], 10, 64)
	if e != nil || n == 0 && !zero {
		return 0, errors.New("invalid key duration")
	}
	unit := map[string]int64{"s": 1, "m": 60, "h": 3600, "d": 86400, "w": 604800}[match[2]]
	if n > MaxKeyDurationSeconds/unit {
		return 0, errors.New("key duration exceeds supported range")
	}
	return time.Duration(n*unit) * time.Second, nil
}
func ValidKeyExpiry(at time.Time) bool {
	return !at.IsZero() && at.UTC().Year() >= 1 && at.UTC().Year() <= 9999
}
func CloneKeyTags(tags map[string]string) map[string]string {
	if tags == nil {
		return nil
	}
	out := make(map[string]string, len(tags))
	for k, v := range tags {
		out[k] = v
	}
	return out
}
func ValidateKeyTags(tags map[string]string) error {
	if len(tags) > MaxKeyTags {
		return errors.New("invalid key tags")
	}
	for k, v := range tags {
		if !ValidUsageTagToken(k) || !ValidUsageTagToken(v) {
			return errors.New("invalid key tags")
		}
	}
	return nil
}

type KeyPolicy struct {
	MaxExpiringLifetime string   `yaml:"max_expiring_lifetime,omitempty" json:"max_expiring_lifetime"`
	RequireOwner        bool     `yaml:"require_owner,omitempty" json:"require_owner"`
	RequiredTags        []string `yaml:"required_tags,omitempty" json:"required_tags"`
}
type KeyLifecycle struct {
	Interval      string   `yaml:"interval,omitempty" json:"interval"`
	StateTimeout  string   `yaml:"state_timeout,omitempty" json:"state_timeout"`
	BatchSize     *int     `yaml:"batch_size,omitempty" json:"batch_size"`
	WarningBefore []string `yaml:"warning_before,omitempty" json:"warning_before"`
}
type KeySecurityPolicy struct {
	KeyPolicy    KeyPolicy    `json:"key_policy"`
	KeyLifecycle KeyLifecycle `json:"key_lifecycle"`
}
type KeySecurityPolicyOverride struct {
	Policy          KeySecurityPolicy
	BaseFingerprint string
}

func (p KeyPolicy) Normalized() KeyPolicy {
	p.RequiredTags = append([]string{}, p.RequiredTags...)
	if p.MaxExpiringLifetime == "" {
		p.MaxExpiringLifetime = "0s"
	}
	sort.Strings(p.RequiredTags)
	return p
}
func (p KeyPolicy) Validate() error {
	if _, e := ParseKeyDuration(p.Normalized().MaxExpiringLifetime, true); e != nil {
		return e
	}
	if len(p.RequiredTags) > MaxKeyTags {
		return errors.New("invalid required key tags")
	}
	seen := map[string]bool{}
	for _, tag := range p.RequiredTags {
		if !ValidUsageTagToken(tag) || seen[tag] {
			return errors.New("invalid required key tags")
		}
		seen[tag] = true
	}
	return nil
}
func (p KeyLifecycle) Normalized() KeyLifecycle {
	if p.Interval == "" {
		p.Interval = "30s"
	}
	if p.StateTimeout == "" {
		p.StateTimeout = "5s"
	}
	if p.BatchSize == nil {
		x := 100
		p.BatchSize = &x
	} else {
		x := *p.BatchSize
		p.BatchSize = &x
	}
	if p.WarningBefore == nil {
		p.WarningBefore = []string{"168h", "24h", "0s"}
	} else {
		p.WarningBefore = append([]string{}, p.WarningBefore...)
	}
	return p
}
func (p KeyLifecycle) IntervalDuration() time.Duration {
	d, _ := time.ParseDuration(p.Normalized().Interval)
	return d
}
func (p KeyLifecycle) StateTimeoutDuration() time.Duration {
	d, _ := time.ParseDuration(p.Normalized().StateTimeout)
	return d
}
func (p KeyLifecycle) BatchLimit() int { return *p.Normalized().BatchSize }
func (p KeyLifecycle) Validate() error {
	p = p.Normalized()
	for _, v := range []struct {
		raw      string
		min, max time.Duration
	}{{p.Interval, time.Second, time.Hour}, {p.StateTimeout, 100 * time.Millisecond, time.Minute}} {
		d, e := time.ParseDuration(v.raw)
		if e != nil || d < v.min || d > v.max || d%time.Millisecond != 0 {
			return errors.New("invalid key lifecycle duration")
		}
	}
	if *p.BatchSize < 1 || *p.BatchSize > 1000 || len(p.WarningBefore) > 8 {
		return errors.New("invalid key lifecycle bounds")
	}
	seen := map[time.Duration]bool{}
	for _, raw := range p.WarningBefore {
		d, e := ParseKeyDuration(raw, true)
		if e != nil || d > 8760*time.Hour || seen[d] {
			return errors.New("invalid key warning threshold")
		}
		seen[d] = true
	}
	return nil
}
func (p KeySecurityPolicy) Normalized() KeySecurityPolicy {
	return KeySecurityPolicy{p.KeyPolicy.Normalized(), p.KeyLifecycle.Normalized()}
}
func (p KeySecurityPolicy) Validate() error {
	if e := p.KeyPolicy.Validate(); e != nil {
		return e
	}
	return p.KeyLifecycle.Validate()
}
func (c *Config) EffectiveKeySecurity() KeySecurityPolicy {
	p := KeySecurityPolicy{}
	if c.Security.KeyPolicy != nil {
		p.KeyPolicy = *c.Security.KeyPolicy
	}
	if c.Security.KeyLifecycle != nil {
		p.KeyLifecycle = *c.Security.KeyLifecycle
	}
	return p.Normalized()
}
func (s SecurityConfig) KeySecurityFingerprint() string {
	c := Config{Security: s}
	p := c.EffectiveKeySecurity()
	max, _ := ParseKeyDuration(p.KeyPolicy.MaxExpiringLifetime, true)
	interval, _ := time.ParseDuration(p.KeyLifecycle.Interval)
	timeout, _ := time.ParseDuration(p.KeyLifecycle.StateTimeout)
	warnings := make([]int64, 0, len(p.KeyLifecycle.WarningBefore))
	for _, raw := range p.KeyLifecycle.WarningBefore {
		d, _ := ParseKeyDuration(raw, true)
		warnings = append(warnings, int64(d))
	}
	sort.Slice(warnings, func(i, j int) bool { return warnings[i] < warnings[j] })
	raw, _ := json.Marshal(struct {
		Max, Interval, Timeout int64
		Owner                  bool
		Tags                   []string
		Batch                  int
		Warnings               []int64
	}{int64(max), int64(interval), int64(timeout), p.KeyPolicy.RequireOwner, p.KeyPolicy.RequiredTags, p.KeyLifecycle.BatchLimit(), warnings})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func (c *Config) ValidateKeySecurity() error {
	if e := c.EffectiveKeySecurity().Validate(); e != nil {
		return e
	}
	p := c.EffectiveKeySecurity().KeyPolicy
	if c.Features["key_policies"] && len(p.RequiredTags) > 0 && !c.Features["key_metadata_tags"] {
		return errors.New("key policies requiring tags need key_metadata_tags")
	}
	if c.Features["key_policies"] && p.RequireOwner && !c.Features["identity_ownership"] {
		return errors.New("key policies requiring owners need identity_ownership")
	}
	return nil
}
