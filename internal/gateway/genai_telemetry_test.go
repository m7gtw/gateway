package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
)

type exportedSpan struct {
	Name         string `json:"name"`
	Kind         int    `json:"kind"`
	ParentSpanID string `json:"parentSpanId"`
	Status       *struct {
		Code int `json:"code"`
	} `json:"status"`
	Attributes []struct {
		Key   string `json:"key"`
		Value struct {
			StringValue string `json:"stringValue"`
			IntValue    string `json:"intValue"`
			BoolValue   *bool  `json:"boolValue"`
			ArrayValue  *struct {
				Values []struct {
					StringValue string `json:"stringValue"`
				} `json:"values"`
			} `json:"arrayValue"`
		} `json:"value"`
	} `json:"attributes"`
}

func (s exportedSpan) attr(key string) (string, bool) {
	for _, a := range s.Attributes {
		if a.Key != key {
			continue
		}
		switch {
		case a.Value.ArrayValue != nil:
			parts := []string{}
			for _, v := range a.Value.ArrayValue.Values {
				parts = append(parts, v.StringValue)
			}
			return "[" + strings.Join(parts, ",") + "]", true
		case a.Value.IntValue != "":
			return a.Value.IntValue, true
		case a.Value.BoolValue != nil:
			if *a.Value.BoolValue {
				return "true", true
			}
			return "false", true
		}
		return a.Value.StringValue, true
	}
	return "", false
}

// captureSpans runs one request through a gateway whose tracer exports
// OTLP JSON to an in-process collector and returns the spans and raw body.
func captureSpans(t *testing.T, s *Server, r *http.Request) ([]exportedSpan, string, *httptest.ResponseRecorder) {
	t.Helper()
	bodies := make(chan []byte, 8)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies <- b
	}))
	defer collector.Close()
	tracer, err := telemetry.NewTracer(collector.URL+"/v1/traces", telemetry.ProtocolJSON)
	if err != nil {
		t.Fatal(err)
	}
	s.SetTelemetry(nil, tracer)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := tracer.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	close(bodies)
	var spans []exportedSpan
	var raw strings.Builder
	for b := range bodies {
		raw.Write(b)
		var doc struct {
			ResourceSpans []struct {
				ScopeSpans []struct {
					Spans []exportedSpan `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"resourceSpans"`
		}
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		for _, rs := range doc.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				spans = append(spans, ss.Spans...)
			}
		}
	}
	return spans, raw.String(), w
}

func spanOfKind(t *testing.T, spans []exportedSpan, kind int) exportedSpan {
	t.Helper()
	for _, s := range spans {
		if s.Kind == kind {
			return s
		}
	}
	t.Fatalf("no span of kind %d in %+v", kind, spans)
	return exportedSpan{}
}

func TestGenAISpansFollowSemanticConventions(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","model":"upstream-model-2026","choices":[{"index":0,"message":{"role":"assistant","content":"answer-canary"},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":3}}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["session_tracking"] = true })
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"prompt-canary"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("X-Gateway-Session-Id", "conv-7")
	spans, raw, w := captureSpans(t, s, r)
	if w.Code != 200 {
		t.Fatalf("status %d %s", w.Code, w.Body.String())
	}
	for _, canary := range []string{"prompt-canary", "answer-canary", "upstream-secret", testToken} {
		if strings.Contains(raw, canary) {
			t.Fatalf("telemetry exported %q: %s", canary, raw)
		}
	}
	client := spanOfKind(t, spans, 3)
	if client.Name != "chat upstream-model" {
		t.Errorf("client span name = %q", client.Name)
	}
	host := strings.TrimPrefix(upstream.URL, "http://")
	host = host[:strings.LastIndex(host, ":")]
	for key, want := range map[string]string{"gen_ai.operation.name": "chat", "gen_ai.provider.name": "openai", "gen_ai.request.model": "upstream-model",
		"server.address": host, "gateway.provider.id": "a", "gateway.model.alias": "public", "gen_ai.conversation.id": "conv-7"} {
		if got, _ := client.attr(key); got != want {
			t.Errorf("client %s = %q, want %q", key, got, want)
		}
	}
	if _, ok := client.attr("server.port"); !ok {
		t.Error("client span lacks server.port")
	}
	// Usage lives on the server span only, so a trace counts it once.
	for _, key := range []string{"gen_ai.usage.input_tokens", "gen_ai.usage.output_tokens", "error.type"} {
		if v, ok := client.attr(key); ok {
			t.Errorf("client span carries %s=%s", key, v)
		}
	}
	server := spanOfKind(t, spans, 2)
	for key, want := range map[string]string{"gen_ai.operation.name": "chat", "gen_ai.provider.name": "openai", "gen_ai.request.model": "public",
		"gen_ai.response.model": "upstream-model-2026", "gen_ai.response.id": "chatcmpl-1", "gen_ai.response.finish_reasons": "[tool_calls]",
		"gen_ai.usage.input_tokens": "11", "gen_ai.usage.output_tokens": "7", "gen_ai.usage.cache_read.input_tokens": "3", "gen_ai.conversation.id": "conv-7"} {
		if got, _ := server.attr(key); got != want {
			t.Errorf("server %s = %q, want %q", key, got, want)
		}
	}
	if _, ok := server.attr("gen_ai.usage.reasoning.output_tokens"); ok {
		t.Error("unreported reasoning tokens must stay absent, not zero")
	}
}

func TestGenAIAttemptErrorType(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(429)
		_, _ = w.Write([]byte(`{"error":{"message":"slow down"}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"x"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	spans, _, w := captureSpans(t, s, r)
	if w.Code != 429 {
		t.Fatalf("status %d", w.Code)
	}
	client := spanOfKind(t, spans, 3)
	if got, _ := client.attr("error.type"); got != "429" || client.Status == nil || client.Status.Code != 2 {
		t.Errorf("client error.type=%q status=%+v", got, client.Status)
	}
	server := spanOfKind(t, spans, 2)
	if got, _ := server.attr("error.type"); got != "429" {
		t.Errorf("server error.type=%q", got)
	}
	if _, ok := server.attr("gen_ai.response.model"); ok {
		t.Error("an error body must not report a response model")
	}
}

func TestServerGenAIOmitsTranslatedOrCachedIdentity(t *testing.T) {
	s := fixture(t, "https://example.org/v1")
	c := s.config.Load()
	base := func() *usageState {
		u := &usageState{operation: "chat", model: "public", provider: "a"}
		u.genai.noteIdentity("resp-1", "public")
		u.genai.noteReason("stop")
		return u
	}
	u := base()
	u.answerTranslated = true
	if g := s.serverGenAI(c, u, 200, nil); g.ResponseModel != "" || g.ResponseID != "" || len(g.FinishReasons) != 1 {
		t.Fatalf("translated answer: %+v", g)
	}
	u = base()
	u.ingressTranslated = true
	if g := s.serverGenAI(c, u, 200, nil); g.ResponseModel != "" {
		t.Fatalf("translated ingress: %+v", g)
	}
	u = base()
	u.cacheKind = "exact"
	if g := s.serverGenAI(c, u, 200, nil); g.ResponseModel != "" || len(g.FinishReasons) != 0 {
		t.Fatalf("cache hit: %+v", g)
	}
	if g := s.serverGenAI(c, &usageState{operation: "files"}, 200, nil); g != nil {
		t.Fatalf("a non-model operation is not a GenAI span: %+v", g)
	}
}

func TestGenAIProviderNames(t *testing.T) {
	for want, p := range map[string]config.Provider{
		"openai":             {Protocol: "openai", BaseURL: "https://api.openai.com/v1"},
		"azure.ai.openai":    {Protocol: "openai", BaseURL: "https://x.openai.azure.com/openai"},
		"azure.ai.inference": {Protocol: "openai", Preset: "azure_ai_foundry", BaseURL: "https://x.services.ai.azure.com"},
		"anthropic":          {Protocol: "anthropic", BaseURL: "https://api.anthropic.com/v1"},
		"gcp.gemini":         {Protocol: "gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta"},
		"gcp.vertex_ai":      {Protocol: "gemini", BaseURL: "https://us-central1-aiplatform.googleapis.com/v1/projects/my-project-1/locations/us-central1/publishers/google"},
		"aws.bedrock":        {Protocol: "bedrock", BaseURL: "https://bedrock-runtime.us-east-1.amazonaws.com"},
		"cohere":             {Protocol: "cohere", BaseURL: "https://api.cohere.com/v2"},
		"sagemaker":          {Protocol: "sagemaker", BaseURL: "https://runtime.sagemaker.us-east-1.amazonaws.com"},
	} {
		if got := genAIProviderName(&p); got != want {
			t.Errorf("%+v = %q, want %q", p, got, want)
		}
	}
	host, port := providerServer(&config.Provider{BaseURL: "https://user:pw@API.Example.com/v1?x=y"})
	if host != "api.example.com" || port != 443 {
		t.Errorf("server = %q %d", host, port)
	}
}

func TestGenAIResponseShapes(t *testing.T) {
	cases := map[string]struct {
		body          string
		model, id     string
		finishReasons string
	}{
		"chat":      {`{"id":"c1","model":"gpt-x","choices":[{"finish_reason":"stop"},{"finish_reason":"length"}]}`, "gpt-x", "c1", "stop,length"},
		"responses": {`{"id":"r1","object":"response","model":"gpt-y","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}`, "gpt-y", "r1", "max_output_tokens"},
		"messages":  {`{"id":"m1","type":"message","model":"claude-z","stop_reason":"end_turn"}`, "claude-z", "m1", "end_turn"},
		"gemini":    {`{"responseId":"g1","modelVersion":"gemini-2.5","candidates":[{"finishReason":"MAX_TOKENS"}]}`, "gemini-2.5", "g1", "MAX_TOKENS"},
		"unsafe":    {`{"id":"has space","model":"m\n","choices":[{"finish_reason":"<script>"}]}`, "", "", ""},
	}
	for name, c := range cases {
		var g genAIResponse
		g.observeBody([]byte(c.body))
		if g.model != c.model || g.id != c.id || strings.Join(g.reasons, ",") != c.finishReasons {
			t.Errorf("%s: %+v", name, g)
		}
	}
	var g genAIResponse
	for _, event := range []struct{ profile, kind, data string }{
		{"messages", "message_start", `{"type":"message_start","message":{"id":"m2","model":"claude-s"}}`},
		{"messages", "message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`},
	} {
		var envelope map[string]json.RawMessage
		_ = json.Unmarshal([]byte(event.data), &envelope)
		g.observeStreamEvent(event.profile, event.kind, envelope)
	}
	if g.model != "claude-s" || g.id != "m2" || strings.Join(g.reasons, ",") != "tool_use" {
		t.Errorf("messages stream: %+v", g)
	}
	var many genAIResponse
	for range 40 {
		many.noteReason("stop")
	}
	if len(many.reasons) != 16 {
		t.Errorf("finish reasons are bounded: %d", len(many.reasons))
	}
}

func TestGenAIStreamEventsReachTheServerSpan(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"s1\",\"model\":\"upstream-model-2026\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":null}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"id\":\"s1\",\"model\":\"upstream-model-2026\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"id\":\"s1\",\"model\":\"upstream-model-2026\",\"choices\":[],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":2}}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["stream_usage"] = true })
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","stream":true,"messages":[{"role":"user","content":"x"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	spans, _, w := captureSpans(t, s, r)
	if w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	server := spanOfKind(t, spans, 2)
	for key, want := range map[string]string{"gen_ai.request.stream": "true", "gen_ai.response.model": "upstream-model-2026", "gen_ai.response.id": "s1",
		"gen_ai.response.finish_reasons": "[stop]", "gen_ai.usage.input_tokens": "4", "gen_ai.usage.output_tokens": "2"} {
		if got, _ := server.attr(key); got != want {
			t.Errorf("server %s = %q, want %q", key, got, want)
		}
	}
	if _, ok := server.attr("gen_ai.response.time_to_first_chunk"); !ok {
		t.Error("a streamed answer reports time to first chunk")
	}
}
