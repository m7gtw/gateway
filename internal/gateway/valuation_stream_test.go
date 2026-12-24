package gateway

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestValuationStreamsCheckEveryEventLikeAnAnswer(t *testing.T) {
	chunk := func(model, choices, usage string) string {
		return sseEvent("", `{"id":"c1","object":"chat.completion.chunk","model":"`+model+`","choices":`+choices+`,"usage":`+usage+`}`)
	}
	stream := func(model, usage string) string {
		return chunk(model, `[{"index":0,"delta":{"role":"assistant","content":null,"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"weather","arguments":""}}]},"finish_reason":null}]`, "null") +
			chunk(model, `[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{}"}}]},"finish_reason":null}]`, "null") +
			chunk(model, `[{"index":0,"delta":{},"finish_reason":"tool_calls"}]`, "null") +
			chunk(model, "[]", usage) + sseEvent("", "[DONE]")
	}
	plain := `{"prompt_tokens":40,"completion_tokens":12,"total_tokens":52,"prompt_tokens_details":{"cached_tokens":0}}`
	for name, tc := range map[string]struct {
		stream, reason string
		readRequired   bool
	}{
		"tool call stream":      {stream("m", plain), "", false},
		"published cache price": {stream("m", plain), "", true},
		"cache read":            {stream("m", `{"prompt_tokens":40,"completion_tokens":12,"total_tokens":52,"prompt_tokens_details":{"cached_tokens":32}}`), "", false},
		"audio input detail":    {stream("m", `{"prompt_tokens":40,"completion_tokens":12,"total_tokens":52,"prompt_tokens_details":{"audio_tokens":3}}`), "specialized_usage_unresolved", false},
		"no cache counter":      {stream("m", `{"prompt_tokens":40,"completion_tokens":12,"total_tokens":52}`), "cache_usage_unreported", true},
		"other model":           {stream("snapshot", plain), "response_model_mismatch", false},
		"priority tier":         {strings.Replace(stream("m", plain), `"object":"chat.completion.chunk"`, `"object":"chat.completion.chunk","service_tier":"priority"`, -1), "", false},
		"two tiers":             {strings.Replace(strings.Replace(stream("m", plain), `"object":"chat.completion.chunk"`, `"object":"chat.completion.chunk","service_tier":"priority"`, 1), `"object":"chat.completion.chunk","model"`, `"object":"chat.completion.chunk","service_tier":"default","model"`, -1), "service_tier_conflict", false},
		"tier not a name":       {strings.Replace(stream("m", plain), `"object":"chat.completion.chunk"`, `"object":"chat.completion.chunk","service_tier":{"x":1}`, 1), "billing_tier_unresolved", false},
		"audio output":          {strings.Replace(stream("m", plain), `"content":null,`, `"content":null,"audio":{"id":"a"},`, 1), "non_text_or_stateful_profile", false},
	} {
		v := &valuationAttempt{rate: &store.RateSnapshot{ModelID: "m", Unit: "per_million_text_tokens", CacheReadCounterRequired: tc.readRequired}}
		result := copyStreamWithUsage(context.Background(), httptest.NewRecorder(), strings.NewReader(tc.stream), "chat", v)
		if v.reason != tc.reason {
			t.Errorf("%s: reason %q, want %q", name, v.reason, tc.reason)
		}
		if tc.reason == "" && (result.Status != "reported" || result.InputTokens == nil || result.OutputTokens == nil || *result.InputTokens != 40 || *result.OutputTokens != 12) {
			t.Errorf("%s: %+v", name, result)
		}
		// The measurement splits the cache read out of the prompt; the
		// rate's cache price, or its absence, decides at evaluation.
		if name == "cache read" && (v.tokens == nil || *v.tokens != config.QuotaTokens{Input: 40, Output: 12, CacheRead: 32}) {
			t.Errorf("cache read split: %+v", v.tokens)
		}
		// Every chunk names the tier; it travels with the measurement.
		if name == "priority tier" && (v.tokens == nil || v.tokens.ServiceTier != "priority" || result.ServiceTier != "priority") {
			t.Errorf("priority tier measurement: %+v %+v", v.tokens, result)
		}
	}
	// A Gemini stream whose last usage came before its finishing chunk
	// reports a running count, so it reports nothing (V-002).
	early := sseEvent("", `{"modelVersion":"m","candidates":[{"content":{"role":"model","parts":[{"text":"Hel"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11}}`)
	last := sseEvent("", `{"modelVersion":"m","candidates":[{"content":{"role":"model","parts":[{"text":"lo"}]},"finishReason":"STOP"}]}`)
	if result := copyStreamWithUsage(context.Background(), httptest.NewRecorder(), strings.NewReader(early+last), "generate_content", nil); result.Status == "reported" {
		t.Fatalf("gemini running count reported: %+v", result)
	}
	final := sseEvent("", `{"modelVersion":"m","candidates":[{"content":{"role":"model","parts":[{"text":"lo"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12}}`)
	if result := copyStreamWithUsage(context.Background(), httptest.NewRecorder(), strings.NewReader(early+final), "generate_content", nil); result.Status != "reported" || result.OutputTokens == nil || *result.OutputTokens != 2 {
		t.Fatalf("gemini final usage: %+v", result)
	}
	// A cut stream reports no counters. The valuation uses the text
	// available on the request path and states its basis.
	v := &valuationAttempt{model: "m", inputPayload: []byte(`{"messages":[{"content":"hello"}]}`),
		rate: &store.RateSnapshot{ModelID: "m", Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "2"}}
	cut := stream("m", plain)
	result := copyStreamWithUsage(context.Background(), httptest.NewRecorder(), strings.NewReader(cut[:len(cut)/2]), "chat", v)
	if result.Status == "reported" || result.InputTokens != nil {
		t.Fatalf("cut stream reported counters: %+v", result)
	}
	if got := v.evaluate(store.UsageEvent{Status: 200}, v.rate, v.reason); got.State != "estimated" || got.AmountUSD == nil || len(got.Basis) == 0 {
		t.Fatalf("cut stream valuation: %+v", got)
	}
}
