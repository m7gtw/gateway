package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testwait"
)

func TestPanicStopsTheDataPlaneAndPropagatesPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	release := make(chan struct{})
	started := make(chan struct{}, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		holdLimit := testwait.NewDeadline(t, r, "release")
		defer holdLimit.Stop()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		case <-holdLimit.C:
		}
		w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	db, databaseURL := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.base.Providers[0].BaseURL = upstream.URL + "/v1"
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Providers[0].BaseURL = upstream.URL + "/v1" })
	t.Setenv("PANIC_DATABASE_URL", databaseURL)
	s.base.Storage.DatabaseURLEnv = "PANIC_DATABASE_URL"
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Providers[0].BaseURL = upstream.URL + "/v1" })
	csrf := strings.Split(cookie, ".")[1]
	chat := `{"model":"public","messages":[{"role":"user","content":"hi"}]}`
	// A request in flight when the switch is thrown is cut.
	inflight := make(chan int, 1)
	go func() { inflight <- call(s, "POST", "/v1/chat/completions", testToken, chat).Code }()
	<-started
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/panic", cookie, csrf, `{}`); got.Code != 400 {
		t.Fatal("engaged without a reason", got.Code)
	}
	got := adminProviderRequest(s, "POST", "/api/v1/admin/panic", cookie, csrf, `{"reason":"provider leaking data"}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"propagated":true`) {
		t.Fatal("engage", got.Code, got.Body.String())
	}
	select {
	case code := <-inflight:
		if code == 200 {
			t.Fatal("in-flight request completed after panic")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight request was not cut")
	}
	for _, path := range []string{"/v1/chat/completions", "/v1/models", "/a2a/x", "/ag-ui/x", "/v1beta/models/m:generateContent"} {
		method := "POST"
		if path == "/v1/models" {
			method = "GET"
		}
		if got := call(s, method, path, testToken, chat); got.Code != 503 || !strings.Contains(got.Body.String(), "gateway_panic") {
			t.Errorf("%s served during panic: %d", path, got.Code)
		}
	}
	// The console and health stay up so the switch can be released.
	if got := adminGet(s, "/api/v1/admin/panic", cookie); got.Code != 200 || !strings.Contains(got.Body.String(), `"engaged":true`) || !strings.Contains(got.Body.String(), "provider leaking data") {
		t.Fatal("state", got.Code, got.Body.String())
	}
	if got := call(s, "GET", "/health/live", "", ""); got.Code != 200 {
		t.Fatal("health", got.Code)
	}
	// Another replica on the same database stops on its next sync.
	replica := New(s.base, s.log)
	replica.SetStore(db, 0)
	if err := replica.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	if !replica.Panicked() || call(replica, "POST", "/v1/chat/completions", testToken, chat).Code != 503 {
		t.Fatal("replica did not stop")
	}
	// Workers wait while engaged and resume on release.
	resumed := make(chan bool, 1)
	go func() { resumed <- s.waitWhilePanicked(ctx) }()
	if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/panic", cookie, csrf, `{}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"engaged":false`) {
		t.Fatal("release", got.Code, got.Body.String())
	}
	if !<-resumed {
		t.Fatal("worker did not resume")
	}
	close(release)
	if got := call(s, "POST", "/v1/chat/completions", testToken, chat); got.Code != 200 {
		t.Fatal("after release", got.Code, got.Body.String())
	}
	if err := replica.RefreshControl(ctx); err != nil || replica.Panicked() {
		t.Fatal("replica did not release", err)
	}
}

// The emergency stop reaches the database while console steps hold every
// connection of the console's share: its write and the refresh after it
// take the admission class. Here the pool is the 5 connections a
// Kubernetes replica is advised to use (console share derived: 2), and two
// console steps (an export, a dashboard) hold both behind a table lock.
// Before, the stop's write waited acquire_timeout for a console slot, the
// answer said propagated: false and no other replica heard the stop.
func TestEmergencyStopPropagatesWithTheConsoleShareFullPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, databaseURL := isolatedPostgresStore(t)
	db, err := store.OpenConfigured(ctx, databaseURL, config.Storage{Database: config.DatabaseConfig{MaxConns: 5, StartupTimeout: "30s"}})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, cookie := adminFixture(t)
	t.Setenv("PANIC_DATABASE_URL", databaseURL)
	s.base.Storage.DatabaseURLEnv = "PANIC_DATABASE_URL"
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	s.databaseBounds.admin.Store(int64(20 * time.Second))
	locker, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close(context.Background())
	tx, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, `LOCK TABLE gateway_usage_events IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	held := make(chan error, 2)
	for range 2 {
		step, release := s.adminStoreContext(context.Background(), 20*time.Second)
		defer release()
		go func() {
			_, err := db.CountEndUserData(step, "alpha", "alice@example.test")
			held <- err
		}()
	}
	waitFor(t, "two console steps to hold their connections behind the lock", func() bool {
		var waiting int
		if err := locker.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE relation='gateway_usage_events'::regclass AND NOT granted`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting == 2
	})
	full, stop := s.adminStoreContext(context.Background(), 0)
	full, stopFull := context.WithTimeout(full, 300*time.Millisecond)
	if err := db.Ping(full); err == nil {
		t.Fatal("the console share is not full")
	}
	stopFull()
	stop()
	csrf := strings.Split(cookie, ".")[1]
	got := adminProviderRequest(s, "POST", "/api/v1/admin/panic", cookie, csrf, `{"reason":"provider leaking data"}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"propagated":true`) {
		t.Fatal("engage with the console share full", got.Code, got.Body.String())
	}
	head, cancelHead := context.WithTimeout(ctx, 5*time.Second)
	defer cancelHead()
	if _, state, err := db.ControlHead(store.WithStepClass(head, store.StepAdmission)); err != nil || !state.Engaged {
		t.Fatal("the stop is not recorded for the other replicas", state, err)
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-held; err != nil {
			t.Fatal("a console step", err)
		}
	}
}
