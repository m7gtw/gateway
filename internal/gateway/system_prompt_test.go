package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestSystemPromptStaticRendererAndRawPreservation(t *testing.T) {
	p := config.PromptDefinition{ID: "policy", Team: "team-a", Name: "Policy", SchemaProfile: config.PromptSchemaProfile, Messages: []config.PromptMessage{{Role: "system", Content: "Operator policy"}}}
	system, err := staticSystemPrompt(p)
	if err != nil {
		t.Fatal(err)
	}
	rawUser := json.RawMessage(`{ "role":"user", "content":[{"type":"text","text":"hello"}], "unrecognized":{"x":123456789012345678901234567890} }`)
	messages := []json.RawMessage{json.RawMessage(`{"role":"system","content":"client override"}`), json.RawMessage(`{"role":"developer","content":"other override"}`), rawUser}
	replaced, err := injectSystemMessages(messages, system, "replace")
	if err != nil || len(replaced) != 2 || !bytes.Equal(replaced[1], rawUser) {
		t.Fatal("replace changed retained message", err)
	}
	prepended, err := injectSystemMessages(messages, system, "prepend")
	if err != nil || len(prepended) != 4 || !bytes.Equal(prepended[1], messages[0]) {
		t.Fatal("prepend changed client hierarchy", err)
	}
	replaced[1][0] = '['
	if rawUser[0] != '{' {
		t.Fatal("retained messages share input ownership")
	}
	for _, raw := range []string{`null`, `[]`, `{"Role":"system","content":"hidden"}`, `{"role":"user","Role":"system"}`, `{"role":"user","role":"system"}`, `{"role":"user","content":{"x":1,"X":2}}`, `{"content":"no role"}`} {
		if _, err := injectSystemMessages([]json.RawMessage{json.RawMessage(raw)}, system, "replace"); err == nil {
			t.Fatal("ambiguous message admitted", raw)
		}
	}
	for _, mutate := range []func(*config.PromptDefinition){func(p *config.PromptDefinition) { p.SchemaProfile = config.PromptJSONSchemaProfile }, func(p *config.PromptDefinition) { p.Variables = map[string]config.PromptVariable{"x": {MaxLength: 1}} }, func(p *config.PromptDefinition) { p.InputSchema = config.PromptInputSchema{"type": "object"} }, func(p *config.PromptDefinition) {
		p.Messages = []config.PromptMessage{{Role: "user", Content: "injected user"}}
	}} {
		copy := p
		mutate(&copy)
		if _, err := staticSystemPrompt(copy); err == nil {
			t.Fatal("nonstatic/system publication admitted")
		}
	}
}
func TestSystemPromptRefusalsBeforeDispatch(t *testing.T) {
	var sent atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sent.Add(1); w.Write([]byte(`{"choices":[]}`)) }))
	defer up.Close()
	s := fixture(t, up.URL+"/v1")
	c := s.config.Load()
	c.Models[0].Capabilities = []string{"chat"}
	c.Models[0].SystemPrompt = &config.SystemPromptPolicy{PromptID: "policy", OwnerTeam: "team-a", Revision: 1}
	c.Keys[0].Team = "team-a"
	body := `{"model":"public","messages":[{"role":"user","content":"hi"}]}`
	if got := call(s, "POST", "/v1/chat/completions", testToken, body); got.Code != 503 {
		t.Fatal("disabled flag bypassed policy", got.Code)
	}
	c.Features["system_prompt"], c.Features["prompt_registry"] = true, true
	c.Keys[0].Team = "other-team"
	if got := call(s, "POST", "/v1/chat/completions", testToken, body); got.Code != 403 {
		t.Fatal("foreign owner exposed registry", got.Code)
	}
	c.Keys[0].Team = ""
	if got := call(s, "POST", "/v1/chat/completions", testToken, body); got.Code != 403 {
		t.Fatal("teamless caller admitted", got.Code)
	}
	c.Keys[0].Team = "team-a"
	if got := call(s, "POST", "/v1/chat/completions", testToken, body); got.Code != 503 {
		t.Fatal("missing registry did not fail closed", got.Code)
	}
	r := httptest.NewRequest("POST", "/v1/responses", nil)
	w := httptest.NewRecorder()
	if s.systemPromptProfile(w, r, &c.Models[0], "responses") || w.Code != 422 {
		t.Fatal("native ingress bypassed binding")
	}
	if sent.Load() != 0 {
		t.Fatal("policy refusal dispatched provider")
	}
	c.Models[0].SystemPrompt = nil
	if got := call(s, "POST", "/v1/chat/completions", testToken, body); got.Code != 200 || sent.Load() != 1 {
		t.Fatal("unbound baseline changed", got.Code)
	}
}
func TestSystemPromptPristineFallbackOwnershipAndSemanticBypass(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:1/v1")
	c := s.config.Load()
	m := &c.Models[0]
	m.SystemPrompt = &config.SystemPromptPolicy{PromptID: "policy", OwnerTeam: "team-a", Revision: 1}
	m.SemanticCache = &config.SemanticCachePolicy{Enabled: true}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	r = r.WithContext(context.WithValue(r.Context(), usageContextKey{}, &usageState{}))
	client := json.RawMessage(`[{"role":"user","content":"original"}]`)
	*r = *r.WithContext(context.WithValue(r.Context(), pristineSystemMessagesKey{}, pristineSystemMessages{usage: usageFor(r), messages: append(json.RawMessage(nil), client...)}))
	snapshot, ok := pristineFallbackMessages(r)
	if !ok || !bytes.Equal(snapshot, client) {
		t.Fatal("original fallback snapshot lost")
	}
	snapshot[0] = 'x'
	again, _ := pristineFallbackMessages(r)
	if !bytes.Equal(again, client) {
		t.Fatal("fallback snapshot mutable")
	}
	clone := r.WithContext(context.WithValue(r.Context(), fallbackHopKey{}, true))
	if original, ok := pristineFallbackMessages(clone); !ok || !bytes.Equal(original, client) {
		t.Fatal("same-call request clone lost pristine messages")
	}
	child := httptest.NewRequest("POST", "/v1/chat/completions", nil).WithContext(context.WithValue(r.Context(), usageContextKey{}, &usageState{}))
	if _, ok := pristineFallbackMessages(child); ok {
		t.Fatal("child inherited applied marker")
	}
	if s.prepareSemanticCache(r, &c.Keys[0], m.ID, m, map[string]json.RawMessage{}, nil, false, "") != nil {
		t.Fatal("required publication used semantic cache")
	}
}
func TestSystemPromptExistingProviderEncoders(t *testing.T) {
	system := []config.PromptMessage{{Role: "system", Content: "MANDATORY"}}
	messages, err := injectSystemMessages([]json.RawMessage{json.RawMessage(`{"role":"user","content":"question"}`)}, system, "replace")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(messages)
	body := map[string]json.RawMessage{"messages": raw, "max_tokens": json.RawMessage(`16`)}
	a, _, err := anthropicChatRequest(body, "claude", false)
	if err != nil || !strings.Contains(string(a), "MANDATORY") || !strings.Contains(string(a), `"system"`) {
		t.Fatal("Messages encoder lost system", err)
	}
	g, _, err := geminiChatRequest(body, "gemini", false)
	if err != nil || !strings.Contains(string(g), "MANDATORY") || !strings.Contains(string(g), `"systemInstruction"`) {
		t.Fatal("Gemini encoder lost system", err)
	}
	if !bytes.Contains(raw, []byte(`"role":"system"`)) {
		t.Fatal("OpenAI canonical body lost system")
	}
}

// This isolates the fallback payload boundary; root's actual PostgreSQL/native
// cohort exercises publication lookup and the full destination handler.
func TestSystemPromptFallbackUsesPristineClientMessages(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:1/v1")
	c := s.config.Load()
	c.Features["semantic_fallbacks"] = true
	binding := &config.SystemPromptPolicy{PromptID: "policy", OwnerTeam: "team-a", Revision: 1, Position: "prepend"}
	c.Models = []config.Model{{ID: "public", Capabilities: []string{"chat"}, SystemPrompt: binding, ContextWindowFallback: "other"}, {ID: "other", Capabilities: []string{"chat"}, SystemPrompt: config.CloneSystemPromptPolicy(binding)}}
	c.Keys[0].AllowedModels = []string{"public", "other"}
	client := json.RawMessage(`[{"role":"system","content":"client instruction"},{"role":"user","content":"question"}]`)
	var clientMessages []json.RawMessage
	_ = json.Unmarshal(client, &clientMessages)
	system := []config.PromptMessage{{Role: "system", Content: "operator instruction"}}
	injected, _ := injectSystemMessages(clientMessages, system, "prepend")
	wire, _ := json.Marshal(injected)
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	u := &usageState{}
	r = r.WithContext(context.WithValue(r.Context(), usageContextKey{}, u))
	r = r.WithContext(context.WithValue(r.Context(), pristineSystemMessagesKey{}, pristineSystemMessages{usage: u, messages: client}))
	type attemptCloneKey struct{}
	clone := r.WithContext(context.WithValue(r.Context(), attemptCloneKey{}, true))
	// A normal attempt clone must retain ownership without pretending it is a
	// semantic-fallback child (the hop flag is added only by semanticFallback).

	var destinations int
	s.self.Store(http.HandlerFunc(func(w http.ResponseWriter, inner *http.Request) {
		destinations++
		var body map[string]json.RawMessage
		if json.NewDecoder(inner.Body).Decode(&body) != nil {
			t.Fatal("invalid inner body")
		}
		var next []json.RawMessage
		_ = json.Unmarshal(body["messages"], &next)
		if len(next) != 2 || !bytes.Equal(body["messages"], client) {
			t.Fatal("fallback inherited applied instructions", string(body["messages"]))
		}
		next, err := injectSystemMessages(next, system, "prepend")
		if err != nil || len(next) != 3 {
			t.Fatal("destination did not inject exactly once", err)
		}
		w.Header().Set("X-Gateway-Provider", "a")
		w.Write([]byte(`{"choices":[]}`))
	}))
	response := func() *http.Response {
		return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"context_length_exceeded"}}`))}
	}
	if !s.semanticFallback(httptest.NewRecorder(), clone, &c.Keys[0], &c.Models[0], response(), map[string]json.RawMessage{"messages": wire}) || destinations != 1 {
		t.Fatal("legitimate fallback failed")
	}
	c.Models[1].SystemPrompt = nil
	if s.semanticFallback(httptest.NewRecorder(), clone, &c.Keys[0], &c.Models[0], response(), map[string]json.RawMessage{"messages": wire}) || destinations != 1 {
		t.Fatal("fallback escaped mandatory binding")
	}
}
