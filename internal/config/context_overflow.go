package config

import "fmt"

// ContextOverflowPolicy (features.context_overflow) says what an
// alias does with a request whose input is clearly larger than its
// targets' declared max_input_tokens, in this order:
//   - escalate (default true): the next target whose window fits takes it,
//     as the context window check does; false compresses for the
//     smallest window instead, so every target fits;
//   - truncate: drop the oldest turns, keeping every system and developer
//     message and every tool call with its results;
//   - summarize_model: replace the oldest turns with a summary written by
//     that chat alias, called as the caller's key and billed to it.
//
// Without any of them the request is refused, as before.
type ContextOverflowPolicy struct {
	Escalate       *bool  `yaml:"escalate,omitempty" json:"escalate,omitempty"`
	Truncate       bool   `yaml:"truncate,omitempty" json:"truncate,omitempty"`
	SummarizeModel string `yaml:"summarize_model,omitempty" json:"summarize_model,omitempty"`
	// SummaryMaxTokens bounds the summary (64..4096; default 512).
	SummaryMaxTokens int `yaml:"summary_max_tokens,omitempty" json:"summary_max_tokens,omitempty"`
	// TargetPercent is how much of the window the compressed input may
	// fill by the gateway's estimate (10..100; default 80): the estimate is
	// a floor of the real count, so the rest is the safety room.
	TargetPercent int `yaml:"target_percent,omitempty" json:"target_percent,omitempty"`
}

func (p ContextOverflowPolicy) EffectiveEscalate() bool { return p.Escalate == nil || *p.Escalate }

func (p ContextOverflowPolicy) EffectiveSummaryMaxTokens() int {
	if p.SummaryMaxTokens == 0 {
		return 512
	}
	return p.SummaryMaxTokens
}

func (p ContextOverflowPolicy) EffectiveTargetPercent() int {
	if p.TargetPercent == 0 {
		return 80
	}
	return p.TargetPercent
}

// ValidateContextOverflow checks every policy, even with the flag off.
func (c *Config) ValidateContextOverflow() error {
	byID := map[string]*Model{}
	for i := range c.Models {
		byID[c.Models[i].ID] = &c.Models[i]
	}
	for _, m := range c.Models {
		p := m.ContextOverflow
		if p == nil {
			continue
		}
		if !m.Supports("chat") && !m.Supports("messages") && !m.Supports("responses") || m.AutoRoute != nil {
			return fmt.Errorf("model %q context_overflow requires a chat, messages or responses alias that is not auto-routed", m.ID)
		}
		if !m.HasInputTokenLimit() {
			return fmt.Errorf("model %q context_overflow requires max_input_tokens on its targets", m.ID)
		}
		if p.SummaryMaxTokens != 0 && (p.SummaryMaxTokens < 64 || p.SummaryMaxTokens > 4096) {
			return fmt.Errorf("model %q context_overflow.summary_max_tokens must be from 64 to 4096", m.ID)
		}
		if p.TargetPercent != 0 && (p.TargetPercent < 10 || p.TargetPercent > 100) {
			return fmt.Errorf("model %q context_overflow.target_percent must be from 10 to 100", m.ID)
		}
		if p.SummarizeModel == "" {
			if p.SummaryMaxTokens != 0 {
				return fmt.Errorf("model %q context_overflow.summary_max_tokens requires summarize_model", m.ID)
			}
			continue
		}
		s := byID[p.SummarizeModel]
		if p.SummarizeModel == m.ID || s == nil || !s.Supports("chat") || s.Disabled || IsWildcardAlias(p.SummarizeModel) {
			return fmt.Errorf("model %q context_overflow.summarize_model %q must be another chat alias", m.ID, p.SummarizeModel)
		}
		// One level only: a summary never asks for another summary.
		if s.ContextOverflow != nil && s.ContextOverflow.SummarizeModel != "" {
			return fmt.Errorf("model %q context_overflow.summarize_model %q must not summarize itself", m.ID, p.SummarizeModel)
		}
	}
	if c.Features["context_overflow"] && !c.Features["context_window_check"] {
		return fmt.Errorf("context_overflow requires context_window_check")
	}
	return nil
}
