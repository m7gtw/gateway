package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

// The real-call plan: one standard and one flex
// request on a cheap Gemini model, JSON and streamed, each answer valued
// and measured for the budget with the cost map's prices. By default it
// runs against a mock that answers in the shapes the API answered on
// 2026-11-15, and again with the tier only in the JSON header; GATEWAY_TIER_REAL_GEMINI=1 with GEMINI_API_KEY
// in the environment sends the same four requests to the Gemini API
// instead (about 6 input and at most 4 output tokens each). Only run it
// that way when a paid call is authorized.

// geminiPlanModel is the cheapest current text model in the cost map
// (gemini-2.5-flash-lite answers 404 to new users since 2026-11).
const geminiPlanModel = "gemini-3.5-flash-lite"

// geminiPlanRate is gemini/gemini-3.5-flash-lite in the community cost map
// (2026-11-15), USD per million tokens: standard 0.30 / 2.50, flex 0.15 / 1.25,
// priority 0.54 / 4.50.
func geminiPlanRate() *store.RateSnapshot {
	return &store.RateSnapshot{ModelID: geminiPlanModel, Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "0.3", OutputPerMillion: "2.5", CacheReadPerMillion: "0.03",
		ServiceTiers: map[string]store.RateSnapshotServiceTier{
			"flex":     {InputPerMillion: "0.15", OutputPerMillion: "1.25", CacheReadPerMillion: "0.02", Source: "cost_map"},
			"priority": {InputPerMillion: "0.54", OutputPerMillion: "4.5", CacheReadPerMillion: "0.05", Source: "cost_map"},
		}}
}

func geminiPlanRequest(tier string) []byte {
	body := `{"contents":[{"role":"user","parts":[{"text":"Reply with OK."}]}],"generationConfig":{"maxOutputTokens":4,"thinkingConfig":{"thinkingLevel":"minimal"}}`
	if tier != "" {
		body += `,"serviceTier":"` + tier + `"`
	}
	return []byte(body + `}`)
}

// geminiPlanMock answers like the Gemini API did on 2026-11-15
// (gemini-3.5-flash-lite): the tier in usageMetadata.serviceTier in JSON
// and streams, and x-gemini-service-tier on JSON answers only. With
// headerOnly the JSON usage omits the tier, so only the header (the
// Fallback) names it.
func geminiPlanMock(headerOnly bool) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		tier := "standard"
		if bytes.Contains(body, []byte(`"serviceTier":"flex"`)) {
			tier = "flex"
		}
		stream := strings.Contains(r.URL.Path, "streamGenerateContent")
		named := `,"serviceTier":"` + tier + `"`
		if headerOnly && !stream {
			named = ""
		}
		usage := `{"promptTokenCount":6,"candidatesTokenCount":1,"totalTokenCount":7,"promptTokensDetails":[{"modality":"TEXT","tokenCount":6}]` + named + `}`
		answer := `{"candidates":[{"content":{"parts":[{"text":"OK"}],"role":"model"},"finishReason":"STOP","index":0}],"usageMetadata":` + usage + `,"modelVersion":"` + geminiPlanModel + `","responseId":"r"}`
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: "+answer+"\r\n\r\n")
			return
		}
		w.Header().Set("x-gemini-service-tier", tier)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer)
	}))
}

func TestGeminiTierRealCallPlan(t *testing.T) {
	if os.Getenv("GATEWAY_TIER_REAL_GEMINI") == "1" {
		key := os.Getenv("GEMINI_API_KEY")
		if key == "" {
			t.Fatal("GEMINI_API_KEY is required for the real run")
		}
		runGeminiTierPlan(t, "https://generativelanguage.googleapis.com/v1beta", key)
		return
	}
	for _, headerOnly := range []bool{false, true} {
		mock := geminiPlanMock(headerOnly)
		runGeminiTierPlan(t, mock.URL+"/v1beta", "mock")
		mock.Close()
	}
}

func runGeminiTierPlan(t *testing.T, base, key string) {
	client := &http.Client{Timeout: 30 * time.Second}
	for _, tier := range []string{"", "flex"} {
		for _, stream := range []bool{false, true} {
			method := "generateContent"
			if stream {
				method = "streamGenerateContent?alt=sse"
			}
			request, err := http.NewRequest(http.MethodPost, base+"/models/"+geminiPlanModel+":"+method, bytes.NewReader(geminiPlanRequest(tier)))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("x-goog-api-key", key)
			response, err := client.Do(request)
			if err != nil {
				t.Fatalf("tier %q stream %t: %v", tier, stream, err)
			}
			body, _ := io.ReadAll(response.Body)
			response.Body.Close()
			if response.StatusCode != http.StatusOK {
				// The body of an error names no credential; keep it short.
				t.Fatalf("tier %q stream %t: HTTP %d %.300s", tier, stream, response.StatusCode, body)
			}
			requested := valuationRequestedTier("generate_content", geminiPlanRequest(tier))
			v := &valuationAttempt{rate: geminiPlanRate(), attempts: 1, profile: "generate_content", requestedTier: requested}
			u := &usageState{valuation: v}
			// The budget measurement of the same answer: the
			// request reserves at its tier, the answer settles at it.
			var asked map[string]any
			_ = json.Unmarshal(geminiPlanRequest(tier), &asked)
			reserved, _ := quotaGeminiRequestedTier(asked)
			quota := &quotaRequest{profile: "generate_content", reservation: &store.QuotaReservation{UpstreamModel: geminiPlanModel}, requestedTier: reserved}
			budget := &usageState{quota: quota}
			if stream {
				result := copyStreamWithUsage(context.Background(), httptest.NewRecorder(), bytes.NewReader(body), "generate_content", v, quota)
				if result.Status != "reported" {
					t.Fatalf("tier %q stream: status %q", tier, result.Status)
				}
			} else {
				u.noteGeminiHeaderTier(response.Header.Values(geminiServiceTierHeader))
				budget.noteGeminiHeaderTier(response.Header.Values(geminiServiceTierHeader))
				markValuationResponse(u, body)
				observeQuotaResponse(budget, body)
			}
			if measured := quota.tokens(); !quota.responseValid || measured == nil || measured.ServiceTier != tier {
				t.Errorf("tier %q stream %t: budget measurement %+v valid %t", tier, stream, measured, quota.responseValid)
			}
			rate, reason, tokens := u.valuationInputs()
			valued := store.EvaluateUsage(store.UsageEvent{Status: 200, Tokens: tokens}, rate, reason)
			amount := "-"
			if valued.AmountUSD != nil {
				amount = *valued.AmountUSD
			}
			reported := ""
			if tokens != nil {
				reported = tokens.ServiceTier
			}
			t.Logf("tier %q stream %t: header tier %q, usage tier %q, %s/%s, %s USD", tier, stream, response.Header.Get("x-gemini-service-tier"), reported, valued.State, valued.Reason, amount)
			if valued.State != "known" || reported != tier {
				t.Errorf("tier %q stream %t: %s/%s with usage tier %q", tier, stream, valued.State, valued.Reason, reported)
			}
		}
	}
}
