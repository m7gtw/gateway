package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestTagRoutingReservesTaggedTargets(t *testing.T) {
	served := func(name string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"` + name + `"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	s := fixture(t, served("general").URL+"/v1", served("enterprise").URL+"/v1", served("eu").URL+"/v1")
	c := s.config.Load()
	c.Features["tag_routing"] = true
	c.Features["usage_tags"] = true
	c.Features["usage_analytics"] = true
	c.Storage.DatabaseURLEnv = "TAG_TEST_DATABASE_URL"
	t.Setenv("TAG_TEST_DATABASE_URL", "postgres://unused.invalid/db")
	c.UsageTags = config.UsageTagPolicy{AllowedValues: map[string][]string{"tier": {"enterprise", "free"}, "region": {"eu", "us"}}}
	// Declared order puts the reserved targets first on purpose.
	c.Models[0].Targets = []config.Target{
		{Provider: "b", Model: "m", Tags: map[string]string{"tier": "enterprise"}},
		{Provider: "c", Model: "m", Tags: map[string]string{"region": "eu"}},
		{Provider: "a", Model: "m"},
	}
	for _, target := range c.Models[0].Targets {
		addTestTextPrices(c, target.Provider, target.Model)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	chat := func(tags string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		if tags != "" {
			r.Header.Set("X-Gateway-Tags", tags)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	for tags, want := range map[string]string{
		"":                      "general",
		`{"tier":"free"}`:       "general",
		`{"tier":"enterprise"}`: "enterprise",
		`{"region":"eu"}`:       "eu",
		`{"region":"us"}`:       "general",
	} {
		if got := chat(tags); got.Code != 200 || !strings.Contains(got.Body.String(), `"`+want+`"`) {
			t.Errorf("%q: %d %s", tags, got.Code, got.Body.String())
		}
	}
	// Team default tags route too.
	c.Keys[0].Team = "platform"
	c.UsageTags.DefaultsByTeam = map[string]map[string]string{"platform": {"tier": "enterprise"}}
	c.Features["usage_tag_defaults"] = true
	if got := chat(""); !strings.Contains(got.Body.String(), `"enterprise"`) {
		t.Fatal("team default tags", got.Body.String())
	}
	// Only reserved targets and no match: refused, not sent to a reserved one.
	c.UsageTags.DefaultsByTeam = nil
	c.Models[0].Targets = c.Models[0].Targets[:2]
	if got := chat(`{"tier":"free"}`); got.Code != 403 || !strings.Contains(got.Body.String(), "no_target_for_tags") {
		t.Fatal("unmatched reserved targets", got.Code, got.Body.String())
	}
	c.Features["tag_routing"] = false
	if got := chat(`{"tier":"free"}`); !strings.Contains(got.Body.String(), `"enterprise"`) {
		t.Fatal("flag off keeps the declared order", got.Body.String())
	}
	bad := *c
	bad.Models = []config.Model{{ID: "x", Targets: []config.Target{{Provider: "a", Model: "m", Tags: map[string]string{"tier": "platinum"}}}}}
	if err := bad.Validate(); err == nil {
		t.Fatal("unreachable tag accepted")
	}
}
