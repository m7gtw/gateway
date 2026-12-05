package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestUsageTagDefaultsCaptureOnceUsesAuthenticatedTeam(t *testing.T) {
	s, _ := adminFixture(t)
	c := s.config.Load()
	c.Features["usage_tags"] = true
	c.Features["usage_tag_defaults"] = true
	c.UsageTags = config.UsageTagPolicy{AllowedValues: map[string][]string{"env": {"prod", "dev"}}, DefaultsByTeam: map[string]map[string]string{"platform": {"env": "prod"}, "foreign": {"env": "dev"}}}
	for _, tc := range []struct{ team, header, want string }{{"platform", "", "prod"}, {"platform", "{}", "prod"}, {"platform", `{"env":"dev"}`, "dev"}, {"foreign", "", "dev"}, {"unlisted", "", ""}} {
		u := &usageState{team: tc.team}
		r := httptest.NewRequest("POST", "/v1/embeddings?team=foreign", strings.NewReader(`{"team":"foreign"}`)).WithContext(context.WithValue(context.Background(), usageContextKey{}, u))
		if tc.header != "" {
			r.Header.Set("X-Gateway-Tags", tc.header)
		}
		r.Header.Set("X-Team-Id", "foreign")
		w := httptest.NewRecorder()
		if !s.captureUsageTags(w, r) || u.tags["env"] != tc.want {
			t.Fatal(tc, w.Code, u.tags)
		}
		r.Header.Set("X-Gateway-Tags", `{"env":"invalid"}`)
		if !s.captureUsageTags(w, r) || u.tags["env"] != tc.want {
			t.Fatal("captured twice")
		}
	}
	c.Features["usage_tag_defaults"] = false
	u := &usageState{team: "platform"}
	r := httptest.NewRequest("POST", "/", nil).WithContext(context.WithValue(context.Background(), usageContextKey{}, u))
	w := httptest.NewRecorder()
	if !s.captureUsageTags(w, r) || u.tags != nil {
		t.Fatal("disabled defaults applied")
	}
	r.Header.Set("X-Gateway-Tags", `{"env":"dev"}`)
	u.tagsCaptured = false
	if !s.captureUsageTags(w, r) || u.tags["env"] != "dev" {
		t.Fatal("disabled defaults broke client profile")
	}
}

func TestUsageTagDefaultsPolicyRoundTripWithoutMigrationPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.base.Features["usage_tags"] = true
	s.base.Features["usage_tag_management"] = true
	s.base.Features["usage_tag_defaults"] = true
	s.base.Features["usage_analytics"] = true
	s.base.Storage.DatabaseURLEnv = "TAG_DEFAULTS_TEST_DB"
	t.Setenv("TAG_DEFAULTS_TEST_DB", url)
	s.SetStore(db, 0)
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	get := adminGet(s, "/api/v1/admin/usage-tags", cookie)
	var state struct {
		Version int64  `json:"version"`
		Base    string `json:"base_fingerprint"`
	}
	if err := json.Unmarshal(get.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	for _, policy := range []string{`{"allowed_values":{},"defaults_by_team":null}`, `{"allowed_values":{"env":["prod"]},"defaults_by_team":{"platform":null}}`, `{"allowed_values":{"env":["prod"]},"defaults_by_team":{"platform":{"env":"prod","\u0065nv":"prod"}}}`} {
		got := adminProviderRequest(s, "PUT", "/api/v1/admin/usage-tags", cookie, csrf, fmt.Sprintf(`{"version":%d,"expected_base_fingerprint":%q,"policy":%s}`, state.Version, state.Base, policy))
		if got.Code != 400 && got.Code != 422 {
			t.Fatal("invalid accepted", got.Code, got.Body.String())
		}
	}
	body := fmt.Sprintf(`{"version":%d,"expected_base_fingerprint":%q,"policy":{"allowed_values":{"env":["prod"]},"defaults_by_team":{"team_latent":{"env":"prod"}}}}`, state.Version, state.Base)
	got := adminProviderRequest(s, "PUT", "/api/v1/admin/usage-tags", cookie, csrf, body)
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if s.config.Load().UsageTags.DefaultsByTeam["team_latent"]["env"] != "prod" {
		t.Fatal("defaults missing after publish")
	}
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.config.Load().UsageTags.DefaultsByTeam["team_latent"]["env"] != "prod" {
		t.Fatal("defaults lost on refresh")
	}
	stale := adminProviderRequest(s, "PUT", "/api/v1/admin/usage-tags", cookie, csrf, body)
	if stale.Code != 409 {
		t.Fatal("stale defaults overwrite", stale.Code)
	}
	reverted := adminProviderRequest(s, "DELETE", "/api/v1/admin/usage-tags", cookie, csrf, fmt.Sprintf(`{"version":%d,"expected_base_fingerprint":%q}`, state.Version+1, state.Base))
	if reverted.Code != 200 || len(s.config.Load().UsageTags.DefaultsByTeam) != 0 {
		t.Fatal("revert failed", reverted.Code)
	}
}

func TestUsageTagDefaultsPersistCapturedMapAfterPolicyChangePostgres(t *testing.T) {
	f := newRotationFixture(t)
	s := f.server
	c := s.config.Load()
	c.Features["usage_tags"] = true
	c.Features["usage_tag_defaults"] = true
	c.Features["durable_usage"] = true
	c.Models[0].Capabilities = []string{"embeddings"}
	c.UsageTags = config.UsageTagPolicy{AllowedValues: map[string][]string{"env": {"original", "new"}}, DefaultsByTeam: map[string]map[string]string{"platform": {"env": "original"}}}
	calls := 0
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("X-Gateway-Tags") != "" {
			t.Error("metadata leaked upstream")
		}
		next, err := cloneConfig(c)
		if err != nil {
			t.Fatal(err)
		}
		next.UsageTags.DefaultsByTeam["platform"]["env"] = "new"
		s.config.Store(next)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[{"embedding":[0.1]}],"usage":{"prompt_tokens":1}}`))}, nil
	})
	r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"public","input":"synthetic"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+testToken)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || calls != 1 {
		t.Fatal(w.Code, w.Body.String(), calls)
	}
	receipt := w.Header().Get("X-Gateway-Usage-Receipt")
	if receipt == "" {
		t.Fatal("missing receipt")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var accepted, completed string
	if err := conn.QueryRow(ctx, `SELECT d.tags->>'env',e.tags->>'env' FROM gateway_durable_usage d JOIN gateway_usage_events e ON e.internal_event_id=d.internal_event_id WHERE d.internal_event_id=$1`, receipt).Scan(&accepted, &completed); err != nil || accepted != "original" || completed != "original" {
		t.Fatal("defaults re-evaluated after admission", accepted, completed, err)
	}
}
