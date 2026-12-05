package gateway

import (
	"bytes"
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/store"
)

// A real gemini-3.5-flash-lite stream (2026-11-15) whose maxOutputTokens was
// spent on reasoning: one event, no candidatesTokenCount, a closing total.
const geminiOmittedCandidatesEvent = `data: {"candidates": [{"content": {"parts": [{"text": "","thoughtSignature": "EmIKYAFpFH0T"}],"role": "model"},"finishReason": "MAX_TOKENS","index": 0}],"usageMetadata": {"promptTokenCount": 5,"totalTokenCount": 5,"promptTokensDetails": [{"modality": "TEXT","tokenCount": 5}],"serviceTier": "standard"},"modelVersion": "gemini-3.5-flash-lite","responseId": "r"}` + "\r\n\r\n"

func TestGeminiStreamOmittedCandidatesIsAProvenZero(t *testing.T) {
	v := &valuationAttempt{rate: geminiPlanRate(), attempts: 1, profile: "generate_content"}
	res := copyStreamWithUsage(context.Background(), httptest.NewRecorder(), strings.NewReader(geminiOmittedCandidatesEvent), "generate_content", v)
	if res.Status != "reported" || res.InputTokens == nil || *res.InputTokens != 5 || res.OutputTokens == nil || *res.OutputTokens != 0 {
		t.Fatalf("stream result %+v", res)
	}
	u := &usageState{valuation: v}
	rate, reason, tokens := u.valuationInputs()
	valued := store.EvaluateUsage(store.UsageEvent{Status: 200, Tokens: tokens}, rate, reason)
	if valued.State != "known" || valued.AmountUSD == nil {
		t.Fatalf("valuation %s/%s", valued.State, valued.Reason)
	}
	// The non-streamed answer of the same body values the same.
	j := bytes.TrimPrefix(bytes.TrimSpace([]byte(geminiOmittedCandidatesEvent)), []byte("data: "))
	v2 := &valuationAttempt{rate: geminiPlanRate(), attempts: 1, profile: "generate_content"}
	u2 := &usageState{valuation: v2}
	markValuationResponse(u2, j)
	r2, reason2, tokens2 := u2.valuationInputs()
	valued2 := store.EvaluateUsage(store.UsageEvent{Status: 200, Tokens: tokens2}, r2, reason2)
	if valued2.AmountUSD == nil || *valued2.AmountUSD != *valued.AmountUSD {
		t.Fatalf("stream %v vs json %v", valued.AmountUSD, valued2.AmountUSD)
	}
}

func TestGeminiStreamOmittedCandidatesNeedsAClosingTotal(t *testing.T) {
	for name, event := range map[string]string{
		"total does not close": strings.Replace(geminiOmittedCandidatesEvent, `"totalTokenCount": 5`, `"totalTokenCount": 9`, 1),
		"no total":             strings.Replace(geminiOmittedCandidatesEvent, `"totalTokenCount": 5,`, ``, 1),
	} {
		v := &valuationAttempt{rate: geminiPlanRate(), attempts: 1, profile: "generate_content"}
		res := copyStreamWithUsage(context.Background(), httptest.NewRecorder(), strings.NewReader(event), "generate_content", v)
		if res.Status == "reported" && res.OutputTokens != nil {
			t.Fatalf("%s: output proven as %d", name, *res.OutputTokens)
		}
	}
}
