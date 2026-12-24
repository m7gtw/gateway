package gateway

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/store"
)

// geminiUnresolvedUsage exercises invalid counter and tier evidence.
// The stream must preserve the refusal of that evidence and derive any
// estimated cost from observed text.
var geminiUnresolvedUsage = map[string]string{
	"inconsistent total":      `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":99}`,
	"details exceed count":    `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":11}]}`,
	"text detail mismatch":    `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"promptTokensDetails":[{"modality":"TEXT","tokenCount":9}]}`,
	"contradictory duplicate": `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"candidatesTokensDetails":[{"modality":"TEXT","tokenCount":1},{"modality":"TEXT","tokenCount":2}]}`,
	"tier conflict":           `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"serviceTier":"flex","trafficType":"ON_DEMAND_PRIORITY"}`,
	"unknown traffic":         `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"trafficType":"TRAFFIC_TYPE_UNSPECIFIED"}`,
}

func geminiUnresolvedChunk(text, finish, usage string) string {
	f := ""
	if finish != "" {
		f = `,"finishReason":"` + finish + `"`
	}
	return sseEvent("", `{"candidates":[{"content":{"parts":[{"text":"`+text+`"}],"role":"model"},"index":0`+f+`}],"usageMetadata":`+usage+`,"modelVersion":"m"}`)
}

// The usage parser's refusal used to be cleared by the walk over the
// same event, so the stream ended with no reason and, after an earlier
// valid running count, valued that stale count.
func TestGeminiStreamUnresolvedUsageIsEstimated(t *testing.T) {
	running := `{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11}`
	for name, usage := range geminiUnresolvedUsage {
		for _, earlier := range []bool{false, true} {
			stream := geminiUnresolvedChunk("lo", "STOP", usage)
			if earlier {
				stream = geminiUnresolvedChunk("Hel", "", running) + stream
			}
			v := &valuationAttempt{model: "m", inputPayload: []byte(`{"input":"hello"}`), rate: &store.RateSnapshot{ModelID: "m", Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "2"}}
			result := copyStreamWithUsage(context.Background(), httptest.NewRecorder(), strings.NewReader(stream), "generate_content", v)
			if result.Status != "reported" {
				t.Fatalf("%s (earlier count %t): status %q", name, earlier, result.Status)
			}
			if v.reason != "specialized_usage_unresolved" || v.tokens != nil {
				t.Errorf("%s (earlier count %t): reason %q tokens %+v", name, earlier, v.reason, v.tokens)
			}
			valued := v.evaluate(store.UsageEvent{Status: 200, InputTokens: result.InputTokens, OutputTokens: result.OutputTokens}, v.rate, v.reason)
			if valued.State != "estimated" || valued.AmountUSD == nil || len(valued.Basis) == 0 {
				t.Errorf("%s (earlier count %t): valued %+v", name, earlier, valued)
			}
		}
	}
	// The same streams with standard final usage are still valued, from
	// the final count.
	final := `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12}`
	for _, earlier := range []bool{false, true} {
		stream := geminiUnresolvedChunk("lo", "STOP", final)
		if earlier {
			stream = geminiUnresolvedChunk("Hel", "", running) + stream
		}
		v := &valuationAttempt{rate: &store.RateSnapshot{ModelID: "m", Unit: "per_million_text_tokens"}}
		copyStreamWithUsage(context.Background(), httptest.NewRecorder(), strings.NewReader(stream), "generate_content", v)
		if v.reason != "" || v.tokens == nil || v.tokens.Input != 10 || v.tokens.Output != 2 {
			t.Errorf("standard usage (earlier count %t): reason %q tokens %+v", earlier, v.reason, v.tokens)
		}
	}
	// A more specific reason the walk finds in the same event is kept.
	v := &valuationAttempt{rate: &store.RateSnapshot{ModelID: "m", Unit: "per_million_text_tokens"}}
	stream := sseEvent("", `{"candidates":[{"content":{"parts":[{"fileData":{"mimeType":"image/png","fileUri":"gs://b/o"}}],"role":"model"},"index":0,"finishReason":"STOP"}],"usageMetadata":`+geminiUnresolvedUsage["inconsistent total"]+`,"modelVersion":"m"}`)
	copyStreamWithUsage(context.Background(), httptest.NewRecorder(), strings.NewReader(stream), "generate_content", v)
	if v.reason != "non_text_or_stateful_profile" {
		t.Errorf("walk reason: %q", v.reason)
	}
}

// A Messages usage that reads but does not account for its cache writes
// is the same case: it used to set nothing, so the previous event's count
// (or, with none, the measured counters) was valued.
func TestMessagesStreamUnaccountedCacheWritesAreEstimated(t *testing.T) {
	start := func(usage string) string {
		return sseEvent("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"usage":`+usage+`}}`)
	}
	delta := func(usage string) string {
		return sseEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":`+usage+`}`)
	}
	text := sseEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`)
	stop := sseEvent("message_stop", `{"type":"message_stop"}`)
	for name, stream := range map[string]string{
		"writes in the delta, no breakdown": start(`{"input_tokens":10,"output_tokens":1}`) + text + delta(`{"output_tokens":50,"cache_creation_input_tokens":100}`) + stop,
		"writes at the start, no breakdown": start(`{"input_tokens":10,"cache_creation_input_tokens":100,"output_tokens":1}`) + text + delta(`{"output_tokens":50}`) + stop,
		"breakdown no longer adds up":       start(`{"input_tokens":10,"cache_creation_input_tokens":100,"cache_creation":{"ephemeral_5m_input_tokens":100,"ephemeral_1h_input_tokens":0},"output_tokens":1}`) + text + delta(`{"output_tokens":50,"cache_creation_input_tokens":120}`) + stop,
	} {
		v := &valuationAttempt{model: "m", inputPayload: []byte(`{"input":"hello"}`), rate: &store.RateSnapshot{ModelID: "m", Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "2"}}
		result := copyStreamWithUsage(context.Background(), httptest.NewRecorder(), strings.NewReader(stream), "messages", v)
		if v.reason != "specialized_usage_unresolved" || v.tokens != nil {
			t.Errorf("%s: reason %q tokens %+v (status %s)", name, v.reason, v.tokens, result.Status)
		}
		if valued := v.evaluate(store.UsageEvent{Status: 200, InputTokens: result.InputTokens, OutputTokens: result.OutputTokens}, v.rate, v.reason); valued.State != "estimated" || valued.AmountUSD == nil || len(valued.Basis) == 0 {
			t.Errorf("%s: valued %+v", name, valued)
		}
	}
	// A breakdown that accounts for every write is still valued.
	v := &valuationAttempt{rate: &store.RateSnapshot{ModelID: "m", Unit: "per_million_text_tokens"}}
	copyStreamWithUsage(context.Background(), httptest.NewRecorder(), strings.NewReader(start(`{"input_tokens":10,"cache_creation_input_tokens":100,"cache_creation":{"ephemeral_5m_input_tokens":100,"ephemeral_1h_input_tokens":0},"output_tokens":1}`)+text+delta(`{"output_tokens":50}`)+stop), "messages", v)
	if v.reason != "" || v.tokens == nil || v.tokens.CacheWrite != 100 || v.tokens.Output != 50 {
		t.Errorf("accounted writes: reason %q tokens %+v", v.reason, v.tokens)
	}
}

// The JSON answer checks the walk first and the usage after it, so the
// usage's refusal is never cleared; held here for the same triggers.
func TestGeminiAnswerUnresolvedUsageStaysUnknown(t *testing.T) {
	for name, usage := range geminiUnresolvedUsage {
		state := &usageState{valuation: &valuationAttempt{rate: &store.RateSnapshot{ModelID: "m", Unit: "per_million_text_tokens"}, attempts: 1, profile: "generate_content"}}
		markValuationResponse(state, []byte(`{"candidates":[{"content":{"parts":[{"text":"Hello"}],"role":"model"},"finishReason":"STOP","index":0}],"usageMetadata":`+usage+`,"modelVersion":"m"}`))
		if state.valuation.reason != "specialized_usage_unresolved" || state.valuation.tokens != nil {
			t.Errorf("%s: reason %q tokens %+v", name, state.valuation.reason, state.valuation.tokens)
		}
	}
}
