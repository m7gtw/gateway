package config

import (
	"reflect"
	"strings"
	"testing"
)

func askAIConfig(settings AskAISettings) *Config {
	return &Config{
		Features: map[string]bool{"model_aliases": true},
		Models: []Model{
			{ID: "chat-a"},
			{ID: "embed", Capabilities: []string{"embeddings"}},
			{ID: "off", Disabled: true},
			{ID: "router", AutoRoute: &AutoRoute{}},
			{ID: "chat-b", Capabilities: []string{"chat", "responses"}},
			{ID: "alias-a", AliasOf: "chat-a"},
		},
		AskAI: settings,
	}
}

func TestAskAISettingsValidation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		settings AskAISettings
		want     string
	}{
		{"empty keeps today's behaviour", AskAISettings{}, ""},
		{"default only", AskAISettings{Model: "chat-b"}, ""},
		{"alias allowed", AskAISettings{Model: "alias-a", Models: []string{"chat-b", "alias-a"}}, ""},
		{"unknown model", AskAISettings{Models: []string{"nope"}}, `ask_ai.models: "nope" is not a declared model`},
		{"embedding only", AskAISettings{Model: "embed"}, `ask_ai.model: "embed" does not serve chat`},
		{"disabled", AskAISettings{Models: []string{"off"}}, `"off" is disabled`},
		{"auto-routed", AskAISettings{Models: []string{"router"}}, `"router" is auto-routed`},
		{"wildcard", AskAISettings{Models: []string{"openai/*"}}, "wildcard alias"},
		{"duplicate", AskAISettings{Models: []string{"chat-a", "chat-a"}}, "lists \"chat-a\" twice"},
		{"blank entry", AskAISettings{Models: []string{" chat-a"}}, "without surrounding spaces"},
		{"default outside the list", AskAISettings{Model: "chat-a", Models: []string{"chat-b"}}, `ask_ai.model "chat-a" is not in ask_ai.models`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := askAIConfig(tc.settings).ValidateAskAI()
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestAskAIEffectiveModels(t *testing.T) {
	c := askAIConfig(AskAISettings{})
	if got := c.AskAIModels(); !reflect.DeepEqual(got, []string{"chat-a", "chat-b", "alias-a"}) {
		t.Fatalf("every eligible model in declaration order, got %v", got)
	}
	if c.AskAIDefaultModel() != "chat-a" || !c.AskAIAllows("chat-b") {
		t.Fatal("empty settings: the first eligible model is the default and every model is allowed")
	}
	c = askAIConfig(AskAISettings{Model: "alias-a", Models: []string{"chat-b", "alias-a"}})
	if got := c.AskAIModels(); !reflect.DeepEqual(got, []string{"chat-b", "alias-a"}) || c.AskAIDefaultModel() != "alias-a" {
		t.Fatalf("the list keeps its order and the default is ask_ai.model, got %v %q", got, c.AskAIDefaultModel())
	}
	if c.AskAIAllows("chat-a") {
		t.Fatal("a model outside ask_ai.models is not allowed, even when its alias is")
	}
	c = askAIConfig(AskAISettings{Models: []string{"chat-b"}})
	if c.AskAIDefaultModel() != "chat-b" {
		t.Fatal("without ask_ai.model the first allowed model is the default")
	}
	// Startup refuses the block too, with the ask_ai message, and loads a
	// valid one from the YAML.
	t.Setenv("REQUEST_EVENTS_KEY_HASH", strings.Repeat("ab", 32))
	t.Setenv("REQUEST_EVENTS_PROVIDER", "synthetic")
	t.Setenv(DefaultDatabaseURLEnv, "postgres://gateway@127.0.0.1:5432/gateway")
	if _, err := LoadRaw([]byte(requestEventsYAML("ask_ai:\n  model: missing\n"))); err == nil || !strings.Contains(err.Error(), `ask_ai.model: "missing" is not a declared model`) {
		t.Fatalf("startup must refuse an unknown ask_ai.model, got %v", err)
	}
	loaded, err := LoadRaw([]byte(requestEventsYAML("ask_ai:\n  model: model\n  models: [model]\n")))
	if err != nil || loaded.AskAI.Model != "model" || !reflect.DeepEqual(loaded.AskAI.Models, []string{"model"}) {
		t.Fatalf("ask_ai loads from the YAML, got %v %+v", err, loaded)
	}
	if askAIConfig(AskAISettings{}).AskAI.Clone().Models != nil {
		t.Fatal("clone of empty settings stays empty")
	}
}
