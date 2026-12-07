package config

import (
	"go.yaml.in/yaml/v3"
	"math"
	"testing"
	"time"
)

func TestPresidioProviderValidation(t *testing.T) {
	ok := GuardrailProvider{Type: "presidio", Endpoint: "http://presidio-analyzer:3000", Entities: []string{"PERSON", "CREDIT_CARD"}}
	if err := ok.validate("p"); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]GuardrailProvider{
		"no entities":         {Type: "presidio", Endpoint: "http://a:3000"},
		"lower-case entity":   {Type: "presidio", Endpoint: "http://a:3000", Entities: []string{"person"}},
		"score above 1":       {Type: "presidio", Endpoint: "http://a:3000", Entities: []string{"PERSON"}, ScoreThreshold: 2},
		"azure field":         {Type: "presidio", Endpoint: "http://a:3000", Entities: []string{"PERSON"}, PromptShields: true},
		"bad language":        {Type: "presidio", Endpoint: "http://a:3000", Entities: []string{"PERSON"}, Language: "eng"},
		"endpoint with query": {Type: "presidio", Endpoint: "http://a:3000/?x=1", Entities: []string{"PERSON"}},
		"presidio on azure":   {Type: "azure_content_safety", Endpoint: "https://x.cognitiveservices.azure.com", Categories: []string{"Hate"}, Entities: []string{"PERSON"}},
	} {
		if err := p.validate("p"); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

func TestModerationGuardrailConfigValidation(t *testing.T) {
	base := func(p GuardrailProvider) error {
		c := &Config{Version: 1, Features: map[string]bool{"guardrails": true}, Models: []Model{
			{ID: "chat", Targets: []Target{{Provider: "p", Model: "m"}}},
			{ID: "mod", Capabilities: []string{"moderations"}, Targets: []Target{{Provider: "p", Model: "omni"}}},
		}, Guardrails: []Guardrail{{ID: "m", Name: "M", Mode: "block", Provider: &p}}}
		return c.validateGuardrails(map[string]bool{"chat": true, "mod": true})
	}
	for name, p := range map[string]GuardrailProvider{
		"no model":       {Type: "moderation"},
		"chat model":     {Type: "moderation", Model: "chat"},
		"unknown model":  {Type: "moderation", Model: "nope"},
		"endpoint":       {Type: "moderation", Model: "mod", Endpoint: "https://x"},
		"bad category":   {Type: "moderation", Model: "mod", Categories: []string{"Violence"}},
		"bad threshold":  {Type: "moderation", Model: "mod", ScoreThreshold: 2},
		"presidio+model": {Type: "presidio", Endpoint: "http://a", Entities: []string{"PERSON"}, Model: "mod"},
	} {
		if base(p) == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := base(GuardrailProvider{Type: "moderation", Model: "mod", Categories: []string{"violence", "self-harm/intent"}, ScoreThreshold: 0.5}); err != nil {
		t.Fatal(err)
	}
}

func TestBedrockGuardrailConfigValidation(t *testing.T) {
	base := func(p GuardrailProvider) error {
		c := &Config{Version: 1, Features: map[string]bool{"guardrails": true},
			Providers:  []Provider{{ID: "aws", Protocol: "bedrock"}, {ID: "oai", Protocol: "openai"}},
			Guardrails: []Guardrail{{ID: "b", Name: "B", Mode: "block", Provider: &p}}}
		return c.validateGuardrails(map[string]bool{})
	}
	for name, p := range map[string]GuardrailProvider{
		"no id":         {Type: "bedrock_guardrail", Connection: "aws"},
		"bad id":        {Type: "bedrock_guardrail", Connection: "aws", GuardrailID: "../x"},
		"bad version":   {Type: "bedrock_guardrail", Connection: "aws", GuardrailID: "gr1", GuardrailVersion: "latest"},
		"openai conn":   {Type: "bedrock_guardrail", Connection: "oai", GuardrailID: "gr1"},
		"unknown conn":  {Type: "bedrock_guardrail", Connection: "nope", GuardrailID: "gr1"},
		"endpoint":      {Type: "bedrock_guardrail", Connection: "aws", GuardrailID: "gr1", Endpoint: "https://x"},
		"categories":    {Type: "bedrock_guardrail", Connection: "aws", GuardrailID: "gr1", Categories: []string{"violence"}},
		"azure+bedrock": {Type: "azure_content_safety", Endpoint: "https://a.cognitiveservices.azure.com", PromptShields: true, GuardrailID: "gr1"},
	} {
		if base(p) == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := base(GuardrailProvider{Type: "bedrock_guardrail", Connection: "aws", GuardrailID: "abc123def456", GuardrailVersion: "2"}); err != nil {
		t.Fatal(err)
	}
}

func TestGenericGuardrailConfigValidation(t *testing.T) {
	check := func(p GuardrailProvider) error {
		return Guardrail{ID: "g", Name: "G", Mode: "block", Provider: &p}.Validate(map[string]bool{})
	}
	for name, p := range map[string]GuardrailProvider{
		"no endpoint":     {Type: "generic_api"},
		"ftp":             {Type: "generic_api", Endpoint: "ftp://x"},
		"credentials":     {Type: "generic_api", Endpoint: "https://u:p@x"},
		"categories":      {Type: "generic_api", Endpoint: "https://x", Categories: []string{"violence"}},
		"bad param":       {Type: "generic_api", Endpoint: "https://x", Params: map[string]string{"a b": "c"}},
		"params on azure": {Type: "azure_content_safety", Endpoint: "https://a.cognitiveservices.azure.com", PromptShields: true, Params: map[string]string{"a": "b"}},
	} {
		if check(p) == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := check(GuardrailProvider{Type: "generic_api", Endpoint: "http://guard.internal:8080", APIKeyEnv: "GUARD_KEY", Params: map[string]string{"policy": "strict"}}); err != nil {
		t.Fatal(err)
	}
}

// Apply_redactions belongs to generic_api; timeout is a bounded
// duration every provider type takes.
func TestGuardrailRedactionsAndTimeoutValidation(t *testing.T) {
	check := func(p GuardrailProvider) error {
		return Guardrail{ID: "g", Name: "G", Mode: "block", Provider: &p}.Validate(map[string]bool{})
	}
	generic := GuardrailProvider{Type: "generic_api", Endpoint: "http://guard.internal:8080"}
	for name, p := range map[string]GuardrailProvider{
		"redactions on presidio": {Type: "presidio", Endpoint: "http://presidio:3000", Entities: []string{"PERSON"}, ApplyRedactions: true},
		"redactions on lakera":   {Type: "lakera_guard", APIKeyEnv: "K", ApplyRedactions: true},
		"too short":              {Type: "generic_api", Endpoint: generic.Endpoint, Timeout: "99ms"},
		"too long":               {Type: "generic_api", Endpoint: generic.Endpoint, Timeout: "30001ms"},
		"no unit":                {Type: "generic_api", Endpoint: generic.Endpoint, Timeout: "5"},
		"negative":               {Type: "generic_api", Endpoint: generic.Endpoint, Timeout: "-1s"},
		"garbage":                {Type: "generic_api", Endpoint: generic.Endpoint, Timeout: "soon"},
		"timeout on extension":   {Type: "extension", Extension: "ticket-guard", Timeout: "1s"},
		"compound":               {Type: "generic_api", Endpoint: generic.Endpoint, Timeout: "1s500ms"},
		"minutes":                {Type: "generic_api", Endpoint: generic.Endpoint, Timeout: "0.2m"},
	} {
		if check(p) == nil {
			t.Errorf("%s accepted", name)
		}
	}
	for _, timeout := range []string{"", "100ms", "2.5s", "30s"} {
		p := generic
		p.Timeout, p.ApplyRedactions = timeout, true
		if err := check(p); err != nil {
			t.Fatal(timeout, err)
		}
	}
	if err := check(GuardrailProvider{Type: "presidio", Endpoint: "http://presidio:3000", Entities: []string{"PERSON"}, Timeout: "1s"}); err != nil {
		t.Fatal(err)
	}
	for timeout, want := range map[string]time.Duration{"": 5 * time.Second, "250ms": 250 * time.Millisecond, "30s": 30 * time.Second, "1h": 5 * time.Second} {
		if got := (GuardrailProvider{Timeout: timeout}).CheckTimeout(); got != want {
			t.Errorf("%q: %s", timeout, got)
		}
	}
	// A monitor may keep the option for when it is switched to enforcement.
	if err := (Guardrail{ID: "g", Name: "G", Mode: "monitor", Provider: &GuardrailProvider{Type: "generic_api", Endpoint: generic.Endpoint, ApplyRedactions: true}}).Validate(map[string]bool{}); err != nil {
		t.Fatal(err)
	}
}

func TestLakeraGuardConfigValidation(t *testing.T) {
	check := func(p GuardrailProvider) error {
		return Guardrail{ID: "l", Name: "L", Mode: "block", Provider: &p}.Validate(map[string]bool{})
	}
	for name, p := range map[string]GuardrailProvider{
		"no key":           {Type: "lakera_guard"},
		"http endpoint":    {Type: "lakera_guard", APIKeyEnv: "K", Endpoint: "http://lakera.internal"},
		"bad project":      {Type: "lakera_guard", APIKeyEnv: "K", ProjectID: "a b"},
		"categories":       {Type: "lakera_guard", APIKeyEnv: "K", Categories: []string{"x"}},
		"project on azure": {Type: "azure_content_safety", Endpoint: "https://a.cognitiveservices.azure.com", PromptShields: true, ProjectID: "p"},
	} {
		if check(p) == nil {
			t.Errorf("%s accepted", name)
		}
	}
	for _, p := range []GuardrailProvider{{Type: "lakera_guard", APIKeyEnv: "LAKERA_API_KEY"}, {Type: "lakera_guard", APIKeyEnv: "K", Endpoint: "https://lakera.internal", ProjectID: "project-1"}} {
		if err := check(p); err != nil {
			t.Fatal(err)
		}
	}
	if (GuardrailProvider{}).LakeraEndpoint() != "https://api.lakera.ai" {
		t.Fatal("default endpoint")
	}
}

func TestPolicyYAMLProbabilityFiniteAndContextZero(t *testing.T) {
	for _, provider := range []string{"presidio", "moderation"} {
		for _, raw := range []string{".nan", ".inf", "-.inf", "-0.00001", "0", "0.955", "1", "1.00001"} {
			p := GuardrailProvider{Type: provider, Endpoint: "http://presidio:3000", Entities: []string{"PERSON"}}
			if provider == "moderation" {
				p.Endpoint = ""
				p.Entities = nil
				p.Model = "mod"
			}
			var value struct {
				Score float64 `yaml:"score"`
			}
			if yaml.Unmarshal([]byte("score: "+raw), &value) != nil {
				t.Fatal("decode")
			}
			p.ScoreThreshold = value.Score
			ok := raw == "0" || raw == "0.955" || raw == "1"
			if (p.validate("p") == nil) != ok {
				t.Fatal("provider finite boundary", provider, raw)
			}
		}
	}
	for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -0.1, 1.1} {
		if validPolicyProbability(value, 1) {
			t.Fatal("invalid probability")
		}
	}
	for _, raw := range []string{".nan", ".inf", "-.inf", "0", "0.955", "1"} {
		var a AutoRoute
		if err := yaml.Unmarshal([]byte("embedding_model: embed\ndefault: chat\nroutes:\n- name: r\n  target: chat\n  utterances: [hello]\n  threshold: "+raw), &a); err != nil {
			t.Fatal("semantic decode", err)
		}
		c := Config{Models: []Model{{ID: "chat", Targets: []Target{{Provider: "p", Model: "m"}}}, {ID: "embed", Capabilities: []string{"embeddings"}, Targets: []Target{{Provider: "p", Model: "e"}}}, {ID: "auto", AutoRoute: &a}}}
		if (c.validateRoutingModes() == nil) != (raw == "0" || raw == "0.955" || raw == "1") {
			t.Fatal("semantic YAML finite", raw)
		}
		var classifier ComplexityClassifier
		if err := yaml.Unmarshal([]byte("mode: near_boundary\nmodel: chat\nboundary_margin: "+raw), &classifier); err != nil {
			t.Fatal("classifier decode", err)
		}
		err := validateClassifier("auto", &AutoRoute{Classifier: &classifier}, func(s string) bool { return s == "chat" })
		if (err == nil) != (raw == "0") {
			t.Fatal("classifier YAML finite", raw, err)
		}
	}
	for _, timeout := range []int{0, 99, 100, 101, 30000, 30001} {
		a := AutoRoute{Classifier: &ComplexityClassifier{Mode: "model", Model: "chat", TimeoutMS: timeout}}
		if (validateClassifier("auto", &a, func(string) bool { return true }) == nil) != (timeout == 0 || timeout >= 100 && timeout <= 30000) {
			t.Fatal("timeout union", timeout)
		}
	}
	for _, st := range []StallEscalation{{}, {Window: 1}, {RepeatThreshold: 1}, {Window: 2, RepeatThreshold: 0}, {Window: 2, RepeatThreshold: 2}, {Window: 50, RepeatThreshold: 50}} {
		err := validateClassifier("auto", &AutoRoute{StallEscalation: &st}, func(string) bool { return true })
		valid := st.Window == 0 && st.RepeatThreshold == 0 || st.Window == 2 && st.RepeatThreshold == 2 || st.Window == 50 && st.RepeatThreshold == 50
		if (err == nil) != valid {
			t.Fatal("stall union", st, err)
		}
	}
}
