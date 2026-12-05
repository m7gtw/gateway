package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestRollupRebuildAnswersQueuedPostgres: the manual rebuild tells a range
// it rebuilt (204) from one it left to the background rebuild (202 with
// the number of days), and keeps 400 for a range it refuses. The range
// that does not fit is made without the clock: another session holds the
// rollup table, so the build stops on its bound while it holds the build
// lock, which is the case that queues.
func TestRollupRebuildAnswersQueuedPostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}`))
	}))
	defer upstream.Close()
	s, db, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["analytics_rollups"] = true })
	for range 2 {
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		if s.Handler().ServeHTTP(w, req); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	today := time.Now().UTC().Format("2006-01-02")
	rebuild := func(query string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, "POST", "/api/admin/analytics/rollups/rebuild?"+query, admin, csrf, "")
	}
	queued := func() (days, sliced int) {
		t.Helper()
		if err := conn.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_usage_rollup_rebuild WHERE day=$1::date),(SELECT count(*) FROM gateway_usage_rollup_slices WHERE day=$1::date)`, today).Scan(&days, &sliced); err != nil {
			t.Fatal(err)
		}
		return days, sliced
	}

	if got := rebuild("from=" + today + "&to=" + today); got.Code != 204 || got.Body.Len() != 0 {
		t.Fatal("a rebuild that fits", got.Code, got.Body.String())
	}
	if days, sliced := queued(); days != 0 || sliced != 0 {
		t.Fatal("a rebuild that fits queued its day", days, sliced)
	}
	for _, query := range []string{"from=yesterday&to=" + today, "from=2026-01-01&to=2026-06-01", "from=" + today + "&to=2026-01-01"} {
		if got := rebuild(query); got.Code != 400 {
			t.Fatal("an invalid range", query, got.Code, got.Body.String())
		}
	}

	// The rollup table is held, so the build waits on it under the build
	// lock until its bound.
	previous := rollupRebuildTimeout
	rollupRebuildTimeout = time.Second
	t.Cleanup(func() { rollupRebuildTimeout = previous })
	if _, err = conn.Exec(ctx, `BEGIN; LOCK TABLE gateway_usage_rollups IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	got := rebuild("from=" + today + "&to=" + today)
	if _, err = conn.Exec(ctx, `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	rollupRebuildTimeout = previous
	var body struct {
		Queued   bool
		From, To string
		Days     int
	}
	if got.Code != 202 || json.Unmarshal(got.Body.Bytes(), &body) != nil || !body.Queued || body.From != today || body.To != today || body.Days != 1 {
		t.Fatal("a rebuild past its bound", got.Code, got.Body.String())
	}
	// The day is queued; a second spent waiting on a lock says nothing
	// about the day itself, so it is not marked as needing slices.
	if days, sliced := queued(); days != 1 || sliced != 0 {
		t.Fatalf("a rebuild past its bound left %d queue rows and %d slice widths for the day (want 1, 0)", days, sliced)
	}
	// The earlier build stays readable while the day waits.
	var report struct {
		Days []struct{ Requests int64 } `json:"days"`
	}
	read := func() int64 {
		t.Helper()
		got := adminGet(s, "/api/admin/analytics/rollups?from="+today+"&to="+today, admin)
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &report) != nil || len(report.Days) != 1 {
			t.Fatal(got.Code, got.Body.String())
		}
		return report.Days[0].Requests
	}
	if n := read(); n != 2 {
		t.Fatal("the day's earlier rollup while it is queued", n)
	}

	// A day known to need slices (one whose own aggregate ran out of its
	// bound): the next rebuild is queued at once, and the background
	// rebuild finishes it.
	if _, err = conn.Exec(ctx, `INSERT INTO gateway_usage_rollup_slices(day,seconds) VALUES($1::date,3600)`, today); err != nil {
		t.Fatal(err)
	}
	if got := rebuild("from=" + today + "&to=" + today); got.Code != 202 || !strings.Contains(got.Body.String(), `"days":1`) {
		t.Fatal("a rebuild of a day built in slices", got.Code, got.Body.String())
	}
	if rebuilt, slices, remaining, err := db.RebuildPendingRollups(ctx, 31); err != nil || rebuilt != 1 || slices != 24 || remaining != 0 {
		t.Fatalf("the background rebuild: %d days, %d slices, %d remaining: %v", rebuilt, slices, remaining, err)
	}
	if n := read(); n != 2 {
		t.Fatal("the day after its sliced rebuild", n)
	}
}
