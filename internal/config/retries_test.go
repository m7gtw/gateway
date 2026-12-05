package config

import "testing"

func TestRetryPolicyRejectsUnsafeProfiles(t *testing.T) {
	valid := func() *Config {
		return &Config{Models: []Model{{ID: "embed", Capabilities: []string{"embeddings"}, Targets: []Target{{Provider: "p", Model: "up"}}, Retry: &RetryPolicy{MaxAttempts: 2, InitialBackoff: "10ms", MaxBackoff: "1s"}}}}
	}
	if err := valid().ValidateRetries(); err != nil {
		t.Fatal(err)
	}
	// Each target gets its own attempts, and chat, messages and
	// responses are retry capabilities.
	for _, mutate := range []func(*Model){func(m *Model) { m.Targets = append(m.Targets, m.Targets[0]) }, func(m *Model) { m.Capabilities = []string{"responses"} },
		func(m *Model) { m.Capabilities = []string{"messages"} }, func(m *Model) { m.Capabilities = nil }} {
		c := valid()
		mutate(&c.Models[0])
		if err := c.ValidateRetries(); err != nil {
			t.Fatalf("refused a retry profile %+v: %v", c.Models[0], err)
		}
	}
	for _, mutate := range []func(*Model){func(m *Model) { m.Retry.MaxAttempts = 4 }, func(m *Model) { m.Retry.InitialBackoff = "0s" }, func(m *Model) { m.Retry.MaxBackoff = "11s" }, func(m *Model) { m.Retry.MaxBackoff = "1ms" }, func(m *Model) { m.Targets = nil }, func(m *Model) { m.Capabilities = []string{"images"} }} {
		c := valid()
		mutate(&c.Models[0])
		if c.ValidateRetries() == nil {
			t.Fatalf("accepted unsafe retry profile: %+v", c.Models[0])
		}
	}
}

func TestRetryRegistryRequiredMembersAreNotCreationPresets(t *testing.T) {
	initial, maximum := (RetryPolicy{}).Settings()
	if initial != 0 || maximum != 0 {
		t.Fatal("UI presets became runtime defaults")
	}
	if validManagedInteger(retryAttemptsPolicy, 1) || validManagedInteger(retryAttemptsPolicy, 4) || !validManagedInteger(retryAttemptsPolicy, 2) || !validManagedInteger(retryAttemptsPolicy, 3) {
		t.Fatal("retry attempts bounds")
	}
}
