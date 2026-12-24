package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/testwait"
)

// An OpenAI refusal (finish_reason "stop" plus refusal text) is a refusal
// stop for Messages and SAFETY for Gemini, JSON and stream alike.
func TestRefusalBecomesAStopReason(t *testing.T) {
	canonical := `{"choices":[{"index":0,"message":{"content":null,"refusal":"I can't help with that."},"finish_reason":"stop"}]}`
	for ingress, want := range map[string]string{"messages": `"stop_reason":"refusal"`, "generate_content": `"finishReason":"SAFETY"`} {
		out, err := codecFor(ingress).response([]byte(canonical))
		if err != nil || !strings.Contains(string(out), want) || !strings.Contains(string(out), "can't help") {
			t.Fatalf("%s: %v %s", ingress, err, out)
		}
		stream := "data: {\"choices\":[{\"index\":0,\"delta\":{\"refusal\":\"I can't help with that.\"}}]}\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
		got := translateStream(t, ingress, stream, func(int) int { return 3 })
		if a := readIngress(t, ingress, true, got); !a.complete || (ingress == "messages" && a.stop != "refusal") || (ingress == "generate_content" && a.stop != "SAFETY") {
			t.Fatalf("%s stream: %+v %s", ingress, a, got)
		}
	}
}

// F-003: a Cohere answer stopped by its safety filter is a content filter
// stop in every dialect, never a normal end.
func TestCohereToxicFinishIsContentFilter(t *testing.T) {
	if got := cohereFinish("ERROR_TOXIC"); got != "content_filter" {
		t.Fatalf("ERROR_TOXIC -> %s", got)
	}
	if got := cohereFinish("ERROR_LIMIT"); got != "length" {
		t.Fatalf("ERROR_LIMIT -> %s", got)
	}
	resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"id":"r","finish_reason":"ERROR_TOXIC","message":{"role":"assistant","content":[{"type":"text","text":"x"}]},"usage":{"billed_units":{"input_tokens":1,"output_tokens":1}}}`))}
	out, err := cohereChatResponse(resp, "m", false, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(out.Body)
	if !strings.Contains(string(raw), `"finish_reason":"content_filter"`) {
		t.Fatalf("%s", raw)
	}
	stream := `data: {"id":"s","type":"message-start","delta":{"message":{"role":"assistant","content":[],"tool_calls":[]}}}

data: {"type":"content-delta","index":0,"delta":{"message":{"content":{"text":"x"}}}}

data: {"type":"message-end","delta":{"finish_reason":"ERROR_TOXIC","usage":{"billed_units":{"input_tokens":1,"output_tokens":1}}}}
`
	var dst bytes.Buffer
	if err := translateCohereStream(strings.NewReader(stream), &dst, "m", false, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dst.String(), `"finish_reason":"content_filter"`) {
		t.Fatalf("%s", dst.String())
	}
	// Through the codecs: Messages refusal, Responses incomplete, Gemini SAFETY.
	canonical := `{"choices":[{"index":0,"message":{"content":"x"},"finish_reason":"content_filter"}]}`
	for ingress, want := range map[string]string{"messages": `"stop_reason":"refusal"`, "responses": `"reason":"content_filter"`, "generate_content": `"finishReason":"SAFETY"`} {
		out, err := codecFor(ingress).response([]byte(canonical))
		if err != nil || !strings.Contains(string(out), want) {
			t.Fatalf("%s: %v %s", ingress, err, out)
		}
	}
}

// signatureMismatch answers like AWS on a SigV4 mismatch: the canonical
// request it expected, signed header values (the session token) included.
func signatureMismatch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("x-amzn-ErrorType", "InvalidSignatureException:http://internal.amazon.com/coral/com.amazon.coral.service/")
	w.WriteHeader(403)
	msg := "The request signature we calculated does not match the signature you provided. Check your AWS Secret Access Key and signing method.\n\nThe Canonical String for this request should have been\n'POST\n" + r.URL.Path + "\n\nhost:" + r.Host + "\nx-amz-date:" + r.Header.Get("X-Amz-Date") + "\nx-amz-security-token:" + r.Header.Get("X-Amz-Security-Token") + "\n\nhost;x-amz-date;x-amz-security-token\n'\n"
	json.NewEncoder(w).Encode(map[string]string{"message": msg})
}

// F-004: a provider error that echoes AWS credential material (the session
// token in the canonical request of a signature mismatch) never reaches the
// API client, on any route, translated or native.
func TestAWSCredentialEchoIsScrubbed(t *testing.T) {
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"AccessKeyId": "ASIAEXAMPLE", "SecretAccessKey": "s", "Token": "SESSIONTOKEN-SHOULD-NOT-LEAK", "Expiration": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	}))
	defer agent.Close()
	endpoint := httptest.NewServer(http.HandlerFunc(signatureMismatch))
	defer endpoint.Close()
	for _, ingress := range []string{"chat", "messages", "responses", "generate_content"} {
		for _, stream := range []bool{false, true} {
			u := &dialectUpstream{srv: endpoint}
			s := translationServer(t, u, ingress, "bedrock")
			c := s.config.Load()
			c.Providers[0].APIKeyEnv = ""
			c.Providers[0].Auth = &config.ProviderAuth{Type: "aws_sigv4", Region: "us-east-1", Credential: "container"}
			env := map[string]string{"AWS_CONTAINER_CREDENTIALS_FULL_URI": agent.URL}
			s.cloudAuth.env = cloudauth.Env{Getenv: func(k string) string { return env[k] }}
			method, path, body := ingressRequest(ingress, "Hi", stream, false)
			got := sendIngress(s, method, path, body)
			raw := got.Body.String()
			if got.Code != 403 || strings.Contains(raw, "SESSIONTOKEN") || strings.Contains(raw, "Canonical String") || strings.Contains(raw, "ASIAEXAMPLE") {
				t.Fatalf("%s stream=%v: %d %s", ingress, stream, got.Code, raw)
			}
			if !strings.Contains(raw, "rejected the gateway's credentials") {
				t.Fatalf("%s: no explanation: %s", ingress, raw)
			}
		}
	}
	// The same on an OpenAI-protocol connection signed with SigV4.
	s := fixture(t, endpoint.URL+"/openai/v1")
	c := s.config.Load()
	c.Providers[0].APIKeyEnv = ""
	c.Providers[0].Auth = &config.ProviderAuth{Type: "aws_sigv4", Region: "us-east-1", Credential: "container"}
	env := map[string]string{"AWS_CONTAINER_CREDENTIALS_FULL_URI": agent.URL}
	s.cloudAuth.env = cloudauth.Env{Getenv: func(k string) string { return env[k] }}
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"x"}]}`)
	if got.Code != 403 || strings.Contains(got.Body.String(), "SESSIONTOKEN") {
		t.Fatalf("openai+sigv4: %d %s", got.Code, got.Body.String())
	}
}

// F-005: GenerateContent is admitted like the other inference routes, not
// through the 4-slot limit of administrative heavy work.
func TestGenerateContentConcurrency(t *testing.T) {
	release := make(chan struct{})
	var inflight, peak atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := inflight.Add(1)
		defer inflight.Add(-1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		testwait.Hold(t, r, release, "release")
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"c","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"Hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	defer srv.Close()
	s := translationServer(t, &dialectUpstream{srv: srv}, "generate_content", "openai")
	var wg sync.WaitGroup
	codes := make(chan int, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, path, body := ingressRequest("generate_content", "Hi", false, false)
			codes <- sendIngress(s, "POST", path, body).Code
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for peak.Load() < 12 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	close(release)
	wg.Wait()
	close(codes)
	for code := range codes {
		if code != 200 {
			t.Fatalf("a concurrent GenerateContent request answered %d (peak %d)", code, peak.Load())
		}
	}
}

// F-006: the Anthropic and Gemini SDKs send the key in their own header;
// the gateway key is accepted there, never in the query string.
func TestDialectKeyHeaders(t *testing.T) {
	u := newDialectUpstream(t)
	for ingress, header := range map[string]string{"messages": "x-api-key", "generate_content": "x-goog-api-key"} {
		s := translationServer(t, u, ingress, "openai")
		_, path, body := ingressRequest(ingress, "Hi", false, false)
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set(header, testToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%s via %s: %d %s", ingress, header, w.Code, w.Body.String())
		}
		if leaked := u.last(t).Header.Get(header); leaked != "" || strings.Contains(u.last(t).Header.Get("Authorization"), testToken) {
			t.Fatalf("%s: the gateway key went upstream", ingress)
		}
		r = httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set(header, "gw_wrong_token_with_enough_entropy_for_auth_x")
		r.Header.Set("Content-Type", "application/json")
		w = httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 401 {
			t.Fatalf("%s wrong key: %d", ingress, w.Code)
		}
	}
	s := translationServer(t, u, "generate_content", "openai")
	r := httptest.NewRequest("POST", "/v1beta/models/m:generateContent?key="+testToken, strings.NewReader(`{"contents":[{"parts":[{"text":"x"}]}]}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code == 200 {
		t.Fatal("a key in the query string was accepted")
	}
}

// F-007: a stream without alt=sse is a 400 that says what to send, and other
// query parameters next to alt=sse are tolerated.
func TestStreamGenerateContentQuery(t *testing.T) {
	u := newDialectUpstream(t)
	s := translationServer(t, u, "generate_content", "openai")
	body := `{"contents":[{"parts":[{"text":"Hi"}]}]}`
	if got := sendIngress(s, "POST", "/v1beta/models/m:streamGenerateContent", body); got.Code != 400 || !strings.Contains(got.Body.String(), "alt=sse") {
		t.Fatalf("no alt: %d %s", got.Code, got.Body.String())
	}
	got := sendIngress(s, "POST", "/v1beta/models/m:streamGenerateContent?$fields=x&alt=sse", body)
	if a := readIngress(t, "generate_content", true, got.Body.String()); got.Code != 200 || a.text != "Hello" || !a.complete {
		t.Fatalf("alt=sse with another parameter: %d %s", got.Code, got.Body.String())
	}
}

// F-008: a provider redirect is never followed and never relayed: it is a
// 502 that says so, on every route.
func TestProviderRedirectIsABadGateway(t *testing.T) {
	var followed atomic.Int64
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Add(1) }))
	defer elsewhere.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	for _, ingress := range []string{"chat", "messages", "responses", "generate_content"} {
		s := translationServer(t, &dialectUpstream{srv: srv}, ingress, "bedrock")
		method, path, body := ingressRequest(ingress, "Hi", false, false)
		got := sendIngress(s, method, path, body)
		if got.Code != 502 || !strings.Contains(got.Body.String(), "redirect") || got.Header().Get("Location") != "" {
			t.Fatalf("%s: %d %v %s", ingress, got.Code, got.Header(), got.Body.String())
		}
	}
	if followed.Load() != 0 {
		t.Fatal("a redirect was followed")
	}
}

// F-009: one chunk id for the whole Chat Completions stream from Responses.
func TestResponsesStreamKeepsOneChunkID(t *testing.T) {
	stream := "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_up\",\"object\":\"response\",\"status\":\"in_progress\"}}\n\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"Hi\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_up\",\"object\":\"response\",\"status\":\"completed\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"
	var dst bytes.Buffer
	if err := translateResponsesStream(strings.NewReader(stream), &dst, "m", true, nil); err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, ev := range sseData(dst.String()) {
		var c struct {
			ID string `json:"id"`
		}
		if json.Unmarshal([]byte(ev[1]), &c) == nil && c.ID != "" {
			ids[c.ID] = true
		}
	}
	if len(ids) != 1 {
		t.Fatalf("chunk ids %v", ids)
	}
}

// F-010: the provider's Retry-After comes back on 429 and 503, translated or
// not.
func TestRetryAfterIsRelayed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(429)
		io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
	}))
	defer srv.Close()
	for _, ingress := range []string{"chat", "messages", "responses", "generate_content"} {
		s := translationServer(t, &dialectUpstream{srv: srv}, ingress, "anthropic")
		if ingress == "messages" {
			s = translationServer(t, &dialectUpstream{srv: srv}, ingress, "gemini")
		}
		method, path, body := ingressRequest(ingress, "Hi", false, false)
		got := sendIngress(s, method, path, body)
		if got.Code != 429 || got.Header().Get("Retry-After") != "7" {
			t.Fatalf("%s: %d Retry-After=%q", ingress, got.Code, got.Header().Get("Retry-After"))
		}
	}
	// The native GenerateContent passthrough too.
	s := translationServer(t, &dialectUpstream{srv: srv}, "generate_content", "gemini")
	method, path, body := ingressRequest("generate_content", "Hi", false, false)
	if got := sendIngress(s, method, path, body); got.Code != 429 || got.Header().Get("Retry-After") != "7" {
		t.Fatalf("native gemini: %d Retry-After=%q", got.Code, got.Header().Get("Retry-After"))
	}
}

// F-011: a provider refusal names the field the client sent, not the
// canonical one.
func TestProviderRefusalNamesTheClientField(t *testing.T) {
	u := newDialectUpstream(t)
	for ingress, c := range map[string]struct{ body, want string }{
		"messages":         {`{"model":"m","max_tokens":50,"thinking":{"type":"enabled","budget_tokens":1024},"messages":[{"role":"user","content":"x"}]}`, "thinking"},
		"responses":        {`{"model":"m","input":"x","reasoning":{"effort":"low"}}`, "reasoning.effort"},
		"generate_content": {`{"contents":[{"parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"low"}}}`, "generationConfig.thinkingConfig"},
	} {
		s := translationServer(t, u, ingress, "bedrock")
		s.config.Load().Models[0].Targets[0].Model = "amazon.nova-micro-v1:0"
		_, path, _ := ingressRequest(ingress, "x", false, false)
		got := sendIngress(s, "POST", path, c.body)
		if got.Code != 422 || !strings.Contains(got.Body.String(), c.want) || strings.Contains(got.Body.String(), "reasoning_effort") {
			t.Fatalf("%s: %d %s", ingress, got.Code, got.Body.String())
		}
	}
}

// F-013: a custom endpoint is never a link-local or cloud metadata address.
func TestBedrockCustomEndpointRefusesMetadataHosts(t *testing.T) {
	for _, base := range []string{"https://169.254.169.254", "https://169.254.170.2:443", "https://[fe80::1]", "https://[fd00:ec2::254]", "https://metadata.google.internal", "https://metadata"} {
		c := &config.Config{Version: 1, Features: map[string]bool{}, Keys: gatewaytest.BootstrapKeys(config.Key{ID: "k", Principal: "p", Kind: "service_account", SHA256: strings.Repeat("a", 64), AllowedModels: []string{"m"}, Scopes: []string{"route:*"}}),
			Providers: []config.Provider{{ID: "b", Protocol: "bedrock", BaseURL: base, CustomEndpoint: true, Auth: &config.ProviderAuth{Type: "aws_sigv4", Region: "us-east-1"}}},
			Models:    []config.Model{{ID: "m", Targets: []config.Target{{Provider: "b", Model: "x"}}}}}
		if err := c.Validate(); err == nil {
			t.Errorf("%s accepted", base)
		}
	}
}

// F-015: a provider that answers a stream request with a buffered JSON body
// gets a 502 before any byte is committed, not a 200 stream that only says
// it was interrupted.
func TestProviderThatDoesNotStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"x","object":"response","type":"message","status":"completed","output":[]}`)
	}))
	defer srv.Close()
	for _, upstream := range []string{"openai-responses", "anthropic", "gemini", "cohere", "bedrock"} {
		for _, ingress := range []string{"chat", "messages", "responses", "generate_content"} {
			if (ingress == "messages" && upstream == "anthropic") || (ingress == "generate_content" && upstream == "gemini") || (ingress == "responses" && upstream == "openai-responses") {
				continue
			}
			s := translationServer(t, &dialectUpstream{srv: srv}, ingress, upstream)
			method, path, body := ingressRequest(ingress, "Hi", true, false)
			got := sendIngress(s, method, path, body)
			if got.Code != 502 || !strings.Contains(got.Body.String(), "did not stream") {
				t.Fatalf("%s>%s: %d %s", ingress, upstream, got.Code, got.Body.String())
			}
		}
	}
}

// F-014: the provider's own mid-stream error (its message and kind) reaches
// the client, translated or not; the generic interruption is only for a cut
// connection.
func TestProviderMidStreamErrorKeepsItsMessage(t *testing.T) {
	u := newDialectUpstream(t)
	for _, ingress := range ingressDialects {
		for _, upstream := range []string{"openai-responses", "anthropic", "gemini", "bedrock"} {
			s := translationServer(t, u, ingress, upstream)
			method, path, body := ingressRequest(ingress, "BREAK", true, false)
			got := sendIngress(s, method, path, body)
			raw := got.Body.String()
			if !strings.Contains(raw, "Overloaded") && !strings.Contains(raw, "upstream exploded") {
				t.Fatalf("%s>%s lost the provider message: %s", ingress, upstream, raw)
			}
			if strings.Contains(raw, "stream_interrupted") {
				t.Fatalf("%s>%s reported a provider error as a cut: %s", ingress, upstream, raw)
			}
		}
	}
	// An overloaded provider stays retryable in the Messages dialect.
	s := translationServer(t, u, "messages", "openai")
	got := translateStream(t, "messages", "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"a\"}}]}\n\ndata: {\"error\":{\"message\":\"Overloaded\",\"type\":\"overloaded_error\"}}\n\n", func(int) int { return 1 << 20 })
	_ = s
	if !strings.Contains(got, `"type":"overloaded_error"`) {
		t.Fatalf("messages lost the error kind: %s", got)
	}
}
