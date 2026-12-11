package gateway

import (
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestQuotaNativeAgentProfiles(t *testing.T) {
	s := fixture(t, "https://api.openai.com/v1")
	c, m := s.base, &s.base.Models[0]
	c.Features["quota_native_protocols"] = true
	responses := `{"model":"public","max_output_tokens":64,"instructions":"Be brief.","store":false,"include":["reasoning.encrypted_content"],"reasoning":{"effort":"low","summary":"auto"},
		"text":{"format":{"type":"json_schema","name":"answer","schema":{"type":"object"},"strict":true}},
		"tools":[{"type":"function","name":"weather","parameters":{"type":"object"},"strict":true}],"tool_choice":"auto","parallel_tool_calls":false,
		"input":[{"role":"user","content":[{"type":"input_text","text":"Weather?"}]},{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"gAAA"},
		{"type":"function_call","call_id":"c1","name":"weather","arguments":"{}"},{"type":"function_call_output","call_id":"c1","output":"Sunny"}]}`
	messages := `{"model":"public","max_tokens":64,"system":[{"type":"text","text":"Be brief.","cache_control":{"type":"ephemeral"}}],
		"tools":[{"name":"weather","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral","ttl":"5m"}}],"tool_choice":{"type":"auto","disable_parallel_tool_use":true},
		"messages":[{"role":"user","content":"Weather?"},{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"weather","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"Sunny"}]}]}`
	gemini := `{"systemInstruction":{"parts":[{"text":"Be brief."}]},"tools":[{"functionDeclarations":[{"name":"weather","parameters":{"type":"OBJECT"}}]}],
		"toolConfig":{"functionCallingConfig":{"mode":"AUTO"}},"generationConfig":{"maxOutputTokens":64,"responseMimeType":"application/json","responseSchema":{"type":"OBJECT"}},
		"contents":[{"role":"user","parts":[{"text":"Weather?"}]},{"role":"model","parts":[{"functionCall":{"name":"weather","args":{}},"thoughtSignature":"c2ln"}]},
		{"role":"user","parts":[{"functionResponse":{"name":"weather","response":{"sky":"Sunny"}}}]}]}`
	cases := []struct {
		capability, protocol, body string
		edits                      map[string][2]string
	}{
		{"responses", "openai", responses, map[string][2]string{
			"stored turn":       {`"store":false`, `"previous_response_id":"resp_1"`},
			"conversation":      {`"store":false`, `"conversation":"conv_1"`},
			"background":        {`"store":false`, `"background":true`},
			"hosted tool":       {`[{"type":"function","name":"weather"`, `[{"type":"web_search"},{"type":"function","name":"weather"`},
			"stored item":       {`{"type":"function_call_output","call_id":"c1","output":"Sunny"}`, `{"type":"item_reference","id":"msg_1"}`},
			"stored image":      {`{"type":"input_text","text":"Weather?"}`, `{"type":"input_image","file_id":"file_1"}`},
			"file input":        {`{"type":"input_text","text":"Weather?"}`, `{"type":"input_file","file_id":"file_1"}`},
			"auto truncation":   {`"store":false`, `"truncation":"auto"`},
			"logprobs":          {`"include":["reasoning.encrypted_content"]`, `"include":["message.output_text.logprobs"]`},
			"no output limit":   {`"max_output_tokens":64,`, ``},
			"template prompt":   {`"store":false`, `"prompt":{"id":"pmpt_1"}`},
			"tier not a name":   {`"store":false`, `"service_tier":{"tier":"priority"}`},
			"unknown reasoning": {`"effort":"low"`, `"effort":"extreme"`},
		}},
		{"messages", "anthropic", messages, map[string][2]string{
			"day cache":       {`"ttl":"5m"`, `"ttl":"24h"`},
			"server tool":     {`[{"name":"weather"`, `[{"type":"web_search_20250305","name":"web_search"},{"name":"weather"`},
			"document":        {`{"type":"tool_result","tool_use_id":"t1","content":"Sunny"}`, `{"type":"document","source":{"type":"url","url":"https://example.invalid/x.pdf"}}`},
			"assistant image": {`{"type":"tool_use","id":"t1","name":"weather","input":{}}`, `{"type":"image","source":{"type":"url","url":"https://example.invalid/x.png"}}`},
			"user tool call":  {`{"role":"user","content":"Weather?"}`, `{"role":"user","content":[{"type":"tool_use","id":"t0","name":"weather","input":{}}]}`},
			// A known thinking setting is admitted: it is inside max_tokens
			// (TestMessagesThinkingBudgetMatchesValuation).
			"thinking": {`"max_tokens":64,`, `"max_tokens":64,"thinking":{"type":"enabled","budget_tokens":32,"interleaved":true},`},
		}},
		{"generate_content", "gemini", gemini, map[string][2]string{
			"grounding":        {`[{"functionDeclarations"`, `[{"googleSearch":{}},{"functionDeclarations"`},
			"code execution":   {`[{"functionDeclarations"`, `[{"codeExecution":{}},{"functionDeclarations"`},
			"inline audio":     {`{"text":"Weather?"}`, `{"inlineData":{"mimeType":"audio/wav","data":"AAAA"}}`},
			"thinking unknown": {`"maxOutputTokens":64,`, `"maxOutputTokens":64,"thinkingConfig":{"thinkingBudget":1024,"thinkingMode":"deep"},`},
			"answer in a call": {`{"functionResponse":{"name":"weather","response":{"sky":"Sunny"}}}`, `{"functionResponse":{"name":"weather","response":{}},"text":"x"}`},
		}},
	}
	for _, tc := range cases {
		c.Providers[0].Protocol = tc.protocol
		if a, reason := quotaProfile(c, m, tc.capability, []byte(tc.body)); reason != "" || a.OutputTokens != 64 {
			t.Fatalf("%s agent request refused: %q", tc.capability, reason)
		}
		for name, edit := range tc.edits {
			changed := strings.Replace(tc.body, edit[0], edit[1], 1)
			if changed == tc.body {
				t.Fatalf("%s %s: case does not change the request", tc.capability, name)
			}
			if _, reason := quotaProfile(c, m, tc.capability, []byte(changed)); reason == "" {
				t.Errorf("%s %s accepted", tc.capability, name)
			}
		}
	}
	// The native Responses profile needs a Responses target.
	c.Providers[0].Protocol = "anthropic"
	if _, reason := quotaProfile(c, m, "responses", []byte(responses)); reason != "unsupported_provider" {
		t.Fatalf("responses on anthropic: %q", reason)
	}
}

func TestQuotaRatesApproveEveryMeteredChatProtocol(t *testing.T) {
	text := config.QuotaRate{Model: "m", InputUSDPerMillion: "1", OutputUSDPerMillion: "1", CacheReadUSDPerMillion: "0.1"}
	for protocol, ok := range map[string]bool{"openai": true, "anthropic": true, "gemini": true, "bedrock": true, "cohere": true, "sagemaker": false, "oci": false} {
		if got := quotaRateProviderProfile(config.Provider{Protocol: protocol}, text); got != ok {
			t.Errorf("%s text rate approvable=%v", protocol, got)
		}
	}
	image := config.QuotaRate{Model: "m", Unit: "image", Variant: "1024x1024_standard", UnitUSD: "0.04"}
	for _, protocol := range []string{"bedrock", "cohere", "anthropic"} {
		if quotaRateProviderProfile(config.Provider{Protocol: protocol}, image) {
			t.Errorf("%s physical rate approvable", protocol)
		}
	}
	// Cohere v2 rerank search units, on the native connection only.
	rerank := config.QuotaRate{Model: "rerank-v3.5", Unit: "rerank_search", Variant: "cohere_v2", UnitUSD: "0.002"}
	for protocol, ok := range map[string]bool{"cohere": true, "openai": true, "bedrock": false, "anthropic": false} {
		if got := quotaRateProviderProfile(config.Provider{Protocol: protocol}, rerank); got != ok {
			t.Errorf("%s rerank rate approvable=%v", protocol, got)
		}
	}
	// Fine-tuning jobs and containers exist on the OpenAI APIs only; agent
	// and tool calls are approved against their agent or server, never a
	// provider.
	for _, rate := range []config.QuotaRate{
		{Model: "gpt-4o-mini", Unit: config.QuotaUnitFineTuningJob, Variant: "supervised", UnitUSD: "5"},
		{Model: "container", Unit: config.QuotaUnitContainer, Variant: "1g", UnitUSD: "0.03"},
		{Model: "agent", Unit: config.QuotaUnitAgentCall, Variant: "a2a", UnitUSD: "0.01"},
		{Model: "lookup", Unit: config.QuotaUnitToolCall, Variant: "mcp", UnitUSD: "0.01"},
	} {
		provider := rate.Unit == config.QuotaUnitFineTuningJob || rate.Unit == config.QuotaUnitContainer
		for protocol, ok := range map[string]bool{"openai": provider, "anthropic": false, "gemini": false, "cohere": false} {
			if got := quotaRateProviderProfile(config.Provider{Protocol: protocol}, rate); got != ok {
				t.Errorf("%s %s rate approvable=%v", protocol, rate.Unit, got)
			}
		}
	}
}
