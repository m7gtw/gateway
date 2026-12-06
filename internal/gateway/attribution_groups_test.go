package gateway

import (
	"context"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// End to end: a request is attributed from its authenticated key,
// the group budget is reserved and settled with the same attribution the
// usage event records, a team that denies unmatched traffic refuses before
// any provider call, and the management API is versioned, CSRF-protected,
// administrator-only for writes and hidden when the flag is off.
func TestAttributionGroupsEndToEndWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"upstream-model","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s, cookie := adminFixture(t)
	csrf := strings.Split(cookie, ".")[1]
	s.base.Providers[0].ID = "provider"
	s.base.Providers[0].BaseURL = upstream.URL + "/v1"
	s.base.Models[0].Targets[0].Provider = "provider"
	for _, flag := range []string{"budget_limits", "tpm_limits", "quota_management", "durable_usage", "usage_analytics", "attribution_groups"} {
		s.base.Features[flag] = true
	}
	s.base.Storage.DatabaseURLEnv = "TEST_ATTRIBUTION_DB"
	t.Setenv("TEST_ATTRIBUTION_DB", url)
	s.base.AttributionGroups = config.AttributionGroupPolicy{
		Groups: []config.AttributionGroup{{ID: "platform-app", Kind: "application", TeamID: "platform"}, {ID: "platform-ci", Kind: "repository", TeamID: "platform"}},
		Rules:  []config.AttributionRule{{ID: "test-key", Group: "platform-app", Precedence: 10, KeyIDs: []string{"test"}}},
		Teams:  []config.AttributionTeam{{TeamID: "platform", Unmatched: "deny"}},
	}
	s.base.Quotas = config.QuotaConfig{
		Policies: []config.QuotaPolicy{{ID: "app_budget", Subject: "group", SubjectID: "platform-app", BudgetUSD: "1", BudgetPeriod: "day"}},
		Rates:    []config.QuotaRate{{ProviderID: "provider", Model: "upstream-model", Connection: config.QuotaConnection(s.base.Providers[0]), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "attribution_v1"}},
	}
	if err := s.base.Validate(); err != nil {
		t.Fatal(err)
	}
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	request := `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":8}`
	first := call(s, "POST", "/v1/chat/completions", testToken, request)
	if first.Code != 200 || first.Header().Get("X-Gateway-Quota-Reservation") == "" {
		t.Fatalf("attributed request %d %s", first.Code, first.Body.String())
	}
	conn := reviewQuotaConnection(t, url)
	var used int64
	if err := conn.QueryRow(context.Background(), `SELECT coalesce(sum(used),0) FROM gateway_quota_counters WHERE subject='group' AND subject_id='platform-app' AND dimension='day'`).Scan(&used); err != nil || used != 3_000_000 {
		t.Fatalf("group counter not settled to the measured 3 tokens: %d %v", used, err)
	}
	var group, rule, source string
	var version int64
	if err := conn.QueryRow(context.Background(), `SELECT attribution_group,attribution_rule,attribution_source,attribution_version FROM gateway_usage_events ORDER BY id DESC LIMIT 1`).Scan(&group, &rule, &source, &version); err != nil || group != "platform-app" || rule != "test-key" || source != "rule" || version != 1 {
		t.Fatalf("usage event attribution %q %q %q %d %v", group, rule, source, version, err)
	}
	// Read the rule set, then publish a version whose rule no longer
	// matches the key: the team denies unmatched traffic before any call.
	got := adminGet(s, "/api/v1/admin/attribution-groups", cookie)
	var current struct {
		Version     int64  `json:"version"`
		Source      string `json:"source"`
		BaseDiffers bool   `json:"base_differs"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &current) != nil || current.Version != 1 || current.Source != "yaml" || current.BaseDiffers || got.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("read %d %s", got.Code, got.Body.String())
	}
	policy := `{"groups":[{"id":"platform-app","kind":"application","team_id":"platform"}],"rules":[{"id":"other-key","group":"platform-app","precedence":5,"key_ids":["other"]}],"teams":[{"team_id":"platform","unmatched":"deny"}]}`
	if w := adminProviderRequest(s, "PUT", "/api/v1/admin/attribution-groups", cookie, "wrong", `{"version":1,"policy":`+policy+`}`); w.Code != 403 {
		t.Fatal("CSRF must be required", w.Code)
	}
	if w := adminProviderRequest(s, "PUT", "/api/v1/admin/attribution-groups", cookie, csrf, `{"version":0,"policy":`+policy+`}`); w.Code != 409 {
		t.Fatal("stale version must conflict", w.Code, w.Body.String())
	}
	if w := adminProviderRequest(s, "PUT", "/api/v1/admin/attribution-groups", cookie, csrf, `{"version":1,"policy":{"groups":[],"rules":[],"teams":[]}}`); w.Code != 409 || !strings.Contains(w.Body.String(), "group_in_use") {
		t.Fatal("dropping a budgeted group must be refused", w.Code, w.Body.String())
	}
	if w := adminProviderRequest(s, "PUT", "/api/v1/admin/attribution-groups", cookie, csrf, `{"version":1,"policy":{"groups":[],"rules":[],"teams":[],"extra":1}}`); w.Code != 400 {
		t.Fatal("unknown fields must be refused", w.Code)
	}
	if w := adminProviderRequest(s, "PUT", "/api/v1/admin/attribution-groups", cookie, csrf, `{"version":1,"policy":`+policy+`}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"version":2`) || !strings.Contains(w.Body.String(), `"base_differs":true`) {
		t.Fatal("publish", w.Code, w.Body.String())
	}
	before := calls.Load()
	denied := call(s, "POST", "/v1/chat/completions", testToken, request)
	if denied.Code != 422 || !strings.Contains(denied.Body.String(), "attribution_group_required") || calls.Load() != before {
		t.Fatalf("unmatched request must be refused before the provider: %d %s", denied.Code, denied.Body.String())
	}
	// History keeps both versions; the report covers both sources.
	if w := adminGet(s, "/api/v1/admin/attribution-groups/versions", cookie); w.Code != 200 || strings.Count(w.Body.String(), `"version":`) != 2 {
		t.Fatal("history", w.Code, w.Body.String())
	}
	if w := adminGet(s, "/api/v1/admin/attribution-groups/versions?version=1", cookie); w.Code != 200 || !strings.Contains(w.Body.String(), "test-key") {
		t.Fatal("old version body", w.Code, w.Body.String())
	}
	report := adminGet(s, "/api/v1/admin/attribution-groups/report", cookie)
	if report.Code != 200 || !strings.Contains(report.Body.String(), `"by_rule":1`) || !strings.Contains(report.Body.String(), `"group":"platform-app"`) {
		t.Fatal("report", report.Code, report.Body.String())
	}
	csv := adminGet(s, "/api/v1/admin/attribution-groups/report?format=csv", cookie)
	if csv.Code != 200 || !strings.HasPrefix(csv.Body.String(), "team,group,source,") || !strings.Contains(csv.Body.String(), "#coverage") {
		t.Fatal("csv", csv.Code, csv.Body.String())
	}
	if w := adminGet(s, "/api/v1/admin/attribution-groups/report?from=bad", cookie); w.Code != 400 {
		t.Fatal("bad range", w.Code)
	}
	// Revert publishes the YAML base again as a new version.
	if w := adminProviderRequest(s, "DELETE", "/api/v1/admin/attribution-groups", cookie, csrf, `{"version":2}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"version":3`) || !strings.Contains(w.Body.String(), `"source":"yaml"`) {
		t.Fatal("revert", w.Code, w.Body.String())
	}
	if again := call(s, "POST", "/v1/chat/completions", testToken, request); again.Code != 200 {
		t.Fatal("reverted rules must attribute again", again.Code)
	}
	// Unauthenticated and inference credentials never reach the API.
	if w := adminGet(s, "/api/v1/admin/attribution-groups", ""); w.Code != 401 {
		t.Fatal("anonymous read", w.Code)
	}
	// Flag off: API hidden, and the group budget fails closed for the team
	// that owns the budgeted group instead of silently dropping the ceiling.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["attribution_groups"] = false })
	if w := adminGet(s, "/api/v1/admin/attribution-groups", cookie); w.Code != 404 {
		t.Fatal("flag off must hide the API", w.Code)
	}
	before = calls.Load()
	if off := call(s, "POST", "/v1/chat/completions", testToken, request); off.Code != 503 || calls.Load() != before {
		t.Fatalf("flag off with a group budget must fail closed: %d %s", off.Code, off.Body.String())
	}
}

func TestAttributionGroupPermissionsAreGlobalQuotaRights(t *testing.T) {
	for route, want := range map[string]string{
		"GET /api/admin/attribution-groups":          "quotas:read",
		"PUT /api/admin/attribution-groups":          "quotas:manage",
		"DELETE /api/admin/attribution-groups":       "quotas:manage",
		"GET /api/admin/attribution-groups/versions": "quotas:read",
		"GET /api/admin/attribution-groups/report":   "quotas:read",
	} {
		if controlRoutePermissions[route] != want {
			t.Fatal(route, controlRoutePermissions[route])
		}
	}
}

// An internal call made while serving a captured client request of the
// same team inherits its attribution; a moderation guardrail without a
// parent records none and never refuses; any other internal call (a batch
// line, an evaluation) is resolved like a direct request, so it cannot
// bypass a group budget or deny.
func TestAttributionInternalCallInheritsParentCapture(t *testing.T) {
	s := &Server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.config.Store(&config.Config{Features: map[string]bool{"attribution_groups": true}})
	parent := config.Attribution{Group: "platform-app", Rule: "test-key", Source: "rule", Version: 3}
	request := func(key *config.Key, p *attributionParent, u *usageState) *http.Request {
		ctx := context.WithValue(context.Background(), internalCallerKey{}, key)
		if p != nil {
			ctx = context.WithValue(ctx, attributionParentKey{}, *p)
		}
		return httptest.NewRequest("POST", "/v1/moderations", nil).WithContext(context.WithValue(ctx, usageContextKey{}, u))
	}
	u := &usageState{keyID: "test", team: "platform", model: "moderation-model"}
	if !s.captureAttribution(httptest.NewRecorder(), request(&config.Key{ID: "test", Team: "platform", GuardrailCall: true}, &attributionParent{team: "platform", attribution: parent}, u)) || u.attribution != parent {
		t.Fatalf("internal call did not inherit: %+v", u.attribution)
	}
	foreign := &usageState{keyID: "other", team: "beta", model: "m"}
	w := httptest.NewRecorder()
	if s.captureAttribution(w, request(&config.Key{ID: "other", Team: "beta"}, &attributionParent{team: "platform", attribution: parent}, foreign)) || foreign.attribution.Group == "platform-app" {
		t.Fatal("another team's internal call must not inherit; it resolves (and here, without storage, refuses)", w.Code)
	}
	guard := &usageState{keyID: "test", team: "platform", model: "m"}
	if !s.captureAttribution(httptest.NewRecorder(), request(&config.Key{ID: "test", Team: "platform", GuardrailCall: true}, nil, guard)) || guard.attribution.Source != "" {
		t.Fatal("a guardrail call without a parent capture records none and never refuses")
	}
	batch := &usageState{keyID: "test", team: "platform", model: "m"}
	w = httptest.NewRecorder()
	if s.captureAttribution(w, request(&config.Key{ID: "test", Team: "platform"}, nil, batch)) || w.Code != 503 {
		t.Fatal("a batch line must resolve rules like a direct request", w.Code)
	}
}

// TestAttributionFollowsARaisedAdmissionBoundPostgres: with
// storage.database.admission_timeout raised for a far or busy database,
// the attribution rules read before the provider call gets that bound like
// the other admission steps; its fixed 1.5 s refused the request with 503
// attribution_unavailable while the database was still answering.
func TestAttributionFollowsARaisedAdmissionBoundPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"upstream-model","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s, _ := adminFixture(t)
	s.base.Providers[0].BaseURL = upstream.URL + "/v1"
	for _, flag := range []string{"usage_analytics", "attribution_groups"} {
		s.base.Features[flag] = true
	}
	s.base.Storage.DatabaseURLEnv = "TEST_ATTRIBUTION_DB"
	t.Setenv("TEST_ATTRIBUTION_DB", url)
	s.base.AttributionGroups = config.AttributionGroupPolicy{
		Groups: []config.AttributionGroup{{ID: "platform-app", Kind: "application", TeamID: "platform"}},
		Rules:  []config.AttributionRule{{ID: "test-key", Group: "platform-app", Precedence: 10, KeyIDs: []string{"test"}}},
		Teams:  []config.AttributionTeam{{TeamID: "platform", Unmatched: "deny"}},
	}
	if err := s.base.Validate(); err != nil {
		t.Fatal(err)
	}
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	request := `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":8}`
	if got := call(s, "POST", "/v1/chat/completions", testToken, request); got.Code != 200 {
		t.Fatal("before the stall", got.Code, got.Body.String())
	}
	s.databaseBounds.admission.Store(int64(6 * time.Second))
	release := lockTables(t, url, "gateway_attribution_rule_sets")
	time.AfterFunc(2500*time.Millisecond, release)
	started := time.Now()
	if got := call(s, "POST", "/v1/chat/completions", testToken, request); got.Code != 200 || time.Since(started) < 2*time.Second {
		t.Fatalf("attribution within the raised admission bound = %d after %v: %s", got.Code, time.Since(started), got.Body.String())
	}
}
