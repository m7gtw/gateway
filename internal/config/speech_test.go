package config

import (
	"strings"
	"testing"
)

func speechConfig(t *testing.T, mutate func(*Config)) error {
	c := extensionConfig(t)
	c.Providers = []Provider{{ID: "p", Protocol: "openai", BaseURL: "https://api.example.com/v1", APIKeyEnv: "SPEECH_TEST_KEY"}}
	c.Models = []Model{{ID: "tts", Capabilities: []string{"audio_speech"}, Targets: []Target{{Provider: "p", Model: "tts-1"}}}}
	for i := range c.Keys {
		c.Keys[i].AllowedModels = []string{"tts"}
	}
	for i := range c.TeamPolicies {
		c.TeamPolicies[i].AllowedModels = []string{"tts"}
	}
	c.PriceBook = nil
	mutate(c)
	return c.Validate()
}

// models[].speech is checked whatever the flags say.
func TestSpeechPolicyValidation(t *testing.T) {
	t.Setenv("SPEECH_TEST_KEY", "k")
	if err := speechConfig(t, func(c *Config) {
		c.Models[0].Speech = &SpeechPolicy{Delivery: "buffer", BufferMaxMiB: 8, Voices: []string{"af_heart", "en-US-Ava:DragonHDLatestNeural"}}
	}); err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		mutate func(*Config)
		want   string
	}{
		"delivery":     {func(c *Config) { c.Models[0].Speech = &SpeechPolicy{Delivery: "whole"} }, "speech.delivery must be stream or buffer"},
		"buffer low":   {func(c *Config) { c.Models[0].Speech = &SpeechPolicy{BufferMaxMiB: -1} }, "speech.buffer_max_mib must be 1-256"},
		"buffer high":  {func(c *Config) { c.Models[0].Speech = &SpeechPolicy{BufferMaxMiB: 257} }, "speech.buffer_max_mib must be 1-256"},
		"voice name":   {func(c *Config) { c.Models[0].Speech = &SpeechPolicy{Voices: []string{"a b"}} }, "speech.voices entries"},
		"voice twice":  {func(c *Config) { c.Models[0].Speech = &SpeechPolicy{Voices: []string{"a", "a"}} }, "speech.voices entries"},
		"voice count":  {func(c *Config) { c.Models[0].Speech = &SpeechPolicy{Voices: make([]string, 257)} }, "at most 256 voices"},
		"not speech":   {func(c *Config) { c.Models[0].Capabilities = nil; c.Models[0].Speech = &SpeechPolicy{} }, "only to aliases with the audio_speech capability"},
		"polly engine": {func(c *Config) { pollyProvider(c); c.Models[0].Targets[0].Model = "tts-1" }, ""},
		"polly chat": {func(c *Config) {
			pollyProvider(c)
			c.Models[0].Capabilities = nil
			c.Models[0].Targets[0].Model = "neural"
		}, ""},
		"polly host":   {func(c *Config) { pollyProvider(c); c.Providers[0].BaseURL = "https://polly.example.com" }, ""},
		"polly region": {func(c *Config) { pollyProvider(c); c.Providers[0].Auth.Region = "eu-west-1" }, "region must match"},
		"polly bearer": {func(c *Config) {
			pollyProvider(c)
			c.Providers[0].Auth = nil
			c.Providers[0].APIKeyEnv = "SPEECH_TEST_KEY"
		}, "polly needs"},
		"azure chat":  {func(c *Config) { azureProvider(c); c.Models[0].Capabilities = nil }, ""},
		"azure query": {func(c *Config) { azureProvider(c); c.Providers[0].BaseURL += "?x=1" }, "query or fragment"},
		"gemini mixed": {func(c *Config) {
			c.Providers[0].Protocol = "gemini"
			c.Models[0].Capabilities = []string{"audio_speech", "chat"}
		}, ""},
		"gemini vertex": {func(c *Config) {
			c.Providers[0] = Provider{ID: "p", Protocol: "gemini", BaseURL: "https://us-central1-aiplatform.googleapis.com/v1/projects/x/locations/us-central1", Auth: &ProviderAuth{Type: "gcp_adc"}}
		}, ""},
	} {
		err := speechConfig(t, test.mutate)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, mutate := range map[string]func(*Config){
		"polly": func(c *Config) { pollyProvider(c); c.Models[0].Targets[0].Model = "generative" },
		"polly china": func(c *Config) {
			pollyProvider(c)
			c.Providers[0].BaseURL, c.Providers[0].Auth.Region = "https://polly.cn-north-1.amazonaws.com.cn", "cn-north-1"
		},
		"azure": azureProvider,
		"gemini": func(c *Config) {
			c.Providers[0].Protocol = "gemini"
			c.Providers[0].BaseURL = "https://generativelanguage.googleapis.com"
		},
	} {
		if err := speechConfig(t, mutate); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if (Provider{Protocol: ProtocolPolly}).SigningService() != "polly" {
		t.Fatal("polly signing service")
	}
}

func pollyProvider(c *Config) {
	c.Providers[0] = Provider{ID: "p", Protocol: ProtocolPolly, BaseURL: "https://polly.us-east-1.amazonaws.com", Auth: &ProviderAuth{Type: "aws_sigv4", Region: "us-east-1"}}
	c.Models[0].Targets[0].Model = "neural"
}

func azureProvider(c *Config) {
	c.Providers[0] = Provider{ID: "p", Protocol: ProtocolAzureSpeech, BaseURL: "https://eastus.tts.speech.microsoft.com", APIKeyEnv: "SPEECH_TEST_KEY", Auth: &ProviderAuth{Type: "header", Header: "Ocp-Apim-Subscription-Key"}}
	c.Models[0].Targets[0].Model = "neural"
}

func TestSpeechPolicyClone(t *testing.T) {
	p := &SpeechPolicy{Delivery: "buffer", Voices: []string{"a"}}
	q := CloneSpeechPolicy(p)
	q.Voices[0] = "b"
	if p.Voices[0] != "a" || CloneSpeechPolicy(nil) != nil {
		t.Fatal("clone shares state")
	}
	m := Model{Speech: p}
	if !m.BuffersSpeech() || m.SpeechBufferBytes() != 32<<20 || (Model{}).BuffersSpeech() || (Model{Speech: &SpeechPolicy{BufferMaxMiB: 2}}).SpeechBufferBytes() != 2<<20 {
		t.Fatal("buffer settings")
	}
}
