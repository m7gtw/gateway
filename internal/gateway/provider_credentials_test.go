package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
)

const credentialChatFixture = `{"model":"upstream-model","messages":[{"role":"user","content":"file_id is literal text"}]}`

func credentialPoolFixture(t *testing.T, endpoint string) (*Server, *config.Provider, context.Context) {
	t.Helper()
	s := fixture(t, endpoint)
	c := s.config.Load()
	c.Features["provider_credential_pools"], c.Features["provider_credential_cooldowns"] = true, true
	p := &c.Providers[0]
	weight := 3
	p.APIKey, p.APIKeyEnv = "", ""
	p.PrimaryCredentialID = "first"
	p.Credentials = []config.ProviderCredential{{ID: "first", APIKey: "pool-secret-first", Weight: &weight}, {ID: "second", APIKey: "pool-secret-second"}}
	ctx := context.WithValue(context.Background(), configContextKey{}, c)
	return s, p, credentialChatContext(ctx)
}

func TestProviderCredentialWeightedCooldownPrimaryAndGeneration(t *testing.T) {
	s, p, ctx := credentialPoolFixture(t, "http://unused.invalid")
	now := time.Unix(1700000000, 0)
	s.providerCredentials.now = func() time.Time { return now }
	counts := map[string]int{}
	var oldReceipt *providerCredentialReceipt
	for i := 0; i < 40; i++ {
		captured, receipt, err := s.selectProviderCredential(ctx, p, []byte(credentialChatFixture))
		if err != nil {
			t.Fatal(err)
		}
		counts[captured.APIKey]++
		if captured.APIKeyEnv != "" || captured.HasCredentialPool() {
			t.Fatal("send handle can re-resolve")
		}
		if captured.APIKey == "pool-secret-first" {
			oldReceipt = receipt
		}
	}
	if counts["pool-secret-first"] != 30 || counts["pool-secret-second"] != 10 {
		t.Fatalf("weights: %v", counts)
	}
	s.observeProviderCredential(ctx, oldReceipt, &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": []string{"2"}}})
	for i := 0; i < 4; i++ {
		got, _, err := s.selectProviderCredential(ctx, p, []byte(credentialChatFixture))
		if err != nil || got.APIKey != "pool-secret-second" {
			t.Fatalf("cooldown choice: %v %v", got, err)
		}
	}
	// Primary-only operations ignore weighted cooldown, never account-switch.
	plain := context.WithValue(context.Background(), configContextKey{}, s.config.Load())
	got, _, err := s.selectProviderCredential(plain, p, []byte(credentialChatFixture))
	if err != nil || got.APIKey != "pool-secret-first" {
		t.Fatal("primary ignored")
	}
	now = now.Add(2 * time.Second)
	got, _, err = s.selectProviderCredential(ctx, p, []byte(credentialChatFixture))
	if err != nil {
		t.Fatal(err)
	}
	// Same-ID material rotation installs a fresh generation. An old completion
	// must not cool or reset the replacement's state.
	p.Credentials[0].APIKey = "pool-secret-replacement"
	got, receipt, err := s.selectProviderCredential(ctx, p, []byte(credentialChatFixture))
	if err != nil {
		t.Fatal(err)
	}
	s.observeProviderCredential(ctx, oldReceipt, &http.Response{StatusCode: 401, Header: http.Header{}})
	s.providerCredentials.mu.Lock()
	if !receipt.pool.entries[0].until.IsZero() {
		t.Fatal("late feedback cooled replacement")
	}
	s.providerCredentials.mu.Unlock()
	p.Credentials[0].Disabled = true
	if _, _, err = s.selectProviderCredential(plain, p, nil); credentialUnavailable(err) == nil {
		t.Fatal("disabled primary silently switched account")
	}
	_ = got
}

func TestProviderCredentialAllUnavailableIsNotSent(t *testing.T) {
	var calls int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(429)
		_, _ = io.WriteString(w, `{"error":"rate limit"}`)
	}))
	defer upstream.Close()
	s, p, ctx := credentialPoolFixture(t, upstream.URL)
	now := time.Unix(1700000000, 0)
	s.providerCredentials.now = func() time.Time { return now }
	for i := 0; i < 2; i++ {
		_, receipt, err := s.selectProviderCredential(ctx, p, []byte(credentialChatFixture))
		if err != nil {
			t.Fatal(err)
		}
		s.observeProviderCredential(ctx, receipt, &http.Response{StatusCode: 429, Header: http.Header{}})
	}
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"x"}]}`)
	if got.Code != 503 || !strings.Contains(got.Body.String(), "provider_credentials_unavailable") || calls != 0 || got.Header().Get("Retry-After") != "30" {
		t.Fatalf("refusal: %d calls=%d retry=%s %s", got.Code, calls, got.Header().Get("Retry-After"), got.Body.String())
	}
	// Secret rotation and even an unresolved primary cannot revive legacy key.
	p.Credentials[0].APIKey = ""
	p.Credentials[1].APIKey = ""
	p.APIKey = "inactive-legacy"
	if _, _, err := s.selectProviderCredential(ctx, p, []byte(credentialChatFixture)); credentialUnavailable(err) == nil {
		t.Fatal("legacy credential revived")
	}
}

func TestProviderCredentialConcurrentSelectionAndCanceledWaiter(t *testing.T) {
	s, p, ctx := credentialPoolFixture(t, "http://unused.invalid")
	var wg sync.WaitGroup
	var mu sync.Mutex
	counts := map[string]int{}
	for i := 0; i < 80; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, _, err := s.selectProviderCredential(ctx, p, []byte(credentialChatFixture))
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			counts[got.APIKey]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if counts["pool-secret-first"] != 60 || counts["pool-secret-second"] != 20 {
		t.Fatalf("concurrent weights %v", counts)
	}
	owner := s.providerCredentials.providers[p.ID]
	owner.admission <- struct{}{}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := s.selectProviderCredential(canceled, p, []byte(credentialChatFixture)); err != context.Canceled {
		t.Fatalf("waiter cancellation %v", err)
	}
	<-owner.admission
}

func TestProviderCredentialProfileFinalWireAndPrimaryInverse(t *testing.T) {
	cases := []struct {
		protocol, body string
		eligible       bool
	}{
		{"openai", credentialChatFixture, true},
		{"openai", `{"model":"x","messages":[{"role":"user","content":"hi"}],"store":false,"stream":true,"stream_options":{"include_usage":true}}`, true},
		{"openai", `{"model":"x","messages":[{"role":"assistant","content":"hi","audio":{"id":"audio-1"}}]}`, false},
		{"openai", `{"model":"x","messages":[{"role":"user","content":[{"type":"file","file":{"file_id":"file-1"}}]}]}`, false},
		{"openai", `{"model":"x","messages":[{"role":"user","content":"first","content":"last"}]}`, false},
		{"openai", `{"model":"x","messages":[{"Role":"user","content":"hi"}]}`, false},
		{"openai", `{"model":"x","messages":[{"role":"user","content":"hi"}],"store":true}`, false},
		{"openai", `{"model":"x","messages":[{"role":"user","content":"hi"}],"tools":[]}`, false},
		{"openai", `{"model":"x","input":"hi","store":false}`, false},
		{"anthropic", `{"model":"x","max_tokens":8,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`, true},
		{"anthropic", `{"model":"x","max_tokens":8,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"file","file_id":"file-1"}}]}]}`, false},
		{"gemini", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":8}}`, true},
		{"gemini", `{"contents":[{"role":"user","parts":[{"fileData":{"fileUri":"files/1"}}]}]}`, false},
	}
	for _, tc := range cases {
		p := config.Provider{Protocol: tc.protocol}
		if got := credentialChatEligible(&p, []byte(tc.body)); got != tc.eligible {
			t.Errorf("%s profile got%v want%v: %s", tc.protocol, got, tc.eligible, tc.body)
		}
	}
	s, p, _ := credentialPoolFixture(t, "http://unused.invalid")
	// A native Messages-shaped body must not become weighted by shape/path.
	p.Protocol = "anthropic"
	ctx := context.WithValue(context.Background(), configContextKey{}, s.config.Load())
	for i := 0; i < 4; i++ {
		got, receipt, err := s.selectProviderCredential(ctx, p, []byte(cases[9].body))
		if err != nil || receipt != nil || got.APIKey != "pool-secret-first" {
			t.Fatal("native path became weighted")
		}
	}
}

func TestProviderCredentialRuntimeMaterialAndCacheIdentity(t *testing.T) {
	s, p, ctx := credentialPoolFixture(t, "http://unused.invalid")
	before := providerCredentialIdentity(p)
	p.Credentials[0].APIKey = ""
	p.Credentials[0].APIKeyEnv = "CREDENTIALS_ROTATED_SECRET"
	t.Setenv("CREDENTIALS_ROTATED_SECRET", "invalid\x01secret")
	for i := 0; i < 3; i++ {
		got, _, err := s.selectProviderCredential(ctx, p, []byte(credentialChatFixture))
		if err != nil || got.APIKey != "pool-secret-second" {
			t.Fatal("invalid material not excluded")
		}
	}
	if _, err := primaryCredentialProvider(p); credentialUnavailable(err) == nil {
		t.Fatal("invalid primary accepted")
	}
	t.Setenv("CREDENTIALS_ROTATED_SECRET", "valid-replacement")
	after := providerCredentialIdentity(p)
	if string(before) == string(after) {
		t.Fatal("effective material missing from namespace")
	}
	p.Credentials[1].APIKey = "valid-replacement"
	if _, _, err := s.selectProviderCredential(ctx, p, []byte(credentialChatFixture)); credentialUnavailable(err) == nil {
		t.Fatal("duplicate effective identities accepted")
	}
	// Namespace material is digest-only for pools, never exposed plaintext.
	if strings.Contains(string(after), "valid-replacement") {
		t.Fatal("namespace retained plaintext")
	}
}

func TestProviderCredentialChatHTTPProtocolsAndStreamSingleSend(t *testing.T) {
	for _, protocol := range []string{"openai", "anthropic", "gemini"} {
		for _, stream := range []bool{false, true} {
			t.Run(protocol+map[bool]string{false: "-json", true: "-stream"}[stream], func(t *testing.T) {
				seen := map[string]int{}
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					secret := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
					if protocol == "anthropic" {
						secret = r.Header.Get("X-Api-Key")
					}
					if protocol == "gemini" {
						secret = r.Header.Get("X-Goog-Api-Key")
					}
					seen[secret]++
					_, _ = io.Copy(io.Discard, r.Body)
					if !stream {
						w.Header().Set("Content-Type", "application/json")
						switch protocol {
						case "openai":
							_, _ = io.WriteString(w, `{"id":"chat-1","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
						case "anthropic":
							_, _ = io.WriteString(w, `{"id":"msg-1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
						case "gemini":
							_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}}`)
						}
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					switch protocol {
					case "openai":
						_, _ = io.WriteString(w, "data: {\"id\":\"chat-1\",\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
					case "anthropic":
						_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg-1\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
					case "gemini":
						_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":1,\"candidatesTokenCount\":1,\"totalTokenCount\":2}}\n\n")
					}
				}))
				defer upstream.Close()
				s, p, _ := credentialPoolFixture(t, upstream.URL)
				p.Protocol = protocol
				s.config.Load().Features["anthropic_messages"], s.config.Load().Features["gemini_generate_content"] = true, true
				body := `{"model":"public","messages":[{"role":"user","content":"hello"}]}`
				if stream {
					body = `{"model":"public","messages":[{"role":"user","content":"hello"}],"stream":true}`
				}
				for i := 0; i < 4; i++ {
					got := call(s, "POST", "/v1/chat/completions", testToken, body)
					if got.Code != 200 || !strings.Contains(got.Body.String(), "ok") {
						t.Fatalf("chat result %d %s", got.Code, got.Body.String())
					}
				}
				if seen["pool-secret-first"] != 3 || seen["pool-secret-second"] != 1 || len(seen) != 2 {
					t.Fatalf("not one immutable send per attempt: %v", seen)
				}
			})
		}
	}
}

func TestProviderCredentialNotSentFallbackKeepsAccounting(t *testing.T) {
	var firstCalls, secondCalls int
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { firstCalls++ }))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	defer second.Close()
	s, p, ctx := credentialPoolFixture(t, first.URL)
	c := s.config.Load()
	c.Features["inference_fallback"] = true
	c.Providers = append(c.Providers, config.Provider{ID: "b", Protocol: "openai", BaseURL: second.URL, APIKey: "scalar-second"})
	c.Models[0].Targets = append(c.Models[0].Targets, config.Target{Provider: "b", Model: "other"})
	addTestTextPrices(c, "b", "other")
	// Rebind pointer after append may have moved the provider slice.
	p = &c.Providers[0]
	for i := 0; i < 2; i++ {
		_, receipt, err := s.selectProviderCredential(ctx, p, []byte(credentialChatFixture))
		if err != nil {
			t.Fatal(err)
		}
		s.observeProviderCredential(ctx, receipt, &http.Response{StatusCode: 429, Header: http.Header{}})
	}
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hello"}]}`)
	if got.Code != 200 || firstCalls != 0 || secondCalls != 1 || got.Header().Get("X-Gateway-Provider") != "b" {
		t.Fatalf("fallback %d a=%d b=%d %s", got.Code, firstCalls, secondCalls, got.Body.String())
	}
	// The common dispatcher must not mark a durable attempt for a local refusal.
	u := &usageState{durable: &durableReceipt{}}
	direct := context.WithValue(ctx, usageContextKey{}, u)
	if _, err := s.forward(direct, p, "/chat/completions", "application/json", []byte(credentialChatFixture)); credentialUnavailable(err) == nil {
		t.Fatalf("expected local refusal: %v", err)
	}
	if u.durable.attempts != 0 || u.sends != 0 {
		t.Fatal("local refusal invented a durable send")
	}
}

func TestProviderCredentialTranslatedNativeIngressKeepsPrimary(t *testing.T) {
	seen := map[string]int{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen[r.Header.Get("Authorization")]++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chat-1","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	defer upstream.Close()
	s, _, _ := credentialPoolFixture(t, upstream.URL)
	c := s.config.Load()
	c.Features["ingress_translation"] = true
	c.Features["anthropic_messages"] = true
	c.Models[0].Capabilities = []string{"messages"}
	for i := 0; i < 4; i++ {
		got := retryCall(s, "/v1/messages", `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"hello"}]}`)
		if got.Code != 200 {
			t.Fatalf("translated native ingress: %d %s", got.Code, got.Body.String())
		}
	}
	if seen["Bearer pool-secret-first"] != 4 || len(seen) != 1 {
		t.Fatalf("native ingress became weighted: %v", seen)
	}
}

func TestProviderCredentialCooldownBoundsAndCanceledFeedback(t *testing.T) {
	now := time.Unix(1700000000, 0)
	for _, tc := range []struct {
		header string
		want   time.Duration
	}{{"", 30 * time.Second}, {"2", 2 * time.Second}, {"999999999999999999999", 30 * time.Second}, {"-1", 30 * time.Second}, {"bad", 30 * time.Second}, {"0", 0}, {now.Add(5 * time.Second).UTC().Format(http.TimeFormat), 5 * time.Second}, {now.Add(time.Hour).UTC().Format(http.TimeFormat), 30 * time.Second}} {
		if got := credentialCooldown(tc.header, 30*time.Second, now); got != tc.want {
			t.Errorf("Retry-After %q got%s want%s", tc.header, got, tc.want)
		}
	}
	s, p, ctx := credentialPoolFixture(t, "http://unused.invalid")
	s.providerCredentials.now = func() time.Time { return now }
	_, receipt, err := s.selectProviderCredential(ctx, p, []byte(credentialChatFixture))
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	s.observeProviderCredential(canceled, receipt, &http.Response{StatusCode: 429, Header: http.Header{}})
	if !receipt.pool.entries[receipt.index].until.IsZero() {
		t.Fatal("canceled request changed future selection")
	}
	newConfig := *s.config.Load()
	s.config.Store(&newConfig)
	s.observeProviderCredential(ctx, receipt, &http.Response{StatusCode: 429, Header: http.Header{}})
	if !receipt.pool.entries[receipt.index].until.IsZero() {
		t.Fatal("old configuration completion changed state")
	}
}

func TestProviderCredentialExactAndLatencyNamespacesAndSemanticBypass(t *testing.T) {
	s, p, _ := credentialPoolFixture(t, "http://unused.invalid")
	c := s.config.Load()
	model := &c.Models[0]
	cache := newExactResponseCache()
	first := cache.snapshotIdentity(c)
	latencyFirst := latencySignature(c, model)
	p.Credentials[1].APIKey = "another-pool-material"
	if first == cache.snapshotIdentity(c) || latencyFirst == latencySignature(c, model) {
		t.Fatal("effective pool material did not invalidate private namespaces")
	}
	c.Features["semantic_cache"] = true
	c.Features["provider_credential_pools"] = false // bypass is safe even while weighting is off
	model.SemanticCache = &config.SemanticCachePolicy{Enabled: true, TTL: "1m"}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	body := map[string]json.RawMessage{"messages": json.RawMessage(`[{"role":"user","content":"hello"}]`)}
	messages := []json.RawMessage{json.RawMessage(`{"role":"user","content":"hello"}`)}
	if sess := s.prepareSemanticCache(r, &c.Keys[0], model.ID, model, body, messages, false, ""); sess != nil {
		t.Fatal("pooled answer model entered semantic cache")
	}
	// The embedding model may use a pool even when the answer does not.
	answerProvider := *p
	answerProvider.ID = "scalar"
	answerProvider.Credentials = nil
	answerProvider.APIKey = "scalar-key"
	c.Providers = append(c.Providers, answerProvider)
	embedding := config.Model{ID: "embedding", Targets: []config.Target{{Provider: p.ID, Model: "embed"}}}
	c.Models = append(c.Models, embedding)
	model = &c.Models[0]
	model.Targets = []config.Target{{Provider: "scalar", Model: "answer"}}
	model.SemanticCache.EmbeddingModel = "embedding"
	if sess := s.prepareSemanticCache(r, &c.Keys[0], model.ID, model, body, messages, false, ""); sess != nil {
		t.Fatal("pooled embedding model entered semantic cache")
	}
}

func TestProviderCredentialHTTPFailureCoolsFutureCallsWithoutRetry(t *testing.T) {
	seen := []string{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		if len(seen) == 1 {
			w.WriteHeader(401)
			_, _ = io.WriteString(w, `{"error":{"message":"bad auth"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer upstream.Close()
	s, _, _ := credentialPoolFixture(t, upstream.URL)
	body := `{"model":"public","messages":[{"role":"user","content":"hello"}]}`
	if got := call(s, "POST", "/v1/chat/completions", testToken, body); got.Code != 401 || len(seen) != 1 {
		t.Fatalf("credential error retried: %d calls=%d", got.Code, len(seen))
	}
	if got := call(s, "POST", "/v1/chat/completions", testToken, body); got.Code != 200 || len(seen) != 2 {
		t.Fatalf("future selection %d calls=%d", got.Code, len(seen))
	}
	if seen[0] != "Bearer pool-secret-first" || seen[1] != "Bearer pool-secret-second" {
		t.Fatalf("cooldown did not affect future call: %v", seen)
	}
}

type credentialAdmissionContext struct {
	context.Context
	entered chan struct{}
	once    sync.Once
}

func (c *credentialAdmissionContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.entered) })
	return c.Context.Done()
}

func TestProviderCredentialResolutionCannotPublishOldMaterialAfterNewGeneration(t *testing.T) {
	s, p, ctx := credentialPoolFixture(t, "http://unused.invalid")
	p.Credentials[0].APIKey = ""
	p.Credentials[0].APIKeyEnv = "CREDENTIALS_ORDERED_SECRET"
	t.Setenv("CREDENTIALS_ORDERED_SECRET", "original-material")
	if _, _, err := s.selectProviderCredential(ctx, p, []byte(credentialChatFixture)); err != nil {
		t.Fatal(err)
	}
	owner := s.providerCredentials.providers[p.ID]
	owner.admission <- struct{}{}
	waiting := &credentialAdmissionContext{Context: ctx, entered: make(chan struct{})}
	type result struct {
		p   *config.Provider
		r   *providerCredentialReceipt
		err error
	}
	completed := make(chan result, 1)
	go func() {
		p, r, err := s.selectProviderCredential(waiting, p, []byte(credentialChatFixture))
		completed <- result{p, r, err}
	}()
	<-waiting.entered // positive witness: the same-provider selection is waiting
	t.Setenv("CREDENTIALS_ORDERED_SECRET", "replacement-material")
	<-owner.admission
	got := <-completed
	if got.err != nil {
		t.Fatal(got.err)
	}
	if got.p.APIKey == "original-material" {
		t.Fatal("waiting selection captured material before its admission")
	}
	// Install and cool the replacement, then prove subsequent selection does
	// not resurrect the old generation or discard its recorded cooldown.
	var receipt *providerCredentialReceipt
	for i := 0; i < 4; i++ {
		p, r, err := s.selectProviderCredential(ctx, p, []byte(credentialChatFixture))
		if err != nil {
			t.Fatal(err)
		}
		if p.APIKey == "replacement-material" {
			receipt = r
			break
		}
	}
	if receipt == nil {
		t.Fatal("replacement was not selected")
	}
	s.observeProviderCredential(ctx, receipt, &http.Response{StatusCode: 429, Header: http.Header{}})
	for i := 0; i < 4; i++ {
		got, _, err := s.selectProviderCredential(ctx, p, []byte(credentialChatFixture))
		if err != nil || got.APIKey != "pool-secret-second" {
			t.Fatal("replacement generation lost cooldown")
		}
	}
}

func TestProviderCredentialDiscoveryCapturesPrimaryAcrossPages(t *testing.T) {
	seen := []string{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("X-Api-Key"))
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("after_id") == "" {
			t.Setenv("CREDENTIALS_CATALOG_SECRET", "replaced-primary")
			_, _ = io.WriteString(w, `{"data":[{"id":"first-model","display_name":"First"}],"has_more":true,"last_id":"first-model"}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":[{"id":"second-model","display_name":"Second"}],"has_more":false}`)
	}))
	defer upstream.Close()
	s, p, ctx := credentialPoolFixture(t, upstream.URL)
	p.Protocol = "anthropic"
	p.Credentials[0].APIKey = ""
	p.Credentials[0].APIKeyEnv = "CREDENTIALS_CATALOG_SECRET"
	t.Setenv("CREDENTIALS_CATALOG_SECRET", "original-primary")
	snapshot, _, err := s.discoverConnection(ctx, p)
	if err != nil || len(snapshot.Models) != 2 {
		t.Fatalf("catalog: %v %+v", err, snapshot)
	}
	if len(seen) != 2 || seen[0] != "original-primary" || seen[1] != "original-primary" {
		t.Fatalf("pagination changed accounts: %v", seen)
	}
	p.Credentials[0].Disabled = true
	if _, _, err = s.discoverConnection(ctx, p); credentialUnavailable(err) == nil {
		t.Fatal("disabled primary served old catalog")
	}
}

func TestProviderCredentialCanceledPrimaryNeverStartsDurableAttempt(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		s, p, base := credentialPoolFixture(t, "http://unused.invalid")
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["provider_credential_pools"] = enabled })
		u := &usageState{durable: &durableReceipt{}}
		ctx := context.WithValue(base, usageContextKey{}, u)
		ctx, cancel := context.WithCancel(ctx)
		cancel()
		if _, _, err := s.selectProviderCredential(ctx, p, nil); err != context.Canceled {
			t.Fatalf("canceled primary selected: flag=%v err=%v", enabled, err)
		}
		if _, err := s.forward(ctx, p, "/chat/completions", "application/json", []byte(credentialChatFixture)); err != context.Canceled {
			t.Fatalf("canceled forward: %v", err)
		}
		if u.durable.attempts != 0 {
			t.Fatal("canceled-before-send became financially unknown")
		}
	}
}

func TestProviderCredentialDiagnosticsCorrelateNamedEntryWithoutMaterial(t *testing.T) {
	s, p, ctx := credentialPoolFixture(t, "http://unused.invalid")
	p.Credentials[0].APIKey = ""
	p.Credentials[0].APIKeyEnv = "CREDENTIALS_PRIVATE_REFERENCE"
	t.Setenv("CREDENTIALS_PRIVATE_REFERENCE", "synthetic-private-provider-token")
	var output bytes.Buffer
	s.log = slog.New(telemetry.NewContextHandler(slog.NewJSONHandler(&output, nil)))
	span := telemetry.SpanContext{RequestID: "credentials-diagnostic-request", TraceID: "1234567890abcdef1234567890abcdef", SpanID: "1234567890abcdef", Flags: "01"}
	ctx = telemetry.ContextWithSpan(ctx, span)
	_, receipt, err := s.selectProviderCredential(ctx, p, []byte(credentialChatFixture))
	if err != nil {
		t.Fatal(err)
	}
	s.observeProviderCredential(ctx, receipt, &http.Response{StatusCode: 429, Header: http.Header{}})
	scalar := context.WithValue(context.Background(), configContextKey{}, s.config.Load())
	scalar = telemetry.ContextWithSpan(scalar, span)
	if _, _, err = s.selectProviderCredential(scalar, p, nil); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected selection/cooldown/primary records, got%d", len(lines))
	}
	for _, line := range lines {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		if event["credential_id"] != "first" || event["request_id"] != span.RequestID || event["trace_id"] != span.TraceID || event["span_id"] != span.SpanID {
			t.Fatal("missing named-entry request/trace correlation")
		}
	}
	raw := output.String()
	signature := sha256.Sum256([]byte("synthetic-private-provider-token"))
	for _, forbidden := range []string{"CREDENTIALS_PRIVATE_REFERENCE", "synthetic-private-provider-token", "pool-secret-second", hex.EncodeToString(signature[:]), "api_key", "fingerprint", "ciphertext", "Authorization"} {
		if strings.Contains(raw, forbidden) {
			t.Fatal("credential diagnostic exposed private material")
		}
	}
}
