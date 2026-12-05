package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/csv"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

func TestAnalyticsSummaryExportPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.SetStore(db, 0)
	c := s.config.Load()
	for _, flag := range []string{"analytics_export", "usage_analytics", "analytics_comparison", "analytics_status_breakdown", "console_users", "team_scoped_console"} {
		c.Features[flag] = true
	}
	ctx := context.Background()
	if err := db.EnsureDeclaredTeams(ctx, c.Keys); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(-time.Second)
	ten := int64(10)
	for _, event := range []store.UsageEvent{
		{At: now, RequestID: "export-own", Principal: "=formula", Team: "platform", Operation: "chat", Model: "public", Provider: "example", Status: 200, InputTokens: &ten, OutputTokens: &ten},
		{At: now, RequestID: "export-other", Principal: "foreign-principal", Team: "foreign-team", Operation: "chat", Model: "secret-model", Provider: "private-provider", Status: 429},
	} {
		if err := db.Record(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	query := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Second).Format(time.RFC3339Nano)}}
	endpoint := "/api/v1/admin/analytics/export?" + query.Encode()
	exported := adminGet(s, endpoint, cookie)
	if exported.Code != 200 || exported.Header().Get("Cache-Control") != "no-store" || exported.Header().Get("X-Analytics-Export-Scope") != "summary-and-top-dimensions" {
		t.Fatalf("export %d %s", exported.Code, exported.Body.String())
	}
	rows, err := csv.NewReader(strings.NewReader(exported.Body.String())).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if rows[1][5] != "2" || rows[1][9] != "1" {
		t.Fatalf("coverage summary %v", rows[1])
	}
	if !strings.Contains(exported.Body.String(), "'=formula") || strings.Contains(exported.Body.String(), "export-own") {
		t.Fatal("formula safety or raw event included")
	}
	digest := sha256.Sum256([]byte("summary-user"))
	user, err := db.CreateConsoleUser(ctx, "Summary reader", "team_viewer", []string{"platform"}, digest[:], "test", "summary-reader")
	if err != nil {
		t.Fatal(err)
	}
	scoped := adminCookie + "=" + s.signSession(fmt.Sprintf("%d.%s.csrf-summary", time.Now().Add(time.Hour).Unix(), user.ID), c)
	own := adminGet(s, endpoint, scoped)
	if own.Code != 200 || strings.Contains(own.Body.String(), "foreign-principal") || strings.Contains(own.Body.String(), "private-provider") || strings.Contains(own.Body.String(), "secret-model") {
		t.Fatalf("scope leak %d %s", own.Code, own.Body.String())
	}
	ownRows, _ := csv.NewReader(strings.NewReader(own.Body.String())).ReadAll()
	if ownRows[1][5] != "1" {
		t.Fatalf("scope summary %v", ownRows[1])
	}
	if got := adminGet(s, endpoint+"&team=foreign-team", scoped); got.Code != 403 {
		t.Fatalf("foreign filter %d", got.Code)
	}
	if got := adminGet(s, "/api/v1/admin/analytics/export?from=bad", cookie); got.Code != 400 {
		t.Fatalf("range %d", got.Code)
	}
	c.Features["analytics_export"] = false
	if got := adminGet(s, endpoint, cookie); got.Code != 404 {
		t.Fatalf("flag %d", got.Code)
	}
	if consoleRouteAllowed("operator", &http.Request{Pattern: "GET /api/admin/analytics/export"}) {
		t.Fatal("operator acquired usage")
	}
	c.Features["analytics_export"] = true
	db.Close()
	if got := adminGet(s, endpoint, cookie); got.Code != 503 {
		t.Fatalf("storage %d", got.Code)
	}
}
