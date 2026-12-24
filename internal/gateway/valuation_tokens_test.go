package gateway

import (
	"encoding/json"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestCatalogTokenPricesReadEachSourceShape(t *testing.T) {
	costMap := `{"input_cost_per_token":3e-06,"output_cost_per_token":1.5e-05,"cache_read_input_token_cost":3e-07,"cache_creation_input_token_cost":3.75e-06,"cache_creation_input_token_cost_above_1hr":6e-06,
		"input_cost_per_token_above_200k_tokens":6e-06,"output_cost_per_token_above_200k_tokens":2.25e-05,"cache_read_input_token_cost_above_200k_tokens":6e-07,"cache_creation_input_token_cost_above_1hr_above_200k_tokens":1.2e-05}`
	rate := &store.RateSnapshot{}
	if !catalogTokenPrices("cost_map", json.RawMessage(costMap), rate) {
		t.Fatal("cost map tier not resolved")
	}
	if rate.CacheReadPerMillion != "0.3" || rate.CacheWritePerMillion != "3.75" || rate.CacheWrite1hPerMillion != "6" {
		t.Fatalf("cost map cache %+v", rate)
	}
	if l := rate.LongContext; l == nil || *l != (store.RateSnapshotLongTier{ThresholdTokens: 200000, InputPerMillion: "6", OutputPerMillion: "22.5", CacheReadPerMillion: "0.6", CacheWrite1hPerMillion: "12"}) {
		t.Fatalf("cost map tier %+v", rate.LongContext)
	}
	two := `{"input_cost_per_token_above_128k_tokens":1e-06,"output_cost_per_token_above_128k_tokens":1e-06,"input_cost_per_token_above_200k_tokens":2e-06,"output_cost_per_token_above_200k_tokens":2e-06}`
	if catalogTokenPrices("cost_map", json.RawMessage(two), &store.RateSnapshot{}) {
		t.Fatal("two thresholds resolved as one tier")
	}
	incomplete := &store.RateSnapshot{}
	if !catalogTokenPrices("cost_map", json.RawMessage(`{"input_cost_per_token_above_200k_tokens":1e-06}`), incomplete) ||
		incomplete.LongContext == nil || incomplete.LongContext.ThresholdTokens != 200000 || incomplete.LongContext.OutputPerMillion != "" {
		t.Fatal("an incomplete tier must retain its threshold", incomplete)
	}
	router := &store.RateSnapshot{}
	catalogTokenPrices("openrouter", json.RawMessage(`{"prompt":"0.000001","completion":"0.000002","input_cache_read":"0.0000001","input_cache_write":"0.00000125"}`), router)
	if router.CacheReadPerMillion != "0.1" || router.CacheWritePerMillion != "1.25" {
		t.Fatalf("openrouter %+v", router)
	}
	dev := &store.RateSnapshot{}
	if !catalogTokenPrices("modelsdev", json.RawMessage(`{"input":1.25,"output":10,"cache_read":0.31,"context_over_200k":{"input":2.5,"output":15,"cache_read":0.625}}`), dev) {
		t.Fatal("models.dev tier not resolved")
	}
	if dev.CacheReadPerMillion != "0.31" || dev.LongContext == nil || dev.LongContext.ThresholdTokens != 200000 || dev.LongContext.CacheReadPerMillion != "0.625" {
		t.Fatalf("models.dev %+v %+v", dev, dev.LongContext)
	}
}

// Both recording paths (plain and durable) value with the same inputs; a
// translated answer's measurement comes from its meter.
func TestValuationInputsTakeTheMeter(t *testing.T) {
	if rate, reason, tokens := (&usageState{}).valuationInputs(); rate != nil || reason != "attempt_unobserved" || tokens != nil {
		t.Fatalf("no attempt: %v %q %v", rate, reason, tokens)
	}
	m := &providerMeter{pinned: "upstream"}
	m.prove("upstream", config.QuotaTokens{Input: 10, Output: 5, CacheWrite: 3}, true)
	u := &usageState{meter: m, valuation: &valuationAttempt{rate: &store.RateSnapshot{ModelID: "upstream"}}}
	if _, reason, tokens := u.valuationInputs(); reason != "" || tokens == nil || tokens.CacheWrite != 3 {
		t.Fatalf("metered: %q %+v", reason, tokens)
	}
	// A nonzero cache counter is a reported counter: the price decides.
	read, write := valuationCacheCounters(decodeNumbers(t, `{"usage":{"prompt_tokens":300,"prompt_tokens_details":{"cached_tokens":256,"created_cache_tokens":0}}}`))
	if !read || !write {
		t.Fatalf("counters %v %v", read, write)
	}
}

func TestValuationSplitsCacheByDialectAndUsesTheMeter(t *testing.T) {
	// Anthropic: input_tokens excludes the cache read; OpenAI's prompt
	// includes it. Both become the same split.
	for profile, body := range map[string]string{
		"messages": `{"id":"m","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"Hi"}],"stop_reason":"end_turn","usage":{"input_tokens":6,"cache_read_input_tokens":4,"output_tokens":5}}`,
		"chat":     `{"id":"c","object":"chat.completion","model":"m","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"Hi"}}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_tokens_details":{"cached_tokens":4}}}`,
	} {
		state := &usageState{valuation: &valuationAttempt{profile: profile, rate: &store.RateSnapshot{ModelID: "m"}}}
		markValuationResponse(state, []byte(body))
		if state.valuation.reason != "" || state.valuation.tokens == nil || *state.valuation.tokens != (config.QuotaTokens{Input: 10, Output: 5, CacheRead: 4}) {
			t.Errorf("%s: %q %+v", profile, state.valuation.reason, state.valuation.tokens)
		}
	}
	// A translated answer is valued from its adapter's meter, never from
	// the translated body that names the alias.
	for name, tc := range map[string]struct {
		model  string
		proven bool
		reason string
	}{"proven": {"upstream", true, ""}, "unproven": {"upstream", false, "provider_usage_unproven"}, "other model": {"other", true, "response_model_mismatch"}} {
		m := &providerMeter{pinned: tc.model}
		if tc.proven {
			m.prove(tc.model, config.QuotaTokens{Input: 10, Output: 5, CacheRead: 4}, true)
		}
		v := &valuationAttempt{profile: "chat", rate: &store.RateSnapshot{ModelID: "upstream"}}
		state := &usageState{valuation: v, meter: m}
		markValuationResponse(state, []byte(`{"model":"alias","choices":[],"usage":{"prompt_tokens":10}}`))
		v.useMeter(m)
		if v.reason != tc.reason || tc.reason == "" && (v.tokens == nil || v.tokens.CacheRead != 4) {
			t.Errorf("%s: %q %+v", name, v.reason, v.tokens)
		}
	}
}

func TestMissingTextUsageCountsRequestAndResponseBPE(t *testing.T) {
	v := &valuationAttempt{model: "gpt-4o", inputPayload: []byte(`{"model":"ignored","messages":[{"role":"user","content":"hello world"}]}`)}
	v.outputText = valuationText(nil, []byte(`{"choices":[{"message":{"role":"assistant","content":"お誕生日おめでとう"}}]}`))
	in, out := v.estimatedCounts()
	if in != 2 || out != 8 {
		t.Fatalf("tokenizer counts = %d input, %d output", in, out)
	}
}
