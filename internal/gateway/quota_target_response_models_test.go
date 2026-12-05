package gateway

import (
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// A provider that answers an alias with its dated snapshot (OpenAI answers
// gpt-4o-mini as gpt-4o-mini-2024-07-18) settles a token-only reservation
// only when the target declares that snapshot; an undeclared one
// stays unproven, and a budget keeps its approved rate's rule.
func TestTokenOnlyReservationAcceptsDeclaredSnapshot(t *testing.T) {
	chunks := []string{
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o-mini-2024-07-18","service_tier":"default","system_fingerprint":"fp","choices":[{"index":0,"delta":{"role":"assistant","content":"","refusal":null},"logprobs":null,"finish_reason":null}],"usage":null,"obfuscation":"a"}`,
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o-mini-2024-07-18","service_tier":"default","system_fingerprint":"fp","choices":[{"index":0,"delta":{"content":"Ok"},"logprobs":null,"finish_reason":null}],"usage":null,"obfuscation":"b"}`,
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o-mini-2024-07-18","service_tier":"default","system_fingerprint":"fp","choices":[{"index":0,"delta":{},"logprobs":null,"finish_reason":"stop"}],"usage":null,"obfuscation":"c"}`,
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o-mini-2024-07-18","service_tier":"default","system_fingerprint":"fp","choices":[],"usage":{"prompt_tokens":11,"completion_tokens":1,"total_tokens":12,"prompt_tokens_details":{"cached_tokens":0,"audio_tokens":0},"completion_tokens_details":{"reasoning_tokens":0,"audio_tokens":0,"accepted_prediction_tokens":0,"rejected_prediction_tokens":0}},"obfuscation":"d"}`,
		`[DONE]`,
	}
	run := func(declared []string, rate *config.QuotaRate) *quotaStreamObservation {
		q := &quotaStreamObservation{request: &quotaRequest{profile: "chat", reservation: &store.QuotaReservation{UpstreamModel: "gpt-4o-mini", ResponseModels: declared, Rate: rate}}}
		for _, c := range chunks {
			q.observe([]byte(c), "")
		}
		return q
	}
	if q := run(nil, nil); !q.invalid {
		t.Fatal("an undeclared snapshot must stay unproven")
	}
	if q := run([]string{"gpt-4o-mini-2024-07-18"}, nil); q.invalid || !q.usageSeen || q.tokens.Input != 11 || q.tokens.Output != 1 {
		t.Fatalf("declared snapshot: invalid=%v usage=%v tokens=%+v", q.invalid, q.usageSeen, q.tokens)
	}
	if q := run([]string{"gpt-4o-mini-2025-01-01"}, nil); !q.invalid {
		t.Fatal("another snapshot than the declared one must stay unproven")
	}
	rate := &config.QuotaRate{Model: "gpt-4o-mini", InputUSDPerMillion: "1", OutputUSDPerMillion: "2"}
	if q := run([]string{"gpt-4o-mini-2024-07-18"}, rate); !q.invalid {
		t.Fatal("a budget reservation keeps the approved rate's response_models")
	}
	// The JSON profile reads the same proof.
	body := `{"id":"x","object":"chat.completion","created":1,"model":"gpt-4o-mini-2024-07-18","choices":[{"index":0,"message":{"role":"assistant","content":"Ok","refusal":null},"logprobs":null,"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":1,"total_tokens":12},"service_tier":"default","system_fingerprint":"fp"}`
	obj, err := quotaJSONObject([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := quotaJSONResponse("chat", "gpt-4o-mini", obj, config.QuotaResponseModelRate(nil, "gpt-4o-mini", nil), false); ok {
		t.Fatal("JSON: an undeclared snapshot must stay unproven")
	}
	if tok, ok := quotaJSONResponse("chat", "gpt-4o-mini", obj, config.QuotaResponseModelRate(nil, "gpt-4o-mini", []string{"gpt-4o-mini-2024-07-18"}), false); !ok || tok.Input != 11 {
		t.Fatalf("JSON declared snapshot: ok=%v tokens=%+v", ok, tok)
	}
}
