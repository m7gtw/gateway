package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTargetConditionsPlainEligibilityAndCacheIdentity(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"conditional_routing": true}, Models: []config.Model{{ID: "model", Targets: []config.Target{{Provider: "a", Model: "upstream", When: &config.TargetWhen{TeamIDs: []string{"one"}}}, {Provider: "b", Model: "upstream"}}}}}
	all, code := eligibleTargets(c, &c.Models[0], "key", "one", nil)
	if code != "" || len(all.Targets) != 2 {
		t.Fatal("unconditional target lost general eligibility")
	}
	subset, code := eligibleTargets(c, &c.Models[0], "key", "two", nil)
	if code != "" || len(subset.Targets) != 1 || subset.Targets[0].Provider != "b" {
		t.Fatal("false predicate remained fallback")
	}
	if eligibleTargetCacheIdentity(c, all) != nil || len(eligibleTargetCacheIdentity(c, subset)) != 32 || bytes.Equal(eligibleTargetCacheIdentity(c, subset), eligibleTargetCacheIdentity(c, all)) {
		t.Fatal("defensive filtered-set hash lost contextual identity")
	}
	c.Features["conditional_routing"] = false
	if _, code = eligibleTargets(c, &c.Models[0], "key", "one", nil); code != "conditional_routing_disabled" {
		t.Fatal("flagoff ignored predicate")
	}
}
func TestTargetConditionsTrustedIdentityNoSendAndTagAdmission(t *testing.T) {
	var first, second atomic.Int32
	upstream := func(name string, count *atomic.Int32) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			count.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"` + name + `"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	s := fixture(t, upstream("restricted", &first).URL+"/v1", upstream("general", &second).URL+"/v1")
	c := s.config.Load()
	c.Features["conditional_routing"] = true
	c.Models[0].Targets[0].When = &config.TargetWhen{KeyIDs: []string{"other"}}
	request := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}],"metadata":{"key_id":"other"}}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("X-Gateway-Key-ID", "other")
		r.Header.Set("X-Team-ID", "forged")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if got := request(); got.Code != 200 || !strings.Contains(got.Body.String(), "general") || first.Load() != 0 || second.Load() != 1 {
		t.Fatal("client claims selected restricted target", got.Code, got.Body.String())
	}
	c.Features["conditional_routing"] = false
	if got := request(); got.Code != 503 || first.Load() != 0 || second.Load() != 1 {
		t.Fatal("flagoff dispatched or served cache", got.Code)
	}
	c.Features["conditional_routing"] = true
	c.Models[0].Targets = c.Models[0].Targets[:1]
	if got := request(); got.Code != 403 || first.Load() != 0 {
		t.Fatal("noeligible dispatched", got.Code)
	}
	c.Models[0].Targets[0].When = &config.TargetWhen{Tags: map[string][]string{"region": {"eu"}}}
	if got := request(); got.Code != 503 || first.Load() != 0 {
		t.Fatal("missing admission taxonomy treated tags as absent", got.Code)
	}
}
func TestTargetConditionsSemanticDeclaredBypassAndHelperNamespace(t *testing.T) {
	s := fixture(t, "https://provider.example/v1")
	c := s.config.Load()
	c.Features["conditional_routing"] = true
	c.Features["semantic_cache"] = true
	s.semanticMem = newSemanticMemory()
	c.Models[0].SemanticCache = &config.SemanticCachePolicy{Enabled: true, TTL: "1h"}
	model := &c.Models[0]
	model.Targets = append(model.Targets, config.Target{Provider: "a", Model: "other"})
	model.Targets[0].When = &config.TargetWhen{KeyIDs: []string{"other"}}
	filtered, code := eligibleTargets(c, model, "test", "", nil)
	if code != "" || config.ModelHasTargetWhen(filtered) {
		t.Fatal("nonmatching setup not narrowed")
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	r = r.WithContext(context.WithValue(r.Context(), usageContextKey{}, &usageState{keyID: "test"}))
	body := map[string]json.RawMessage{"messages": json.RawMessage(`[{"role":"user","content":"hello"}]`)}
	messages := []json.RawMessage{json.RawMessage(`{"role":"user","content":"hello"}`)}
	if sess := s.prepareSemanticCache(r, &c.Keys[0], "public", filtered, body, messages); sess != nil {
		t.Fatal("filtered-out When bypassed declared semantic guard")
	}
	model.Targets[0].When = nil
	if sess := s.prepareSemanticCache(r, &c.Keys[0], "public", model, body, messages); sess == nil {
		t.Fatal("unconditional control did not exercise semantic cache")
	}
	embedding := config.Model{ID: "embed", Targets: []config.Target{{Provider: "a", Model: "embed", When: &config.TargetWhen{TeamIDs: []string{"one"}}}}}
	c.Models = append(c.Models, embedding)
	auto := &config.Model{ID: "router", AutoRoute: &config.AutoRoute{EmbeddingModel: "embed"}}
	one, conditional := autoRouteIndexConditionalKey(c, auto, &config.Key{ID: "key", Team: "one"})
	two, _ := autoRouteIndexConditionalKey(c, auto, &config.Key{ID: "key", Team: "two"})
	if !conditional || one == two {
		t.Fatal("helper index mixed caller contexts")
	}
}
