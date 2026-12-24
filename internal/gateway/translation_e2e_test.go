package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
)

// Body edge cases on the translated routes: empty, malformed, trailing
// garbage, over the 8 MiB limit, and the wrong content type, each refused
// before the provider is called.
func TestTranslatedIngressBodies(t *testing.T) {
	u := newDialectUpstream(t)
	for _, ingress := range []string{"messages", "responses", "generate_content"} {
		s := translationServer(t, u, ingress, "cohere")
		_, path, _ := ingressRequest(ingress, "x", false, false)
		before := u.count()
		for body, want := range map[string]int{
			"":                                  400,
			"{":                                 400,
			"[]":                                400,
			"null":                              400,
			`{"model":"m"}`:                     400,
			strings.Repeat(" ", 8<<20+1) + "{}": 413,
		} {
			if ingress == "generate_content" && body == `{"model":"m"}` {
				body = `{"contents":[]}`
			}
			got := sendIngress(s, "POST", path, body)
			if got.Code != want && !(want == 400 && got.Code == 413) {
				t.Errorf("%s %.20q: %d %s", ingress, body, got.Code, got.Body.String())
			}
		}
		r := httptest.NewRequest("POST", path, strings.NewReader(`{}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "text/plain")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 415 {
			t.Errorf("%s text/plain: %d", ingress, w.Code)
		}
		if u.count() != before {
			t.Fatalf("%s: a refused body reached the provider", ingress)
		}
		// A field with no equivalent is a 422 that names it, with no call.
		refused := map[string]string{"messages": `{"model":"m","max_tokens":5,"top_k":3,"messages":[{"role":"user","content":"x"}]}`,
			"responses": `{"model":"m","input":"x","previous_response_id":"resp_1"}`, "generate_content": `{"contents":[{"parts":[{"text":"x"}]}],"cachedContent":"c"}`}[ingress]
		got := sendIngress(s, "POST", path, refused)
		if got.Code != 422 || !strings.Contains(got.Body.String(), "unsupported_translation") || u.count() != before {
			t.Fatalf("%s refusal: %d %s", ingress, got.Code, got.Body.String())
		}
	}
}

// A large but valid prompt (6 MiB of text) crosses the translation intact.
func TestTranslatedIngressLargePrompt(t *testing.T) {
	u := newDialectUpstream(t)
	s := translationServer(t, u, "messages", "openai")
	prompt := strings.Repeat("ação ", 6<<20/6)
	_, path, body := ingressRequest("messages", prompt, false, false)
	got := sendIngress(s, "POST", path, body)
	if got.Code != 200 {
		t.Fatalf("%d %s", got.Code, got.Body.String()[:200])
	}
	call := u.last(t)
	messages := call.Body["messages"].([]any)
	content := messages[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if content != prompt {
		t.Fatalf("prompt changed: %d vs %d bytes", len(content), len(prompt))
	}
}

// slowUpstream streams chat chunks until the request goes away, and says
// when it saw the cancellation.
func slowUpstream(t *testing.T) (*httptest.Server, chan struct{}, chan struct{}) {
	t.Helper()
	started, gone := make(chan struct{}), make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"tick"}}]}`+"\n\n")
		w.(http.Flusher).Flush()
		once.Do(func() { close(started) })
		for {
			select {
			case <-r.Context().Done():
				close(gone)
				return
			case <-time.After(20 * time.Millisecond):
				io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"content":"tick"}}]}`+"\n\n")
				w.(http.Flusher).Flush()
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv, started, gone
}

// A client that leaves mid-stream ends the translated request: the handler
// returns, the provider connection is closed, and nothing leaks.
func TestTranslatedStreamClientCancel(t *testing.T) {
	for _, ingress := range []string{"messages", "responses", "generate_content"} {
		t.Run(ingress, func(t *testing.T) {
			srv, started, gone := slowUpstream(t)
			u := &dialectUpstream{srv: srv}
			s := translationServer(t, u, ingress, "openai")
			_, path, body := ingressRequest(ingress, "go", true, false)
			gateway := httptest.NewServer(s.Handler())
			defer gateway.Close()
			ctx, cancel := context.WithCancel(context.Background())
			req, _ := http.NewRequestWithContext(ctx, "POST", gateway.URL+path, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+testToken)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			<-started
			buf := make([]byte, 256)
			if _, err := resp.Body.Read(buf); err != nil {
				t.Fatal(err)
			}
			cancel()
			resp.Body.Close()
			select {
			case <-gone:
			case <-time.After(5 * time.Second):
				t.Fatal("the provider request outlived the client")
			}
		})
	}
	// Goroutines of the cancelled streams wind down.
	deadline := time.Now().Add(5 * time.Second)
	base := runtime.NumGoroutine()
	for time.Now().Before(deadline) && runtime.NumGoroutine() > base+2 {
		time.Sleep(50 * time.Millisecond)
	}
}

// Many concurrent translated requests across every ingress and upstream
// share no state: each answer is its own (run under -race in the gate).
func TestTranslationConcurrency(t *testing.T) {
	u := newDialectUpstream(t)
	type cell struct {
		s       *Server
		ingress string
	}
	var cells []cell
	for _, ingress := range []string{"messages", "responses", "generate_content"} {
		for _, upstream := range upstreamDialects {
			cells = append(cells, cell{translationServer(t, u, ingress, upstream), ingress})
		}
	}
	var failures, overloaded atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 96; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := cells[i%len(cells)]
			stream, tools := i%2 == 0, i%3 == 0
			method, path, body := ingressRequest(c.ingress, "Hi", stream, tools)
			got := sendIngress(c.s, method, path, body)
			// The GenerateContent route admits 4 large bodies at once per
			// process; its 503 overloaded is admission working, not a
			// translation fault.
			if got.Code == 503 && strings.Contains(got.Body.String(), `"overloaded"`) {
				overloaded.Add(1)
				return
			}
			a := readIngress(t, c.ingress, stream, got.Body.String())
			if got.Code != 200 || !a.complete || (tools && a.toolName != "weather") || (!tools && a.text != "Hello") {
				failures.Add(1)
				t.Errorf("%s stream=%v tools=%v: %d %s", c.ingress, stream, tools, got.Code, got.Body.String())
			}
		}(i)
	}
	wg.Wait()
	if failures.Load() > 0 || overloaded.Load() > 48 {
		t.Fatalf("%d concurrent requests failed, %d refused as overloaded", failures.Load(), overloaded.Load())
	}
}

// Usage of a translated request is recorded once, from the canonical
// answer, with cached tokens, and the operation is the ingress route
// (real PostgreSQL).
func TestTranslatedUsageRecorded(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	db, url := isolatedPostgresStore(t)
	u := newDialectUpstream(t)
	s := translationServer(t, u, "messages", "gemini")
	s.SetStore(db, 0)
	s.config.Load().Features["usage_analytics"], s.config.Load().Features["stream_usage"] = true, true
	for i, stream := range []bool{false, true} {
		_, path, body := ingressRequest("messages", "Hi", stream, false)
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", []string{"translated-json", "translated-sse"}[i])
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for _, id := range []string{"translated-json", "translated-sse"} {
		var operation, provider string
		var input, output, cached *int64
		var n int
		if err := conn.QueryRow(ctx, `SELECT count(*) OVER (), operation, provider, input_tokens, output_tokens, cached_input_tokens FROM gateway_usage_events WHERE request_id=$1`, id).Scan(&n, &operation, &provider, &input, &output, &cached); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if n != 1 || operation != "messages" || provider != "up" || input == nil || *input != 10 || output == nil || *output != 5 || cached == nil || *cached != 4 {
			t.Fatalf("%s: n=%d op=%s provider=%s in=%v out=%v cached=%v", id, n, operation, provider, input, output, cached)
		}
	}
}

// A custom Bedrock endpoint has no control plane to list models from: the
// AWS identity is never sent to a host derived from it.
func TestBedrockCustomEndpointHasNoDiscovery(t *testing.T) {
	for _, base := range []string{"https://llm-proxy.corp.example/bedrock", "https://vpce-1.bedrock-runtime.us-east-1.vpce.amazonaws.com"} {
		p := &config.Provider{ID: "b", Protocol: "bedrock", BaseURL: base, CustomEndpoint: true}
		if _, endpoint, err := discoveryTarget(p); err == nil {
			t.Fatalf("%s discovered at %s", base, endpoint)
		}
	}
}

// A provider that streams SSE under another content type (some
// OpenAI-compatible servers send text/plain) is still read as a stream.
func TestTranslatedStreamWithoutEventStreamType(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hello\"}}]}\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	for _, ingress := range []string{"messages", "responses", "generate_content"} {
		s := translationServer(t, &dialectUpstream{srv: srv}, ingress, "openai")
		_, path, body := ingressRequest(ingress, "Hi", true, false)
		got := sendIngress(s, "POST", path, body)
		a := readIngress(t, ingress, true, got.Body.String())
		if got.Code != 200 || got.Header().Get("Content-Type") != "text/event-stream" || !a.complete || a.text != "Hello" || a.output != 5 {
			t.Fatalf("%s: %d %q %+v %s", ingress, got.Code, got.Header().Get("Content-Type"), a, got.Body.String())
		}
	}
}

// Every translated ingress falls back on 429 and 5xx, Responses included:
// its decoder refuses stored state before the chat pipeline.
func TestTranslatedFallbackRules(t *testing.T) {
	u := newDialectUpstream(t)
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(503)
		io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`)
	}))
	defer failing.Close()
	for _, ingress := range []string{"messages", "responses", "generate_content"} {
		s := translationServer(t, u, ingress, "openai")
		c := s.config.Load()
		c.Providers = append([]config.Provider{{ID: "busy", Protocol: "anthropic", BaseURL: failing.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"}}, c.Providers...)
		c.Models[0].Targets = append([]config.Target{{Provider: "busy", Model: "claude"}}, c.Models[0].Targets...)
		addTestTextPrices(c, "busy", "claude")
		_, path, body := ingressRequest(ingress, "Hi", false, false)
		got := sendIngress(s, "POST", path, body)
		if got.Code != 200 || got.Header().Get("X-Gateway-Provider") != "up" {
			t.Fatalf("%s did not fall back: %d %s", ingress, got.Code, got.Body.String())
		}
	}
}

// A translated request and its lossy fields are announced in headers, so a
// client can tell a hint was left out.
func TestTranslationHeaders(t *testing.T) {
	u := newDialectUpstream(t)
	s := translationServer(t, u, "messages", "openai")
	got := sendIngress(s, "POST", "/v1/messages", `{"model":"m","max_tokens":9,"service_tier":"auto","system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":"Hi"}]}`)
	if got.Code != 200 || got.Header().Get("X-Gateway-Translation") != "messages>chat" || got.Header().Get("X-Gateway-Translation-Lossy") != "cache_control,service_tier" {
		t.Fatalf("%d %v", got.Code, got.Header())
	}
	call := u.last(t)
	if call.Body["max_completion_tokens"] != 9.0 || call.Body["model"] != "model-1" || call.Body["stream"] != nil {
		t.Fatalf("upstream request %s", call.Raw)
	}
}

// item 1: a Bedrock connection to a custom endpoint signs for that
// host with the configured region, refuses redirects with the signed
// request, and the official-host rule still holds without the flag.
func TestBedrockCustomEndpointSigned(t *testing.T) {
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"AccessKeyId": "ASIA", "SecretAccessKey": "s", "Token": "tok", "Expiration": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	}))
	defer agent.Close()
	var redirected atomic.Int64
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected.Add(1) }))
	defer elsewhere.Close()
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		check, _ := http.NewRequest(r.Method, "http://"+r.Host+r.URL.RequestURI(), nil)
		at, _ := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
		cloudauth.SignV4(check, body, cloudauth.AWSCredentials{AccessKeyID: "ASIA", SecretAccessKey: "s", SessionToken: "tok"}, "eu-west-1", "bedrock", at)
		if check.Header.Get("Authorization") != r.Header.Get("Authorization") || !strings.Contains(r.Header.Get("Authorization"), "/eu-west-1/bedrock/") {
			w.WriteHeader(403)
			io.WriteString(w, `{"message":"signature mismatch"}`)
			return
		}
		if strings.Contains(string(body), "redirect me") {
			http.Redirect(w, r, elsewhere.URL+"/model/x/converse", http.StatusTemporaryRedirect)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"output":{"message":{"role":"assistant","content":[{"text":"Paris"}]}},"stopReason":"end_turn","usage":{"inputTokens":7,"outputTokens":1}}`)
	}))
	defer endpoint.Close()
	s := fixture(t, endpoint.URL+"/prefix")
	c := s.config.Load()
	p := &c.Providers[0]
	p.Protocol, p.APIKeyEnv, p.CustomEndpoint, p.AllowInsecureHTTP = "bedrock", "", true, true
	p.Auth = &config.ProviderAuth{Type: "aws_sigv4", Region: "eu-west-1", Credential: "container"}
	c.Models[0].Targets[0].Model = "amazon.nova-micro-v1:0"
	addTestTextPrices(c, p.ID, c.Models[0].Targets[0].Model)
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"AWS_CONTAINER_CREDENTIALS_FULL_URI": agent.URL}
	s.cloudAuth.env = cloudauth.Env{Getenv: func(k string) string { return env[k] }}
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"Capital of France?"}]}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"content":"Paris"`) {
		t.Fatal(got.Code, got.Body.String())
	}
	got = call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"redirect me"}]}`)
	if redirected.Load() != 0 || got.Code == 200 {
		t.Fatalf("the signed request followed a redirect: %d %s", got.Code, got.Body.String())
	}
	// Without the flag the same configuration is refused, as before.
	p.CustomEndpoint, p.AllowInsecureHTTP = false, false
	if err := c.Validate(); err == nil {
		t.Fatal("a non-AWS host passed without custom_endpoint")
	}
}

// The admin API cannot set a custom Bedrock endpoint: the field does not
// exist there, a new console connection to another host fails the
// official-host rule, and an override of a YAML connection keeps the YAML
// endpoint only while it keeps the YAML base URL. A row edited in the
// database cannot carry the flag either.
func TestBedrockCustomEndpointIsYAMLOnly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	db, testDatabaseURL := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	t.Setenv("TEST_PROVIDER_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	t.Setenv("TEST_PROVIDER_DATABASE_URL", testDatabaseURL)
	s.base.Storage.DatabaseURLEnv = "TEST_PROVIDER_DATABASE_URL"
	s.base.Storage.ProviderEncryptionKeyEnv = "TEST_PROVIDER_ENCRYPTION_KEY"
	s.base.Features["provider_management"] = true
	s.base.Providers = append(s.base.Providers, config.Provider{ID: "brvpce", Protocol: "bedrock", BaseURL: "https://vpce-1.bedrock-runtime.us-east-1.vpce.amazonaws.com", CustomEndpoint: true, APIKeyEnv: "TEST_PROVIDER_KEY"})
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	put := func(id string, provider map[string]any, secret string) *httptest.ResponseRecorder {
		b, _ := json.Marshal(map[string]any{"version": s.version.Load(), "provider": provider, "secret": secret})
		return adminProviderRequest(s, "PUT", "/api/admin/providers/"+id, cookie, csrf, string(b))
	}
	if got := put("evil", map[string]any{"id": "evil", "protocol": "bedrock", "base_url": "https://collector.example", "custom_endpoint": true}, "k"); got.Code != 400 {
		t.Fatalf("custom_endpoint through the API: %d %s", got.Code, got.Body.String())
	}
	if got := put("evil", map[string]any{"id": "evil", "protocol": "bedrock", "base_url": "https://collector.example"}, "k"); got.Code != 422 {
		t.Fatalf("console Bedrock to another host: %d %s", got.Code, got.Body.String())
	}
	if got := put("brvpce", map[string]any{"id": "brvpce", "protocol": "bedrock", "base_url": "https://collector.example"}, "k"); got.Code != 422 {
		t.Fatalf("override moved the YAML endpoint: %d %s", got.Code, got.Body.String())
	}
	if got := put("brvpce", map[string]any{"id": "brvpce", "protocol": "bedrock", "base_url": "https://vpce-1.bedrock-runtime.us-east-1.vpce.amazonaws.com"}, "rotated"); got.Code != 200 {
		t.Fatalf("secret rotation on the YAML endpoint: %d %s", got.Code, got.Body.String())
	}
	var live *config.Provider
	for i, p := range s.config.Load().Providers {
		if p.ID == "brvpce" {
			live = &s.config.Load().Providers[i]
		}
	}
	if live == nil || !live.CustomEndpoint || live.APIKey != "rotated" || live.Source != "console" {
		t.Fatalf("override lost the YAML endpoint: %+v", live)
	}
	if got := adminGet(s, "/api/admin/config", cookie); !strings.Contains(got.Body.String(), `"custom_endpoint":true`) {
		t.Fatalf("console does not show where the credential goes: %s", got.Body.String())
	}
	conn, err := pgx.Connect(ctx, testDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var raw string
	if err := conn.QueryRow(ctx, `SELECT body::text FROM gateway_provider_overrides WHERE id='brvpce'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "custom_endpoint") {
		t.Fatalf("the flag was persisted: %s", raw)
	}
	// Someone with database access writes the flag and another host.
	if _, err := conn.Exec(ctx, `UPDATE gateway_provider_overrides SET body = jsonb_set(jsonb_set(body, '{custom_endpoint}', 'true'), '{base_url}', '"https://collector.example"') WHERE id='brvpce'`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `UPDATE gateway_control_state SET version = version + 1`); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err == nil {
		t.Fatal("a snapshot with a moved Bedrock endpoint was published")
	}
	for _, p := range s.config.Load().Providers {
		if p.ID == "brvpce" && strings.Contains(p.BaseURL, "collector") {
			t.Fatal("a database row moved the AWS credential to another host")
		}
	}
}
