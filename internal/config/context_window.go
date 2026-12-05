package config

import "fmt"

// Pre-dispatch context window check (flag context_window_check).
// targets[].max_input_tokens declares the most input tokens a target
// accepts. Before a Chat Completions, Messages or Responses request is sent
// there, the gateway estimates its input tokens from below and skips the
// target, with no provider call, when the estimate exceeds the limit by
// more than targets[].max_input_tokens_margin_percent. Unset, the target is
// called as before and only the provider's own refusal reveals an
// oversized request.
const (
	// MaxInputTokensLimit bounds max_input_tokens: well above any context
	// window offered today (10 million).
	MaxInputTokensLimit = 100_000_000
	// DefaultInputTokensMarginPercent is the margin when none is set: the
	// estimate is a floor on every measured tokenizer, and the margin covers
	// a tokenizer that was not measured (https://m7gtw.com/docs/features/context-window-check/).
	DefaultInputTokensMarginPercent = 10
	// MaxInputTokensMarginPercent bounds the margin.
	MaxInputTokensMarginPercent = 100
)

// InputTokensMargin is the effective margin of t in percent.
func (t Target) InputTokensMargin() int {
	if t.MaxInputTokensMarginPercent != nil {
		return *t.MaxInputTokensMarginPercent
	}
	return DefaultInputTokensMarginPercent
}

// ContextWindowExceeded reports that an input estimate is clearly above
// t's declared limit: more than max_input_tokens plus the margin. A target
// without a limit is never exceeded.
func (t Target) ContextWindowExceeded(estimate int64) bool {
	if t.MaxInputTokens <= 0 {
		return false
	}
	return estimate*100 > int64(t.MaxInputTokens)*int64(100+t.InputTokensMargin())
}

// HasInputTokenLimit reports whether any target of m declares
// max_input_tokens.
func (m Model) HasInputTokenLimit() bool {
	for _, t := range m.Targets {
		if t.MaxInputTokens > 0 {
			return true
		}
	}
	return false
}

// validateContextWindow checks targets[].max_input_tokens and its margin.
// The check runs on the text-generation routes, so the limit is accepted
// only on aliases that serve them.
func validateContextWindow(m Model, t Target) error {
	if t.MaxInputTokens == 0 && t.MaxInputTokensMarginPercent == nil {
		return nil
	}
	where := fmt.Sprintf("model %q target %q", m.ID, t.Provider)
	if t.MaxInputTokens < 0 || t.MaxInputTokens > MaxInputTokensLimit {
		return fmt.Errorf("%s: max_input_tokens must be from 1 to %d", where, MaxInputTokensLimit)
	}
	if t.MaxInputTokensMarginPercent != nil {
		if t.MaxInputTokens == 0 {
			return fmt.Errorf("%s: max_input_tokens_margin_percent requires max_input_tokens", where)
		}
		if p := *t.MaxInputTokensMarginPercent; p < 0 || p > MaxInputTokensMarginPercent {
			return fmt.Errorf("%s: max_input_tokens_margin_percent must be from 0 to %d", where, MaxInputTokensMarginPercent)
		}
	}
	for _, capability := range m.Capabilities {
		if capability != "chat" && capability != "messages" && capability != "responses" && capability != "generate_content" {
			return fmt.Errorf("%s: max_input_tokens applies only to chat, messages, responses and generate_content aliases", where)
		}
	}
	return nil
}
