package config

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestStreamUsageModeValidates(t *testing.T) {
	c := extensionConfig(t)
	var m Model
	if err := yaml.Unmarshal([]byte("id: chat-inject\nstream_usage: inject\ntargets: [{provider: openai, model: gpt-5-mini}]\n"), &m); err != nil {
		t.Fatal(err)
	}
	c.Models = append(c.Models, m)
	// Valid whatever the flag says, so turning stream_usage on later never
	// activates a value that was never checked.
	c.ApplyFeatureOverrides(map[string]bool{
		"stream_usage": false, "guardrail_streaming": false, "guardrail_stream_responses_mask": false,
		"quota_streaming": false, "stream_settle_on_disconnect": false, "stream_settle_overrides": false,
	})
	if err := c.Validate(); err != nil || !c.Models[len(c.Models)-1].InjectsStreamUsage() {
		t.Fatal("inject refused:", err)
	}
	for _, value := range []string{"", StreamUsageClient} {
		c.Models[len(c.Models)-1].StreamUsage = value
		if err := c.Validate(); err != nil || c.Models[len(c.Models)-1].InjectsStreamUsage() {
			t.Fatalf("%q: %v", value, err)
		}
	}
	for name, tc := range map[string]struct {
		change func(*Model)
		want   string
	}{
		"unknown value":      {func(m *Model) { m.StreamUsage = "always" }, "stream_usage must be client or inject"},
		"wrong case":         {func(m *Model) { m.StreamUsage = "Inject" }, "stream_usage must be client or inject"},
		"no chat capability": {func(m *Model) { m.StreamUsage, m.Capabilities = StreamUsageInject, []string{"embeddings"} }, "only to aliases with the chat capability"},
		"auto route": {func(m *Model) {
			m.StreamUsage, m.Targets, m.AutoRoute = StreamUsageInject, nil, &AutoRoute{Strategy: "keyword", Default: "chat-inject"}
		}, "not to the auto route itself"},
	} {
		probe := *c
		probe.Models = append([]Model(nil), c.Models...)
		m := Model{ID: "probe", Targets: []Target{{Provider: "openai", Model: "gpt-5-mini"}}}
		tc.change(&m)
		probe.Models = append(probe.Models, m)
		if err := probe.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A model alias takes the setting from its canonical model.
	probe := *c
	probe.Features = map[string]bool{"model_aliases": true}
	for k, v := range c.Features {
		probe.Features[k] = v
	}
	probe.Models = append(append([]Model(nil), c.Models...), Model{ID: "other-name", AliasOf: "chat-inject", StreamUsage: StreamUsageInject})
	if err := probe.Validate(); err == nil || !strings.Contains(err.Error(), "declares only id, alias_of and disabled") {
		t.Fatalf("alias with stream_usage: %v", err)
	}
}
