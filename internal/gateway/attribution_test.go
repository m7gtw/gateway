package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// attributionFixture serves chat and embeddings from a counting upstream,
// for one YAML key of team t1, with the flags the requirements need.
func attributionFixture(t *testing.T) (*Server, *config.Config, *atomic.Int64) {
	t.Helper()
	calls := &atomic.Int64{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/embeddings") {
			_, _ = w.Write([]byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"usage":{"prompt_tokens":1,"total_tokens":1}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	t.Cleanup(upstream.Close)
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	for _, flag := range []string{"attribution_requirements", "end_user_tracking", "usage_analytics", "usage_tags"} {
		c.Features[flag] = true
	}
	c.Models[0].Capabilities = []string{"chat", "embeddings"}
	c.UsageTags = config.UsageTagPolicy{AllowedValues: map[string][]string{"project": {"apollo"}, "cost_center": {"cc1"}}}
	c.Keys[0].Team = "t1"
	return s, c, calls
}

func attributedCall(s *Server, path, endUser, tags string) *httptest.ResponseRecorder {
	body := `{"model":"public","messages":[{"role":"user","content":"hi"}]}`
	if strings.HasSuffix(path, "/embeddings") {
		body = `{"model":"public","input":"hi"}`
	}
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	if endUser != "" {
		r.Header.Set(endUserHeader, endUser)
	}
	if tags != "" {
		r.Header.Set("X-Gateway-Tags", tags)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func assertMissing(t *testing.T, label string, got *httptest.ResponseRecorder, calls *atomic.Int64, before int64, parts ...string) {
	t.Helper()
	var e struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	_ = json.Unmarshal(got.Body.Bytes(), &e)
	if got.Code != 400 || e.Error.Code != "missing_attribution" {
		t.Fatalf("%s: want 400 missing_attribution, got %d %s", label, got.Code, got.Body.String())
	}
	for _, part := range parts {
		if !strings.Contains(e.Error.Message, part) {
			t.Fatalf("%s: message %q lacks %q", label, e.Error.Message, part)
		}
	}
	if calls.Load() != before {
		t.Fatalf("%s: the provider was called for a refused request", label)
	}
}

func TestAttributionRequirementsTeamKeyAndUnion(t *testing.T) {
	s, c, calls := attributionFixture(t)
	chat := func(endUser, tags string) *httptest.ResponseRecorder {
		return attributedCall(s, "/v1/chat/completions", endUser, tags)
	}
	ok := func(label string, got *httptest.ResponseRecorder) {
		t.Helper()
		if got.Code != 200 {
			t.Fatalf("%s: %d %s", label, got.Code, got.Body.String())
		}
	}
	ok("no requirement", chat("", ""))

	// Team only: every key of the team, including one with no require block.
	c.TeamRequirements = []config.TeamRequirement{{Team: "t1", Require: config.AttributionRequirement{EndUser: true}}}
	before := calls.Load()
	assertMissing(t, "team only", chat("", ""), calls, before, "X-Gateway-End-User", "required by the team policy")
	// The OpenAI body field does not satisfy it: only the header is read at admission.
	assertMissing(t, "embeddings route", attributedCall(s, "/v1/embeddings", "", ""), calls, before, "required by the team policy")
	ok("team only, declared", chat("alice", ""))
	ok("embeddings, declared", attributedCall(s, "/v1/embeddings", "alice", ""))

	// The flag off turns enforcement off.
	c.Features["attribution_requirements"] = false
	ok("flag off", chat("", ""))
	c.Features["attribution_requirements"] = true

	// Key only.
	c.TeamRequirements = nil
	c.Keys[0].Require = config.AttributionRequirement{Tags: []string{"project"}}
	before = calls.Load()
	assertMissing(t, "key only", chat("alice", ""), calls, before, "usage tag project (required by the key policy)")
	ok("key only, declared", chat("", `{"project":"apollo"}`))

	// Both: the union of the two requirements.
	c.TeamRequirements = []config.TeamRequirement{{Team: "t1", Require: config.AttributionRequirement{EndUser: true, Tags: []string{"cost_center"}}}}
	before = calls.Load()
	assertMissing(t, "union, nothing", chat("", ""), calls, before, "X-Gateway-End-User header (required by the team policy)", "usage tag project (required by the key policy)", "usage tag cost_center (required by the team policy)")
	assertMissing(t, "union, key part only", chat("", `{"project":"apollo"}`), calls, before, "X-Gateway-End-User", "cost_center")
	assertMissing(t, "union, team part only", chat("alice", `{"cost_center":"cc1"}`), calls, before, "usage tag project (required by the key policy)")
	ok("union, everything", chat("alice", `{"project":"apollo","cost_center":"cc1"}`))

	// The same name in both names both policies.
	c.Keys[0].Require = config.AttributionRequirement{EndUser: true, Tags: []string{"cost_center"}}
	before = calls.Load()
	assertMissing(t, "both require the same", chat("", `{"project":"apollo"}`), calls, before, "required by the team and the key policy")

	// A key cannot relax its team: an empty key block, a key block that says
	// end_user false, or a stored team requirement read with a managed key.
	c.Keys[0].Require = config.AttributionRequirement{EndUser: false}
	c.TeamRequirements = []config.TeamRequirement{{Team: "t1", Require: config.AttributionRequirement{EndUser: true}}}
	assertMissing(t, "key relaxing the YAML team", chat("", ""), calls, before, "required by the team policy")
	c.TeamRequirements = nil
	c.Keys[0].TeamRequire = config.AttributionRequirement{EndUser: true}
	assertMissing(t, "key relaxing the stored team", chat("", ""), calls, before, "required by the team policy")
	ok("stored team, declared", chat("alice", ""))

	// Without end-user tracking the header is not recorded: refused, and said why.
	c.Features["end_user_tracking"] = false
	before = calls.Load()
	assertMissing(t, "tracking off", chat("alice", ""), calls, before, "end_user_tracking is off")

	// A tag the taxonomy no longer has, or tags off, cannot be met: said so.
	c.Features["end_user_tracking"] = true
	c.Keys[0].TeamRequire = config.AttributionRequirement{}
	c.Keys[0].Require = config.AttributionRequirement{Tags: []string{"retired"}}
	assertMissing(t, "tag outside the taxonomy", chat("", ""), calls, before, "usage tag retired (required by the key policy); it is not in usage_tags.allowed_values")
	c.Features["usage_tags"] = false
	assertMissing(t, "tags off", chat("", ""), calls, before, "usage_tags is off")
}

func TestAttributionRequirementCarriedThroughSemanticFallback(t *testing.T) {
	var big atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		w.Header().Set("Content-Type", "application/json")
		if in.Model == "small" {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":{"code":"context_length_exceeded","message":"maximum context length is 8192 tokens"}}`))
			return
		}
		big.Add(1)
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"answered by big"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	for _, flag := range []string{"attribution_requirements", "end_user_tracking", "usage_analytics", "semantic_fallbacks"} {
		c.Features[flag] = true
	}
	c.Models = []config.Model{
		{ID: "public", Targets: []config.Target{{Provider: "a", Model: "small"}}, ContextWindowFallback: "big"},
		{ID: "big", Targets: []config.Target{{Provider: "a", Model: "big"}}},
	}
	addTestTextPrices(c, "a", "small", "big")
	c.Keys[0].AllowedModels, c.Keys[0].Team = []string{"public", "big"}, "t1"
	c.TeamRequirements = []config.TeamRequirement{{Team: "t1", Require: config.AttributionRequirement{EndUser: true}}}
	got := attributedCall(s, "/v1/chat/completions", "alice", "")
	if got.Code != 200 || got.Header().Get("X-Gateway-Fallback") != "context_window:big" || big.Load() != 1 {
		t.Fatalf("the fallback must carry the end user and be served: %d %q %s", got.Code, got.Header().Get("X-Gateway-Fallback"), got.Body.String())
	}

	// The destination is admitted as a client request: without the
	// client's header the same in-process call is refused before the
	// provider, while the gateway's own in-process work is not checked.
	k := &c.Keys[0]
	body := []byte(`{"model":"big","messages":[{"role":"user","content":"hi"}]}`)
	ctx := context.Background()
	if rec := s.internalCall(withAttributionCheck(contextWithHop(ctx)), "POST", "/v1/chat/completions", body, k, "fallback-check"); rec.Code != 400 || !strings.Contains(rec.Body.String(), "missing_attribution") || big.Load() != 1 {
		t.Fatalf("fallback destination without the end user: %d %s", rec.Code, rec.Body.String())
	}
	if rec := s.internalCall(withAttributionCheck(contextWithHop(ctx)), "POST", "/v1/chat/completions", body, k, "fallback-ok", endUserHeader, "alice"); rec.Code != 200 {
		t.Fatalf("fallback destination with the end user: %d %s", rec.Code, rec.Body.String())
	}
	if rec := s.internalCall(ctx, "POST", "/v1/chat/completions", body, k, "own-work"); rec.Code != 200 {
		t.Fatalf("the gateway's own in-process call must not be checked: %d %s", rec.Code, rec.Body.String())
	}
	// The fallback of the gateway's own call (an evaluation, a batch line, a
	// classifier) is exempt like the call: it has no client headers to carry.
	served := big.Load()
	own := []byte(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if rec := s.internalCall(ctx, "POST", "/v1/chat/completions", own, k, "own-work-fallback"); rec.Code != 200 || rec.Header().Get("X-Gateway-Fallback") != "context_window:big" || big.Load() != served+1 {
		t.Fatalf("fallback of an in-process call: %d %q %s", rec.Code, rec.Header().Get("X-Gateway-Fallback"), rec.Body.String())
	}
}

func TestAttributionRequirementValidation(t *testing.T) {
	c := &config.Config{Features: map[string]bool{}, UsageTags: config.UsageTagPolicy{AllowedValues: map[string][]string{"project": {"apollo"}}}}
	cases := []struct {
		label   string
		flags   []string
		require config.AttributionRequirement
		fails   string
	}{
		{"empty is always valid", nil, config.AttributionRequirement{}, ""},
		{"flag off", []string{"end_user_tracking"}, config.AttributionRequirement{EndUser: true}, "attribution_requirements"},
		{"end user without tracking", []string{"attribution_requirements"}, config.AttributionRequirement{EndUser: true}, "end_user_tracking"},
		{"tags without usage_tags", []string{"attribution_requirements"}, config.AttributionRequirement{Tags: []string{"project"}}, "usage_tags"},
		{"tag outside the taxonomy", []string{"attribution_requirements", "usage_tags"}, config.AttributionRequirement{Tags: []string{"team"}}, "allowed_values"},
		{"duplicate tag", []string{"attribution_requirements", "usage_tags"}, config.AttributionRequirement{Tags: []string{"project", "project"}}, "unique"},
		{"too many tags", []string{"attribution_requirements", "usage_tags"}, config.AttributionRequirement{Tags: []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}}, "at most 8"},
		{"valid", []string{"attribution_requirements", "usage_tags", "end_user_tracking"}, config.AttributionRequirement{EndUser: true, Tags: []string{"project"}}, ""},
	}
	for _, tc := range cases {
		c.Features = map[string]bool{}
		for _, f := range tc.flags {
			c.Features[f] = true
		}
		err := c.AttributionRequirementUsable(tc.require)
		if (tc.fails == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.fails) {
			t.Errorf("%s: %v", tc.label, err)
		}
	}
	union := config.AttributionRequirement{Tags: []string{"a"}}.Union(config.AttributionRequirement{EndUser: true, Tags: []string{"b", "a"}})
	if !union.EndUser || strings.Join(union.Tags, ",") != "a,b" {
		t.Fatal("union", union)
	}
}
