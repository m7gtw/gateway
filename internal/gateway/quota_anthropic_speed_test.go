package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Shape and counters of the current live Messages response,
// with synthetic identity/content. The empty inference_geo is an already
// accepted synthetic substitution: the live geography value was masked.
// Standard speed uses the approved text rate; fast speed has a separate price and must keep its reservation.
// Contract: https://platform.claude.com/docs/en/build-with-claude/fast-mode
const quotaAnthropicStandardAnswer = `{"id":"msg_synthetic","type":"message","role":"assistant","model":"claude-haiku-4-5-20251001","content":[{"type":"text","text":"synthetic"}],"stop_reason":"end_turn","stop_sequence":null,"container":null,"stop_details":null,"diagnostics":null,"usage":{"input_tokens":12,"output_tokens":4,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0},"service_tier":"standard","inference_geo":"","speed":"standard"}}`

// The cache-write response observed after exposing only the bounded geographic
// enum. Identity and content are synthetic; usage categories/counters are exact.
// not_available denotes no inference geography, not an unknown regional charge:
// https://platform.claude.com/docs/en/manage-claude/usage-cost-analytics-api
const quotaAnthropicLegacyCacheAnswer = `{"id":"msg_synthetic_cache","type":"message","role":"assistant","model":"claude-haiku-4-5-20251001","content":[{"type":"text","text":"synthetic"}],"stop_reason":"end_turn","stop_sequence":null,"container":null,"stop_details":null,"diagnostics":null,"usage":{"input_tokens":11,"output_tokens":4,"cache_creation_input_tokens":12026,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":12026},"service_tier":"standard","inference_geo":"not_available","speed":"standard"}}`

func TestQuotaAnthropicUnavailableGeoOneHourCacheProof(t *testing.T) {
	assertQuotaAnthropicNativeAndTranslatedProof(t, decodeNumbers(t, quotaAnthropicLegacyCacheAnswer), true, config.QuotaTokens{Input: 12037, Output: 4, CacheWrite1h: 12026})
}

func TestQuotaAnthropicSpeedNativeAndTranslatedProof(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edit  func(map[string]any)
		known bool
	}{
		{"standard", func(map[string]any) {}, true},
		{"legacy_absent", func(u map[string]any) { delete(u, "speed") }, true},
		{"null", func(u map[string]any) { u["speed"] = nil }, true},
		{"global_geo", func(u map[string]any) { u["inference_geo"] = "global" }, true},
		{"null_geo", func(u map[string]any) { u["inference_geo"] = nil }, true},
		{"legacy_unavailable_geo", func(u map[string]any) { u["inference_geo"] = "not_available" }, true},
		{"unknown_geo", func(u map[string]any) { u["inference_geo"] = "future" }, false},
		{"whitespace_geo", func(u map[string]any) { u["inference_geo"] = "not_available " }, false},
		{"case_geo", func(u map[string]any) { u["inference_geo"] = "NOT_AVAILABLE" }, false},
		{"fast", func(u map[string]any) { u["speed"] = "fast" }, false},
		{"unknown", func(u map[string]any) { u["speed"] = "future" }, false},
		{"empty", func(u map[string]any) { u["speed"] = "" }, false},
		{"numeric", func(u map[string]any) { u["speed"] = json.Number("0") }, false},
		{"bool", func(u map[string]any) { u["speed"] = false }, false},
		{"object", func(u map[string]any) { u["speed"] = map[string]any{} }, false},
		{"array", func(u map[string]any) { u["speed"] = []any{} }, false},
		{"regional", func(u map[string]any) { u["inference_geo"] = "us" }, false},
		{"malformed_geo", func(u map[string]any) { u["inference_geo"] = false }, false},
		{"hosted_tool", func(u map[string]any) { u["server_tool_use"] = map[string]any{"web_search_requests": json.Number("1")} }, false},
		{"missing_input", func(u map[string]any) { delete(u, "input_tokens") }, false},
		{"missing_output", func(u map[string]any) { delete(u, "output_tokens") }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := decodeNumbers(t, quotaAnthropicStandardAnswer)
			usage := body["usage"].(map[string]any)
			tc.edit(usage)
			assertQuotaAnthropicNativeAndTranslatedProof(t, body, tc.known, config.QuotaTokens{Input: 12, Output: 4})
		})
	}
}

func assertQuotaAnthropicNativeAndTranslatedProof(t *testing.T, body map[string]any, known bool, want config.QuotaTokens) {
	t.Helper()
	usage := body["usage"].(map[string]any)
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	newQuota := func() *quotaRequest {
		return &quotaRequest{profile: "messages", reservation: &store.QuotaReservation{UpstreamModel: "claude-haiku-4-5-20251001"}}
	}
	check := func(name string, q *quotaRequest) {
		t.Helper()
		if q.responseValid != known || known && (q.tokens() == nil || *q.tokens() != want) || !known && q.tokens() != nil {
			t.Fatalf("%s valid=%v tokens=%+v", name, q.responseValid, q.tokens())
		}
	}
	q := newQuota()
	observeQuotaResponse(&usageState{quota: q}, raw)
	check("native JSON", q)
	meter := &providerMeter{}
	anthropicMeasure(meter, raw)
	q = newQuota()
	q.meter = meter
	q.useMeter()
	check("translated JSON", q)
	// message_delta counters are cumulative. Keep output_tokens absent
	// when testing that inverse, rather than inventing a final count.
	initial := make(map[string]any, len(usage))
	for key, value := range usage {
		initial[key] = value
	}
	if _, exists := initial["output_tokens"]; exists {
		initial["output_tokens"] = json.Number("0")
	}
	start, _ := json.Marshal(map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_synthetic", "type": "message", "role": "assistant", "model": body["model"], "content": []any{}, "usage": initial}})
	delta, _ := json.Marshal(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn"}, "usage": usage})
	events := []string{string(start), `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"synthetic"}}`, `{"type":"content_block_stop","index":0}`, string(delta), `{"type":"message_stop"}`}
	var wire strings.Builder
	var translated anthropicStreamMeter
	for _, event := range events {
		parsed := decodeNumbers(t, event)
		wire.WriteString(sseEvent(parsed["type"].(string), event))
		translated.event([]byte(event))
	}
	q = newQuota()
	got := httptest.NewRecorder()
	copyStreamWithUsage(context.Background(), got, strings.NewReader(wire.String()), "messages", nil, q)
	if got.Body.String() != wire.String() {
		t.Fatal("observer changed native SSE bytes")
	}
	check("native SSE", q)
	meter = &providerMeter{}
	translated.prove(meter)
	q = newQuota()
	q.meter = meter
	q.useMeter()
	check("translated SSE", q)
}
