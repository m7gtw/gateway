package config

import (
	"errors"
	"slices"
	"time"
)

// RetryPolicy is explicit consent to repeat a bounded, stateless inference
// operation. A repeated request can be charged again by the provider.
type RetryPolicy struct {
	MaxAttempts    int    `yaml:"max_attempts" json:"max_attempts"`
	InitialBackoff string `yaml:"initial_backoff" json:"initial_backoff"`
	MaxBackoff     string `yaml:"max_backoff" json:"max_backoff"`
}

// retryCapabilities are the operations a retry policy can repeat. Chat,
// Messages and Responses repeat only before the first byte reaches the
// client, and Responses only without stored state. Native Gemini
// generateContent repeats only with features.gemini_retries.
var retryCapabilities = []string{"chat", "messages", "responses", "embeddings", "moderations", "rerank", "generate_content"}

func RetryCapability(capability string) bool {
	return slices.Contains(retryCapabilities, capability)
}
func (p RetryPolicy) Settings() (time.Duration, time.Duration) {
	initial := managedDuration(retryInitialPolicy, p.InitialBackoff)
	maximum := managedDuration(retryMaximumPolicy, p.MaxBackoff)
	return initial, maximum
}

// ValidateRetries checks every retry policy. Any number of targets is
// accepted: each target gets its own bounded attempts before the alias falls
// back to the next one, so one target never borrows another's budget.
func (c *Config) ValidateRetries() error {
	for _, m := range c.Models {
		if m.Retry == nil {
			continue
		}
		initial, maximum := m.Retry.Settings()
		if !validManagedInteger(retryAttemptsPolicy, m.Retry.MaxAttempts) || !validManagedDuration(retryInitialPolicy, initial) || maximum < initial || !validManagedDuration(retryMaximumPolicy, maximum) {
			return errors.New("retry requires 2–3 total attempts, initial backoff 10ms–1s and maximum between initial and 10s")
		}
		eligible := false
		for _, capability := range retryCapabilities {
			eligible = eligible || m.Supports(capability)
		}
		if len(m.Targets) == 0 || !eligible {
			return errors.New("retry requires an alias with targets and chat, messages, responses, embeddings, moderations, rerank or generate_content")
		}
	}
	return nil
}
