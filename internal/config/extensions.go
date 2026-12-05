package config

import (
	"errors"
	"fmt"
	"net/netip"
	"time"
)

// ExtensionsConfig is the boot configuration of the sandboxed WebAssembly
// extension runtime (features.extensions).
// Every value is a ceiling: a plugin manifest may ask for less, never more.
// Trusted keys are boot trust, like skill signing keys: a runtime override
// can never add one. Zero takes the default. Restart to apply.
type ExtensionsConfig struct {
	// TrustedKeys verify plugin signatures (Ed25519). Removing a key makes
	// every version it signed refuse to load.
	TrustedKeys []SkillTrustedKey `yaml:"trusted_keys" json:"-"`
	// MaxModuleBytes bounds an uploaded module.
	MaxModuleBytes int `yaml:"max_module_bytes" json:"max_module_bytes"`
	// MaxMemoryPages bounds a plugin's linear memory (64 KiB pages).
	MaxMemoryPages int `yaml:"max_memory_pages" json:"max_memory_pages"`
	// MaxTimeoutMS bounds one call; the call is interrupted at its deadline.
	MaxTimeoutMS int `yaml:"max_timeout_ms" json:"max_timeout_ms"`
	// MaxInputBytes and MaxOutputBytes bound what crosses the sandbox.
	MaxInputBytes  int `yaml:"max_input_bytes" json:"max_input_bytes"`
	MaxOutputBytes int `yaml:"max_output_bytes" json:"max_output_bytes"`
	// MaxConcurrency bounds the calls one replica runs at once, and
	// TeamMaxConcurrency those of one team; past either a call is refused
	// at once and counted, never queued.
	MaxConcurrency     int `yaml:"max_concurrency" json:"max_concurrency"`
	TeamMaxConcurrency int `yaml:"team_max_concurrency" json:"team_max_concurrency"`
	// AuditRetentionDays keeps execution records this long; older rows are
	// pruned in the background.
	AuditRetentionDays int `yaml:"audit_retention_days" json:"audit_retention_days"`
	// HTTP bounds the http_call host function.
	HTTP ExtensionHTTPConfig `yaml:"http" json:"http"`
	// CodeMode bounds the MCP code mode programs.
	CodeMode CodeModeConfig `yaml:"code_mode" json:"code_mode"`
}

// ExtensionHTTPConfig bounds plugin egress. The destination must also be in
// the plugin's signed manifest and in the calling team's binding.
type ExtensionHTTPConfig struct {
	MaxCalls         int      `yaml:"max_calls" json:"max_calls"`
	TimeoutMS        int      `yaml:"timeout_ms" json:"timeout_ms"`
	MaxResponseBytes int      `yaml:"max_response_bytes" json:"max_response_bytes"`
	AllowLoopback    bool     `yaml:"allow_loopback_http" json:"allow_loopback_http"`
	AllowedPrivate   []string `yaml:"allowed_private_cidrs" json:"allowed_private_cidrs"`
}

// CodeModeConfig bounds one code mode program.
type CodeModeConfig struct {
	MaxProgramBytes int `yaml:"max_program_bytes" json:"max_program_bytes"`
	MaxSteps        int `yaml:"max_steps" json:"max_steps"`
	TimeoutMS       int `yaml:"timeout_ms" json:"timeout_ms"`
	StepTimeoutMS   int `yaml:"step_timeout_ms" json:"step_timeout_ms"`
	MaxResultBytes  int `yaml:"max_result_bytes" json:"max_result_bytes"`
	MaxStepBytes    int `yaml:"max_step_bytes" json:"max_step_bytes"`
	MemoryPages     int `yaml:"memory_pages" json:"memory_pages"`
	HeapBytes       int `yaml:"heap_bytes" json:"heap_bytes"`
	SearchLimit     int `yaml:"search_limit" json:"search_limit"`
	TeamConcurrency int `yaml:"team_concurrency" json:"team_concurrency"`
}

// Effective returns the configuration with its defaults applied.
func (x ExtensionsConfig) Effective() ExtensionsConfig {
	def := func(v *int, d int) {
		if *v == 0 {
			*v = d
		}
	}
	def(&x.MaxModuleBytes, 16<<20)
	def(&x.MaxMemoryPages, 1024)
	def(&x.MaxTimeoutMS, 1000)
	def(&x.MaxInputBytes, 1<<20)
	def(&x.MaxOutputBytes, 1<<20)
	def(&x.MaxConcurrency, 32)
	def(&x.TeamMaxConcurrency, 4)
	def(&x.AuditRetentionDays, 30)
	def(&x.HTTP.MaxCalls, 4)
	def(&x.HTTP.TimeoutMS, 2000)
	def(&x.HTTP.MaxResponseBytes, 256<<10)
	c := &x.CodeMode
	def(&c.MaxProgramBytes, 16<<10)
	def(&c.MaxSteps, 25)
	def(&c.TimeoutMS, 15000)
	def(&c.StepTimeoutMS, 10000)
	def(&c.MaxResultBytes, 64<<10)
	def(&c.MaxStepBytes, 256<<10)
	def(&c.MemoryPages, 1024)
	def(&c.HeapBytes, 32<<20)
	def(&c.SearchLimit, 10)
	def(&c.TeamConcurrency, 2)
	if x.HTTP.AllowedPrivate == nil {
		x.HTTP.AllowedPrivate = []string{}
	}
	return x
}

// MaxTimeout is the effective call ceiling.
func (x ExtensionsConfig) MaxTimeout() time.Duration {
	return time.Duration(x.Effective().MaxTimeoutMS) * time.Millisecond
}

// Clone copies the slices, for boot trust cloning.
func (x ExtensionsConfig) Clone() ExtensionsConfig {
	if x.TrustedKeys != nil {
		x.TrustedKeys = append([]SkillTrustedKey{}, x.TrustedKeys...)
	}
	if x.HTTP.AllowedPrivate != nil {
		x.HTTP.AllowedPrivate = append([]string{}, x.HTTP.AllowedPrivate...)
	}
	return x
}

// TrustedKeyFingerprints are the short public identities of the trusted keys.
func (x ExtensionsConfig) TrustedKeyFingerprints() []map[string]string {
	return SkillSigningConfig{TrustedKeys: x.TrustedKeys}.Fingerprints()
}

// ValidateExtensions checks the extension ceilings and trusted keys.
func (c *Config) ValidateExtensions() error {
	if err := (SkillSigningConfig{TrustedKeys: c.Extensions.TrustedKeys}).Validate(); err != nil {
		return errors.New("extensions." + err.Error()[len("skill_signing."):])
	}
	x := c.Extensions.Effective()
	checks := []struct {
		field    string
		v, lo, h int
	}{
		{"max_module_bytes", x.MaxModuleBytes, 1024, 64 << 20},
		{"max_memory_pages", x.MaxMemoryPages, 1, 16384},
		{"max_timeout_ms", x.MaxTimeoutMS, 1, 30000},
		{"max_input_bytes", x.MaxInputBytes, 1024, 16 << 20},
		{"max_output_bytes", x.MaxOutputBytes, 1024, 16 << 20},
		{"max_concurrency", x.MaxConcurrency, 1, 4096},
		{"team_max_concurrency", x.TeamMaxConcurrency, 1, 4096},
		{"audit_retention_days", x.AuditRetentionDays, 1, 3650},
		{"http.max_calls", x.HTTP.MaxCalls, 1, 64},
		{"http.timeout_ms", x.HTTP.TimeoutMS, 100, 30000},
		{"http.max_response_bytes", x.HTTP.MaxResponseBytes, 1024, 16 << 20},
		{"code_mode.max_program_bytes", x.CodeMode.MaxProgramBytes, 256, 256 << 10},
		{"code_mode.max_steps", x.CodeMode.MaxSteps, 1, 200},
		{"code_mode.timeout_ms", x.CodeMode.TimeoutMS, 100, 120000},
		{"code_mode.step_timeout_ms", x.CodeMode.StepTimeoutMS, 100, 60000},
		{"code_mode.max_result_bytes", x.CodeMode.MaxResultBytes, 1024, 4 << 20},
		{"code_mode.max_step_bytes", x.CodeMode.MaxStepBytes, 1024, 4 << 20},
		{"code_mode.memory_pages", x.CodeMode.MemoryPages, 16, 16384},
		{"code_mode.heap_bytes", x.CodeMode.HeapBytes, 1 << 20, 1 << 30},
		{"code_mode.search_limit", x.CodeMode.SearchLimit, 1, 50},
		{"code_mode.team_concurrency", x.CodeMode.TeamConcurrency, 1, 256},
	}
	for _, check := range checks {
		if check.v < check.lo || check.v > check.h {
			return fmt.Errorf("extensions.%s must be %d-%d", check.field, check.lo, check.h)
		}
	}
	if x.TeamMaxConcurrency > x.MaxConcurrency {
		return errors.New("extensions.team_max_concurrency must be at most max_concurrency")
	}
	if x.CodeMode.HeapBytes > x.CodeMode.MemoryPages*65536 {
		return errors.New("extensions.code_mode.heap_bytes must fit in code_mode.memory_pages")
	}
	if len(x.HTTP.AllowedPrivate) > 16 {
		return errors.New("extensions.http.allowed_private_cidrs allows at most 16 prefixes")
	}
	for _, raw := range x.HTTP.AllowedPrivate {
		if p, err := netip.ParsePrefix(raw); err != nil || !p.Addr().IsPrivate() || p.Masked() != p {
			return errors.New("extensions.http.allowed_private_cidrs must list canonical private prefixes")
		}
	}
	return nil
}
