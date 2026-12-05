package config

import (
	"errors"
	"strconv"
	"time"
)

const MaxBreakerDestinations = 4096

type ResiliencyConfig struct {
	StateTimeout      string               `yaml:"state_timeout,omitempty" json:"state_timeout,omitempty"`
	StateRetention    string               `yaml:"state_retention,omitempty" json:"state_retention,omitempty"`
	HealthChecks      *HealthChecksConfig  `yaml:"health_checks,omitempty" json:"health_checks,omitempty"`
	SharedCircuit     *SharedCircuitConfig `yaml:"shared_circuit,omitempty" json:"shared_circuit,omitempty"`
	metadataKnown     bool
	metadataExplicit  [2]bool
	metadataThreshold int
	metadataDuration  time.Duration
	metadataManaged   bool
	CircuitBreaker    CircuitBreakerConfig `yaml:"circuit_breaker" json:"circuit_breaker"`
}

// WithOriginsFrom preserves private origin trust without aliasing public policy
// pointers already copied by the control-plane clone.
func (c ResiliencyConfig) WithOriginsFrom(source ResiliencyConfig) ResiliencyConfig {
	c.metadataKnown = source.metadataKnown
	c.metadataExplicit = source.metadataExplicit
	c.metadataThreshold, c.metadataDuration = source.metadataThreshold, source.metadataDuration
	c.metadataManaged = source.metadataManaged
	return c
}

// WithManagedOrigin is called after a validated persisted override is loaded.
func (c ResiliencyConfig) WithManagedOrigin() ResiliencyConfig {
	c.markOrigins()
	c.metadataManaged = true
	return c
}

func (c *ResiliencyConfig) markOrigins() {
	c.metadataKnown = true
	c.metadataExplicit = [2]bool{c.CircuitBreaker.FailureThreshold != nil, c.CircuitBreaker.OpenDuration != ""}
	c.metadataThreshold, c.metadataDuration = c.CircuitBreaker.Settings()
	c.metadataManaged = false
}

// Settings describes current policy for new attempts, never circuit health or
// existing streams. File edits need a rollout; managed overrides remain hot.
func (c ResiliencyConfig) Settings(source string) []BootSetting {
	rows := []BootSetting{
		{Key: "resiliency.circuit_breaker.failure_threshold", Group: "resilience", Default: managedPolicies[breakerThresholdPolicy].fallback, RestartRequired: true},
		{Key: "resiliency.circuit_breaker.open_duration", Group: "resilience", Default: managedPolicies[breakerOpenPolicy].fallback, RestartRequired: true},
	}
	threshold, duration := c.CircuitBreaker.Settings()
	if !c.metadataKnown || threshold != c.metadataThreshold || duration != c.metadataDuration || (source == "console") != c.metadataManaged || !validManagedInteger(breakerThresholdPolicy, threshold) || !validManagedDuration(breakerOpenPolicy, duration) || source != "" && source != "yaml" && source != "console" {
		return rows
	}
	values := [2]string{strconv.Itoa(threshold), httpDurationString(duration)}
	explicit := c.metadataExplicit
	for i := range rows {
		value, origin := values[i], "default"
		if source == "console" {
			origin = "console"
			rows[i].RestartRequired = false
		} else if explicit[i] {
			origin = "yaml"
		}
		rows[i].Value, rows[i].Source = &value, &origin
	}
	return rows
}

type CircuitBreakerConfig struct {
	FailureThreshold *int   `yaml:"failure_threshold" json:"failure_threshold,omitempty"`
	OpenDuration     string `yaml:"open_duration" json:"open_duration"`
}

func (c CircuitBreakerConfig) Settings() (int, time.Duration) {
	threshold, duration := managedIntegerDefault(breakerThresholdPolicy), managedDuration(breakerOpenPolicy, "")
	if c.FailureThreshold != nil {
		threshold = *c.FailureThreshold
	}
	if c.OpenDuration != "" {
		duration = managedDuration(breakerOpenPolicy, c.OpenDuration)
	}
	return threshold, duration
}

func (c *Config) ValidateResiliency() error {
	threshold, duration := c.Resiliency.CircuitBreaker.Settings()
	if !validManagedInteger(breakerThresholdPolicy, threshold) {
		return errors.New("resiliency.circuit_breaker.failure_threshold must be 1..100")
	}
	if !validManagedDuration(breakerOpenPolicy, duration) {
		return errors.New("resiliency.circuit_breaker.open_duration must be 1s..10m")
	}
	count := 0
	for _, model := range c.Models {
		capabilities := len(model.Capabilities)
		if capabilities == 0 {
			capabilities = 1
		}
		for _, capability := range model.Capabilities {
			if capability == "generate_content" {
				capabilities++
				break
			}
		}
		count += len(model.Targets) * capabilities
		if count > MaxBreakerDestinations {
			return errors.New("configuration exceeds 4096 circuit breaker destinations")
		}
	}
	return nil
}
