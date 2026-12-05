package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

// Defaults per model alias and per key layer over the team's, lowest
// first team, model, key, then the client header; only with the flag on.
func TestUsageTagScopedDefaultsPrecedence(t *testing.T) {
	s, _ := adminFixture(t)
	c := s.config.Load()
	c.Features["usage_tags"], c.Features["usage_tag_defaults"] = true, true
	c.UsageTags = config.UsageTagPolicy{
		AllowedValues:   map[string][]string{"env": {"team", "model", "key", "client"}, "app": {"a", "b"}, "repo": {"r"}},
		DefaultsByTeam:  map[string]map[string]string{"platform": {"env": "team", "app": "a"}},
		DefaultsByModel: map[string]map[string]string{"chat": {"env": "model", "repo": "r"}},
		DefaultsByKey:   map[string]map[string]string{"key-1": {"env": "key"}},
	}
	capture := func(team, key, model, header string) map[string]string {
		t.Helper()
		u := &usageState{team: team, keyID: key, model: model}
		r := httptest.NewRequest("POST", "/v1/chat/completions", nil).WithContext(context.WithValue(context.Background(), usageContextKey{}, u))
		if header != "" {
			r.Header.Set("X-Gateway-Tags", header)
		}
		w := httptest.NewRecorder()
		if !s.captureUsageTags(w, r) {
			t.Fatal(w.Code, w.Body.String())
		}
		return u.tags
	}
	// Flag off: model and key defaults are configured but inactive.
	if got := capture("platform", "key-1", "chat", ""); got["env"] != "team" || got["repo"] != "" {
		t.Fatal("scoped defaults applied with the flag off", got)
	}
	c.Features["usage_tag_scoped_defaults"] = true
	for _, tc := range []struct {
		team, key, model, header string
		want                     map[string]string
	}{
		{"platform", "key-1", "chat", "", map[string]string{"env": "key", "app": "a", "repo": "r"}},
		{"platform", "key-2", "chat", "", map[string]string{"env": "model", "app": "a", "repo": "r"}},
		{"platform", "key-2", "other", "", map[string]string{"env": "team", "app": "a"}},
		{"other", "key-1", "", "", map[string]string{"env": "key"}},
		{"platform", "key-1", "chat", `{"env":"client","app":"b"}`, map[string]string{"env": "client", "app": "b", "repo": "r"}},
		{"nobody", "nokey", "nomodel", "", nil},
	} {
		got := capture(tc.team, tc.key, tc.model, tc.header)
		if fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Fatalf("%+v: got %v", tc, got)
		}
	}
	// usage_tag_defaults off turns every default off, scoped ones included.
	c.Features["usage_tag_defaults"] = false
	if got := capture("platform", "key-1", "chat", ""); got != nil {
		t.Fatal("defaults applied with usage_tag_defaults off", got)
	}
}

func TestUsageTagScopedDefaultsValidation(t *testing.T) {
	base := config.UsageTagPolicy{AllowedValues: map[string][]string{"env": {"prod"}}}
	for name, tc := range map[string]struct {
		mutate func(*config.UsageTagPolicy)
		ok     bool
	}{
		"valid": {func(p *config.UsageTagPolicy) {
			p.DefaultsByModel = map[string]map[string]string{"gpt-4o/mini@1": {"env": "prod"}}
		}, true},
		"unknown value": {func(p *config.UsageTagPolicy) { p.DefaultsByKey = map[string]map[string]string{"k": {"env": "dev"}} }, false},
		"empty tags":    {func(p *config.UsageTagPolicy) { p.DefaultsByKey = map[string]map[string]string{"k": {}} }, false},
		"bad scope": {func(p *config.UsageTagPolicy) {
			p.DefaultsByModel = map[string]map[string]string{"bad id": {"env": "prod"}}
		}, false},
		"too many keys": {func(p *config.UsageTagPolicy) {
			p.DefaultsByKey = map[string]map[string]string{}
			for i := 0; i <= config.MaxUsageTagKeyDefaults; i++ {
				p.DefaultsByKey[fmt.Sprintf("k%d", i)] = map[string]string{"env": "prod"}
			}
		}, false},
	} {
		p := config.CloneUsageTagPolicy(base)
		tc.mutate(&p)
		if err := config.ValidateUsageTagPolicy(p); (err == nil) != tc.ok {
			t.Fatal(name, err)
		}
	}
	// Empty scoped maps leave an existing policy fingerprint unchanged.
	before, _ := config.UsageTagPolicyFingerprint(base)
	withEmpty := config.CloneUsageTagPolicy(base)
	withEmpty.DefaultsByModel, withEmpty.DefaultsByKey = map[string]map[string]string{}, map[string]map[string]string{}
	after, _ := config.UsageTagPolicyFingerprint(withEmpty)
	if before != after {
		t.Fatal("empty scoped defaults changed the fingerprint")
	}
}

func TestUsageTagScopedDefaultsManagedAndRecordedPostgres(t *testing.T) {
	f := newRotationFixture(t)
	s := f.server
	c := s.config.Load()
	for _, flag := range []string{"usage_tags", "usage_tag_defaults", "usage_tag_management", "usage_analytics", "durable_usage"} {
		c.Features[flag] = true
		s.base.Features[flag] = true
	}
	c.Models[0].Capabilities = []string{"embeddings"}
	c.UsageTags = config.UsageTagPolicy{AllowedValues: map[string][]string{"env": {"team", "model", "key"}, "repo": {"payments"}}}
	s.base.UsageTags = config.CloneUsageTagPolicy(c.UsageTags)
	keyID := ""
	for _, k := range c.Keys {
		if k.Team == "platform" || keyID == "" {
			keyID = k.ID
		}
	}
	if keyID == "" {
		t.Fatal("fixture has no key")
	}
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[{"embedding":[0.1]}],"usage":{"prompt_tokens":1}}`))}, nil
	})
	call := func() string {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"public","input":"synthetic"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+testToken)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Header().Get("X-Gateway-Usage-Receipt")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	stored := func(receipt string) map[string]string {
		t.Helper()
		var raw []byte
		if err := conn.QueryRow(ctx, `SELECT coalesce(e.tags,'{}'::jsonb) FROM gateway_usage_events e WHERE e.internal_event_id=$1`, receipt).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		_ = json.Unmarshal(raw, &out)
		return out
	}
	model := c.Models[0].ID
	next, _ := cloneConfig(c)
	next.UsageTags.DefaultsByModel = map[string]map[string]string{model: {"env": "model", "repo": "payments"}}
	next.UsageTags.DefaultsByKey = map[string]map[string]string{keyID: {"env": "key"}}
	s.config.Store(next)
	if got := stored(call()); got["env"] != "" || got["repo"] != "" {
		t.Fatal("scoped defaults recorded with the flag off", got)
	}
	next.Features["usage_tag_scoped_defaults"] = true
	if got := stored(call()); got["env"] != "key" || got["repo"] != "payments" {
		t.Fatal("scoped defaults not recorded", got)
	}
}

func TestUsageTagScopedDefaultsPolicyAPIPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	for _, flag := range []string{"usage_tags", "usage_tag_management", "usage_tag_defaults", "usage_analytics"} {
		s.base.Features[flag] = true
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[flag] = true })
	}
	s.base.Storage.DatabaseURLEnv = "TAG_SCOPED_TEST_DB"
	t.Setenv("TAG_SCOPED_TEST_DB", url)
	s.SetStore(db, 0)
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	put := func(policy string) *httptest.ResponseRecorder {
		get := adminGet(s, "/api/v1/admin/usage-tags", cookie)
		var state struct {
			Version int64  `json:"version"`
			Base    string `json:"base_fingerprint"`
		}
		if err := json.Unmarshal(get.Body.Bytes(), &state); err != nil {
			t.Fatal(err)
		}
		return adminProviderRequest(s, "PUT", "/api/v1/admin/usage-tags", cookie, csrf, fmt.Sprintf(`{"version":%d,"expected_base_fingerprint":%q,"policy":%s}`, state.Version, state.Base, policy))
	}
	scoped := `{"allowed_values":{"env":["prod"]},"defaults_by_model":{"public":{"env":"prod"}},"defaults_by_key":{"key-1":{"env":"prod"}}}`
	if got := put(scoped); got.Code != 403 || !strings.Contains(got.Body.String(), "feature_disabled") {
		t.Fatal("flag off", got.Code, got.Body.String())
	}
	// A plain policy still saves with the flag off.
	if got := put(`{"allowed_values":{"env":["prod"]}}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	s.base.Features["usage_tag_scoped_defaults"] = true
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["usage_tag_scoped_defaults"] = true })
	for _, bad := range []string{
		`{"allowed_values":{"env":["prod"]},"defaults_by_model":null}`,
		`{"allowed_values":{"env":["prod"]},"defaults_by_key":{"key-1":{"env":"dev"}}}`,
		`{"allowed_values":{"env":["prod"]},"defaults_by_key":{"bad key":{"env":"prod"}}}`,
	} {
		if got := put(bad); got.Code != 400 && got.Code != 422 {
			t.Fatal("invalid accepted", bad, got.Code, got.Body.String())
		}
	}
	if got := put(scoped); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	p := s.config.Load().UsageTags
	if p.DefaultsByModel["public"]["env"] != "prod" || p.DefaultsByKey["key-1"]["env"] != "prod" {
		t.Fatal("scoped defaults lost on refresh", p)
	}
	got := adminGet(s, "/api/v1/admin/usage-tags", cookie)
	if !strings.Contains(got.Body.String(), `"defaults_by_key":{"key-1":{"env":"prod"}}`) {
		t.Fatal("scoped defaults not shown", got.Body.String())
	}
}

// Regression: conditional routing captures the usage tags before
// dispatch; the served alias must already be known then, so its model
// defaults take part in the target condition on Chat Completions.
func TestUsageTagModelDefaultsDriveConditionalChatRouting(t *testing.T) {
	var tagged, general atomic.Int32
	upstream := func(name string, count *atomic.Int32) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			count.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"` + name + `"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
		}))
		t.Cleanup(srv.Close)
		return srv.URL + "/v1"
	}
	s := fixture(t, upstream("tagged", &tagged), upstream("general", &general))
	c := s.config.Load()
	for _, flag := range []string{"conditional_routing", "usage_tags", "usage_tag_defaults", "usage_analytics"} {
		c.Features[flag] = true
	}
	c.UsageTags = config.UsageTagPolicy{AllowedValues: map[string][]string{"app": {"batch"}}, DefaultsByModel: map[string]map[string]string{c.Models[0].ID: {"app": "batch"}}}
	c.Models[0].Targets[0].When = &config.TargetWhen{Tags: map[string][]string{"app": {"batch"}}}
	chat := func() string {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	if got := chat(); !strings.Contains(got, "general") || tagged.Load() != 0 {
		t.Fatal("model default applied with the flag off", got)
	}
	c.Features["usage_tag_scoped_defaults"] = true
	if got := chat(); !strings.Contains(got, "tagged") || tagged.Load() != 1 {
		t.Fatal("model default did not reach the target condition", got)
	}
}
