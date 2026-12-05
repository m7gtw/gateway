package gateway

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

// Independent session-level inverse: sorting and cutting a page must never
// select rows from a second membership or a foreign team. CSV has the same
// order/window, while every subsequent request rechecks the named identity.
func TestRequestLogOrderReviewScopedPagesAndLiveRevocationPostgres(t *testing.T) {
	f := newRotationFixture(t)
	c := f.server.config.Load()
	for _, flag := range []string{"request_logs", "usage_analytics", "request_log_export", "request_log_columns"} {
		c.Features[flag] = true
	}
	ctx := context.Background()
	second, err := f.db.CreateTeam(ctx, "Independent second log membership", "review-log-second")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := f.db.CreateTeam(ctx, "Independent foreign log owner", "review-log-foreign")
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	for _, e := range []store.UsageEvent{
		{At: from, RequestID: "own-a", Team: "platform", Status: 503, DurationMS: 20},
		{At: from.Add(time.Minute), RequestID: "own-b", Team: "platform", Status: 201, DurationMS: 30},
		{At: from.Add(2 * time.Minute), RequestID: "own-c", Team: "platform", Status: 400, DurationMS: 10},
		{At: from.Add(-time.Microsecond), RequestID: "outside-before", Team: "platform", Status: 100, DurationMS: 0},
		{At: to, RequestID: "outside-end", Team: "platform", Status: 599, DurationMS: 999},
		{At: from, RequestID: "second-membership", Team: second.ID, Status: 100, DurationMS: 0},
		{At: from, RequestID: "foreign-row", Team: foreign.ID, Status: 100, DurationMS: 0},
	} {
		if err = f.db.Record(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	base := url.Values{"team": {"platform"}, "from": {from.Format(time.RFC3339Nano)}, "to": {to.Format(time.RFC3339Nano)}}
	for _, role := range []string{"user", "team_viewer", "team_admin"} {
		u, cookie := inventoryReviewReader(t, f, role, "platform", second.ID)
		for sort, ascending := range map[string][]string{"at": {"own-a", "own-b", "own-c"}, "duration_ms": {"own-c", "own-a", "own-b"}, "status": {"own-b", "own-c", "own-a"}} {
			for _, direction := range []string{"asc", "desc"} {
				want := append([]string(nil), ascending...)
				if direction == "desc" {
					want[0], want[2] = want[2], want[0]
				}
				q, _ := url.ParseQuery(base.Encode())
				q.Set("sort", sort)
				q.Set("order", direction)
				csvResp := adminGet(f.server, "/api/v1/admin/logs/export?"+q.Encode(), cookie)
				rows, e := csv.NewReader(strings.NewReader(csvResp.Body.String())).ReadAll()
				if csvResp.Code != 200 || e != nil || len(rows) != 4 || csvResp.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("CSV %s %s %s: %d %v", role, sort, direction, csvResp.Code, e)
				}
				for offset, id := range want {
					q.Set("limit", "1")
					q.Set("offset", fmt.Sprint(offset))
					got := adminGet(f.server, "/api/v1/admin/logs?"+q.Encode(), cookie)
					var page store.LogPage
					if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &page) != nil || len(page.Items) != 1 || page.Items[0].RequestID != id || page.Items[0].Team != "platform" || rows[offset+1][1] != id || page.HasMore != (offset < 2) {
						t.Fatalf("scope/order/page/CSV mismatch %s %s %s offset%d: %d %s", role, sort, direction, offset, got.Code, got.Body.String())
					}
				}
			}
		}
		for _, endpoint := range []string{"/logs", "/logs/export"} {
			q, _ := url.ParseQuery(base.Encode())
			q.Set("team", foreign.ID)
			q.Set("sort", "status")
			if got := adminGet(f.server, "/api/v1/admin"+endpoint+"?"+q.Encode(), cookie); got.Code != 403 || strings.Contains(got.Body.String(), "foreign-row") {
				t.Fatal("foreign sorted filter granted", got.Code)
			}
		}
		u, err = f.db.UpdateConsoleUser(ctx, u.ID, u.Name, role, []string{second.ID}, u.Version, "test", "review-log-membership-remove")
		if err != nil {
			t.Fatal(err)
		}
		for _, endpoint := range []string{"/logs", "/logs/export"} {
			if got := adminGet(f.server, "/api/v1/admin"+endpoint+"?"+base.Encode(), cookie); got.Code != 403 {
				t.Fatal("removed membership retained sorted logs", got.Code)
			}
		}
		if err = f.db.DisableConsoleUser(ctx, u.ID, "test", "review-log-session-disable"); err != nil {
			t.Fatal(err)
		}
		if got := adminGet(f.server, "/api/v1/admin/logs?"+base.Encode(), cookie); got.Code != 401 {
			t.Fatal("disabled cookie retained logs", got.Code)
		}
	}
}
