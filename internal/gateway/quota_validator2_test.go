package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Second adversarial round: long-context tiers, image ceilings, the
// one-hour cache write, embeddings split across calls, per-dialect
// valuation and the fixes of V-001 to V-007. A skipped test reproduces the
// finding it names; unskip it when the defect is fixed.

// V-101: a request may now place one-hour cache breakpoints (Messages
// ttl "1h"), and the one-hour writes are priced from the answer's
// cache_creation breakdown. An answer without the breakdown is read as
// "every write is a five-minute write", so one-hour writes settle (and are
// valued) at the cheaper five-minute price. Absence of the breakdown
// proves nothing about the split; the reservation should stay.
func TestValidatorOneHourWritesNeedTheBreakdown(t *testing.T) {
	request := decodeNumbers(t, `{"model":"m","max_tokens":8,"system":[{"type":"text","text":"long prefix","cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[{"role":"user","content":"Hi"}]}`)
	if _, _, reason := quotaMessagesRequest(validatorQuotaConfig(), request); reason != "" {
		t.Fatalf("one-hour breakpoint refused: %q", reason)
	}
	answer := decodeNumbers(t, `{"id":"m","type":"message","role":"assistant","model":"claude-x","content":[{"type":"text","text":"Hi"}],"stop_reason":"end_turn","usage":{"input_tokens":6,"cache_creation_input_tokens":1000,"cache_read_input_tokens":0,"output_tokens":5}}`)
	rate := &config.QuotaRate{Model: "claude-x", InputUSDPerMillion: "3", OutputUSDPerMillion: "15", CacheWriteUSDPerMillion: "3.75", CacheWrite1hUSDPerMillion: "6"}
	tokens, ok := quotaJSONResponse("messages", "claude-x", answer, rate, false)
	if ok && tokens.CacheWrite1h == 0 && tokens.CacheWrite == 1000 {
		t.Fatalf("writes of a one-hour request settled as five-minute writes: %+v", tokens)
	}
}

// V-102: Vertex AI text-embedding-* models bill per 1,000 characters, not
// per token (the documentation says so), but nothing refuses a token rate
// for them: the measured token_count settles at a token price, the wrong
// unit. OCI was refused in code for the same reason.
func TestValidatorVertexCharacterBilledEmbeddingsRefused(t *testing.T) {
	vertex := config.Provider{ID: "vx", Protocol: "gemini", BaseURL: "https://us-central1-aiplatform.googleapis.com/v1/projects/my-project-1/locations/us-central1/publishers/google", APIKeyEnv: "TEST_PROVIDER_KEY"}
	if !vertex.VertexGemini() {
		t.Fatal("fixture is not a Vertex provider")
	}
	c := &config.Config{Features: map[string]bool{"quota_embeddings": true}, Providers: []config.Provider{vertex}}
	m := &config.Model{ID: "emb", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "vx", Model: "text-embedding-005"}}}
	if _, reason := quotaProfile(c, m, "embeddings", []byte(`{"model":"emb","input":["hello"]}`)); reason == "" {
		t.Error("a per-character embedding model admitted under a token profile")
	}
	if quotaRateProviderProfile(vertex, config.QuotaRate{ProviderID: "vx", Model: "text-embedding-005", InputUSDPerMillion: "0.1", OutputUSDPerMillion: "0"}) {
		t.Error("a token rate approved for a per-character embedding model")
	}
}

// V-103: a models.dev entry with two long-context tiers keeps whichever the
// map iteration meets first, so the same answer values at one tier or the
// other from run to run. The cost-map reader refuses two thresholds.
func TestValidatorModelsDevTwoTiersAreUnresolved(t *testing.T) {
	raw := json.RawMessage(`{"input":1,"output":2,"context_over_200k":{"input":2,"output":4},"context_over_1000k":{"input":4,"output":8}}`)
	thresholds := map[int64]bool{}
	for range 64 {
		rate := &store.RateSnapshot{}
		if catalogTokenPrices("modelsdev", raw, rate) {
			thresholds[rate.LongContext.ThresholdTokens] = true
		} else {
			thresholds[0] = true
		}
	}
	if len(thresholds) != 1 || !thresholds[0] {
		t.Fatalf("two published tiers resolved to %v; want unresolved", thresholds)
	}
}

// Held: the tier boundary is "more than the threshold", consistent between
// the reservation and the settlement, cache included, and the reservation
// covers the long tier whenever the estimate crosses it.
func TestValidatorLongContextBoundary(t *testing.T) {
	rate := config.QuotaRate{InputUSDPerMillion: "3", OutputUSDPerMillion: "15", CacheReadUSDPerMillion: "0.3", CacheWriteUSDPerMillion: "3.75", CacheWrite1hUSDPerMillion: "6",
		LongContext: &config.QuotaLongContext{ThresholdTokens: 1000, InputUSDPerMillion: "6", OutputUSDPerMillion: "22.5", CacheReadUSDPerMillion: "0.6", CacheWriteUSDPerMillion: "7.5", CacheWrite1hUSDPerMillion: "12"}}
	at, _ := config.QuotaTokenCost(rate, config.QuotaTokens{Input: 1000, Output: 10})
	above, _ := config.QuotaTokenCost(rate, config.QuotaTokens{Input: 1001, Output: 10})
	if at != 1000*3_000_000+10*15_000_000 || above != 1001*6_000_000+10*22_500_000 {
		t.Fatalf("boundary: at %d above %d", at, above)
	}
	// Cache reads count toward the threshold (Anthropic and Gemini rules).
	cached, err := config.QuotaTokenCost(rate, config.QuotaTokens{Input: 1001, Output: 0, CacheRead: 900})
	if err != nil || cached != 101*6_000_000+900*600_000 {
		t.Fatalf("cached long request %d %v", cached, err)
	}
	// Every split of every input up to the estimate, on both sides of the
	// threshold, costs no more than the reservation.
	for _, estimate := range []int64{999, 1000, 1001, 5000} {
		reserved, err := config.QuotaReserveTierCost(rate, "", estimate, 100)
		if err != nil {
			t.Fatal(err)
		}
		for input := int64(1); input <= estimate; input += max(1, estimate/37) {
			for _, split := range [][3]int64{{0, 0, 0}, {input, 0, 0}, {0, input, 0}, {0, 0, input}, {input / 3, input / 3, input / 3}} {
				for _, out := range []int64{0, 100} {
					cost, err := config.QuotaTokenCost(rate, config.QuotaTokens{Input: input, Output: out, CacheRead: split[0], CacheWrite: split[1], CacheWrite1h: split[2]})
					if err != nil || cost > reserved {
						t.Fatalf("estimate %d input %d split %v out %d: cost %d > reserved %d (%v)", estimate, input, split, out, cost, reserved, err)
					}
				}
			}
		}
	}
	// A long tier without a cache price keeps a long cached request held.
	noCache := rate
	noCache.LongContext = &config.QuotaLongContext{ThresholdTokens: 1000, InputUSDPerMillion: "6", OutputUSDPerMillion: "22.5"}
	if _, err := config.QuotaTokenCost(noCache, config.QuotaTokens{Input: 2000, Output: 1, CacheRead: 10}); err == nil {
		t.Fatal("a cache read in an unpriced long tier was priced")
	}
	for name, l := range map[string]*config.QuotaLongContext{
		"zero threshold": {ThresholdTokens: 0, InputUSDPerMillion: "6", OutputUSDPerMillion: "1"},
		"no output":      {ThresholdTokens: 10, InputUSDPerMillion: "6"},
		"bad price":      {ThresholdTokens: 10, InputUSDPerMillion: "-6", OutputUSDPerMillion: "1"},
	} {
		r := config.QuotaRate{ProviderID: "up", Model: "m", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "2", Revision: "r1", LongContext: l}
		if config.ValidateQuotaConfig(config.QuotaConfig{Rates: []config.QuotaRate{r}}) == nil {
			t.Errorf("long tier %s accepted", name)
		}
	}
}

// Held: images are counted wherever they can travel, and refused where no
// ceiling applies.
func TestValidatorImagesCountedOnEveryIngress(t *testing.T) {
	s := fixture(t, "https://api.openai.com/v1")
	c, m := s.base, &s.base.Models[0]
	img := `{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgoAAAANSUhEUg=="}}`
	for name, tc := range map[string]struct {
		body   string
		images int64
		reason string
	}{
		"three in one message": {`{"model":"public","max_tokens":8,"messages":[{"role":"user","content":[` + img + `,` + img + `,` + img + `]}]}`, 3, ""},
		"system and user":      {`{"model":"public","max_tokens":8,"messages":[{"role":"system","content":[` + img + `]},{"role":"user","content":[` + img + `]}]}`, 2, ""},
		"assistant image":      {`{"model":"public","max_tokens":8,"messages":[{"role":"assistant","content":[` + img + `]}]}`, 0, "media_input_not_bounded"},
		"tool image":           {`{"model":"public","max_tokens":8,"messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"1","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"1","content":[` + img + `]}]}`, 0, "media_input_not_bounded"},
		"string image_url":     {`{"model":"public","max_tokens":8,"messages":[{"role":"user","content":[{"type":"image_url","image_url":"https://x/a.png"}]}]}`, 0, "media_input_not_bounded"},
		"extra image field":    {`{"model":"public","max_tokens":8,"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x/a.png","file_id":"f"}}]}]}`, 0, "media_input_not_bounded"},
		"file part":            {`{"model":"public","max_tokens":8,"messages":[{"role":"user","content":[{"type":"file","file":{"file_id":"f"}}]}]}`, 0, "media_input_not_bounded"},
	} {
		a, reason := quotaProfile(c, m, "chat", []byte(tc.body))
		if reason != tc.reason || reason == "" && a.Images != tc.images {
			t.Errorf("chat %s: %q images %d", name, reason, a.Images)
		}
	}
	cfg := validatorQuotaConfig()
	for name, tc := range map[string]struct {
		body   string
		images int64
		ok     bool
	}{
		"two images":       {`{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgoAAAANSUhEUg=="}},{"type":"image","source":{"type":"url","url":"https://x/a.png"}}]}]}`, 2, true},
		"file source":      {`{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"file","file_id":"f"}}]}]}`, 0, false},
		"assistant image":  {`{"model":"m","max_tokens":8,"messages":[{"role":"assistant","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgoAAAANSUhEUg=="}}]}]}`, 0, false},
		"tool result":      {`{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgoAAAANSUhEUg=="}}]}]}]}`, 0, false},
		"document as pdf":  {`{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"AA=="}}]}]}`, 0, false},
		"image in system":  {`{"model":"m","max_tokens":8,"system":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgoAAAANSUhEUg=="}}],"messages":[{"role":"user","content":"x"}]}`, 0, false},
		"extra image keys": {`{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgoAAAANSUhEUg=="},"citations":{"enabled":true}}]}]}`, 0, false},
	} {
		_, e, reason := quotaMessagesRequest(cfg, decodeNumbers(t, tc.body))
		if (reason == "") != tc.ok || tc.ok && e.images != tc.images {
			t.Errorf("messages %s: %q images %d", name, reason, e.images)
		}
	}
	for name, tc := range map[string]struct {
		body   string
		images int64
		ok     bool
	}{
		"inline image": {`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"iVBORw0KGgoAAAANSUhEUg=="}},{"text":"x"}]}],"generationConfig":{"maxOutputTokens":8}}`, 1, true},
		// V-107: a URI's declared type cannot be checked before Gemini
		// fetches it, and Gemini bills the real type.
		"image uri":               {`{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"image/jpeg","fileUri":"gs://b/a.jpg"}},{"text":"x"}]}],"generationConfig":{"maxOutputTokens":8}}`, 0, false},
		"png declared, pdf bytes": {`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"JVBERi0xLjQKJcfsj6IKNSAw"}}]}],"generationConfig":{"maxOutputTokens":8}}`, 0, false},
		"video uri":               {`{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"video/mp4","fileUri":"gs://b/a.mp4"}}]}],"generationConfig":{"maxOutputTokens":8}}`, 0, false},
		"pdf inline":              {`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"application/pdf","data":"AA=="}}]}],"generationConfig":{"maxOutputTokens":8}}`, 0, false},
		"image in system":         {`{"systemInstruction":{"parts":[{"inlineData":{"mimeType":"image/png","data":"AA=="}}]},"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"maxOutputTokens":8}}`, 0, false},
		"image with text part":    {`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"AA=="},"text":"x"}]}],"generationConfig":{"maxOutputTokens":8}}`, 0, false},
		"media resolution":        {`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"AA=="},"mediaResolution":{"level":"MEDIA_RESOLUTION_HIGH"}}]}],"generationConfig":{"maxOutputTokens":8}}`, 0, false},
		"config resolution":       {`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"AA=="}}]}],"generationConfig":{"maxOutputTokens":8,"mediaResolution":"MEDIA_RESOLUTION_HIGH"}}`, 0, false},
	} {
		_, e, reason := quotaGeminiRequest(decodeNumbers(t, tc.body))
		if (reason == "") != tc.ok || tc.ok && e.images != tc.images {
			t.Errorf("gemini %s: %q images %d", name, reason, e.images)
		}
	}
	for name, tc := range map[string]struct {
		item   string
		images int64
		ok     bool
	}{
		"user image":       {`{"role":"user","content":[{"type":"input_image","image_url":"https://x/a.png","detail":"high"},{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgoAAAANSUhEUg=="}]}`, 2, true},
		"developer image":  {`{"role":"developer","content":[{"type":"input_image","image_url":"https://x/a.png"}]}`, 0, false},
		"file id image":    {`{"role":"user","content":[{"type":"input_image","file_id":"file_1"}]}`, 0, false},
		"url and file id":  {`{"role":"user","content":[{"type":"input_image","image_url":"https://x/a.png","file_id":"file_1"}]}`, 0, false},
		"image in output":  {`{"type":"function_call_output","call_id":"c","output":[{"type":"input_image","image_url":"https://x/a.png"}]}`, 0, false},
		"empty encrypted":  {`{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":""}`, 0, false},
		"number encrypted": {`{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":7}`, 0, false},
	} {
		body := decodeNumbers(t, `{"model":"m","max_output_tokens":8,"input":[`+tc.item+`]}`)
		_, e, reason := quotaResponsesRequest(cfg, body)
		if (reason == "") != tc.ok || tc.ok && e.images != tc.images {
			t.Errorf("responses %s: %q images %d", name, reason, e.images)
		}
	}
	// The ceiling: none approved, too many, and the count times the ceiling.
	if _, ok := config.QuotaImageInput(config.QuotaRate{}, 1); ok {
		t.Error("image admitted without an approved ceiling")
	}
	if _, ok := config.QuotaImageInput(config.QuotaRate{ImageInputTokens: 1500, MaxImages: 2}, 3); ok {
		t.Error("max_images exceeded")
	}
	if n, ok := config.QuotaImageInput(config.QuotaRate{ImageInputTokens: 1500, MaxImages: 2}, 2); !ok || n != 3000 {
		t.Errorf("ceiling %d %v", n, ok)
	}
	if _, ok := config.QuotaImageInput(config.QuotaRate{ImageInputTokens: 1500, Unit: "image"}, 1); ok {
		t.Error("a unit rate bounded text-model images")
	}
}

// Held: Gemini usage that arrives on the finishing chunk, or split onto a
// usage-only chunk after it, is final; usage only before it is not.
func TestValidatorGeminiFinalUsageVariants(t *testing.T) {
	usage := `"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5,"totalTokenCount":15}`
	early := `{"modelVersion":"model-1","candidates":[{"content":{"role":"model","parts":[{"text":"Hel"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11}}`
	finishOnly := `{"modelVersion":"model-1","candidates":[{"content":{"role":"model","parts":[{"text":"lo"}]},"finishReason":"STOP"}]}`
	finishUsage := `{"modelVersion":"model-1","candidates":[{"content":{"role":"model","parts":[{"text":"lo"}]},"finishReason":"STOP"}],` + usage + `}`
	after := `{"modelVersion":"model-1",` + usage + `}`
	for name, tc := range map[string]struct {
		chunks []string
		ok     bool
	}{
		"usage on the finish":   {[]string{early, finishUsage}, true},
		"usage after finish":    {[]string{early, finishOnly, after}, true},
		"usage only before":     {[]string{early, finishOnly}, false},
		"after then a decrease": {[]string{finishUsage, strings.Replace(after, `"candidatesTokenCount":5,"totalTokenCount":15`, `"candidatesTokenCount":4,"totalTokenCount":14`, 1)}, false},
	} {
		var g geminiMeter
		for _, c := range tc.chunks {
			g.chunk([]byte(c))
		}
		m := &providerMeter{pinned: "model-1"}
		g.prove(m)
		if _, tokens, ok := m.result(); ok != tc.ok || ok && tokens.Output != 5 {
			t.Errorf("translated %s: %+v %v", name, tokens, ok)
		}
		q := &quotaRequest{profile: "generate_content", reservation: &store.QuotaReservation{UpstreamModel: "model-1"}}
		o := newStreamUsageObserver("generate_content")
		o.quota = &quotaStreamObservation{request: q}
		var stream string
		for _, c := range tc.chunks {
			stream += sseEvent("", c)
		}
		o.write([]byte(stream))
		o.finish("")
		if q.responseValid != tc.ok {
			t.Errorf("native %s: valid %v", name, q.responseValid)
		}
	}
}

// Held: an embeddings list split across calls settles only when every call
// succeeded and reported; a failure in the middle keeps the reservation.
func TestValidatorEmbeddingsPartialFailureProvesNothing(t *testing.T) {
	// The plan calls the provider concurrently; whichever call is second
	// fails, so the order of the answers does not matter.
	var calls atomic.Int32
	titan := func(_ context.Context, _ string, _ []byte) (*http.Response, error) {
		if calls.Add(1) == 2 {
			return &http.Response{StatusCode: 429, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"message":"slow down"}`))}, nil
		}
		h := http.Header{}
		h.Set(bedrockInputTokensHead, "4")
		return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(`{"embedding":[0.5]}`))}, nil
	}
	plan := &bedrockEmbeddingPlan{family: "titan", model: "amazon.titan-embed-text-v2:0", inputs: []string{"a", "b", "c"}}
	m := &providerMeter{pinned: plan.model}
	resp, err := plan.run(context.Background(), titan, "alias", m)
	if err != nil || resp.StatusCode != 429 {
		t.Fatalf("partial failure answered %v %v", resp, err)
	}
	if _, tokens, ok := m.result(); ok {
		t.Fatalf("partial list proved %+v", tokens)
	}
	// A count of zero for a non-empty input is still a count the provider
	// sent; a negative or absurd one is not.
	m = &providerMeter{pinned: plan.model}
	var e embeddingMeter
	e.add(4, true)
	e.add(-1, true)
	e.prove(m)
	if _, _, ok := m.result(); ok {
		t.Fatal("negative count proved")
	}
}

// Held: per-dialect valuation splits the cache the way each dialect
// reports it, and leaves an unpriced write unknown.
func TestValidatorValuationCacheSplitPerDialect(t *testing.T) {
	rate := &store.RateSnapshot{ModelID: "m", Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "3", OutputPerMillion: "15", CacheReadPerMillion: "0.3"}
	for name, tc := range map[string]struct {
		profile, answer string
		tokens          config.QuotaTokens
		reason          string
	}{
		"openai includes cached": {"chat", `{"model":"m","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"x"}}],"usage":{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105,"prompt_tokens_details":{"cached_tokens":80}}}`, config.QuotaTokens{Input: 100, Output: 5, CacheRead: 80}, ""},
		"anthropic excludes":     {"messages", `{"id":"a","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"x"}],"stop_reason":"end_turn","usage":{"input_tokens":20,"cache_read_input_tokens":80,"cache_creation_input_tokens":0,"output_tokens":5}}`, config.QuotaTokens{Input: 100, Output: 5, CacheRead: 80}, ""},
		"gemini cached content":  {"generate_content", `{"modelVersion":"m","candidates":[{"content":{"role":"model","parts":[{"text":"x"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":80,"candidatesTokenCount":5,"totalTokenCount":105}}`, config.QuotaTokens{Input: 100, Output: 5, CacheRead: 80}, ""},
	} {
		state := &usageState{valuation: &valuationAttempt{rate: rate, attempts: 1, profile: tc.profile}}
		markValuationResponse(state, []byte(tc.answer))
		if state.valuation.reason != tc.reason || state.valuation.tokens == nil || *state.valuation.tokens != tc.tokens {
			t.Errorf("%s: reason %q tokens %+v", name, state.valuation.reason, state.valuation.tokens)
			continue
		}
		got := store.EvaluateUsage(store.UsageEvent{Status: 200, Tokens: state.valuation.tokens, InputTokens: &tc.tokens.Input, OutputTokens: &tc.tokens.Output}, rate, "")
		if got.State != "known" {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// A cache write without a published write price stays unknown.
	write := config.QuotaTokens{Input: 100, Output: 5, CacheWrite: 50}
	in, out := write.Input, write.Output
	if got := store.EvaluateUsage(store.UsageEvent{Status: 200, Tokens: &write, InputTokens: &in, OutputTokens: &out}, rate, ""); got.State == "known" {
		t.Errorf("unpriced write valued: %+v", got)
	}
	// A translated answer whose provider names another model is not valued.
	v := &valuationAttempt{rate: rate, attempts: 1, profile: "chat"}
	meter := &providerMeter{pinned: "m"}
	meter.prove("other-model", config.QuotaTokens{Input: 10, Output: 1}, true)
	v.useMeter(meter)
	if v.reason != "response_model_mismatch" || v.tokens != nil {
		t.Errorf("translated model swap valued: %q %+v", v.reason, v.tokens)
	}
	unproven := &valuationAttempt{rate: rate, attempts: 1, profile: "chat"}
	unproven.useMeter(&providerMeter{pinned: "m"})
	if unproven.reason != "provider_usage_unproven" {
		t.Errorf("unproven translated answer: %q", unproven.reason)
	}
}

// catalogValuationState is what captureValuation decides from a catalog
// entry: whether the tier was resolved, and whether the event is kept
// unknown as tiered_rate_unresolved.
func catalogValuationState(source, raw string) (rate *store.RateSnapshot, resolved, unresolved bool) {
	rate = &store.RateSnapshot{}
	resolved = catalogTokenPrices(source, json.RawMessage(raw), rate)
	unresolved = valuationTieredPrice(json.RawMessage(raw)) && !resolved
	return rate, resolved, unresolved
}

// V-105: a models.dev long-context tier the reader cannot resolve (here,
// published without its output price) is not seen as a tier at all: the
// tiered-price detector looks for "above", "tier", "threshold" and
// "long_context", never models.dev's "context_over_200k". The event is then
// valued at the base price whatever its size: unknown becomes known.
func TestValidatorUnresolvedModelsDevTierStaysUnknown(t *testing.T) {
	for name, raw := range map[string]string{
		"tier without output": `{"input":1.25,"output":10,"context_over_200k":{"input":2.5}}`,
		"tier with bad price": `{"input":1.25,"output":10,"context_over_200k":{"input":"abc","output":15}}`,
	} {
		rate, resolved, unresolved := catalogValuationState("modelsdev", raw)
		if !resolved && !unresolved {
			t.Errorf("%s: a published tier was neither priced nor held (long tier %+v)", name, rate.LongContext)
		}
	}
}

// V-104: the cost map publishes cache_creation_input_token_cost_above_1hr
// for one-hour cache writes, which the reader now prices, but its "above"
// still trips the tiered-price detector: every catalog-priced model that
// publishes a one-hour write price and no context tier stays unknown
// (tiered_rate_unresolved). Safe direction; coverage only.
func TestValidatorOneHourCachePriceIsNotATier(t *testing.T) {
	raw := `{"input_cost_per_token":1e-06,"output_cost_per_token":5e-06,"cache_read_input_token_cost":1e-07,"cache_creation_input_token_cost":1.25e-06,"cache_creation_input_token_cost_above_1hr":2e-06}`
	rate, _, unresolved := catalogValuationState("cost_map", raw)
	if rate.CacheWrite1hPerMillion == "" {
		t.Fatal("one-hour price not read")
	}
	if unresolved {
		t.Fatal("a one-hour cache price kept the model unknown as a context tier")
	}
}
