package config

import (
	"strings"
	"testing"
)

func bedrockConfig(p Provider) *Config {
	return &Config{Version: 1, Features: map[string]bool{}, Keys: fixtureKeys(Key{ID: "k", Principal: "p", Kind: "service_account", SHA256: strings.Repeat("a", 64), AllowedModels: []string{"m"}, Scopes: []string{"route:*"}}),
		Providers: []Provider{p}, Models: []Model{{ID: "m", Targets: []Target{{Provider: p.ID, Model: "amazon.nova-micro-v1:0"}}}}}
}

// A Bedrock credential stays on AWS unless the operator names
// another endpoint explicitly; plain http needs a second, separate opt-in.
func TestBedrockCustomEndpoint(t *testing.T) {
	t.Setenv("AWS_BEARER_TOKEN_BEDROCK", "k")
	sigv4 := func(region string) *ProviderAuth { return &ProviderAuth{Type: "aws_sigv4", Region: region} }
	ok := []Provider{
		{ID: "official", Protocol: "bedrock", BaseURL: "https://bedrock-runtime.us-east-1.amazonaws.com", Auth: sigv4("us-east-1")},
		{ID: "vpce", Protocol: "bedrock", BaseURL: "https://vpce-0abc-1234.bedrock-runtime.us-east-1.vpce.amazonaws.com", CustomEndpoint: true, Auth: sigv4("us-east-1")},
		{ID: "proxy", Protocol: "bedrock", BaseURL: "https://llm-proxy.corp.example:8443/bedrock", CustomEndpoint: true, Auth: sigv4("eu-west-1")},
		{ID: "key", Protocol: "bedrock", BaseURL: "https://llm-proxy.corp.example", CustomEndpoint: true, APIKeyEnv: "AWS_BEARER_TOKEN_BEDROCK"},
		{ID: "mock", Protocol: "bedrock", BaseURL: "http://127.0.0.1:9000", CustomEndpoint: true, AllowInsecureHTTP: true, Auth: sigv4("us-east-1")},
	}
	for _, p := range ok {
		if err := bedrockConfig(p).Validate(); err != nil {
			t.Errorf("%s rejected: %v", p.ID, err)
		}
	}
	bad := map[string]Provider{
		// The historical rule: another host without the flag.
		"custom host without flag": {ID: "b", Protocol: "bedrock", BaseURL: "https://llm-proxy.corp.example", Auth: sigv4("us-east-1")},
		"api key without flag":     {ID: "b", Protocol: "bedrock", BaseURL: "https://llm-proxy.corp.example", APIKeyEnv: "AWS_BEARER_TOKEN_BEDROCK"},
		// https is required; the http opt-in is separate and explicit.
		"http without opt-in":            {ID: "b", Protocol: "bedrock", BaseURL: "http://127.0.0.1:9000", CustomEndpoint: true, Auth: sigv4("us-east-1")},
		"http opt-in without custom":     {ID: "b", Protocol: "bedrock", BaseURL: "http://127.0.0.1:9000", AllowInsecureHTTP: true, Auth: sigv4("us-east-1")},
		"http to a remote host":          {ID: "b", Protocol: "bedrock", BaseURL: "http://llm-proxy.corp.example", CustomEndpoint: true, AllowInsecureHTTP: true, Auth: sigv4("us-east-1")},
		"http opt-in on official host":   {ID: "b", Protocol: "bedrock", BaseURL: "https://bedrock-runtime.us-east-1.amazonaws.com", AllowInsecureHTTP: true, Auth: sigv4("us-east-1")},
		"no signing region":              {ID: "b", Protocol: "bedrock", BaseURL: "https://llm-proxy.corp.example", CustomEndpoint: true, Auth: sigv4("")},
		"bad signing region":             {ID: "b", Protocol: "bedrock", BaseURL: "https://llm-proxy.corp.example", CustomEndpoint: true, Auth: sigv4("mars-1")},
		"query smuggles a destination":   {ID: "b", Protocol: "bedrock", BaseURL: "https://llm-proxy.corp.example/?next=https://evil.example", CustomEndpoint: true, Auth: sigv4("us-east-1")},
		"fragment":                       {ID: "b", Protocol: "bedrock", BaseURL: "https://llm-proxy.corp.example/#x", CustomEndpoint: true, Auth: sigv4("us-east-1")},
		"user info":                      {ID: "b", Protocol: "bedrock", BaseURL: "https://user:pw@llm-proxy.corp.example", CustomEndpoint: true, Auth: sigv4("us-east-1")},
		"path traversal":                 {ID: "b", Protocol: "bedrock", BaseURL: "https://llm-proxy.corp.example/a/../b", CustomEndpoint: true, Auth: sigv4("us-east-1")},
		"other scheme":                   {ID: "b", Protocol: "bedrock", BaseURL: "ftp://llm-proxy.corp.example", CustomEndpoint: true, Auth: sigv4("us-east-1")},
		"no credential type":             {ID: "b", Protocol: "bedrock", BaseURL: "https://llm-proxy.corp.example", CustomEndpoint: true, Auth: &ProviderAuth{Type: "none"}},
		"flag on another protocol":       {ID: "b", Protocol: "openai", BaseURL: "https://api.openai.com/v1", CustomEndpoint: true, APIKeyEnv: "AWS_BEARER_TOKEN_BEDROCK"},
		"http flag on another protocol":  {ID: "b", Protocol: "openai", BaseURL: "http://127.0.0.1:9000/v1", AllowInsecureHTTP: true, APIKeyEnv: "AWS_BEARER_TOKEN_BEDROCK"},
		"sagemaker keeps its host check": {ID: "b", Protocol: "sagemaker", BaseURL: "https://llm-proxy.corp.example", CustomEndpoint: true, Auth: sigv4("us-east-1")},
	}
	for name, p := range bad {
		c := bedrockConfig(p)
		if p.Protocol == "sagemaker" || p.Protocol == "openai" {
			c.Models[0].Capabilities = []string{"chat"}
		}
		if err := c.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// The OpenAI wire API of a target: only on the openai protocol,
// only two values, only on text-generation aliases.
func TestTargetAPI(t *testing.T) {
	t.Setenv("K", "k")
	base := func(api string, caps ...string) *Config {
		return &Config{Version: 1, Features: map[string]bool{}, Keys: fixtureKeys(Key{ID: "k", Principal: "p", Kind: "service_account", SHA256: strings.Repeat("a", 64), AllowedModels: []string{"m"}, Scopes: []string{"route:*"}}),
			Providers: []Provider{{ID: "o", Protocol: "openai", BaseURL: "https://api.openai.com/v1", APIKeyEnv: "K"}, {ID: "an", Protocol: "anthropic", BaseURL: "https://api.anthropic.com/v1", APIKeyEnv: "K"}},
			Models:    []Model{{ID: "m", Capabilities: caps, Targets: []Target{{Provider: "o", Model: "gpt-5", API: api}}}}}
	}
	for _, c := range []*Config{base(""), base("responses"), base("chat_completions"), base("responses", "chat"), base("chat_completions", "responses"), base("responses", "messages"), base("", "generate_content"), base("responses", "chat", "messages", "responses"), base("auto"), base("auto", "chat"), base("auto", "responses"), base("auto", "chat", "messages", "responses", "generate_content")} {
		if err := c.Validate(); err != nil {
			t.Errorf("%+v rejected: %v", c.Models[0], err)
		}
	}
	bad := []*Config{base("realtime"), base("Auto"), base("responses", "embeddings"), base("responses", "chat", "embeddings"), base("auto", "embeddings")}
	for _, api := range []string{"responses", "auto"} {
		onAnthropic := base(api, "messages")
		onAnthropic.Models[0].Targets[0].Provider = "an"
		bad = append(bad, onAnthropic)
	}
	for _, c := range bad {
		if err := c.Validate(); err == nil {
			t.Errorf("%+v accepted", c.Models[0])
		}
	}
	if got := (Target{}).EffectiveAPI("responses"); got != "responses" {
		t.Fatal(got)
	}
	if got := (Target{}).EffectiveAPI("messages"); got != "chat_completions" {
		t.Fatal(got)
	}
	if got := (Target{API: "chat_completions"}).EffectiveAPI("responses"); got != "chat_completions" {
		t.Fatal(got)
	}
	// auto is decided per request; only a native Responses request
	// keeps the Responses API without a decision.
	if got := (Target{API: "auto"}).EffectiveAPI("chat"); got != TargetAPIAuto {
		t.Fatal(got)
	}
	if !(Target{API: "auto"}).NativeResponses() || !(Target{}).NativeResponses() || (Target{API: "chat_completions"}).NativeResponses() {
		t.Fatal("NativeResponses")
	}
}

// Every translatable protocol serves the three ingress routes,
// one capability per alias where the protocol always required that, and
// the GenerateContent alias must be a safe path segment on every protocol.
func TestTranslatedIngressCapabilities(t *testing.T) {
	t.Setenv("K", "k")
	providers := map[string]Provider{
		"openai":    {ID: "p", Protocol: "openai", BaseURL: "https://api.openai.com/v1", APIKeyEnv: "K"},
		"anthropic": {ID: "p", Protocol: "anthropic", BaseURL: "https://api.anthropic.com/v1", APIKeyEnv: "K"},
		"gemini":    {ID: "p", Protocol: "gemini", BaseURL: "https://generativelanguage.googleapis.com", APIKeyEnv: "K"},
		"cohere":    {ID: "p", Protocol: "cohere", BaseURL: "https://api.cohere.com/v2", APIKeyEnv: "K"},
		"bedrock":   {ID: "p", Protocol: "bedrock", BaseURL: "https://bedrock-runtime.us-east-1.amazonaws.com", APIKeyEnv: "K"},
	}
	for name, p := range providers {
		for _, capability := range []string{"messages", "responses", "generate_content"} {
			c := &Config{Version: 1, Features: map[string]bool{}, Keys: fixtureKeys(Key{ID: "k", Principal: "p", Kind: "service_account", SHA256: strings.Repeat("a", 64), AllowedModels: []string{"m"}, Scopes: []string{"route:*"}}),
				Providers: []Provider{p}, Models: []Model{{ID: "m", Capabilities: []string{capability}, Targets: []Target{{Provider: "p", Model: "model-1"}}}}}
			if err := c.Validate(); err != nil {
				t.Errorf("%s %s rejected: %v", name, capability, err)
			}
			c.Models[0].ID, c.Keys[0].AllowedModels = "bad/alias", []string{"bad/alias"}
			if err := c.Validate(); capability == "generate_content" && err == nil {
				t.Errorf("%s generate_content accepted an alias with a slash", name)
			}
		}
	}
	// SageMaker and OCI stay chat only: their encoders were not proven
	// against the ingress routes.
	t.Setenv("OCI", "x")
	sm := &Config{Version: 1, Features: map[string]bool{}, Keys: fixtureKeys(Key{ID: "k", Principal: "p", Kind: "service_account", SHA256: strings.Repeat("a", 64), AllowedModels: []string{"m"}, Scopes: []string{"route:*"}}),
		Providers: []Provider{{ID: "p", Protocol: "sagemaker", BaseURL: "https://runtime.sagemaker.us-east-1.amazonaws.com", Auth: &ProviderAuth{Type: "aws_sigv4", Region: "us-east-1"}}},
		Models:    []Model{{ID: "m", Capabilities: []string{"messages"}, Targets: []Target{{Provider: "p", Model: "endpoint-1"}}}}}
	if err := sm.Validate(); err == nil {
		t.Error("sagemaker messages accepted")
	}
}
