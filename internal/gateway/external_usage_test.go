package gateway

import (
	"context"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Over HTTP: the Claude Code report is read one day per call at
// its fixed origin, a repeated sync changes nothing, a revision is a
// correction, a vanished record is withdrawn, gateway traffic of the same
// provider is labelled possible overlap, and the data never enforces.
func TestExternalUsageClaudeCodeConnectorWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -4)
	var input atomic.Int64
	input.Store(100)
	var withActor atomic.Bool
	withActor.Store(true)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/organizations/usage_report/claude_code" || r.Header.Get("x-api-key") != "synthetic-admin" {
			t.Errorf("unexpected %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("starting_at") != day.Format("2006-01-02") {
			_, _ = w.Write([]byte(`{"data":[],"has_more":false,"next_page":null}`))
			return
		}
		records := `{"date":"` + day.Format(time.RFC3339) + `","actor":{"type":"api_actor","api_key_name":"ci-bot"},"customer_type":"api","terminal_type":"cli","core_metrics":{"num_sessions":2},"model_breakdown":[{"model":"claude-x","tokens":{"input":` + strings.TrimSpace(usageJSONInt(input.Load())) + `,"output":5,"cache_read":0,"cache_creation":0},"estimated_cost":{"currency":"USD","amount":10}}]}`
		if withActor.Load() {
			records += `,{"date":"` + day.Format(time.RFC3339) + `","actor":{"type":"user_actor","email_address":"dev@example.test"},"customer_type":"api","terminal_type":"vscode","core_metrics":{"num_sessions":1},"model_breakdown":[{"model":"claude-x","tokens":{"input":1,"output":1,"cache_read":0,"cache_creation":0}}]}`
		}
		_, _ = w.Write([]byte(`{"data":[` + records + `],"has_more":false,"next_page":null}`))
	}))
	defer upstream.Close()
	s, cookie := adminFixture(t)
	csrf := strings.Split(cookie, ".")[1]
	s.billingOriginOverride = map[string]string{config.UsageSourceClaudeCode: upstream.URL}
	for _, flag := range []string{"usage_analytics", "external_usage_connectors"} {
		s.base.Features[flag] = true
	}
	s.base.Storage.DatabaseURLEnv = "TEST_USAGE_DB"
	t.Setenv("TEST_USAGE_DB", url)
	t.Setenv("TEST_USAGE_ADMIN", "synthetic-admin")
	s.base.UsageConnectors = []config.UsageConnector{{ID: "claude-code", Source: config.UsageSourceClaudeCode, AdminKeyEnv: "TEST_USAGE_ADMIN", AccountID: "org-main", ProviderID: s.base.Providers[0].ID, FinalizationHours: 24}}
	if err := s.base.Validate(); err != nil {
		t.Fatal(err)
	}
	s.SetStore(db, 0)
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	from, to := day.AddDate(0, 0, -1).Format("2006-01-02"), day.AddDate(0, 0, 2).Format("2006-01-02")
	sync := func() map[string]any {
		w := adminProviderRequest(s, "POST", "/api/v1/admin/external-usage/connectors/claude-code/sync", cookie, csrf, `{"from":"`+from+`","to":"`+to+`"}`)
		var out map[string]any
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatal("sync", w.Code, w.Body.String())
		}
		return out
	}
	run := sync()
	if run["new_records"].(float64) != 2 || run["pages"].(float64) != 3 || calls.Load() != 3 {
		t.Fatal("one call per day", run, calls.Load())
	}
	if run = sync(); run["new_records"].(float64) != 0 || run["corrected_records"].(float64) != 0 {
		t.Fatal("unchanged report", run)
	}
	input.Store(150)
	withActor.Store(false)
	if run = sync(); run["corrected_records"].(float64) != 1 || run["withdrawn_records"].(float64) != 1 {
		t.Fatal("correction and withdrawal", run)
	}
	// Gateway traffic to the same provider on that day is possible overlap.
	if err := db.Record(context.Background(), usageEventFor(day.Add(time.Hour), s.base.Providers[0].ID)); err != nil {
		t.Fatal(err)
	}
	r := adminGet(s, "/api/v1/admin/external-usage?from="+from+"&to="+to, cookie)
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"input_tokens":150`) || !strings.Contains(r.Body.String(), `"possible_overlap":true`) || !strings.Contains(r.Body.String(), `"provider_estimated_usd":"0.1"`) || strings.Contains(r.Body.String(), "example.test") || !strings.Contains(r.Body.String(), "cannot stop traffic") {
		t.Fatal("report", r.Code, r.Body.String())
	}
	list := adminGet(s, "/api/v1/admin/external-usage/connectors", cookie)
	if list.Code != 200 || strings.Contains(list.Body.String(), "synthetic-admin") || !strings.Contains(list.Body.String(), `"deferred_sources":["github_copilot","cursor"]`) {
		t.Fatal("list", list.Body.String())
	}
	if w := adminProviderRequest(s, "POST", "/api/v1/admin/external-usage/connectors/claude-code/sync", cookie, "bad", `{"from":"`+from+`","to":"`+to+`"}`); w.Code != 403 {
		t.Fatal("CSRF", w.Code)
	}
	if w := adminGet(s, "/api/v1/admin/external-usage", ""); w.Code != 401 {
		t.Fatal("anonymous", w.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["external_usage_connectors"] = false })
	if w := adminGet(s, "/api/v1/admin/external-usage/connectors", cookie); w.Code != 404 {
		t.Fatal("flag off", w.Code)
	}
	for route, want := range map[string]string{"GET /api/admin/external-usage": "quotas:read", "POST /api/admin/external-usage/connectors/{id}/sync": "quotas:manage"} {
		if controlRoutePermissions[route] != want {
			t.Fatal(route)
		}
	}
}

func usageJSONInt(v int64) string { b, _ := json.Marshal(v); return string(b) }

func usageEventFor(at time.Time, provider string) store.UsageEvent {
	in, out := int64(1), int64(1)
	return store.UsageEvent{At: at, RequestID: "overlap", TraceID: strings.Repeat("a", 32), Principal: "app", KeyID: "test", Team: "platform", Operation: "chat", Model: "public", Provider: provider, Status: 200, InputTokens: &in, OutputTokens: &out}
}
