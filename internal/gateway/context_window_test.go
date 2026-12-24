package gateway

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// contextUpstream answers every protocol's call and counts the calls per
// upstream model, so a test can prove which targets received a request.
type contextUpstream struct {
	server *httptest.Server
	mu     sync.Mutex
	calls  map[string]int
}

func newContextUpstream(t *testing.T) *contextUpstream {
	u := &contextUpstream{calls: map[string]int{}}
	u.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		model := in.Model
		if model == "" { // Gemini names the model in the path.
			model = strings.TrimPrefix(strings.Split(r.URL.Path, ":")[0], "/models/")
		}
		u.mu.Lock()
		u.calls[model]++
		u.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case model == "broken":
			w.WriteHeader(503)
			_, _ = w.Write([]byte(`{"error":{"message":"overloaded"}}`))
		case strings.HasSuffix(r.URL.Path, "/messages"):
			_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"` + model + `","content":[{"type":"text","text":"answered by ` + model + `"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
		case strings.HasSuffix(r.URL.Path, "/responses"):
			_, _ = w.Write([]byte(`{"id":"resp_1","object":"response","status":"completed","model":"` + model + `","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answered by ` + model + `"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`))
		case strings.Contains(r.URL.Path, ":generateContent"):
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"answered by ` + model + `"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1}}`))
		default:
			_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"answered by ` + model + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
		}
	}))
	t.Cleanup(u.server.Close)
	return u
}

func (u *contextUpstream) count(model string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls[model]
}

func (u *contextUpstream) reset() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls = map[string]int{}
}

// words is n one-letter words: exactly n pre-tokens for the estimate.
func words(n int) string {
	return strings.TrimSpace(strings.Repeat("w ", n))
}

func contextChat(s *Server, model string, n int) *httptest.ResponseRecorder {
	return call(s, "POST", "/v1/chat/completions", testToken, `{"model":"`+model+`","messages":[{"role":"user","content":"`+words(n)+`"}]}`)
}

func intRef(v int) *int { return &v }

// The check acts before dispatch: an oversized request never reaches the
// small target, a request within the margin does, and an alias without a
// limit (or with the flag off) is served exactly as before.
func TestContextWindowCheckSkipsTargetsBeforeDispatch(t *testing.T) {
	up := newContextUpstream(t)
	s := fixture(t, up.server.URL+"/v1")
	var logs bytes.Buffer
	s.log = slog.New(slog.NewJSONHandler(&logs, nil))
	c := s.config.Load()
	c.Features["context_window_check"] = true
	c.Models = []config.Model{
		{ID: "public", Targets: []config.Target{{Provider: "a", Model: "small", MaxInputTokens: 100}, {Provider: "a", Model: "big"}}},
		{ID: "unlimited", Targets: []config.Target{{Provider: "a", Model: "small"}, {Provider: "a", Model: "big"}}},
	}
	c.Keys[0].AllowedModels = []string{"public", "unlimited"}
	addTestTextPrices(c, "a", "small", "big")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	// 111 > 100 + 10%: the small target is skipped, the next one answers.
	got := contextChat(s, "public", 111)
	if got.Code != 200 || up.count("small") != 0 || up.count("big") != 1 || !strings.Contains(got.Body.String(), "answered by big") {
		t.Fatalf("oversized: %d small=%d big=%d %s", got.Code, up.count("small"), up.count("big"), got.Body.String())
	}
	for _, want := range []string{`"msg":"upstream_attempt_skipped"`, `"reason":"context_window_exceeded"`, `"msg":"context_window_exceeded"`, `"estimated_input_tokens":111`, `"max_input_tokens":100`, `"margin_percent":10`} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("log lacks %s: %s", want, logs.String())
		}
	}
	if strings.Contains(logs.String(), "w w w") {
		t.Fatal("the log carries request text")
	}
	// 110 is within the margin: dispatched to the small target.
	up.reset()
	if got := contextChat(s, "public", 110); got.Code != 200 || up.count("small") != 1 || up.count("big") != 0 {
		t.Fatalf("within margin: %d small=%d big=%d", got.Code, up.count("small"), up.count("big"))
	}
	// A margin of zero skips anything above the limit itself.
	c.Models[0].Targets[0].MaxInputTokensMarginPercent = intRef(0)
	up.reset()
	if got := contextChat(s, "public", 101); got.Code != 200 || up.count("small") != 0 || up.count("big") != 1 {
		t.Fatalf("margin 0: %d small=%d big=%d", got.Code, up.count("small"), up.count("big"))
	}
	c.Models[0].Targets[0].MaxInputTokensMarginPercent = nil
	// No limit: the small target is called first, as before.
	up.reset()
	if got := contextChat(s, "unlimited", 5000); got.Code != 200 || up.count("small") != 1 || up.count("big") != 0 {
		t.Fatalf("limit unset: %d small=%d big=%d", got.Code, up.count("small"), up.count("big"))
	}
	// Flag off: the declared limit is not read.
	c.Features["context_window_check"] = false
	up.reset()
	if got := contextChat(s, "public", 5000); got.Code != 200 || up.count("small") != 1 || up.count("big") != 0 {
		t.Fatalf("flag off: %d small=%d big=%d", got.Code, up.count("small"), up.count("big"))
	}
}

// With every target too small, the request goes to context_window_fallback
// without a paid call, or gets the provider-shaped context error.
func TestContextWindowCheckFallbackAndRefusal(t *testing.T) {
	up := newContextUpstream(t)
	s := fixture(t, up.server.URL+"/v1")
	c := s.config.Load()
	c.Features["context_window_check"] = true
	c.Features["semantic_fallbacks"] = true
	c.Models = []config.Model{
		{ID: "public", Targets: []config.Target{{Provider: "a", Model: "small", MaxInputTokens: 100}}, ContextWindowFallback: "long"},
		{ID: "long", Targets: []config.Target{{Provider: "a", Model: "long", MaxInputTokens: 1000}}},
		{ID: "plain", Targets: []config.Target{{Provider: "a", Model: "small", MaxInputTokens: 100}, {Provider: "a", Model: "small-2", MaxInputTokens: 50}}},
		{ID: "chained", Targets: []config.Target{{Provider: "a", Model: "small", MaxInputTokens: 100}}, ContextWindowFallback: "tiny"},
		{ID: "tiny", Targets: []config.Target{{Provider: "a", Model: "tiny", MaxInputTokens: 10}}},
	}
	c.Keys[0].AllowedModels = []string{"public", "long", "plain", "chained", "tiny"}
	addTestTextPrices(c, "a", "small", "long", "small-2", "tiny", "broken", "big")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got := contextChat(s, "public", 500)
	if got.Code != 200 || got.Header().Get("X-Gateway-Fallback") != "context_window:long" || up.count("small") != 0 || up.count("long") != 1 {
		t.Fatalf("fallback: %d %q small=%d long=%d %s", got.Code, got.Header().Get("X-Gateway-Fallback"), up.count("small"), up.count("long"), got.Body.String())
	}
	// No fallback configured: the client gets a provider's context error.
	up.reset()
	got = contextChat(s, "plain", 500)
	var problemBody struct {
		Error struct{ Code, Message string }
	}
	_ = json.Unmarshal(got.Body.Bytes(), &problemBody)
	if got.Code != 400 || problemBody.Error.Code != "context_length_exceeded" || !strings.Contains(problemBody.Error.Message, "maximum context length of 100 tokens") ||
		!strings.Contains(problemBody.Error.Message, "at least 500 tokens") || up.count("small") != 0 || up.count("small-2") != 0 || got.Header().Get("X-Gateway-Provider") != "" {
		t.Fatalf("refusal: %d %s small=%d", got.Code, got.Body.String(), up.count("small"))
	}
	// A fallback whose own targets are too small refuses before any call
	// too, and the first refusal stands.
	up.reset()
	got = contextChat(s, "chained", 500)
	if got.Code != 400 || got.Header().Get("X-Gateway-Fallback-Refused") != "context_window:context_length_exceeded" || up.count("small") != 0 || up.count("tiny") != 0 {
		t.Fatalf("refused fallback: %d %q %s", got.Code, got.Header().Get("X-Gateway-Fallback-Refused"), got.Body.String())
	}
	// The last target fails after the first was skipped for its window:
	// without the check the first provider would have refused for context,
	// so the context fallback answers instead of the 503.
	c.Models = append(c.Models, config.Model{ID: "flaky", Targets: []config.Target{{Provider: "a", Model: "small", MaxInputTokens: 100}, {Provider: "a", Model: "broken"}}, ContextWindowFallback: "long"},
		config.Model{ID: "flaky-plain", Targets: []config.Target{{Provider: "a", Model: "small", MaxInputTokens: 100}, {Provider: "a", Model: "broken"}}})
	c.Keys[0].AllowedModels = append(c.Keys[0].AllowedModels, "flaky", "flaky-plain")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	up.reset()
	got = contextChat(s, "flaky", 500)
	if got.Code != 200 || got.Header().Get("X-Gateway-Fallback") != "context_window:long" || up.count("small") != 0 || up.count("broken") != 1 || up.count("long") != 1 {
		t.Fatalf("fallback after a failed last target: %d %q %v %s", got.Code, got.Header().Get("X-Gateway-Fallback"), up.calls, got.Body.String())
	}
	// Without a fallback the last target's own answer is relayed as before.
	up.reset()
	if got = contextChat(s, "flaky-plain", 500); got.Code != 503 || up.count("small") != 0 || up.count("broken") != 1 {
		t.Fatalf("failed last target without fallback: %d %s", got.Code, got.Body.String())
	}
	// A short request reaches the small target; the fallback is not used.
	up.reset()
	if got = contextChat(s, "flaky", 10); got.Code != 200 || up.count("small") != 1 || got.Header().Get("X-Gateway-Fallback") != "" {
		t.Fatalf("short request: %d %v", got.Code, up.calls)
	}
	// A member the target's policy drops is not counted for it: 500 words
	// of tool description that this target never receives.
	c.Features["request_parameter_policy"] = true
	c.Models = append(c.Models, config.Model{ID: "dropping", Targets: []config.Target{{Provider: "a", Model: "small", MaxInputTokens: 100, DropParameters: []string{"tools"}}, {Provider: "a", Model: "big"}}})
	c.Keys[0].AllowedModels = append(c.Keys[0].AllowedModels, "dropping")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	up.reset()
	got = call(s, "POST", "/v1/chat/completions", testToken, `{"model":"dropping","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","description":"`+words(500)+`","parameters":{"type":"object","properties":{}}}}]}`)
	if got.Code != 200 || up.count("small") != 1 || up.count("big") != 0 {
		t.Fatalf("dropped member counted: %d %v %s", got.Code, up.calls, got.Body.String())
	}
	// The fallback never widens access, as after a provider's refusal.
	c.Keys[0].AllowedModels = []string{"public"}
	up.reset()
	got = contextChat(s, "public", 500)
	if got.Code != 400 || got.Header().Get("X-Gateway-Fallback-Refused") != "context_window:model_forbidden" || up.count("long") != 0 {
		t.Fatalf("forbidden fallback: %d %q", got.Code, got.Header().Get("X-Gateway-Fallback-Refused"))
	}
}

func nativeCall(s *Server, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// Native Messages, native Responses and native GenerateContent skip a too
// small target for the next one, and refuse without a call when none is
// left; a Messages request translated to an OpenAI target falls back like
// Chat Completions and gets the refusal in its own dialect.
func TestContextWindowCheckNativeAndTranslatedRoutes(t *testing.T) {
	up := newContextUpstream(t)
	s := fixture(t, up.server.URL+"/v1", up.server.URL+"/v1", up.server.URL)
	c := s.config.Load()
	for _, flag := range []string{"context_window_check", "semantic_fallbacks", "anthropic_messages", "openai_responses", "gemini_generate_content"} {
		c.Features[flag] = true
	}
	c.Providers[0].Protocol, c.Providers[0].APIVersion = "anthropic", "2023-06-01"
	c.Providers[2].Protocol = "gemini"
	c.Models = []config.Model{
		{ID: "claude", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "a", Model: "small", MaxInputTokens: 100}, {Provider: "a", Model: "big"}}},
		{ID: "claude-one", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "a", Model: "small", MaxInputTokens: 100}}},
		{ID: "resp", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "b", Model: "small", MaxInputTokens: 100}, {Provider: "b", Model: "big"}}},
		{ID: "resp-one", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "b", Model: "small", MaxInputTokens: 100}}},
		{ID: "gem", Capabilities: []string{"generate_content"}, Targets: []config.Target{{Provider: "c", Model: "small", MaxInputTokens: 100}}},
		{ID: "translated", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "b", Model: "small", MaxInputTokens: 100}}, ContextWindowFallback: "translated-long"},
		{ID: "translated-long", Targets: []config.Target{{Provider: "b", Model: "long"}}},
		{ID: "translated-only", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "b", Model: "small", MaxInputTokens: 100}}},
	}
	c.Keys[0].AllowedModels = []string{"claude", "claude-one", "resp", "resp-one", "gem", "translated", "translated-long", "translated-only"}
	addTestTextPrices(c, "a", "small", "big")
	addTestTextPrices(c, "b", "small", "big", "long")
	addTestTextPrices(c, "c", "small")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	long := words(500)
	messages := func(model string) *httptest.ResponseRecorder {
		return nativeCall(s, "/v1/messages", `{"model":"`+model+`","max_tokens":5,"system":"`+long+`","messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`)
	}
	if got := messages("claude"); got.Code != 200 || up.count("small") != 0 || up.count("big") != 1 {
		t.Fatalf("native messages skip: %d small=%d big=%d %s", got.Code, up.count("small"), up.count("big"), got.Body.String())
	}
	up.reset()
	// Each native route answers in its own error shape, as its provider does.
	if got := messages("claude-one"); got.Code != 400 || !strings.Contains(got.Body.String(), `"type":"invalid_request_error"`) || !strings.Contains(got.Body.String(), "prompt is too long") || up.count("small") != 0 {
		t.Fatalf("native messages refusal: %d %s", got.Code, got.Body.String())
	}
	up.reset()
	responses := func(model string) *httptest.ResponseRecorder {
		return nativeCall(s, "/v1/responses", `{"model":"`+model+`","instructions":"be brief","input":[{"role":"user","content":[{"type":"input_text","text":"`+long+`"}]}]}`)
	}
	if got := responses("resp"); got.Code != 200 || up.count("small") != 0 || up.count("big") != 1 {
		t.Fatalf("native responses skip: %d small=%d big=%d %s", got.Code, up.count("small"), up.count("big"), got.Body.String())
	}
	up.reset()
	if got := responses("resp-one"); got.Code != 400 || !strings.Contains(got.Body.String(), "context_length_exceeded") || up.count("small") != 0 {
		t.Fatalf("native responses refusal: %d %s", got.Code, got.Body.String())
	}
	up.reset()
	if got := nativeCall(s, "/v1beta/models/gem:generateContent", `{"contents":[{"role":"user","parts":[{"text":"`+long+`"}]}]}`); got.Code != 400 || !strings.Contains(got.Body.String(), `"status":"INVALID_ARGUMENT"`) || !strings.Contains(got.Body.String(), "maximum context length") || up.count("small") != 0 {
		t.Fatalf("native generateContent refusal: %d %s calls=%v", got.Code, got.Body.String(), up.calls)
	}
	up.reset()
	if got := messages("translated"); got.Code != 200 || got.Header().Get("X-Gateway-Fallback") != "context_window:translated-long" || up.count("small") != 0 || up.count("long") != 1 ||
		!strings.Contains(got.Body.String(), `"type":"message"`) {
		t.Fatalf("translated messages fallback: %d %q %s", got.Code, got.Header().Get("X-Gateway-Fallback"), got.Body.String())
	}
	up.reset()
	got := messages("translated-only")
	if got.Code != 400 || !strings.Contains(got.Body.String(), `"type":"error"`) || !strings.Contains(got.Body.String(), "maximum context length") || up.count("small") != 0 {
		t.Fatalf("translated messages refusal: %d %s", got.Code, got.Body.String())
	}
}

// The estimate is a floor: on every fixture it stays at or below the
// smallest real count of seven measured tokenizers (o200k_base,
// cl100k_base, the public legacy Claude tokenizer, Qwen2.5, DeepSeek-V3,
// Llama 2 and Gemma; tiktoken 0.14.0, tokenizers 0.23.3), so the check
// never refuses what a provider would accept. The fixtures include the
// cases the segmentation had to learn (line breaks and slashes after
// symbols, long digit runs, unspaced scripts, zero-width joiners, script
// punctuation, emoji with variation selectors).
func TestContextWindowEstimateIsAFloor(t *testing.T) {
	for _, f := range []struct {
		text string
		min  int64
	}{
		{"The quick brown fox jumps over the lazy dog.", 10},
		{"I'm sure it's fine; don't worry, we'll see what they've done.", 14},
		{"O gateway estima os tokens de entrada antes de enviar a requisição ao provedor.", 17},
		{"func (s *Server) chat(w http.ResponseWriter, r *http.Request) {\n\tif !s.inferenceEnabled(w, r, \"chat\") {\n\t\treturn\n\t}\n}", 37},
		{"// one\n// two\n//\n// three\n}\n\n// four", 11},
		{`{"id":"call_9f2","arguments":{"city":"Lisbon","days":3,"metric":true}}`, 24},
		{"00000000000000000000000000000000 1234567890 2026-11-08T17:01:02Z 10.0.0.255", 24},
		{"0xDEADBEEF 3.14159 -42 1e10 ½ ² ³", 21},
		{"大型语言模型的上下文窗口决定了一次请求可以包含多少输入。", 13},
		{"コーヒーを飲みながらログを確認しました。", 8},
		{"หน้าต่างบริบทของแบบจำลองภาษาขนาดใหญ่", 11},
		{"می‌شود به‌عنوان آن‌ها ویکی‌پدیا", 6},
		{"ہے۔ ہے۔", 4},
		{"བོད་ཀྱི་སྐད་ཡིག་", 8},
		{"◼️◼️◼️ ❤️❤️ 👩‍💻 🚀🚀", 13},
		{"naïve café coöperate résumé é", 9},
		{"=====\n-----\n*****\n#####", 4},
		{strings.Repeat("a", 100), 7},
		{"    \t\t  \n\n\n   ", 4},
		{"https://example.com/v1/chat/completions?model=gpt&stream=true#frag", 19},
		{"SGVsbG8sIHdvcmxkISBUaGlzIGlzIGJhc2U2NCB0ZXh0Lg==", 31},
		{"rock'n'roll O'Neil's l’homme d’affaires", 12},
		{`a.b,c;d:e!f?g(h)i[j]k{l}m<n>o/p\q|r`, 24},
		{"Привет, мир! Это тест оценки токенов.", 11},
		{"(ﾟДﾟ)", 3},
	} {
		if got := textTokenFloor(f.text); got > f.min {
			t.Errorf("%q: estimate %d, smallest real count %d", f.text, got, f.min)
		}
	}
	// Not vacuous: ordinary prose keeps most of its real count.
	prose := "The gateway estimates the input tokens of a request before it is sent, so an oversized prompt never costs a provider call."
	if got := textTokenFloor(prose); got < 20 {
		t.Fatalf("prose estimate %d is too low to be useful", got)
	}
}

// The body walker counts only what the model reads, in each dialect.
func TestContextWindowEstimateReadsOnlyModelText(t *testing.T) {
	decode := func(raw string) map[string]json.RawMessage {
		var body map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	image := strings.Repeat("QUJD", 50000)
	text := words(40)
	tool := `{"type":"function","function":{"name":"get_weather","description":"Current weather","parameters":{"type":"object","properties":{"location":{"type":"string","description":"City"}},"required":["location"]}}}`
	chat := estimateInputTokens(decode(`{"model":"m","max_tokens":10,"metadata":{"note":"` + text + `"},"messages":[{"role":"system","content":"` + text + `"},{"role":"user","content":[{"type":"text","text":"` + text + `"},{"type":"image_url","image_url":{"url":"data:image/png;base64,` + image + `"}}]},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"location\":\"Lisbon\"}"}}]},{"role":"tool","tool_call_id":"call_1","content":"sunny"}],"tools":[` + tool + `]}`))
	// 40 + 40 text words (metadata and the image do not count); the call's
	// name (get_weather: get, _weather = 2) and its arguments
	// ({"location":"Lisbon"}: {" location ":" Lisbon "} = 5); sunny; the
	// tool: name 2 + description 2 + type object 1 + property name 1 +
	// type string 1 + description 1.
	if want := int64(40 + 40 + 2 + 5 + 1 + 2 + 2 + 1 + 1 + 1 + 1); chat != want {
		t.Fatalf("chat estimate %d, want %d", chat, want)
	}
	messages := estimateInputTokens(decode(`{"model":"m","max_tokens":10,"system":[{"type":"text","text":"` + text + `","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":[{"type":"text","text":"` + text + `"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + image + `"}}]},{"role":"assistant","content":[{"type":"thinking","thinking":"` + text + `","signature":"` + image + `"},{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"location":"Lisbon"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"}]}],"tools":[{"name":"get_weather","description":"Current weather","input_schema":{"type":"object","properties":{"location":{"type":"string","description":"City"}}}}]}`))
	// The same conversation; the tool_use input is read as JSON keys and
	// values (2) where chat had the arguments string (5); thinking from an
	// earlier turn and the image are not counted.
	if want := chat - 5 + 2; messages != want {
		t.Fatalf("messages estimate %d, want %d", messages, want)
	}
	responses := estimateInputTokens(decode(`{"model":"m","instructions":"` + text + `","input":[{"role":"user","content":[{"type":"input_text","text":"` + text + `"},{"type":"input_image","image_url":"data:image/png;base64,` + image + `"}]},{"type":"reasoning","id":"rs_1","encrypted_content":"` + image + `","summary":[{"type":"summary_text","text":"` + text + `"}]},{"type":"function_call","call_id":"call_1","name":"get_weather","arguments":"{\"location\":\"Lisbon\"}"},{"type":"function_call_output","call_id":"call_1","output":"sunny"}],"tools":[{"type":"function","name":"get_weather","description":"Current weather","parameters":{"type":"object","properties":{"location":{"type":"string","description":"City"}}}}]}`))
	if responses != chat {
		t.Fatalf("responses estimate %d, want %d", responses, chat)
	}
	gemini := estimateInputTokens(decode(`{"systemInstruction":{"parts":[{"text":"` + text + `"}]},"contents":[{"role":"user","parts":[{"text":"` + text + `"},{"inlineData":{"mimeType":"image/png","data":"` + image + `"}}]},{"role":"model","parts":[{"functionCall":{"name":"get_weather","args":{"location":"Lisbon"}},"thoughtSignature":"` + image + `"}]},{"role":"user","parts":[{"functionResponse":{"name":"get_weather","response":{"result":"sunny"}}}]}],"tools":[{"functionDeclarations":[{"name":"get_weather","description":"Current weather","parameters":{"type":"object","properties":{"location":{"type":"string","description":"City"}}}}]}]}`))
	// The function response carries its name (2) and a JSON object
	// ({"result":"sunny"}: 2) where Messages had the result text (1).
	if want := messages + 3; gemini != want {
		t.Fatalf("gemini estimate %d, want %d", gemini, want)
	}
	// A Gemini thought part replayed from an earlier turn is not input,
	// whichever member comes first; a schema title is not counted.
	for _, part := range []string{`{"text":"` + text + `","thought":true}`, `{"thought":true,"text":"` + text + `"}`} {
		if got := estimateInputTokens(decode(`{"contents":[{"role":"model","parts":[` + part + `,{"text":"ok"}]}]}`)); got != 1 {
			t.Fatalf("thought part counted: %d (%s)", got, part)
		}
	}
	if got := estimateInputTokens(decode(`{"tools":[{"name":"f","input_schema":{"type":"object","title":"` + text + `","properties":{"a":{"title":"` + text + `","type":"string"}}}}]}`)); got != 4 {
		t.Fatalf("schema titles counted: %d", got)
	}
	// A body the walker cannot read counts what it read, never more.
	if got := estimateInputTokens(map[string]json.RawMessage{"messages": json.RawMessage(`[{"content":"a b c"},{"content":`)}); got != 3 {
		t.Fatalf("truncated body estimate %d", got)
	}
}

// estimateInputTokens is the floor of the input tokens of a Chat
// Completions, Messages or Responses body. A member that cannot be read
// counts what was read before the error.
func estimateInputTokens(body map[string]json.RawMessage) int64 {
	var total int64
	for _, n := range estimateInputMembers(body) {
		total += n
	}
	return total
}
