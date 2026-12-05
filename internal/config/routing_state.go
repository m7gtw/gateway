package config

import (
	"fmt"
	"strings"
	"time"
)

// RoutingStateConfig (shared_routing_state) tunes the worker that
// shares passive routing state across replicas through PostgreSQL: latency
// observations, in-flight counts per destination (occupancy and the
// destination ceiling) and routing affinity pins. Every
// field is optional; the worker reads it on each cycle, so a change applies
// without a restart.
type RoutingStateConfig struct {
	// SyncInterval is how often a replica publishes and reads the shared
	// state (250ms..60s; default 1s).
	SyncInterval string `yaml:"sync_interval,omitempty" json:"sync_interval,omitempty"`
	// Timeout bounds one store round trip (50ms..10s; default 500ms); a
	// slower or failed cycle falls back to local state at once.
	Timeout string `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	// ReplicaTTL is how long another replica's published state counts after
	// its last write (2s..10m; default 10s; at least twice SyncInterval).
	ReplicaTTL string `yaml:"replica_ttl,omitempty" json:"replica_ttl,omitempty"`
}

func boundedDuration(value string, fallback, low, high time.Duration) (time.Duration, bool) {
	if value == "" {
		return fallback, true
	}
	d, err := time.ParseDuration(strings.TrimSpace(value))
	if err != nil || d < low || d > high {
		return fallback, false
	}
	return d, true
}

func (r RoutingStateConfig) SyncIntervalDuration() time.Duration {
	d, _ := boundedDuration(r.SyncInterval, time.Second, 250*time.Millisecond, time.Minute)
	return d
}
func (r RoutingStateConfig) TimeoutDuration() time.Duration {
	d, _ := boundedDuration(r.Timeout, 500*time.Millisecond, 50*time.Millisecond, 10*time.Second)
	return d
}
func (r RoutingStateConfig) ReplicaTTLDuration() time.Duration {
	d, _ := boundedDuration(r.ReplicaTTL, 10*time.Second, 2*time.Second, 10*time.Minute)
	return d
}

// ValidateRoutingState checks the bounds, even with the flag off.
func (c *Config) ValidateRoutingState() error {
	r := c.RoutingState
	interval, ok := boundedDuration(r.SyncInterval, time.Second, 250*time.Millisecond, time.Minute)
	if !ok {
		return fmt.Errorf("routing_state.sync_interval must be a duration from 250ms to 60s")
	}
	if _, ok := boundedDuration(r.Timeout, 500*time.Millisecond, 50*time.Millisecond, 10*time.Second); !ok {
		return fmt.Errorf("routing_state.timeout must be a duration from 50ms to 10s")
	}
	ttl, ok := boundedDuration(r.ReplicaTTL, 10*time.Second, 2*time.Second, 10*time.Minute)
	if !ok {
		return fmt.Errorf("routing_state.replica_ttl must be a duration from 2s to 10m")
	}
	if ttl < 2*interval {
		return fmt.Errorf("routing_state.replica_ttl must be at least twice sync_interval")
	}
	return nil
}
