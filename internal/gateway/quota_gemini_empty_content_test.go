package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/store"
)

// A real gemini-3.5-flash-lite JSON answer (2026-11-19) that spent
// maxOutputTokens: 4 before any text: "content": {} and no
// candidatesTokenCount, with a total that closes on the prompt.
const geminiEmptyContentAnswer = `{"candidates":[{"content":{},"finishReason":"MAX_TOKENS","index":0}],"usageMetadata":{"promptTokenCount":5,"totalTokenCount":5,"promptTokensDetails":[{"modality":"TEXT","tokenCount":5}],"serviceTier":"standard"},"modelVersion":"gemini-3.5-flash-lite","responseId":"r"}`

func decodeGeminiAnswer(t *testing.T, raw string) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var body map[string]any
	if err := decoder.Decode(&body); err != nil {
		t.Fatal(err)
	}
	return body
}

// The budget measurement used to refuse the empty content and kept the whole
// reservation unknown although the usage proves zero output.
func TestGeminiEmptyContentAnswerIsABudgetMeasurement(t *testing.T) {
	tokens, ok := quotaJSONResponse("generate_content", "gemini-3.5-flash-lite", decodeGeminiAnswer(t, geminiEmptyContentAnswer), nil, false)
	if !ok || tokens.Input != 5 || tokens.Output != 0 {
		t.Fatalf("measurement %+v valid %v", tokens, ok)
	}
	for name, raw := range map[string]string{
		// The usage must still prove the output.
		"total does not close": strings.Replace(geminiEmptyContentAnswer, `"totalTokenCount":5`, `"totalTokenCount":9`, 1),
		// Only an empty object, or one with the model role, is an empty answer.
		"user role":     strings.Replace(geminiEmptyContentAnswer, `"content":{}`, `"content":{"role":"user"}`, 1),
		"unknown field": strings.Replace(geminiEmptyContentAnswer, `"content":{}`, `"content":{"other":1}`, 1),
		"empty parts":   strings.Replace(geminiEmptyContentAnswer, `"content":{}`, `"content":{"parts":[]}`, 1),
	} {
		if _, ok := quotaJSONResponse("generate_content", "gemini-3.5-flash-lite", decodeGeminiAnswer(t, raw), nil, false); ok {
			t.Fatalf("%s: accepted as a measurement", name)
		}
	}
	model := strings.Replace(geminiEmptyContentAnswer, `"content":{}`, `"content":{"role":"model"}`, 1)
	if _, ok := quotaJSONResponse("generate_content", "gemini-3.5-flash-lite", decodeGeminiAnswer(t, model), nil, false); !ok {
		t.Fatal("empty model content refused")
	}
}

// The budget stream observation: the same answer as the finishing event is
// final usage, and an empty chunk before the text no
// longer invalidates a stream that then finishes with proven usage.
func TestGeminiEmptyContentStreamEventIsABudgetMeasurement(t *testing.T) {
	observation := func() *quotaStreamObservation {
		return &quotaStreamObservation{request: &quotaRequest{profile: "generate_content", reservation: &store.QuotaReservation{UpstreamModel: "gemini-3.5-flash-lite"}}}
	}
	q := observation()
	q.observe([]byte(geminiEmptyContentAnswer), "")
	if q.invalid || !q.finished || !q.usageSeen || q.tokens.Input != 5 || q.tokens.Output != 0 {
		t.Fatalf("finishing event: invalid %t finished %t usage %t tokens %+v", q.invalid, q.finished, q.usageSeen, q.tokens)
	}
	q = observation()
	for _, event := range []string{
		`{"candidates":[{"content":{},"index":0}],"modelVersion":"gemini-3.5-flash-lite","responseId":"r"}`,
		`{"candidates":[{"content":{"parts":[{"text":"Hi"}],"role":"model"},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7},"modelVersion":"gemini-3.5-flash-lite","responseId":"r"}`,
	} {
		q.observe([]byte(event), "")
	}
	if q.invalid || !q.finished || !q.usageSeen || q.tokens.Input != 5 || q.tokens.Output != 2 {
		t.Fatalf("empty chunk then text: invalid %t finished %t usage %t tokens %+v", q.invalid, q.finished, q.usageSeen, q.tokens)
	}
	// An empty chunk after the finish still invalidates the stream.
	q.observe([]byte(`{"candidates":[{"content":{},"index":0}],"modelVersion":"gemini-3.5-flash-lite","responseId":"r"}`), "")
	if !q.invalid {
		t.Fatal("chunk after the finish accepted")
	}
}
