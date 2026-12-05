package config

import "fmt"

// MCPScheduledHealthConfig bounds the optional background health and
// discovery checks of MCP servers (flag mcp_scheduled_health). Boot
// configuration under mcp_execution, shown read-only by the API and
// console; zero takes the default. A server runs on schedule when its
// console override says so, else its YAML scheduled_health, else
// DefaultEnabled.
type MCPScheduledHealthConfig struct {
	// DefaultEnabled schedules every trusted server without an explicit
	// choice.
	DefaultEnabled bool `yaml:"default_enabled" json:"default_enabled"`
	// IntervalSeconds is the time between two checks of one server.
	IntervalSeconds int `yaml:"interval_seconds" json:"interval_seconds"`
	// JitterSeconds adds a random 0..jitter to each next check so replicas
	// and servers do not align.
	JitterSeconds int `yaml:"jitter_seconds" json:"jitter_seconds"`
	// TimeoutSeconds bounds one check (initialize or discover, and listing).
	TimeoutSeconds int `yaml:"timeout_seconds" json:"timeout_seconds"`
	// MaxPerTick bounds the checks one replica starts per scheduler tick.
	MaxPerTick int `yaml:"max_per_tick" json:"max_per_tick"`
}

// Effective returns the configuration with its defaults applied.
func (m MCPScheduledHealthConfig) Effective() MCPScheduledHealthConfig {
	if m.IntervalSeconds == 0 {
		m.IntervalSeconds = 300
	}
	if m.JitterSeconds == 0 {
		m.JitterSeconds = 30
	}
	if m.TimeoutSeconds == 0 {
		m.TimeoutSeconds = 10
	}
	if m.MaxPerTick == 0 {
		m.MaxPerTick = 8
	}
	return m
}

func (m MCPScheduledHealthConfig) validate() error {
	e := m.Effective()
	switch {
	case e.IntervalSeconds < 60 || e.IntervalSeconds > 86400:
		return fmt.Errorf("mcp_execution.scheduled_health.interval_seconds must be 60-86400")
	case e.JitterSeconds < 0 || e.JitterSeconds > 3600 || e.JitterSeconds >= e.IntervalSeconds:
		return fmt.Errorf("mcp_execution.scheduled_health.jitter_seconds must be 0-3600 and below interval_seconds")
	case e.TimeoutSeconds < 1 || e.TimeoutSeconds > 60:
		return fmt.Errorf("mcp_execution.scheduled_health.timeout_seconds must be 1-60")
	case e.MaxPerTick < 1 || e.MaxPerTick > 64:
		return fmt.Errorf("mcp_execution.scheduled_health.max_per_tick must be 1-64")
	}
	return nil
}

// ScheduledHealth reports whether a server runs on schedule from YAML alone:
// its own scheduled_health, else the gateway default. A console override
// (stored in PostgreSQL) takes precedence over both.
func (x MCPExecutionConfig) ScheduledHealth(trust *MCPExecutionServer) (bool, string) {
	if trust != nil && trust.ScheduledHealth != nil {
		return *trust.ScheduledHealth, "yaml"
	}
	return x.ScheduledHealthDefaults.DefaultEnabled, "default"
}
