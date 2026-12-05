package config

import "fmt"

// MCPAuditConfig bounds the durable MCP execution trail
// (mcp_execution_audit). Boot configuration under mcp_execution, shown
// read-only by the API and console; zero takes the default.
type MCPAuditConfig struct {
	// RetentionDays keeps execution records this many days after they
	// started; older rows are deleted in bounded batches.
	RetentionDays int `yaml:"retention_days" json:"retention_days"`
	// RequireRecord refuses a tool call (503 mcp_audit_unavailable, nothing
	// sent) when its record cannot be written first. Default true; false
	// sends the call and logs the missing record instead.
	RequireRecord *bool `yaml:"require_record" json:"require_record"`
}

// Effective returns the configuration with its defaults applied.
func (a MCPAuditConfig) Effective() MCPAuditConfig {
	if a.RetentionDays == 0 {
		a.RetentionDays = 30
	}
	if a.RequireRecord == nil {
		required := true
		a.RequireRecord = &required
	}
	return a
}

// Required reports whether a call needs its record before it is sent.
func (a MCPAuditConfig) Required() bool { return *a.Effective().RequireRecord }

func (a MCPAuditConfig) validate() error {
	if e := a.Effective(); e.RetentionDays < 1 || e.RetentionDays > 3650 {
		return fmt.Errorf("mcp_execution.audit.retention_days must be 1-3650")
	}
	return nil
}
