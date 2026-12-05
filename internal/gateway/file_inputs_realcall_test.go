package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The real-call plan: through the gateway to the Gemini API, a
// Chat Completions request with a whole six-page PDF and the same request
// for pages 3-4, then the slice through the Interactions API, streamed.
// It runs only with GATEWAY_FILE_INPUTS_REAL_GEMINI=1, GEMINI_API_KEY in the
// environment and GATEWAY_FILE_INPUTS_FILE_URI naming a PDF of six pages uploaded
// to the Files API with that key (about 4,700 input and 20 output tokens
// in all on gemini-3.5-flash-lite). Only run it when a paid call is
// authorized. The hermetic tests in file_inputs_test.go and
// gemini_interactions_test.go replay the shapes this run returned on
// 2026-11-25.
func TestFileSlicingRealCallPlan(t *testing.T) {
	if os.Getenv("GATEWAY_FILE_INPUTS_REAL_GEMINI") != "1" {
		t.Skip("set GATEWAY_FILE_INPUTS_REAL_GEMINI=1 for the paid run")
	}
	uri := os.Getenv("GATEWAY_FILE_INPUTS_FILE_URI")
	if os.Getenv("GEMINI_API_KEY") == "" || !strings.HasPrefix(uri, config.GeminiFilePrefixes[0]) {
		t.Fatal("GEMINI_API_KEY and GATEWAY_FILE_INPUTS_FILE_URI are required for the real run")
	}
	s := fixture(t)
	c := s.config.Load()
	c.Providers = append(c.Providers, config.Provider{ID: "g", Protocol: "gemini", BaseURL: "https://generativelanguage.googleapis.com", APIKeyEnv: "GEMINI_API_KEY"})
	c.Models[0].Targets = []config.Target{{Provider: "g", Model: geminiPlanModel}}
	c.Features["gemini_file_inputs"], c.Features["gemini_interactions"], c.Features["stream_usage"] = true, true, true
	c.FileInputs.ReferencePrefixes = []string{config.GeminiFilePrefixes[0]}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	post := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			// An error body names no credential; keep it short.
			t.Fatalf("%s: HTTP %d %.300s", path, w.Code, w.Body.String())
		}
		return w
	}
	prompt := func(file string) int64 {
		body := `{"model":"public","max_completion_tokens":40,"reasoning_effort":"low","messages":[{"role":"user","content":[{"type":"text","text":"List the page marker words you can see, comma separated."},{"type":"file","file":` + file + `}]}]}`
		var answer struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
			Usage struct {
				PromptTokens int64 `json:"prompt_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(post("/v1/chat/completions", body).Body.Bytes(), &answer); err != nil || len(answer.Choices) != 1 {
			t.Fatalf("chat answer: %v", err)
		}
		t.Logf("chat %s: %d prompt tokens, answer %q", file[strings.Index(file, `"format"`):], answer.Usage.PromptTokens, answer.Choices[0].Message.Content)
		return answer.Usage.PromptTokens
	}
	whole := prompt(`{"file_id":"` + uri + `","format":"application/pdf"}`)
	sliced := prompt(`{"file_id":"` + uri + `","format":"application/pdf","document_metadata":{"start_page":3,"end_page":4}}`)
	if sliced <= 0 || sliced*2 >= whole {
		t.Fatalf("the slice was not billed as a slice: whole %d, pages 3-4 %d", whole, sliced)
	}

	c.Models[0].Capabilities = []string{"interactions"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	interaction := `{"model":"public","stream":true,"input":[{"type":"text","text":"List the page marker words you can see, comma separated."},{"type":"document","uri":"` + uri + `","mime_type":"application/pdf","resolution":"low","processing":{"type":"static","page_options":{"start_page":3,"end_page":4}}}],"generation_config":{"max_output_tokens":40,"thinking_level":"minimal"}}`
	stream := post("/v1beta/interactions", interaction).Body.String()
	if !strings.Contains(stream, wrappedInteractionPrefix) || !strings.Contains(stream, "interaction.completed") {
		t.Fatalf("interaction stream: %.400s", stream)
	}
	v := &valuationAttempt{rate: geminiPlanRate(), attempts: 1, profile: "interactions", images: true}
	result := copyStreamWithUsage(t.Context(), httptest.NewRecorder(), strings.NewReader(stream), "interactions", v)
	valued := store.EvaluateUsage(store.UsageEvent{Status: 200, Tokens: v.tokens}, v.rate, v.reason)
	amount := "-"
	if valued.AmountUSD != nil {
		amount = *valued.AmountUSD
	}
	t.Logf("interaction stream: %s, %d input and %d output tokens, %s/%s, %s USD", result.Status, deref(result.InputTokens), deref(result.OutputTokens), valued.State, valued.Reason, amount)
	if result.Status != "reported" || valued.State != "known" || deref(result.InputTokens) >= whole/2 {
		t.Fatalf("interaction stream: %+v valued %s/%s", result, valued.State, valued.Reason)
	}
	// The stored interaction is deleted through its signed ID.
	start := strings.Index(stream, wrappedInteractionPrefix)
	id := stream[start : start+strings.IndexByte(stream[start:], '"')]
	r := httptest.NewRequest("DELETE", "/v1beta/interactions/"+id, nil)
	r.Header.Set("Authorization", "Bearer "+testToken)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("delete: HTTP %d %.200s", w.Code, w.Body.String())
	}
}

func deref(v *int64) int64 {
	if v == nil {
		return -1
	}
	return *v
}
