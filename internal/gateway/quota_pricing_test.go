package gateway

import (
	"context"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestQuotaOneHourCacheWritesAreTheirOwnCategory(t *testing.T) {
	var meter anthropicUsageMeter
	if !meter.apply(decodeNumbers(t, `{"input_tokens":6,"cache_read_input_tokens":4,"cache_creation_input_tokens":10,"cache_creation":{"ephemeral_5m_input_tokens":3,"ephemeral_1h_input_tokens":7},"output_tokens":5}`), true) {
		t.Fatal("anthropic hour writes refused")
	}
	if got, ok := meter.tokens(); !ok || got != (config.QuotaTokens{Input: 20, Output: 5, CacheRead: 4, CacheWrite: 3, CacheWrite1h: 7}) {
		t.Fatalf("anthropic %+v", got)
	}
	got, ok := bedrockUsage(decodeNumbers(t, `{"inputTokens":6,"cacheReadInputTokens":4,"cacheWriteInputTokens":10,"outputTokens":5,"totalTokens":25,"cacheDetails":[{"ttl":"5m","inputTokens":3},{"ttl":"1h","inputTokens":7}]}`))
	if !ok || got != (config.QuotaTokens{Input: 20, Output: 5, CacheRead: 4, CacheWrite: 3, CacheWrite1h: 7}) {
		t.Fatalf("bedrock %+v %v", got, ok)
	}
	for name, usage := range map[string]string{
		"more hour writes than writes": `{"inputTokens":6,"cacheWriteInputTokens":2,"outputTokens":5,"cacheDetails":[{"ttl":"1h","inputTokens":7}]}`,
		"unknown time to live":         `{"inputTokens":6,"cacheWriteInputTokens":7,"outputTokens":5,"cacheDetails":[{"ttl":"24h","inputTokens":7}]}`,
		"uncounted detail":             `{"inputTokens":6,"cacheWriteInputTokens":7,"outputTokens":5,"cacheDetails":[{"ttl":"1h"}]}`,
	} {
		if _, ok := bedrockUsage(decodeNumbers(t, usage)); ok {
			t.Errorf("bedrock %s accepted", name)
		}
	}
	// Without the hour price the measurement is not priced; with it, it is.
	rate := config.QuotaRate{InputUSDPerMillion: "3", OutputUSDPerMillion: "15", CacheReadUSDPerMillion: "0.3", CacheWriteUSDPerMillion: "3.75"}
	if quotaPriced(&rate, &got) {
		t.Fatal("hour writes priced without their price")
	}
	rate.CacheWrite1hUSDPerMillion = "6"
	if !quotaPriced(&rate, &got) {
		t.Fatal("hour writes not priced with their price")
	}
}

func TestQuotaImageTokenDetailsCountOnlyForApprovedImages(t *testing.T) {
	openai := `{"prompt_tokens":900,"completion_tokens":5,"total_tokens":905,"prompt_tokens_details":{"image_tokens":850}}`
	if _, ok := quotaOpenAIUsage(decodeNumbers(t, openai), false, false); ok {
		t.Fatal("image tokens on a text request accepted")
	}
	if got, ok := quotaOpenAIUsage(decodeNumbers(t, openai), false, true); !ok || got != (config.QuotaTokens{Input: 900, Output: 5}) {
		t.Fatalf("approved image tokens %+v %v", got, ok)
	}
	// The same detail spelled as a modality map (seen live).
	multimodal := `{"prompt_tokens":26,"completion_tokens":5,"total_tokens":31,"prompt_tokens_details":{"cached_tokens":0,"multimodal_tokens":{"image":4}}}`
	if _, ok := quotaOpenAIUsage(decodeNumbers(t, multimodal), false, false); ok {
		t.Fatal("multimodal image tokens on a text request accepted")
	}
	if _, ok := quotaOpenAIUsage(decodeNumbers(t, multimodal), false, true); !ok {
		t.Fatal("approved multimodal image tokens refused")
	}
	if _, ok := quotaOpenAIUsage(decodeNumbers(t, strings.Replace(multimodal, `"image":4`, `"audio":4`, 1)), false, true); ok {
		t.Fatal("multimodal audio tokens accepted")
	}
	gemini := `{"promptTokenCount":268,"candidatesTokenCount":5,"totalTokenCount":273,"promptTokensDetails":[{"modality":"TEXT","tokenCount":10},{"modality":"IMAGE","tokenCount":258}]}`
	if _, ok := quotaGeminiUsage(decodeNumbers(t, gemini), false); ok {
		t.Fatal("image modality on a text request accepted")
	}
	if _, ok := quotaGeminiUsage(decodeNumbers(t, gemini), true); !ok {
		t.Fatal("approved image modality refused")
	}
	for name, usage := range map[string]string{
		"video modality":    strings.Replace(gemini, `"IMAGE"`, `"VIDEO"`, 1),
		"details off total": strings.Replace(gemini, `"tokenCount":258`, `"tokenCount":250`, 1),
		"image output":      `{"promptTokenCount":10,"candidatesTokenCount":5,"totalTokenCount":15,"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":5}]}`,
	} {
		if _, ok := quotaGeminiUsage(decodeNumbers(t, usage), true); ok {
			t.Errorf("gemini %s accepted", name)
		}
	}
}

func TestQuotaImagesAndLongContextTiersWithPostgres(t *testing.T) {
	u := newDialectUpstream(t)
	db, url := isolatedPostgresStore(t)
	conn := reviewQuotaConnection(t, url)
	base := quotaMatrixBase(t, u, true)
	// The fake answers 10 prompt tokens (4 cached) and 5 output tokens.
	// openai: a tier from 5 input tokens and an image ceiling of 1600.
	// anthropic: no image ceiling.
	for i := range base.Rates {
		switch base.Rates[i].ProviderID {
		case "up-openai":
			base.Rates[i].LongContext = &config.QuotaLongContext{ThresholdTokens: 5, InputUSDPerMillion: "2", OutputUSDPerMillion: "4", CacheReadUSDPerMillion: "1"}
			base.Rates[i].ImageInputTokens, base.Rates[i].MaxImages, base.Rates[i].ImageURLs = 1600, 2, true
		}
	}
	image := `{"model":"m","max_tokens":64,"messages":[{"role":"user","content":[{"type":"text","text":"What is this?"},{"type":"image_url","image_url":{"url":"https://example.invalid/x.png","detail":"high"}}]}]}`
	s := quotaServer(t, u, "chat", "openai", db, url, base)
	got := sendIngress(s, "POST", "/v1/chat/completions", image)
	id := got.Header().Get("X-Gateway-Quota-Reservation")
	if got.Code != 200 || id == "" {
		t.Fatalf("approved image refused: %d %s", got.Code, got.Body.String())
	}
	var reserved int64
	if err := conn.QueryRow(context.Background(), `SELECT reserved_tokens FROM gateway_quota_reservations WHERE id=$1`, id).Scan(&reserved); err != nil {
		t.Fatal(err)
	}
	// The input bound plus one image at its ceiling, plus the output limit.
	if want := int64(len(image)) + 1024*1 + 4096 + 1600 + 64; reserved != want {
		t.Fatalf("reserved %d tokens, want %d", reserved, want)
	}
	// 10 prompt tokens cross the tier of 5: 6 at 2, 4 cached at 1, 5 at 4.
	if state, units := quotaState(t, conn, id); state != "settled" || units == nil || *units != 6*2_000_000+4*1_000_000+5*4_000_000 {
		t.Fatalf("long-context settlement %s %v", state, units)
	}
	three := strings.Replace(image, `{"type":"image_url"`, `{"type":"image_url","image_url":{"url":"https://example.invalid/a.png"}},{"type":"image_url","image_url":{"url":"https://example.invalid/b.png"}},{"type":"image_url"`, 1)
	if got := sendIngress(s, "POST", "/v1/chat/completions", three); got.Code != 422 || !strings.Contains(got.Body.String(), "image_ceiling_not_approved_or_exceeded") {
		t.Fatalf("three images over max_images=2: %d %s", got.Code, got.Body.String())
	}
	a := quotaServer(t, u, "chat", "anthropic", db, url, base)
	calls := u.count()
	if got := sendIngress(a, "POST", "/v1/chat/completions", image); got.Code != 422 || u.count() != calls {
		t.Fatalf("image without a ceiling: %d %s", got.Code, got.Body.String())
	}
}
