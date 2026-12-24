package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// An answer from a dated snapshot of the requested model (OpenAI answers
// gpt-4o-mini as gpt-4o-mini-2024-07-18) is valued at the snapshot's own
// published price, never at the alias's; a snapshot the catalog does not
// price, or any other suffix, stays response_model_mismatch.
func TestValuationOfADatedSnapshotUsesItsOwnPrice(t *testing.T) {
	s, _ := adminFixture(t)
	c := s.config.Load()
	for _, flag := range []string{"usage_valuation", "automatic_price_catalog", "external_model_catalog"} {
		c.Features[flag] = true
	}
	c.Providers[0].BaseURL = "https://api.deepinfra.com/v1/openai"
	models, _ := parseCatalog("deepinfra", []byte(`[
		{"model_name":"m","type":"text-generation","pricing":{"type":"tokens","cents_per_input_token":0.0001,"cents_per_output_token":0.0002}},
		{"model_name":"m-2024-07-18","type":"text-generation","pricing":{"type":"tokens","cents_per_input_token":0.0003,"cents_per_output_token":0.0004}},
		{"model_name":"m-20251001","type":"text-generation","pricing":{"type":"tokens","cents_per_input_token":0.0005,"cents_per_output_token":0.0006}}]`))
	s.catalogCache["deepinfra"] = catalogSnapshot{Source: "deepinfra", SourceURL: catalogURLs["deepinfra"], FetchedAt: time.Now(), Models: models}
	s.catalogClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("valuation made a network call")
		return nil, errors.New("network")
	})
	capture := func() *usageState {
		u := &usageState{model: "public"}
		ctx := context.WithValue(context.WithValue(context.Background(), usageContextKey{}, u), configContextKey{}, c)
		s.captureValuation(ctx, "a", "m", "chat", []byte(`{"messages":[{"role":"user","content":"hi"}]}`))
		if u.valuation.rate == nil || u.valuation.rate.InputPerMillion != "1" {
			t.Fatalf("alias rate %+v", u.valuation.rate)
		}
		return u
	}
	answer := func(model string) []byte {
		return []byte(`{"model":"` + model + `","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`)
	}
	u := capture()
	markValuationResponse(u, answer("m-2024-07-18"))
	if u.valuation.reason != "" || u.valuation.rate.ModelID != "m-2024-07-18" || u.valuation.rate.InputPerMillion != "3" || u.valuation.rate.OutputPerMillion != "4" {
		t.Fatalf("snapshot valued %q at %+v", u.valuation.reason, u.valuation.rate)
	}
	// Anthropic dates its snapshots without dashes: claude-haiku-4-5
	// answered as claude-haiku-4-5-20251001 on the real API (2026-11-29).
	u = capture()
	markValuationResponse(u, answer("m-20251001"))
	if u.valuation.reason != "" || u.valuation.rate.ModelID != "m-20251001" || u.valuation.rate.InputPerMillion != "5" || u.valuation.rate.OutputPerMillion != "6" {
		t.Fatalf("undashed snapshot valued %q at %+v", u.valuation.reason, u.valuation.rate)
	}
	for _, model := range []string{"m-2025-01-01", "m-20250101", "m-2025100", "m-202510011", "m-mini", "m-2024-07-18-x", "other"} {
		u := capture()
		markValuationResponse(u, answer(model))
		if u.valuation.reason != "response_model_mismatch" {
			t.Errorf("%s: %q", model, u.valuation.reason)
		}
	}
	// A translated answer's meter takes the same rule.
	u = capture()
	u.valuation.useMeter(&providerMeter{model: "m-2024-07-18", tokens: config.QuotaTokens{Input: 10, Output: 2}, proven: true})
	if u.valuation.reason != "" || u.valuation.rate.InputPerMillion != "3" {
		t.Fatalf("metered snapshot %q %+v", u.valuation.reason, u.valuation.rate)
	}
}

// Gemini names the tier that billed an answer in usageMetadata.serviceTier
// (seen live on gemini-3.5-flash-lite): the standard tier is the text
// rate's; flex and priority bill at their own prices, which the measured
// tier selects.
func TestQuotaGeminiServiceTier(t *testing.T) {
	usage := func(tier string) any {
		return decodeNumbers(t, `{"promptTokenCount":13,"candidatesTokenCount":2,"totalTokenCount":15,"promptTokensDetails":[{"modality":"TEXT","tokenCount":13}],"serviceTier":"`+tier+`"}`)
	}
	if tokens, ok := quotaGeminiUsage(usage("standard"), false); !ok || tokens.Input != 13 || tokens.Output != 2 {
		t.Fatalf("standard tier: %+v %v", tokens, ok)
	}
	for tier, want := range map[string]string{"flex": "flex", "priority": "priority", "STANDARD": ""} {
		if tokens, ok := quotaGeminiUsage(usage(tier), false); !ok || tokens.ServiceTier != want {
			t.Errorf("tier %q measured as %+v %v", tier, tokens, ok)
		}
	}
	if _, ok := quotaGeminiUsage(usage(""), false); ok {
		t.Error("an empty tier measured")
	}
	// The answer is valued too: thought signatures are opaque, the thoughts
	// bill as output.
	state := &usageState{valuation: &valuationAttempt{rate: valuationRate(), profile: "generate_content"}}
	markValuationResponse(state, []byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"No.","thoughtSignature":"EmAKXg=="}]},"finishReason":"STOP","index":0}],"modelVersion":"upstream","usageMetadata":{"promptTokenCount":13,"candidatesTokenCount":1,"thoughtsTokenCount":387,"totalTokenCount":401,"promptTokensDetails":[{"modality":"TEXT","tokenCount":13}],"serviceTier":"standard"}}`))
	if state.valuation.reason != "" || state.valuation.tokens == nil || state.valuation.tokens.Output != 388 {
		t.Fatalf("Gemini answer with thoughts: %q %+v", state.valuation.reason, state.valuation.tokens)
	}
	// Gemini omits a zero cache counter: a counted prompt reports it, so a
	// catalog cache price does not leave the answer unknown.
	if read, _ := valuationCacheCounters(decodeNumbers(t, `{"usageMetadata":{"promptTokenCount":13}}`)); !read {
		t.Fatal("Gemini zero cache read not recognized")
	}
	if read, _ := valuationCacheCounters(decodeNumbers(t, `{"usageMetadata":{"candidatesTokenCount":13}}`)); read {
		t.Fatal("a usage without the prompt count proves no cache read")
	}
}

// A text-only Responses stream recorded from the provider (ids
// sanitized, model renamed) is valued: its answer echoes an image context
// setting, empty tools and null reasoning settings, none of them priced.
// An image setting that is not that echo stays unknown.
func TestValuationOfARecordedResponsesStream(t *testing.T) {
	raw, err := os.ReadFile("testdata/stream-usage/openai-responses-text-2026-11.sse")
	if err != nil {
		t.Fatal(err)
	}
	run := func(stream string) (streamUsageResult, *valuationAttempt) {
		v := &valuationAttempt{rate: valuationRate(), profile: "responses"}
		result := copyStreamWithUsage(context.Background(), httptest.NewRecorder(), strings.NewReader(stream), "responses", v)
		return result, v
	}
	result, v := run(string(raw))
	if result.Status != "reported" || v.reason != "" || v.tokens == nil || result.InputTokens == nil || result.OutputTokens == nil || *result.InputTokens != 13 || *result.OutputTokens != 7 {
		t.Fatalf("recorded stream: %+v reason %q", result, v.reason)
	}
	if _, v = run(strings.Replace(string(raw), `"image":{"context_compression":"disabled"}`, `"image":{"context_compression":"disabled","detail":"high"}`, 1)); v.reason == "" {
		t.Fatal("an image setting other than the echo was valued")
	}
	if !strings.Contains(string(raw), `"image":{"context_compression":"disabled"}`) {
		t.Fatal("fixture no longer carries the echo it guards")
	}
}

// A native Responses answer echoes settings that bill nothing: the
// reasoning settings (now with a null context), the in-memory prompt cache
// retention, zero hosted-tool counters, and, before it completes, the
// requested "auto" tier. Measured live against the Responses API; each
// changed to a billed value stays unknown.
func TestValuationOfResponsesEchoes(t *testing.T) {
	answer := `{"object":"response","model":"upstream","status":"completed","service_tier":"default","billing":{"payer":"openai"},"prompt_cache_key":null,"prompt_cache_retention":"in_memory","reasoning":{"context":null,"effort":null,"summary":null},"tool_usage":{"image_gen":{"input_tokens":0,"input_tokens_details":{"image_tokens":0,"text_tokens":0},"output_tokens":0,"output_tokens_details":{"image_tokens":0,"text_tokens":0},"total_tokens":0},"web_search":{"num_requests":0}},"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi","annotations":[]}]}],"usage":{"input_tokens":47,"input_tokens_details":{"cache_write_tokens":0,"cached_tokens":0},"output_tokens":16,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":63}}`
	value := func(body string) string {
		state := &usageState{valuation: &valuationAttempt{rate: valuationRate(), profile: "responses"}}
		markValuationResponse(state, []byte(body))
		return state.valuation.reason
	}
	if reason := value(answer); reason != "" {
		t.Fatalf("echoes left the profile: %s", reason)
	}
	for name, changed := range map[string][2]string{
		"unknown retention": {`"prompt_cache_retention":"in_memory"`, `"prompt_cache_retention":"7d"`},
		"web search used":   {`"web_search":{"num_requests":0}`, `"web_search":{"num_requests":1}`},
		"reasoning context": {`"context":null`, `"context":"x"`},
		"tier not a name":   {`"service_tier":"default"`, `"service_tier":7`},
	} {
		if value(strings.Replace(answer, changed[0], changed[1], 1)) == "" {
			t.Errorf("%s valued", name)
		}
	}
	// The tier that served the response is part of the measurement:
	// the rate it selects, or its absence, decides at evaluation.
	for _, tier := range []string{"flex", "priority", "auto", "scale"} {
		state := &usageState{valuation: &valuationAttempt{rate: valuationRate(), profile: "responses"}}
		markValuationResponse(state, []byte(strings.Replace(answer, `"service_tier":"default"`, `"service_tier":"`+tier+`"`, 1)))
		if state.valuation.reason != "" || state.valuation.tokens == nil || state.valuation.tokens.ServiceTier != tier {
			t.Errorf("%s tier: %q %+v", tier, state.valuation.reason, state.valuation.tokens)
		}
	}
	o := &streamUsageObserver{profile: "responses", valuation: &valuationAttempt{rate: valuationRate(), profile: "responses"}}
	o.valueEvent([]byte(`{"type":"response.created","response":{"object":"response","model":"upstream","status":"in_progress","service_tier":"auto","usage":null}}`))
	if o.valuation.reason != "" {
		t.Fatalf("in-progress auto tier: %s", o.valuation.reason)
	}
	// In progress, the response echoes the tier it was asked for, whatever
	// it is; only the terminal response names the tier that billed it.
	o.valueEvent([]byte(`{"type":"response.in_progress","response":{"object":"response","model":"upstream","status":"in_progress","service_tier":"priority","usage":null}}`))
	if o.valuation.reason != "" {
		t.Fatalf("in-progress requested tier: %s", o.valuation.reason)
	}
}
