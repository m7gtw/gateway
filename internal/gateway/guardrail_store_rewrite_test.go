package gateway

import (
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// A chat alias served by a Responses-API target sends store false
// whenever an enforcing output guardrail may rewrite or hold the answer, so
// the raw resp_ ID the chat answer carries names nothing stored and the
// original cannot be read or continued. The client's store goes through
// when no such guardrail applies.
func TestChatOverResponsesTargetIsUnstoredUnderOutputGuardrails(t *testing.T) {
	up := &capturedUpstream{}
	answer := `{"id":"resp_1","object":"response","status":"completed","store":false,"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"mail ana@example.com"}]}],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}`
	s, _ := policyFixture(t, up.server(t, 200, answer).URL)
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Models[0].Targets[0].API = config.TargetAPIResponses
	mask := config.Guardrail{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	stored := `{"model":"public","messages":[{"role":"user","content":"hi"}],"store":true}`

	// No output guardrail: the client's choice reaches the provider.
	if got := chatRequest(s, stored); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	expectField(t, up.last(t), "store", "true")

	// A local mask, a provider guardrail and a monitor-only alias.
	service, _ := redactionService(t)
	generic := config.Guardrail{ID: "tickets", Name: "Tickets", Mode: "block", Stages: []string{"output"}, Provider: &config.GuardrailProvider{Type: "generic_api", Endpoint: service.URL, ApplyRedactions: true}}
	monitor := config.Guardrail{ID: "watch", Name: "Watch", Mode: "monitor", MonitorAction: "mask", Detectors: []string{"email"}, Stages: []string{"output"}}
	for name, tc := range map[string]struct {
		rails []config.Guardrail
		want  string
	}{
		"local mask":        {[]config.Guardrail{mask}, "false"},
		"generic redaction": {[]config.Guardrail{generic}, "false"},
		"monitor only":      {[]config.Guardrail{monitor}, "true"},
	} {
		c.Guardrails = tc.rails
		got := chatRequest(s, stored)
		if got.Code != 200 {
			t.Fatal(name, got.Code, got.Body.String())
		}
		expectField(t, up.last(t), "store", tc.want)
		if name == "local mask" && (strings.Contains(got.Body.String(), "ana@example.com") || !strings.Contains(got.Body.String(), "[REDACTED:email]")) {
			t.Fatal(name, got.Body.String())
		}
	}
	// A stream and a request policy that sets store true are forced too:
	// the guardrail decides after the policy.
	c.Guardrails = []config.Guardrail{mask}
	c.Models[0].Targets[0].RequestOverrides = map[string]any{"store": true}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	before := up.count()
	if got := chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 || up.count() != before+1 {
		t.Fatal("policy store true", got.Code, got.Body.String())
	}
	expectField(t, up.last(t), "store", "false")
	chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	if up.count() != before+2 {
		t.Fatal("stream not sent")
	}
	expectField(t, up.last(t), "stream", "true")
	expectField(t, up.last(t), "store", "false")
	// The request policy's store goes through without output guardrails.
	c.Guardrails = nil
	chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	expectField(t, up.last(t), "store", "true")
}

// An openai Chat Completions target keeps no stored completion of an answer
// the output guardrails may rewrite either: a store true is forced to false,
// an absent store stays absent.
func TestChatCompletionsTargetIsUnstoredUnderOutputGuardrails(t *testing.T) {
	up := &capturedUpstream{}
	s, _ := policyFixture(t, up.server(t, 200, chatAnswer).URL)
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}],"store":true}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	expectField(t, up.last(t), "store", "false")
	chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if _, present := up.last(t)["store"]; present {
		t.Fatal("store added", up.last(t))
	}
	c.Guardrails = nil
	chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}],"store":true}`)
	expectField(t, up.last(t), "store", "true")
}

// The stored-stream rule reads the body each attempt sends, after the
// target's request policy: a policy store true refuses a guarded stream the
// client sent with store false, and a policy store false lets through one
// the client sent without it.
func TestStoredStreamRuleReadsThePolicyAppliedBody(t *testing.T) {
	up := &capturedUpstream{}
	s, _ := policyFixture(t, up.server(t, 200, `{}`).URL)
	c := s.config.Load()
	for _, f := range []string{"openai_responses", "guardrails", "guardrail_streaming", "stream_usage"} {
		c.Features[f] = true
	}
	c.Models[0].Capabilities = []string{"responses"}
	c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}}}
	c.Models[0].Targets[0].RequestOverrides = map[string]any{"store": true}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got := policyJSONCall(s, "/v1/responses", `{"model":"public","input":"hi","stream":true,"store":false}`)
	if got.Code != 400 || !strings.Contains(got.Body.String(), "guardrail_output_unsupported") || up.count() != 0 {
		t.Fatalf("policy store true: %d %s, %d calls", got.Code, got.Body, up.count())
	}
	c.Models[0].Targets[0].RequestOverrides = map[string]any{"store": false}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	policyJSONCall(s, "/v1/responses", `{"model":"public","input":"hi","stream":true}`)
	if up.count() != 1 {
		t.Fatal("policy store false was refused")
	}
	expectField(t, up.last(t), "store", "false")
	// Every target is checked before dispatch, whatever order they are tried
	// in: a second target whose policy stores refuses the stream before the
	// first is called, so a fallback never meets it after a paid send.
	second := &capturedUpstream{}
	s2, _ := policyFixture(t, up.server(t, 503, `{}`).URL, second.server(t, 200, `{}`).URL)
	c2 := s2.config.Load()
	for _, f := range []string{"openai_responses", "guardrails", "guardrail_streaming", "stream_usage"} {
		c2.Features[f] = true
	}
	c2.Models[0].Capabilities = []string{"responses"}
	c2.Guardrails = c.Guardrails
	c2.Models[0].Targets[1].RequestOverrides = map[string]any{"store": true}
	if err := c2.Validate(); err != nil {
		t.Fatal(err)
	}
	calls := up.count()
	if got := policyJSONCall(s2, "/v1/responses", `{"model":"public","input":"hi","stream":true,"store":false}`); got.Code != 400 || up.count() != calls || second.count() != 0 {
		t.Fatalf("second target stores: %d %s, %d/%d calls", got.Code, got.Body, up.count()-calls, second.count())
	}
	// Without a policy the client's body decides, as before.
	c.Models[0].Targets[0].RequestOverrides = nil
	if got := policyJSONCall(s, "/v1/responses", `{"model":"public","input":"hi","stream":true}`); got.Code != 400 || up.count() != 1 {
		t.Fatalf("client without store false: %d %d", got.Code, up.count())
	}
	if got := policyJSONCall(s, "/v1/responses", `{"model":"public","input":"hi","stream":true,"store":null}`); got.Code != 400 || up.count() != 1 {
		t.Fatalf("client store null: %d %d", got.Code, up.count())
	}
}
