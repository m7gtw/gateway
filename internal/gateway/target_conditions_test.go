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
	all, code := eligibleTargets(c, &c.Models[0], "key", "one", nil, nil)
	if code != "" || len(all.Targets) != 2 {
		t.Fatal("unconditional target lost general eligibility")
	}
	subset, code := eligibleTargets(c, &c.Models[0], "key", "two", nil, nil)
	if code != "" || len(subset.Targets) != 1 || subset.Targets[0].Provider != "b" {
		t.Fatal("false predicate remained fallback")
	}
	if eligibleTargetCacheIdentity(c, all) != nil || len(eligibleTargetCacheIdentity(c, subset)) != 32 || bytes.Equal(eligibleTargetCacheIdentity(c, subset), eligibleTargetCacheIdentity(c, all)) {
		t.Fatal("defensive filtered-set hash lost contextual identity")
	}
	c.Features["conditional_routing"] = false
	if _, code = eligibleTargets(c, &c.Models[0], "key", "one", nil, nil); code != "conditional_routing_disabled" {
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
	filtered, code := eligibleTargets(c, model, "test", "", nil, nil)
	if code != "" || config.ModelHasTargetWhen(filtered) {
		t.Fatal("nonmatching setup not narrowed")
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	r = r.WithContext(context.WithValue(r.Context(), usageContextKey{}, &usageState{keyID: "test"}))
	body := map[string]json.RawMessage{"messages": json.RawMessage(`[{"role":"user","content":"hello"}]`)}
	messages := []json.RawMessage{json.RawMessage(`{"role":"user","content":"hello"}`)}
	if sess := s.prepareSemanticCache(r, &c.Keys[0], "public", filtered, body, messages, false, ""); sess != nil {
		t.Fatal("filtered-out When bypassed declared semantic guard")
	}
	model.Targets[0].When = nil
	if sess := s.prepareSemanticCache(r, &c.Keys[0], "public", model, body, messages, false, ""); sess == nil {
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

// A request condition splits an alias's traffic by what the request
// carries; it fails closed on an unreadable limit, with the flag off and on
// a surface that reads nothing of the request.
func TestRequestAttributeConditionsSplitTrafficAndFailClosed(t *testing.T) {
	var conditioned, other atomic.Int32
	upstream := func(name string, count *atomic.Int32) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			count.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"` + name + `"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	s := fixture(t, upstream("conditioned", &conditioned).URL+"/v1", upstream("other", &other).URL+"/v1")
	c := s.config.Load()
	c.Features["conditional_routing"], c.Features["request_attribute_routing"] = true, true
	yes, no := true, false
	n := 0
	send := func(extra string) *httptest.ResponseRecorder {
		// A new prompt each time, so no answer comes from the cache.
		n++
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"request `+string(rune('a'+n))+`"}]`+extra+`}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	served := func(extra, want string) {
		t.Helper()
		if got := send(extra); got.Code != 200 || !strings.Contains(got.Body.String(), `"`+want+`"`) {
			t.Fatalf("%s: want %s, got %d %s", extra, want, got.Code, got.Body.String())
		}
	}
	c.Models[0].Targets[0].When = &config.TargetWhen{Request: &config.TargetRequestWhen{Tools: &yes}}
	c.Models[0].Targets[1].When = &config.TargetWhen{Request: &config.TargetRequestWhen{Tools: &no}}
	served(`,"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]`, "conditioned")
	served(``, "other")
	served(`,"tools":[]`, "other")

	above, upTo := int64(1000), int64(1000)
	c.Models[0].Targets[0].When = &config.TargetWhen{Request: &config.TargetRequestWhen{MaxTokensAbove: &above}}
	c.Models[0].Targets[1].When = &config.TargetWhen{Request: &config.TargetRequestWhen{MaxTokensUpTo: &upTo}}
	served(`,"max_completion_tokens":2000`, "conditioned")
	served(`,"max_tokens":2000`, "conditioned")
	served(`,"max_tokens":1000`, "other")
	served(``, "other")
	// The newer name wins when both are sent.
	served(`,"max_tokens":5000,"max_completion_tokens":10`, "other")
	before := conditioned.Load() + other.Load()
	if got := send(`,"max_tokens":"2000"`); got.Code != 403 || !strings.Contains(got.Body.String(), "no_target_for_conditions") || conditioned.Load()+other.Load() != before {
		t.Fatal("a limit that is not a whole number matched a threshold", got.Code, got.Body.String())
	}

	c.Models[0].Targets[0].When = &config.TargetWhen{Request: &config.TargetRequestWhen{Stream: &yes, Images: &no}}
	c.Models[0].Targets[1].When = &config.TargetWhen{Request: &config.TargetRequestWhen{Stream: &no}}
	served(`,"stream":false`, "other")
	c.Features["request_attribute_routing"] = false
	before = conditioned.Load() + other.Load()
	if got := send(``); got.Code != 503 || !strings.Contains(got.Body.String(), "request_attribute_routing_disabled") || conditioned.Load()+other.Load() != before {
		t.Fatal("flag off dispatched a request-conditioned alias", got.Code, got.Body.String())
	}
	c.Features["request_attribute_routing"] = true
	// An image part written with JSON escapes is an image to the provider:
	// it never reaches the target kept for requests without images.
	c.Models[0].Targets[0].When = &config.TargetWhen{Request: &config.TargetRequestWhen{Images: &yes}}
	c.Models[0].Targets[1].When = &config.TargetWhen{Request: &config.TargetRequestWhen{Images: &no}}
	for i, part := range []string{`{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="}}`, `{"type":"image\u005furl","image_url":{"url":"data:image/png;base64,AA=="}}`, `{"ty\u0070e":"image_url","image_url":{"url":"data:image/png;base64,AA=="}}`} {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":[{"type":"text","text":"image `+string(rune('a'+i))+`"},`+part+`]}]}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"conditioned"`) {
			t.Fatalf("image part %s reached the target for requests without images: %d %s", part, w.Code, w.Body.String())
		}
	}
	served(``, "other")
	c.Models[0].Targets[0].When = &config.TargetWhen{Request: &config.TargetRequestWhen{Stream: &yes, Images: &no}}
	c.Models[0].Targets[1].When = &config.TargetWhen{Request: &config.TargetRequestWhen{Stream: &no}}
	// A surface that reads nothing of the request never matches one.
	if _, code := eligibleTargets(c, &c.Models[0], "test", "", nil, nil); code != "no_target_for_conditions" {
		t.Fatal("a request condition matched without request attributes:", code)
	}
	if filtered, code := eligibleTargets(c, &c.Models[0], "test", "", nil, &config.RequestAttributes{Stream: true}); code != "" || len(filtered.Targets) != 1 || filtered.Targets[0].Provider != c.Models[0].Targets[0].Provider {
		t.Fatal("stream and images are not both required:", code)
	}
}

func TestRequestAttributesAreReadPerSurface(t *testing.T) {
	read := func(capability, raw string) config.RequestAttributes {
		var body map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			t.Fatal(err)
		}
		return *requestAttributes(capability, body)
	}
	for _, tc := range []struct {
		capability, body string
		want             config.RequestAttributes
	}{
		{"chat", `{"messages":[{"role":"user","content":"hi"}]}`, config.RequestAttributes{}},
		{"chat", `{"stream":true,"tools":[{"type":"function"}],"max_completion_tokens":64,"messages":[{"role":"user","content":[{"type":"text","text":"what is this"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="}}]}]}`, config.RequestAttributes{Tools: true, Images: true, Stream: true, MaxTokens: 64, MaxTokensSet: true}},
		{"chat", `{"tools":{"type":"function"},"max_tokens":1.5,"messages":[]}`, config.RequestAttributes{MaxTokensInvalid: true}},
		{"chat", `{"max_tokens":-1,"messages":[]}`, config.RequestAttributes{MaxTokens: -1, MaxTokensInvalid: true}},
		{"chat", `{"max_tokens":null,"messages":[]}`, config.RequestAttributes{}},
		// A null newer name leaves the older one in charge, and the older
		// name for tools still declares them.
		{"chat", `{"max_completion_tokens":null,"max_tokens":100000,"functions":[{"name":"lookup"}],"messages":[]}`, config.RequestAttributes{Tools: true, MaxTokens: 100000, MaxTokensSet: true}},
		{"messages", `{"functions":[{"name":"lookup"}],"messages":[]}`, config.RequestAttributes{}},
		{"chat", `{"messages":[{"role":"user","content":[{"ty\u0070e":"image\u005furl","image_url":{"url":"data:image/png;base64,AA=="}}]}]}`, config.RequestAttributes{Images: true}},
		// Fail closed: a part the scan cannot tell is text may be an image.
		// A type it does not know, a part with no type that carries media,
		// an image handed over as a data URI.
		{"chat", `{"messages":[{"role":"user","content":[{"type":"video_url","video_url":{"url":"https://x/v.mp4"}}]}]}`, config.RequestAttributes{Images: true}},
		{"chat", `{"messages":[{"role":"user","content":[{"type":"some_future_part","payload":"x"}]}]}`, config.RequestAttributes{Images: true}},
		{"chat", `{"messages":[{"role":"user","content":[{"image_url":{"url":"https://x/y.png"}}]}]}`, config.RequestAttributes{Images: true}},
		{"messages", `{"messages":[{"role":"user","content":[{"source":{"type":"base64","media_type":"image/png","data":"AA=="}}]}]}`, config.RequestAttributes{Images: true}},
		{"responses", `{"input":[{"role":"user","content":[{"type":"input_text","text":"x"},{"file_url":"data:image/png;base64,AA=="}]}]}`, config.RequestAttributes{Images: true}},
		// A stored prompt's variables are Responses input too.
		{"responses", `{"prompt":{"id":"pmpt_1","variables":{"city":"Lisbon","photo":{"type":"input_image","image_url":"https://x/y.png"}}},"input":"describe it"}`, config.RequestAttributes{Images: true}},
		{"responses", `{"prompt":{"id":"pmpt_1","variables":{"city":"Lisbon"}},"input":"describe it"}`, config.RequestAttributes{}},
		// Plain text and ordinary agent traffic stay text, whatever the
		// text says or escapes.
		{"chat", `{"messages":[{"role":"system","content":"line one\nline two \"type\": \"image_url\" a\/b"},{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"read","arguments":"{\"type\":\"image\"}"}}]},{"role":"tool","tool_call_id":"c","content":"ok"},{"role":"user","content":[{"type":"text","text":"and now?"}]}]}`, config.RequestAttributes{}},
		{"messages", `{"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}},{"type":"tool_result","tool_use_id":"t","content":[{"type":"text","text":"done"}]}]},{"role":"assistant","content":[{"type":"thinking","thinking":"x","signature":"s"},{"type":"tool_use","id":"t","name":"save","input":{"type":"video_url","image_url":"x"}}]}]}`, config.RequestAttributes{}},
		{"responses", `{"input":[{"role":"user","content":"hi"},{"type":"reasoning","summary":[{"type":"summary_text","text":"x"}]},{"type":"function_call","call_id":"c","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":"ok"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"x","annotations":[{"type":"url_citation","url":"https://x"}]}]}]}`, config.RequestAttributes{}},
		{"messages", `{"max_tokens":1024,"tools":[{"name":"lookup"}],"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA=="}}]}]}`, config.RequestAttributes{Tools: true, Images: true, MaxTokens: 1024, MaxTokensSet: true}},
		// max_completion_tokens is a Chat Completions name only.
		{"messages", `{"max_completion_tokens":9,"max_tokens":1024,"messages":[]}`, config.RequestAttributes{MaxTokens: 1024, MaxTokensSet: true}},
		{"responses", `{"max_output_tokens":300,"max_tokens":9,"stream":true,"input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}]}`, config.RequestAttributes{Images: true, Stream: true, MaxTokens: 300, MaxTokensSet: true}},
	} {
		if got := read(tc.capability, tc.body); got != tc.want {
			t.Errorf("%s %s: got %+v, want %+v", tc.capability, tc.body, got, tc.want)
		}
	}
	plain := &config.Model{Targets: []config.Target{{Provider: "a", Model: "m", When: &config.TargetWhen{TeamIDs: []string{"team"}}}}}
	yes := true
	conditioned := &config.Model{Targets: []config.Target{{Provider: "a", Model: "m", When: &config.TargetWhen{Request: &config.TargetRequestWhen{Tools: &yes}}}}}
	body := map[string]json.RawMessage{"messages": json.RawMessage(`[]`)}
	if requestConditionAttributes(plain, "chat", body) != nil || requestConditionAttributes(conditioned, "embeddings", body) != nil || requestConditionAttributes(conditioned, "chat", nil) != nil || requestConditionAttributes(conditioned, "chat", body) == nil {
		t.Fatal("attributes are read only for a request-conditioned alias on a surface that carries them")
	}
}

// The model API refuses a request condition that would decode to "no
// condition": a null, an unknown or a case-aliased member.
func TestModelWriteRefusesAmbiguousRequestCondition(t *testing.T) {
	decode := func(when string) int {
		raw := `{"version":1,"model":{"id":"m","targets":[{"provider":"a","model":"u","when":` + when + `}]}}`
		w := httptest.NewRecorder()
		_, ok := decodeModelWriteInput(w, httptest.NewRequest("PUT", "/api/admin/models/m", strings.NewReader(raw)))
		if ok {
			return 200
		}
		return w.Code
	}
	for _, bad := range []string{`{"request":null}`, `{"request":{}}`, `{"request":{"tools":null}}`, `{"request":{"Tools":true}}`, `{"request":{"tools":true,"expression":"a>b"}}`, `{"Request":{"tools":true}}`} {
		if code := decode(bad); code != 400 {
			t.Errorf("%s: accepted with %d", bad, code)
		}
	}
	if code := decode(`{"request":{"tools":true,"max_tokens_above":4096}}`); code != 200 {
		t.Fatal("a typed request condition was refused:", code)
	}
}

// A new stateful object with no alias named looks for a home among the
// key's aliases. One whose targets all carry a request condition says why
// it is not a home: the flag when it is off, the conditions when it is on.
func TestRequestConditionedHomeSaysWhyItIsRefused(t *testing.T) {
	s := fixture(t, "https://provider.example/v1")
	c := s.config.Load()
	yes := true
	c.Models = c.Models[:1]
	c.Models[0].Capabilities = []string{"chat", "responses"}
	for i := range c.Models[0].Targets {
		c.Models[0].Targets[i].When = &config.TargetWhen{Request: &config.TargetRequestWhen{Tools: &yes}}
	}
	c.Features["conditional_routing"] = true
	home := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/conversations", nil)
		r = r.WithContext(context.WithValue(r.Context(), usageContextKey{}, &usageState{keyID: "test"}))
		w := httptest.NewRecorder()
		if p := s.conditionalStatefulHome(w, r, &c.Keys[0], "", "Conversation", "conversations", "conversation"); p != nil {
			t.Fatal("a request-conditioned alias became a home without the request being read")
		}
		return w
	}
	c.Features["request_attribute_routing"] = false
	if got := home(); got.Code != 503 || !strings.Contains(got.Body.String(), "request_attribute_routing_disabled") {
		t.Fatal("flag off:", got.Code, got.Body.String())
	}
	c.Features["request_attribute_routing"] = true
	if got := home(); got.Code != 403 || !strings.Contains(got.Body.String(), "no_target_for_conditions") {
		t.Fatal("flag on:", got.Code, got.Body.String())
	}
}
