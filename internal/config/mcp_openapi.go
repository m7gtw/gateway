package config

import "fmt"

// MCPOpenAPIConfig bounds API-operation tools generated from OpenAPI
// documents (mcp_openapi_tools). Boot configuration under
// mcp_execution, shown read-only by the API and console; zero takes the
// default.
type MCPOpenAPIConfig struct {
	// MaxSpecBytes bounds one imported document.
	MaxSpecBytes int `yaml:"max_spec_bytes" json:"max_spec_bytes"`
	// MaxOperations bounds the operations of one document.
	MaxOperations int `yaml:"max_operations" json:"max_operations"`
	// MaxResponseBytes bounds one upstream API response; a longer one fails
	// the call instead of being truncated.
	MaxResponseBytes int `yaml:"max_response_bytes" json:"max_response_bytes"`
	// RequestTimeoutSeconds bounds one upstream API call.
	RequestTimeoutSeconds int `yaml:"request_timeout_seconds" json:"request_timeout_seconds"`
}

// Effective returns the configuration with its defaults applied.
func (o MCPOpenAPIConfig) Effective() MCPOpenAPIConfig {
	if o.MaxSpecBytes == 0 {
		o.MaxSpecBytes = 1 << 20
	}
	if o.MaxOperations == 0 {
		o.MaxOperations = 64
	}
	if o.MaxResponseBytes == 0 {
		o.MaxResponseBytes = 1 << 20
	}
	if o.RequestTimeoutSeconds == 0 {
		o.RequestTimeoutSeconds = 30
	}
	return o
}

func (o MCPOpenAPIConfig) validate() error {
	e := o.Effective()
	switch {
	case e.MaxSpecBytes < 1<<10 || e.MaxSpecBytes > 4<<20:
		return fmt.Errorf("mcp_execution.openapi.max_spec_bytes must be 1024-4194304")
	case e.MaxOperations < 1 || e.MaxOperations > 256:
		return fmt.Errorf("mcp_execution.openapi.max_operations must be 1-256")
	case e.MaxResponseBytes < 1<<10 || e.MaxResponseBytes > 8<<20:
		return fmt.Errorf("mcp_execution.openapi.max_response_bytes must be 1024-8388608")
	case e.RequestTimeoutSeconds < 1 || e.RequestTimeoutSeconds > 30:
		// The MCP execution route bounds every operation to 30 seconds.
		return fmt.Errorf("mcp_execution.openapi.request_timeout_seconds must be 1-30")
	}
	return nil
}
