package config

import "fmt"

// QuotaSettings are the operator's bounds on protected requests and on the
// overrun alert. A zero field takes its default, so the gateway runs with
// none set; the YAML base (quotas.settings) can be replaced from the admin
// API and the console, and reverted to it.
type QuotaSettings struct {
	// MaxInputTokens caps one reservation's input estimate (text bound plus
	// images); a larger request is refused before the provider.
	MaxInputTokens int64 `yaml:"max_input_tokens,omitempty" json:"max_input_tokens,omitempty"`
	// MaxOutputTokens caps the output limit one reservation may hold.
	// A request reserves the limit it asks for, its true worst case; one
	// that asks for more is refused before the provider. An approved rate
	// may declare its model's own maximum, which is then the tighter bound.
	MaxOutputTokens int64 `yaml:"max_output_tokens,omitempty" json:"max_output_tokens,omitempty"`
	// MaxItems caps the messages, contents or input items of one request.
	MaxItems int `yaml:"max_items,omitempty" json:"max_items,omitempty"`
	// MaxTools caps the function tools (or Gemini function declarations).
	MaxTools int `yaml:"max_tools,omitempty" json:"max_tools,omitempty"`
	// MaxContentParts caps the parts or blocks of one message.
	MaxContentParts int `yaml:"max_content_parts,omitempty" json:"max_content_parts,omitempty"`
	// OverrunAlertTolerancePercent raises the overrun alert only when the
	// settlement exceeds the reservation by more than this share, in tokens
	// or USD; the ledger records every overrun regardless.
	OverrunAlertTolerancePercent int `yaml:"overrun_alert_tolerance_percent,omitempty" json:"overrun_alert_tolerance_percent,omitempty"`
	// OverrunAlertDedupeSeconds, when set, folds the overruns of one model
	// within each window into one alert that counts them; 0 raises one
	// alert per reservation.
	OverrunAlertDedupeSeconds int `yaml:"overrun_alert_dedupe_seconds,omitempty" json:"overrun_alert_dedupe_seconds,omitempty"`
}

// Defaults and bounds of the quota settings. The bounds are also what the
// request parsers accept, so a raised setting needs no release.
const (
	DefaultQuotaMaxInputTokens  = 2_000_000
	DefaultQuotaMaxItems        = 1024
	DefaultQuotaMaxTools        = 128
	DefaultQuotaMaxContentParts = 128
	QuotaMaxInputTokensBound    = 100_000_000
	// No model writes a million tokens in one answer; the default only
	// keeps a mistyped limit out. The bound is what the parsers accept.
	DefaultQuotaMaxOutputTokens = 1_000_000
	QuotaMaxOutputTokensBound   = 10_000_000
	QuotaMaxItemsBound          = 100_000
	QuotaMaxListBound           = 4096
)

// Effective fills every unset field with its default.
func (s QuotaSettings) Effective() QuotaSettings {
	if s.MaxInputTokens == 0 {
		s.MaxInputTokens = effectiveQuotaSetting(quotaInputSetting, s.MaxInputTokens)
	}
	if s.MaxOutputTokens == 0 {
		s.MaxOutputTokens = DefaultQuotaMaxOutputTokens
	}
	if s.MaxItems == 0 {
		s.MaxItems = int(effectiveQuotaSetting(quotaItemsSetting, int64(s.MaxItems)))
	}
	if s.MaxTools == 0 {
		s.MaxTools = int(effectiveQuotaSetting(quotaToolsSetting, int64(s.MaxTools)))
	}
	if s.MaxContentParts == 0 {
		s.MaxContentParts = int(effectiveQuotaSetting(quotaPartsSetting, int64(s.MaxContentParts)))
	}
	return s
}

// ValidateQuotaSettings checks every field against its bound; zero means
// the default.
func ValidateQuotaSettings(s QuotaSettings) error {
	switch {
	case !validQuotaSetting(quotaInputSetting, s.MaxInputTokens):
		return fmt.Errorf("quota settings max_input_tokens must be 1-%d", QuotaMaxInputTokensBound)
	case s.MaxOutputTokens < 0 || s.MaxOutputTokens > QuotaMaxOutputTokensBound:
		return fmt.Errorf("quota settings max_output_tokens must be 1-%d", QuotaMaxOutputTokensBound)
	case !validQuotaSetting(quotaItemsSetting, int64(s.MaxItems)):
		return fmt.Errorf("quota settings max_items must be 1-%d", QuotaMaxItemsBound)
	case !validQuotaSetting(quotaToolsSetting, int64(s.MaxTools)) || !validQuotaSetting(quotaPartsSetting, int64(s.MaxContentParts)):
		return fmt.Errorf("quota settings max_tools and max_content_parts must be 1-%d", QuotaMaxListBound)
	case !validQuotaSetting(quotaToleranceSetting, int64(s.OverrunAlertTolerancePercent)):
		return fmt.Errorf("quota settings overrun_alert_tolerance_percent must be 0-1000")
	case !validQuotaSetting(quotaDedupeSetting, int64(s.OverrunAlertDedupeSeconds)):
		return fmt.Errorf("quota settings overrun_alert_dedupe_seconds must be 0-86400")
	}
	return nil
}
