package config

import (
	"errors"
	"fmt"
	"net/netip"
	"time"
)

// EvaluationRemoteConfig bounds remote experiments
// (features.remote_experiments): the defaults and ceilings of each team
// endpoint's timeout, retries, concurrency and batch, how long a run
// waits for posted-back outputs, and the network policy of the outbound
// URL guard (https only; a private address only inside
// allowed_private_cidrs; loopback over plain http only when allowed).
type EvaluationRemoteConfig struct {
	TimeoutMS           int      `yaml:"timeout_ms" json:"timeout_ms,omitempty"`
	MaxTimeoutMS        int      `yaml:"max_timeout_ms" json:"max_timeout_ms,omitempty"`
	MaxRetries          int      `yaml:"max_retries" json:"max_retries,omitempty"`
	MaxConcurrency      int      `yaml:"max_concurrency" json:"max_concurrency,omitempty"`
	MaxBatchItems       int      `yaml:"max_batch_items" json:"max_batch_items,omitempty"`
	CallbackWait        string   `yaml:"callback_wait" json:"callback_wait,omitempty"`
	AllowedPrivateCIDRs []string `yaml:"allowed_private_cidrs" json:"allowed_private_cidrs,omitempty"`
	AllowLoopbackHTTP   bool     `yaml:"allow_loopback_http" json:"allow_loopback_http,omitempty"`
}

// Defaults of evaluation.remote_experiments.
const (
	RemoteDefaultTimeoutMS      = 30000
	RemoteDefaultMaxTimeoutMS   = 120000
	RemoteDefaultMaxRetries     = 2
	RemoteDefaultMaxConcurrency = 8
	RemoteDefaultMaxBatchItems  = 20
	RemoteDefaultCallbackWait   = 10 * time.Minute
)

// Effective applies the defaults.
func (c EvaluationRemoteConfig) Effective() EvaluationRemoteConfig {
	def := func(v *int, d int) {
		if *v == 0 {
			*v = d
		}
	}
	def(&c.TimeoutMS, RemoteDefaultTimeoutMS)
	def(&c.MaxTimeoutMS, RemoteDefaultMaxTimeoutMS)
	def(&c.MaxRetries, RemoteDefaultMaxRetries)
	def(&c.MaxConcurrency, RemoteDefaultMaxConcurrency)
	def(&c.MaxBatchItems, RemoteDefaultMaxBatchItems)
	if c.CallbackWait == "" {
		c.CallbackWait = RemoteDefaultCallbackWait.String()
	}
	return c
}

// CallbackWaitDuration is how long a callback run waits for its outputs.
func (c EvaluationRemoteConfig) CallbackWaitDuration() time.Duration {
	d, err := time.ParseDuration(c.Effective().CallbackWait)
	if err != nil {
		return RemoteDefaultCallbackWait
	}
	return d
}

// Validate checks the explicit values.
func (c EvaluationRemoteConfig) Validate() error {
	for _, check := range []struct {
		field     string
		v, lo, hi int
	}{
		{"timeout_ms", c.TimeoutMS, 1000, 600000},
		{"max_timeout_ms", c.MaxTimeoutMS, 1000, 600000},
		{"max_retries", c.MaxRetries, 0, 10},
		{"max_concurrency", c.MaxConcurrency, 1, 64},
		{"max_batch_items", c.MaxBatchItems, 1, 100},
	} {
		if check.v != 0 && (check.v < check.lo || check.v > check.hi) {
			return fmt.Errorf("evaluation.remote_experiments.%s must be %d to %d", check.field, check.lo, check.hi)
		}
	}
	e := c.Effective()
	if e.TimeoutMS > e.MaxTimeoutMS {
		return errors.New("evaluation.remote_experiments.timeout_ms must not exceed max_timeout_ms")
	}
	if c.CallbackWait != "" {
		if d, err := time.ParseDuration(c.CallbackWait); err != nil || d < time.Minute || d > 24*time.Hour {
			return errors.New("evaluation.remote_experiments.callback_wait must be a duration from 1m to 24h")
		}
	}
	for _, raw := range c.AllowedPrivateCIDRs {
		p, err := netip.ParsePrefix(raw)
		if err != nil || p != p.Masked() || !p.Addr().IsPrivate() {
			return fmt.Errorf("evaluation.remote_experiments.allowed_private_cidrs entry %q must be a private canonical prefix", raw)
		}
	}
	return nil
}
