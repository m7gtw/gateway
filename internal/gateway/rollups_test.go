package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAnalyticsRollupsPostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}`))
	}))
	defer upstream.Close()
	s, _, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	chat := func() {
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
	for i := 0; i < 3; i++ {
		chat()
	}
	today := time.Now().UTC().Format("2006-01-02")
	weekAgo := time.Now().UTC().Add(-6 * 24 * time.Hour).Format("2006-01-02")
	if got := adminGet(s, "/api/admin/analytics/rollups", admin); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["analytics_rollups"] = true })
	rebuild := func() {
		t.Helper()
		if got := adminProviderRequest(s, "POST", "/api/admin/analytics/rollups/rebuild?from="+today+"&to="+today, admin, csrf, ""); got.Code != 204 {
			t.Fatal("rebuild", got.Code, got.Body.String())
		}
	}
	var report struct {
		Days []struct {
			Day          string `json:"day"`
			Requests     int64  `json:"requests"`
			InputTokens  int64  `json:"input_tokens"`
			OutputTokens int64  `json:"output_tokens"`
		} `json:"days"`
		Models  []struct{ Model string } `json:"by_model"`
		Missing []string                 `json:"missing_days"`
		BuiltAt *string                  `json:"built_at"`
	}
	read := func(query string) {
		t.Helper()
		got := adminGet(s, "/api/admin/analytics/rollups?"+query, admin)
		report.Days, report.Models, report.Missing, report.BuiltAt = nil, nil, nil, nil
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &report) != nil {
			t.Fatal(got.Code, got.Body.String())
		}
	}
	read("from=" + weekAgo + "&to=" + today)
	if len(report.Days) != 0 || len(report.Missing) != 7 {
		t.Fatal("unbuilt days must be missing, not zero", report)
	}
	rebuild()
	rebuild() // idempotent: a second build never doubles counts
	read("from=" + weekAgo + "&to=" + today)
	if len(report.Days) != 1 || report.Days[0].Day != today || report.Days[0].Requests != 3 || report.Days[0].InputTokens != 9 || report.Days[0].OutputTokens != 6 || len(report.Missing) != 6 || report.BuiltAt == nil {
		t.Fatalf("rollup %+v", report)
	}
	if len(report.Models) != 1 || report.Models[0].Model != "public" {
		t.Fatalf("by model %+v", report.Models)
	}
	// Late events are folded in by the next build.
	chat()
	rebuild()
	read("from=" + today + "&to=" + today)
	if report.Days[0].Requests != 4 {
		t.Fatal("late event not folded in", report.Days[0].Requests)
	}
	// Two replicas building at once serialize on the advisory lock.
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			errs <- s.store.BuildRollups(t.Context(), time.Now().UTC(), time.Now().UTC())
		}()
	}
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	read("from=" + today + "&to=" + today)
	if report.Days[0].Requests != 4 {
		t.Fatal("concurrent builds double counted", report.Days[0].Requests)
	}
	read("from=" + today + "&to=" + today + "&team=other-team")
	if len(report.Days) != 1 || report.Days[0].Requests != 0 {
		t.Fatal("team scope", report.Days)
	}
	if got := adminGet(s, "/api/admin/analytics/rollups?from=2026-01-01&to=2026-06-01", admin); got.Code != 400 {
		t.Fatal("range over 90 days", got.Code)
	}
	_, viewer := namedConsoleUser(t, s, admin, csrf, "viewer")
	if got := adminProviderRequest(s, "POST", "/api/admin/analytics/rollups/rebuild?from="+today+"&to="+today, viewer, strings.Split(viewer, ".")[2], ""); got.Code != 403 {
		t.Fatal("viewer rebuild", got.Code)
	}
	if got := adminGet(s, "/api/admin/analytics/rollups?from="+today+"&to="+today, viewer); got.Code != 200 {
		t.Fatal("viewer read", got.Code)
	}
}
