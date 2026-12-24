package gateway

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Third adversarial round: the fixes of V-101 to V-107. A skipped test
// reproduces the finding it names; unskip it when the defect is fixed.

const validatorPNG = "iVBORw0KGgoAAAANSUhEUg=="

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func anthropicAnswerWithUsage(usage string) map[string]any {
	var body map[string]any
	d := json.NewDecoder(strings.NewReader(`{"id":"m","type":"message","role":"assistant","model":"claude-x","content":[{"type":"text","text":"Hi"}],"stop_reason":"end_turn","usage":` + usage + `}`))
	d.UseNumber()
	_ = d.Decode(&body)
	return body
}

var validatorCacheRate = &config.QuotaRate{Model: "claude-x", InputUSDPerMillion: "3", OutputUSDPerMillion: "15", CacheReadUSDPerMillion: "0.3", CacheWriteUSDPerMillion: "3.75", CacheWrite1hUSDPerMillion: "6"}

// V-201: the V-101 fix requires a cache_creation (or cacheDetails)
// breakdown, but not one that accounts for the writes: an empty breakdown,
// or one whose parts do not add up to the write total, still prices every
// unaccounted write at the five-minute price. A breakdown that does not
// sum to the total proves the split no better than no breakdown.
func TestValidatorCacheBreakdownMustAccountForEveryWrite(t *testing.T) {
	for name, usage := range map[string]string{
		"empty breakdown":        `{"input_tokens":6,"cache_creation_input_tokens":1000,"cache_creation":{},"output_tokens":5}`,
		"zero parts":             `{"input_tokens":6,"cache_creation_input_tokens":1000,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0},"output_tokens":5}`,
		"parts short of total":   `{"input_tokens":6,"cache_creation_input_tokens":1000,"cache_creation":{"ephemeral_5m_input_tokens":10},"output_tokens":5}`,
		"parts beyond the total": `{"input_tokens":6,"cache_creation_input_tokens":1000,"cache_creation":{"ephemeral_5m_input_tokens":900,"ephemeral_1h_input_tokens":900},"output_tokens":5}`,
	} {
		if tokens, ok := quotaJSONResponse("messages", "claude-x", anthropicAnswerWithUsage(usage), validatorCacheRate, false); ok {
			t.Errorf("anthropic %s settled: %+v", name, tokens)
		}
	}
	for name, usage := range map[string]string{
		"empty details":     `{"inputTokens":6,"cacheWriteInputTokens":1000,"outputTokens":5,"cacheDetails":[]}`,
		"null details":      `{"inputTokens":6,"cacheWriteInputTokens":1000,"outputTokens":5,"cacheDetails":null}`,
		"details short":     `{"inputTokens":6,"cacheWriteInputTokens":1000,"outputTokens":5,"cacheDetails":[{"ttl":"5m","inputTokens":10}]}`,
		"five-minute total": `{"inputTokens":6,"cacheWriteInputTokens":1000,"outputTokens":5,"cacheDetails":[{"ttl":"5m","inputTokens":10},{"ttl":"5m","inputTokens":10}]}`,
	} {
		if tokens, ok := bedrockUsage(decodeNumbers(t, `{"u":`+usage+`}`)["u"]); ok {
			t.Errorf("bedrock %s settled: %+v", name, tokens)
		}
	}
}

// Held: the breakdown is required, its counts are strict, and a stream
// keeps a breakdown seen on message_start.
func TestValidatorCacheBreakdownStrictness(t *testing.T) {
	for name, tc := range map[string]struct {
		usage string
		ok    bool
	}{
		"exact split":         {`{"input_tokens":6,"cache_creation_input_tokens":1000,"cache_creation":{"ephemeral_5m_input_tokens":400,"ephemeral_1h_input_tokens":600},"output_tokens":5}`, true},
		"no breakdown":        {`{"input_tokens":6,"cache_creation_input_tokens":1000,"output_tokens":5}`, false},
		"null breakdown":      {`{"input_tokens":6,"cache_creation_input_tokens":1000,"cache_creation":null,"output_tokens":5}`, false},
		"negative hour":       {`{"input_tokens":6,"cache_creation_input_tokens":1000,"cache_creation":{"ephemeral_1h_input_tokens":-1},"output_tokens":5}`, false},
		"fractional hour":     {`{"input_tokens":6,"cache_creation_input_tokens":1000,"cache_creation":{"ephemeral_1h_input_tokens":1.5},"output_tokens":5}`, false},
		"unknown nonzero key": {`{"input_tokens":6,"cache_creation_input_tokens":1000,"cache_creation":{"ephemeral_5m_input_tokens":1000,"ephemeral_24h_input_tokens":1},"output_tokens":5}`, false},
		"hour above total":    {`{"input_tokens":6,"cache_creation_input_tokens":10,"cache_creation":{"ephemeral_1h_input_tokens":11},"output_tokens":5}`, false},
		"no writes":           {`{"input_tokens":6,"output_tokens":5}`, true},
	} {
		tokens, ok := quotaJSONResponse("messages", "claude-x", anthropicAnswerWithUsage(tc.usage), validatorCacheRate, false)
		if ok != tc.ok {
			t.Errorf("%s: ok=%v %+v", name, ok, tokens)
		}
		if name == "exact split" && ok && (tokens.CacheWrite != 400 || tokens.CacheWrite1h != 600) {
			t.Errorf("exact split measured %+v", tokens)
		}
	}
	// Stream: the breakdown on message_start covers the writes; a stream
	// with writes and no breakdown anywhere is held.
	start := `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-x","content":[],"usage":{"input_tokens":6,"cache_creation_input_tokens":1000,%s"output_tokens":1}}}`
	rest := []string{`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`, `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`, `{"type":"message_stop"}`}
	for name, tc := range map[string]struct {
		breakdown string
		ok        bool
	}{
		"breakdown on start": {`"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":1000},`, true},
		"no breakdown":       {``, false},
	} {
		var a anthropicStreamMeter
		a.event([]byte(strings.Replace(start, "%s", tc.breakdown, 1)))
		for _, e := range rest {
			a.event([]byte(e))
		}
		m := &providerMeter{pinned: "claude-x"}
		a.prove(m)
		_, tokens, ok := m.result()
		if ok != tc.ok || ok && tokens.CacheWrite1h != 1000 {
			t.Errorf("stream %s: %+v %v", name, tokens, ok)
		}
	}
}

// Held: the Vertex refusal covers every character-billed spelling, and a
// rate approved before the change cannot be used, since admission refuses
// the target itself.
func TestValidatorVertexEmbeddingNames(t *testing.T) {
	vertex := config.Provider{ID: "vx", Protocol: "gemini", BaseURL: "https://us-central1-aiplatform.googleapis.com/v1/projects/my-project-1/locations/us-central1/publishers/google", APIKeyEnv: "TEST_PROVIDER_KEY"}
	for model, admitted := range map[string]bool{
		"gemini-embedding-001":                          true,
		"text-embedding-005":                            false,
		"text-embedding-005@001":                        false,
		"text-multilingual-embedding-002":               false,
		"textembedding-gecko@003":                       false,
		"multimodalembedding@001":                       false,
		"publishers/google/models/text-embedding-005":   false,
		"Text-Embedding-005":                            false,
		"TEXT-EMBEDDING-005":                            false,
		"publishers/google/models/gemini-embedding-001": false,
	} {
		c := &config.Config{Features: map[string]bool{"quota_embeddings": true}, Providers: []config.Provider{vertex}}
		m := &config.Model{ID: "emb", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "vx", Model: model}}}
		_, reason := quotaProfile(c, m, "embeddings", []byte(`{"model":"emb","input":["hello"]}`))
		if (reason == "") != admitted {
			t.Errorf("%s: reason %q, admitted want %v", model, reason, admitted)
		}
		if !admitted && strings.Contains(model, "embedding") && quotaRateProviderProfile(vertex, config.QuotaRate{ProviderID: "vx", Model: model, InputUSDPerMillion: "0.1", OutputUSDPerMillion: "0"}) {
			t.Errorf("%s: token rate approvable", model)
		}
	}
}

// Held: catalog tier names other than the two the readers parse leave the
// event unknown instead of valuing it at the base price.
func TestValidatorCatalogTierNames(t *testing.T) {
	for name, tc := range map[string]struct {
		source, raw          string
		resolved, unresolved bool
		threshold            int64
	}{
		"cost map 128k":             {"cost_map", `{"input_cost_per_token":1e-06,"output_cost_per_token":2e-06,"input_cost_per_token_above_128k_tokens":2e-06,"output_cost_per_token_above_128k_tokens":4e-06}`, true, false, 128000},
		"cost map two thresholds":   {"cost_map", `{"input_cost_per_token":1e-06,"output_cost_per_token":2e-06,"input_cost_per_token_above_128k_tokens":2e-06,"output_cost_per_token_above_128k_tokens":4e-06,"input_cost_per_token_above_200k_tokens":3e-06,"output_cost_per_token_above_200k_tokens":5e-06}`, false, true, 0},
		"cost map million spelling": {"cost_map", `{"input_cost_per_token":1e-06,"output_cost_per_token":2e-06,"input_cost_per_token_above_1m_tokens":2e-06}`, false, true, 0},
		"cost map tier w/o output":  {"cost_map", `{"input_cost_per_token":1e-06,"output_cost_per_token":2e-06,"input_cost_per_token_above_200k_tokens":2e-06}`, true, false, 200000},
		"models.dev 128k":           {"modelsdev", `{"input":1,"output":2,"context_over_128k":{"input":2,"output":4}}`, true, false, 128000},
		"models.dev uppercase K":    {"modelsdev", `{"input":1,"output":2,"context_over_200K":{"input":2,"output":4}}`, false, true, 0},
		"models.dev million":        {"modelsdev", `{"input":1,"output":2,"context_over_1m":{"input":2,"output":4}}`, false, true, 0},
		"models.dev not an object":  {"modelsdev", `{"input":1,"output":2,"context_over_200k":3}`, false, true, 0},
		"openrouter tier object":    {"openrouter", `{"prompt":"0.000001","completion":"0.000002","input_cache_read":"0.0000001","tiers":[{"above":200000,"prompt":"0.000002"}]}`, false, true, 0},
		"one-hour write only":       {"cost_map", `{"input_cost_per_token":1e-06,"output_cost_per_token":2e-06,"cache_creation_input_token_cost_above_1hr":2e-06}`, false, false, 0},
	} {
		rate, resolved, unresolved := catalogValuationState(tc.source, tc.raw)
		if resolved != tc.resolved || unresolved != tc.unresolved || resolved && (rate.LongContext == nil || rate.LongContext.ThresholdTokens != tc.threshold) {
			t.Errorf("%s: resolved %v unresolved %v tier %+v", name, resolved, unresolved, rate.LongContext)
		}
	}
}

// Held: the structural image rules still refuse with valid image bytes;
// the round-2 Gemini cases kept "AA==" data, which the magic-byte check now
// refuses on its own, so they no longer prove the structural rule.
func TestValidatorGeminiImageStructureWithRealBytes(t *testing.T) {
	inline := `{"inlineData":{"mimeType":"image/png","data":"` + validatorPNG + `"}}`
	for name, body := range map[string]string{
		"image in system":   `{"systemInstruction":{"parts":[` + inline + `]},"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"maxOutputTokens":8}}`,
		"image with text":   `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"` + validatorPNG + `"},"text":"x"}]}],"generationConfig":{"maxOutputTokens":8}}`,
		"part resolution":   `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"` + validatorPNG + `"},"mediaResolution":{"level":"MEDIA_RESOLUTION_HIGH"}}]}],"generationConfig":{"maxOutputTokens":8}}`,
		"config resolution": `{"contents":[{"role":"user","parts":[` + inline + `]}],"generationConfig":{"maxOutputTokens":8,"mediaResolution":"MEDIA_RESOLUTION_HIGH"}}`,
		"extra inline key":  `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"` + validatorPNG + `","displayName":"a"}}]}],"generationConfig":{"maxOutputTokens":8}}`,
		"in function reply": `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"f","response":{},"parts":[` + inline + `]}}]}],"generationConfig":{"maxOutputTokens":8}}`,
	} {
		if _, _, reason := quotaGeminiRequest(decodeNumbers(t, body)); reason == "" {
			t.Errorf("%s admitted with a real image", name)
		}
	}
}

// Held: the magic-byte check on the encodings and types a client can try.
func TestValidatorImageMagicBytes(t *testing.T) {
	enc := func(b []byte) string { return b64(b) }
	pad := make([]byte, 16)
	for name, tc := range map[string]struct {
		mime, data string
		ok         bool
	}{
		"png":                  {"image/png", validatorPNG, true},
		"truncated png header": {"image/png", enc([]byte("\x89PNG\r\n")), false},
		"png signature only":   {"image/png", enc([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0d")), true},
		"jpeg":                 {"image/jpeg", enc(append([]byte{0xff, 0xd8, 0xff, 0xe0}, pad...)), true},
		"jpg spelling":         {"image/jpg", enc(append([]byte{0xff, 0xd8, 0xff, 0xe0}, pad...)), false},
		"uppercase mime":       {"IMAGE/PNG", validatorPNG, false},
		"gif89a animated":      {"image/gif", enc(append([]byte("GIF89a"), pad...)), true},
		"webp":                 {"image/webp", enc(append([]byte("RIFF\x00\x00\x00\x00WEBPVP8 "), pad...)), true},
		"riff wave as webp":    {"image/webp", enc(append([]byte("RIFF\x00\x00\x00\x00WAVEfmt "), pad...)), false},
		"riff avi as webp":     {"image/webp", enc(append([]byte("RIFF\x00\x00\x00\x00AVI LIST"), pad...)), false},
		"pdf as png":           {"image/png", enc(append([]byte("%PDF-1.7\n"), pad...)), false},
		"mp4 as jpeg":          {"image/jpeg", enc(append([]byte("\x00\x00\x00\x18ftypmp42"), pad...)), false},
		"whitespace in base64": {"image/png", "iVBO Rw0KGgoAAAANSUhEUg==", false},
		"padding inside head":  {"image/png", "iVBORw0K=goAAAANSUhEUg==", false},
		"svg":                  {"image/svg+xml", enc(append([]byte("<svg xmlns='x'>"), pad...)), false},
		"heic (not checked)":   {"image/heic", enc(append([]byte("\x00\x00\x00\x18ftypheic"), pad...)), false},
		"short data":           {"image/png", "iVBORw0K", false},
	} {
		if got := quotaImageBytes(tc.mime, tc.data); got != tc.ok {
			t.Errorf("%s: %v want %v", name, got, tc.ok)
		}
	}
	for url, ok := range map[string]bool{
		"https://user:pass@example.invalid/a.png":             true,
		"https://example.invalid/redirect?to=a.mp4":           true,
		"HTTPS://example.invalid/a.png":                       false,
		"data:image/png;charset=utf-8;base64," + validatorPNG: false,
		"data:image/png," + validatorPNG:                      false,
		" https://example.invalid/a.png":                      false,
		"data:IMAGE/PNG;base64," + validatorPNG:               false,
	} {
		if _, got := quotaImageReference(url); got != ok {
			t.Errorf("%q: want %v", url, ok)
		}
	}
}

// Held: valuation of a long request at the catalog tier the reader
// resolved, cache included.
func TestValidatorCatalogTierValuation(t *testing.T) {
	rate, resolved, _ := catalogValuationState("modelsdev", `{"input":1,"output":2,"cache_read":0.1,"context_over_200k":{"input":2,"output":4,"cache_read":0.2}}`)
	if !resolved {
		t.Fatal("tier not resolved")
	}
	rate.ModelID, rate.Currency, rate.Unit, rate.InputPerMillion, rate.OutputPerMillion = "m", "USD", "per_million_text_tokens", "1", "2"
	tokens := config.QuotaTokens{Input: 200_001, Output: 10, CacheRead: 100_000}
	in, out := tokens.Input, tokens.Output
	got := store.EvaluateUsage(store.UsageEvent{Status: 200, Tokens: &tokens, InputTokens: &in, OutputTokens: &out}, rate, "")
	if got.State != "known" || got.AmountUSD == nil {
		t.Fatalf("%+v", got)
	}
	// 100,001 input at 2, 100,000 cached at 0.2, 10 output at 4 per million.
	// Amounts carry 24 exact decimals, like every valuation amount.
	if *got.AmountUSD != "0.220042000000000000000000" {
		t.Fatalf("long request valued at %s", *got.AmountUSD)
	}
}
