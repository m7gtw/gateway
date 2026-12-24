package config

import (
	"strings"
	"testing"
)

func TestContextWindowLimitMarginAndDecision(t *testing.T) {
	unset := Target{Provider: "a", Model: "m"}
	if unset.ContextWindowExceeded(1 << 40) {
		t.Fatal("a target without max_input_tokens is never exceeded")
	}
	limited := Target{Provider: "a", Model: "m", MaxInputTokens: 1000}
	if limited.InputTokensMargin() != DefaultInputTokensMarginPercent || DefaultInputTokensMarginPercent != 10 {
		t.Fatal("default margin")
	}
	// Skipped only above max_input_tokens plus the margin: 1100 is kept.
	if limited.ContextWindowExceeded(1100) || !limited.ContextWindowExceeded(1101) {
		t.Fatal("default margin boundary")
	}
	zero, wide := 0, 100
	limited.MaxInputTokensMarginPercent = &zero
	if limited.ContextWindowExceeded(1000) || !limited.ContextWindowExceeded(1001) {
		t.Fatal("zero margin boundary")
	}
	limited.MaxInputTokensMarginPercent = &wide
	if limited.ContextWindowExceeded(2000) || !limited.ContextWindowExceeded(2001) {
		t.Fatal("wide margin boundary")
	}
	// No overflow at the bounds.
	huge := Target{MaxInputTokens: MaxInputTokensLimit, MaxInputTokensMarginPercent: &wide}
	if huge.ContextWindowExceeded(2*MaxInputTokensLimit) || !huge.ContextWindowExceeded(2*MaxInputTokensLimit+1) {
		t.Fatal("bound arithmetic")
	}
	if (Model{Targets: []Target{unset}}).HasInputTokenLimit() || !(Model{Targets: []Target{unset, {MaxInputTokens: 5}}}).HasInputTokenLimit() {
		t.Fatal("HasInputTokenLimit")
	}
}

func TestContextWindowValidation(t *testing.T) {
	base := func() *Config {
		t.Setenv("TEST_WINDOW_PROVIDER_KEY", "secret")
		return &Config{Version: 1, Features: map[string]bool{}, Keys: fixtureKeys(Key{ID: "k", Principal: "app", Kind: "virtual", SHA256: strings.Repeat("a", 64), AllowedModels: []string{"public"}}),
			Providers: []Provider{{ID: "a", Protocol: "openai", BaseURL: "https://example.org/v1", APIKeyEnv: "TEST_WINDOW_PROVIDER_KEY"}},
			Models:    []Model{{ID: "public", Targets: []Target{{Provider: "a", Model: "m"}}}}}
	}
	margin := func(v int) *int { return &v }
	for _, tc := range []struct {
		name         string
		capabilities []string
		limit        int
		margin       *int
		want         string
	}{
		{"unset", nil, 0, nil, ""},
		{"chat", nil, 128000, nil, ""},
		{"bounds", []string{"messages"}, MaxInputTokensLimit, margin(MaxInputTokensMarginPercent), ""},
		{"zero margin", []string{"responses"}, 1, margin(0), ""},
		{"generate_content", []string{"generate_content"}, 32000, nil, ""},
		{"negative", nil, -1, nil, "max_input_tokens must be from 1"},
		{"too large", nil, MaxInputTokensLimit + 1, nil, "max_input_tokens must be from 1"},
		{"margin without limit", nil, 0, margin(10), "requires max_input_tokens"},
		{"negative margin", nil, 1000, margin(-1), "max_input_tokens_margin_percent must be from 0"},
		{"margin too large", nil, 1000, margin(MaxInputTokensMarginPercent + 1), "max_input_tokens_margin_percent must be from 0"},
		{"embeddings alias", []string{"embeddings"}, 8192, nil, "applies only to chat"},
	} {
		c := base()
		c.Models[0].Capabilities = tc.capabilities
		c.Models[0].Targets[0].MaxInputTokens, c.Models[0].Targets[0].MaxInputTokensMarginPercent = tc.limit, tc.margin
		err := c.Validate()
		if (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}
