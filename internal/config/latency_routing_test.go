package config

import (
	"fmt"
	"testing"
)

func TestLatencyRoutingValidationLatentAndWeights(t *testing.T) {
	valid := func() *Config {
		return &Config{Features: map[string]bool{}, Models: []Model{{ID: "test", Capabilities: []string{"chat"}, Targets: []Target{{Provider: "p", Model: "a"}, {Provider: "p", Model: "b"}}, LatencyRouting: &LatencyRoutingPolicy{MaxAge: "1m", ProbeEvery: 10}}}}
	}
	if err := valid().ValidateLatencyRouting(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Model){
		func(m *Model) { m.LatencyRouting.MaxAge = "999ms" }, func(m *Model) { m.LatencyRouting.MaxAge = "16m" }, func(m *Model) { m.LatencyRouting.MaxAge = "invalid" },
		func(m *Model) { m.LatencyRouting.ProbeEvery = 1 }, func(m *Model) { m.LatencyRouting.ProbeEvery = 1001 },
		func(m *Model) { m.Targets = m.Targets[:1] }, func(m *Model) { n := 1; m.Targets[0].Weight = &n }, func(m *Model) { m.Capabilities = []string{"responses"} },
	} {
		c := valid()
		change(&c.Models[0])
		if c.ValidateLatencyRouting() == nil {
			t.Fatal("invalid latent policy accepted")
		}
	}
	c := valid()
	c.Models[0].Capabilities = []string{"responses", "embeddings"}
	if err := c.ValidateLatencyRouting(); err != nil {
		t.Fatal(err)
	}
}

func TestLatencyRoutingConfiguredOwnerLimitIncludesLatentAndDisabled(t *testing.T) {
	c := &Config{Features: map[string]bool{"latency_routing": false}}
	for i := 0; i < 1024; i++ {
		c.Models = append(c.Models, Model{ID: fmt.Sprintf("model-%d", i), Disabled: true, Capabilities: []string{"chat", "embeddings", "moderations", "rerank"}, Targets: []Target{{Provider: "a", Model: "one"}, {Provider: "a", Model: "two"}}, LatencyRouting: &LatencyRoutingPolicy{MaxAge: "1m", ProbeEvery: 10}})
	}
	if err := c.ValidateLatencyRouting(); err != nil {
		t.Fatalf("4096 owners rejected %v", err)
	}
	extra := c.Models[0]
	extra.ID = "extra"
	extra.Capabilities = []string{"chat"}
	c.Models = append(c.Models, extra)
	if c.ValidateLatencyRouting() == nil {
		t.Fatal("4097 latent/disabled alias-capability owners accepted")
	}
}

func TestLatencyRegistryRequiredMembersAndFractionalBoundary(t *testing.T) {
	if (LatencyRoutingPolicy{}).MaxAgeDuration() != 0 {
		t.Fatal("UI preset became fallback")
	}
	p := LatencyRoutingPolicy{MaxAge: "0.999999999999999999s"}
	if !validManagedDuration(latencyAgePolicy, p.MaxAgeDuration()) {
		t.Fatal("Go fractional boundary changed")
	}
	for _, n := range []int{1, 1001} {
		if validManagedInteger(latencyProbePolicy, n) {
			t.Fatal("out of bounds probe accepted")
		}
	}
}
