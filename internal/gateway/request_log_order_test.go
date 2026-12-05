package gateway

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

func TestRequestLogOrderingQueryGatedAndStrict(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		for _, q := range []string{"sort=", "order=", "sort=at&sort=status", "order=asc&order=desc", "sort=principal", "sort=at%20DESC", "order=ASC", "sort=%ZZ"} {
			if _, _, e := parseLogOrdering(httptest.NewRequest("GET", "/?"+q, nil), enabled); e == nil {
				t.Fatal(enabled, q)
			}
		}
		a, b, e := parseLogOrdering(httptest.NewRequest("GET", "/", nil), enabled)
		if e != nil || a != "at" || b != "desc" {
			t.Fatal("default", e, a, b)
		}
	}
	for _, q := range []string{"sort=at", "order=desc", "sort=status&order=asc"} {
		if _, _, e := parseLogOrdering(httptest.NewRequest("GET", "/?"+q, nil), false); e == nil {
			t.Fatal("explicit flag-off control ignored", q)
		}
	}
	s, cookie := adminFixture(t)
	fake := &fakeUsageReader{}
	s.usageReader = fake
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["request_log_export"] = true })
	for _, path := range []string{"/api/v1/admin/logs?sort=at", "/api/v1/admin/logs/export?order=desc"} {
		if got := adminGet(s, path, cookie); got.Code != 400 {
			t.Fatal(path, got.Code)
		}
	}
	if fake.called != 0 {
		t.Fatal("disabled controls reached storage")
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["request_log_columns"] = true })
	for _, path := range []string{"/api/v1/admin/logs?sort=duration_ms&order=asc", "/api/v1/admin/logs/export?sort=duration_ms&order=asc"} {
		if got := adminGet(s, path, cookie); got.Code != 200 || fake.filter.Sort != "duration_ms" || fake.filter.Order != "asc" {
			t.Fatal(path, got.Code, fake.filter)
		}
	}
}
func TestRequestLogOrderingPostgresCSVParity(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.SetStore(db, 0)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["request_log_export"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["request_log_columns"] = true })
	at := time.Now().UTC().Add(-time.Minute)
	for _, v := range []struct {
		id, team string
		ms       int64
	}{{"slow", "platform", 900}, {"fast", "platform", 5}, {"tie", "platform", 5}, {"foreign", "other", 1}} {
		if e := db.Record(context.Background(), store.UsageEvent{At: at, RequestID: v.id, Team: v.team, Status: 200, DurationMS: v.ms}); e != nil {
			t.Fatal(e)
		}
	}
	q := "?team=platform&sort=duration_ms&order=asc"
	got := adminGet(s, "/api/v1/admin/logs"+q, cookie)
	var page store.LogPage
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &page) != nil || len(page.Items) != 3 {
		t.Fatal(got.Code, got.Body.String())
	}
	csvResp := adminGet(s, "/api/v1/admin/logs/export"+q, cookie)
	rows, e := csv.NewReader(strings.NewReader(csvResp.Body.String())).ReadAll()
	if csvResp.Code != 200 || e != nil || len(rows) != 4 || csvResp.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(csvResp.Code, e, csvResp.Body.String())
	}
	for i, want := range []string{"fast", "tie", "slow"} {
		if rows[i+1][1] != want || page.Items[i].RequestID != want {
			t.Fatal("JSON/CSV order differs", rows, page)
		}
	}
}
