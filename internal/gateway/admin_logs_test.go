package gateway

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

type fakeUsageReader struct {
	filter store.LogFilter
	called int
}

type fakeExportReader struct {
	filter store.LogFilter
}

func (f *fakeExportReader) ListUsage(_ context.Context, filter store.LogFilter) (store.LogPage, error) {
	f.filter = filter
	return store.LogPage{Items: []store.UsageEvent{{At: time.Date(2026, 10, 22, 22, 0, 0, 0, time.UTC), RequestID: "request-1", Principal: "=SUM(1,1)", Team: "platform", Model: " \t+cmd", Status: 500}}, HasMore: true, NextOffset: 1}, nil
}

func TestAdminLogsCSVExportGuardsAndFormulaSafety(t *testing.T) {
	s, cookie := adminFixture(t)
	fake := &fakeExportReader{}
	s.usageReader = fake
	path := "/api/admin/logs/export?team=platform&request_id=request-1&status=error"
	if got := adminGet(s, path, cookie); got.Code != 404 {
		t.Fatalf("export flag off = %d", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["request_log_export"] = true })
	if got := adminGet(s, path, ""); got.Code != 401 {
		t.Fatalf("unauthenticated export = %d", got.Code)
	}
	for _, query := range []string{"status=unknown", "request_id=bad%20id", "from=2026-01-01T00%3A00%3A00Z&to=2026-05-01T00%3A00%3A00Z"} {
		if got := adminGet(s, "/api/admin/logs/export?"+query, cookie); got.Code != 400 {
			t.Errorf("invalid export %q = %d", query, got.Code)
		}
	}
	got := adminGet(s, path, cookie)
	if got.Code != 200 || got.Header().Get("Cache-Control") != "no-store" || got.Header().Get("X-Export-Truncated") != "true" || !strings.HasPrefix(got.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("export headers = %d %+v", got.Code, got.Header())
	}
	rows, err := csv.NewReader(strings.NewReader(got.Body.String())).ReadAll()
	if err != nil || len(rows) != 2 || rows[1][3] != "'=SUM(1,1)" || rows[1][7] != "' \t+cmd" || rows[1][11] != "" || fake.filter.Team != "platform" || fake.filter.RequestID != "request-1" || fake.filter.Status != "error" || fake.filter.Limit != maxLogExportRows || fake.filter.Offset != 0 {
		t.Fatalf("CSV or filter = %v %+v %+v", err, rows, fake.filter)
	}
}

func (f *fakeUsageReader) ListUsage(_ context.Context, filter store.LogFilter) (store.LogPage, error) {
	f.filter, f.called = filter, f.called+1
	return store.LogPage{Items: []store.UsageEvent{{RequestID: "request-1", Team: "platform"}}, HasMore: true, NextOffset: filter.Offset + 1}, nil
}

func adminGet(s *Server, path, cookie string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	if cookie != "" {
		r.Header.Set("Cookie", cookie)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestAdminLogsFiltersAndGuards(t *testing.T) {
	s, cookie := adminFixture(t)
	fake := &fakeUsageReader{}
	s.usageReader = fake
	if got := adminGet(s, "/api/admin/logs", ""); got.Code != 401 {
		t.Fatalf("unauthorized = %d", got.Code)
	}
	for _, query := range []string{"limit=0", "limit=101", "offset=-1", "offset=10001", "status=unknown", "trace_id=not-a-trace", "request_id=bad%20id", "from=2026-01-01T00%3A00%3A00Z&to=2026-05-01T00%3A00%3A00Z"} {
		if got := adminGet(s, "/api/admin/logs?"+query, cookie); got.Code != 400 {
			t.Errorf("%s = %d", query, got.Code)
		}
	}
	if got := adminGet(s, "/api/admin/logs?status_code=429", cookie); got.Code != 404 {
		t.Fatalf("exact status flag off = %d", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["request_log_status_code"] = true })
	for _, code := range []string{"99", "600", "abc", "429.1"} {
		if got := adminGet(s, "/api/admin/logs?status_code="+code, cookie); got.Code != 400 {
			t.Fatalf("invalid HTTP status %q = %d", code, got.Code)
		}
	}
	if fake.called != 0 {
		t.Fatalf("invalid filters reached storage: %d", fake.called)
	}
	to := time.Now().UTC().Truncate(time.Second)
	from := to.Add(-time.Hour)
	path := "/api/admin/logs?from=" + from.Format(time.RFC3339) + "&to=" + to.Format(time.RFC3339) + "&team=platform&principal=app&key_id=test&model=public&provider=a&operation=chat&status=error&status_code=429&request_id=request-1&trace_id=0123456789abcdef0123456789abcdef&limit=1&offset=3"
	got := adminGet(s, path, cookie)
	if got.Code != 200 {
		t.Fatalf("logs = %d %s", got.Code, got.Body.String())
	}
	if fake.called != 1 || fake.filter.Team != "platform" || fake.filter.RequestID != "request-1" || fake.filter.TraceID != "0123456789abcdef0123456789abcdef" || fake.filter.Status != "error" || fake.filter.StatusCode != 429 || fake.filter.Limit != 1 || fake.filter.Offset != 3 {
		t.Fatalf("filter = %+v", fake.filter)
	}
	var page store.LogPage
	if err := json.Unmarshal(got.Body.Bytes(), &page); err != nil || !page.HasMore || page.NextOffset != 4 {
		t.Fatalf("page = %+v %v", page, err)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["request_logs"] = false })
	if got := adminGet(s, "/api/admin/logs", cookie); got.Code != 404 {
		t.Fatalf("disabled = %d", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["request_logs"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["usage_analytics"] = false })
	if got := adminGet(s, "/api/admin/logs", cookie); got.Code != 404 {
		t.Fatalf("analytics disabled = %d", got.Code)
	}
}

func TestAdminConfigExposesFeatureStatesWithoutSecrets(t *testing.T) {
	s, cookie := adminFixture(t)
	delete(s.config.Load().Features, "otlp_logs")
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.Providers[0].BaseURL = "https://example.org/v1?token=secret-query-value-123#hidden-fragment-123"
	})
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.MCP[0].URL = "https://example.org/mcp?key=secret-query-value-123#hidden-fragment-123"
	})
	got := adminGet(s, "/api/admin/config", cookie)
	if got.Code != 200 {
		t.Fatalf("config = %d", got.Code)
	}
	var out struct {
		FeatureCatalog []struct {
			ID      string `json:"id"`
			Enabled bool   `json:"enabled"`
		} `json:"feature_catalog"`
		Keys []struct{ ID, Team string } `json:"keys"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.FeatureCatalog) != len(config.FeatureCatalog) || len(out.Keys) != 1 || out.Keys[0].Team != "platform" {
		t.Fatalf("catalog or keys = %+v", out)
	}
	for _, f := range out.FeatureCatalog {
		if f.ID == "otlp_logs" && f.Enabled {
			t.Fatal("disabled flag shown enabled")
		}
	}
	for _, secret := range []string{"sha256", "TEST_ADMIN_HASH", "upstream-secret", "secret-query-value-123", "hidden-fragment-123"} {
		if strings.Contains(got.Body.String(), secret) {
			t.Fatalf("secret metadata leaked: %s", secret)
		}
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["api_access_catalog"] = false })
	got = adminGet(s, "/api/admin/config", cookie)
	if strings.Contains(got.Body.String(), `"id":"test"`) {
		t.Fatal("key catalog leaked while disabled")
	}
}
