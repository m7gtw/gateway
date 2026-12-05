package config

import (
	"fmt"
	"time"
)

// DurableQueuesConfig bounds the generic durable queues
// (durable_queues). Boot configuration, shown read-only by the API and
// console; zero takes the default. Each registered queue has its own
// profile; log_delivery holds log-destination batches that exhausted their
// in-memory retries.
type DurableQueuesConfig struct {
	// PollIntervalMS is how often a replica looks for due jobs.
	PollIntervalMS int `yaml:"poll_interval_ms" json:"poll_interval_ms"`
	// LogDelivery is the profile of the log_delivery queue.
	LogDelivery QueueProfile `yaml:"log_delivery" json:"log_delivery"`
	// AlertDelivery holds alert deliveries the outbox gave up on after its
	// own attempts, for a failure that may heal.
	AlertDelivery QueueProfile `yaml:"alert_delivery" json:"alert_delivery"`
	// FXRefresh runs the reference-rate fetch once per refresh slot for the
	// whole deployment, instead of once per replica.
	FXRefresh QueueProfile `yaml:"fx_refresh" json:"fx_refresh"`
}

// QueueProfile bounds one durable queue.
type QueueProfile struct {
	// MaxDepth bounds the jobs waiting or dead-lettered; an enqueue past it
	// is refused (queue_full).
	MaxDepth int `yaml:"max_depth" json:"max_depth"`
	// MaxAttempts is how many times a job is delivered before it becomes a
	// dead letter. A delivery whose worker crashed counts.
	MaxAttempts int `yaml:"max_attempts" json:"max_attempts"`
	// MaxPayloadBytes refuses a larger payload at enqueue.
	MaxPayloadBytes int `yaml:"max_payload_bytes" json:"max_payload_bytes"`
	// VisibilityTimeoutSeconds is the lease: a job whose worker stops
	// renewing it is delivered again after it.
	VisibilityTimeoutSeconds int `yaml:"visibility_timeout_seconds" json:"visibility_timeout_seconds"`
	// HeartbeatSeconds is how often a worker renews the lease.
	HeartbeatSeconds int `yaml:"heartbeat_seconds" json:"heartbeat_seconds"`
	// JobTimeoutSeconds bounds one delivery attempt.
	JobTimeoutSeconds int `yaml:"job_timeout_seconds" json:"job_timeout_seconds"`
	// BackoffBaseSeconds and BackoffMaxSeconds shape the retry delay:
	// base*2^(attempt-1) capped at max, with jitter in its upper half.
	BackoffBaseSeconds int `yaml:"backoff_base_seconds" json:"backoff_base_seconds"`
	BackoffMaxSeconds  int `yaml:"backoff_max_seconds" json:"backoff_max_seconds"`
	// Concurrency bounds the jobs of this queue one replica runs at once.
	Concurrency int `yaml:"concurrency" json:"concurrency"`
	// CompletedRetentionHours keeps a done job's metadata and idempotency
	// key (never its payload) this long.
	CompletedRetentionHours int `yaml:"completed_retention_hours" json:"completed_retention_hours"`
	// DeadLetterRetentionHours keeps a dead letter, payload included, this
	// long before it is purged.
	DeadLetterRetentionHours int `yaml:"dead_letter_retention_hours" json:"dead_letter_retention_hours"`
}

// Effective returns the configuration with its defaults applied.
func (d DurableQueuesConfig) Effective() DurableQueuesConfig {
	if d.PollIntervalMS == 0 {
		d.PollIntervalMS = 1000
	}
	d.LogDelivery = d.LogDelivery.Effective()
	d.AlertDelivery = d.AlertDelivery.Effective()
	d.FXRefresh = d.FXRefresh.Effective()
	return d
}

// Poll is the effective poll interval.
func (d DurableQueuesConfig) Poll() time.Duration {
	return time.Duration(d.Effective().PollIntervalMS) * time.Millisecond
}

// Effective returns the profile with its defaults applied.
func (p QueueProfile) Effective() QueueProfile {
	def := func(v *int, d int) {
		if *v == 0 {
			*v = d
		}
	}
	def(&p.MaxDepth, 1000)
	def(&p.MaxAttempts, 8)
	def(&p.MaxPayloadBytes, 1<<20)
	def(&p.VisibilityTimeoutSeconds, 60)
	def(&p.HeartbeatSeconds, 15)
	def(&p.JobTimeoutSeconds, 30)
	def(&p.BackoffBaseSeconds, 5)
	def(&p.BackoffMaxSeconds, 900)
	def(&p.Concurrency, 2)
	def(&p.CompletedRetentionHours, 24)
	def(&p.DeadLetterRetentionHours, 168)
	return p
}

func (p QueueProfile) validate(name string) error {
	e := p.Effective()
	checks := []struct {
		field    string
		v, lo, h int
	}{
		{"max_depth", e.MaxDepth, 1, 1000000},
		{"max_attempts", e.MaxAttempts, 1, 100},
		{"max_payload_bytes", e.MaxPayloadBytes, 1024, 16 << 20},
		{"visibility_timeout_seconds", e.VisibilityTimeoutSeconds, 5, 3600},
		{"heartbeat_seconds", e.HeartbeatSeconds, 1, 1800},
		{"job_timeout_seconds", e.JobTimeoutSeconds, 1, 3600},
		{"backoff_base_seconds", e.BackoffBaseSeconds, 1, 3600},
		{"backoff_max_seconds", e.BackoffMaxSeconds, 1, 86400},
		{"concurrency", e.Concurrency, 1, 64},
		{"completed_retention_hours", e.CompletedRetentionHours, 1, 8760},
		{"dead_letter_retention_hours", e.DeadLetterRetentionHours, 1, 8760},
	}
	for _, c := range checks {
		if c.v < c.lo || c.v > c.h {
			return fmt.Errorf("durable_queues.%s.%s must be %d-%d", name, c.field, c.lo, c.h)
		}
	}
	if e.HeartbeatSeconds*2 > e.VisibilityTimeoutSeconds {
		return fmt.Errorf("durable_queues.%s.heartbeat_seconds must be at most half of visibility_timeout_seconds", name)
	}
	if e.BackoffMaxSeconds < e.BackoffBaseSeconds {
		return fmt.Errorf("durable_queues.%s.backoff_max_seconds must be at least backoff_base_seconds", name)
	}
	return nil
}

// ValidateDurableQueues checks the queue bounds.
func (c *Config) ValidateDurableQueues() error {
	d := c.DurableQueues.Effective()
	if d.PollIntervalMS < 100 || d.PollIntervalMS > 60000 {
		return fmt.Errorf("durable_queues.poll_interval_ms must be 100-60000")
	}
	for name, p := range map[string]QueueProfile{"log_delivery": c.DurableQueues.LogDelivery, "alert_delivery": c.DurableQueues.AlertDelivery, "fx_refresh": c.DurableQueues.FXRefresh} {
		if err := p.validate(name); err != nil {
			return err
		}
	}
	return nil
}
