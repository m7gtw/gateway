package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testwait"
)

// Only a 503 the gateway answered for its own overload, for a request with
// no charge, skips the synchronous usage write.
func TestShedUsageOnlyForUnchargedOverloadRefusals(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		u      *usageState
		want   bool
	}{
		{"an overload refusal", 503, &usageState{shed: true}, true},
		{"an overload refusal that carries a charge", 503, &usageState{shed: true, chargeReservation: "r1"}, false},
		{"any other 503 (a provider's, storage of an admin call)", 503, &usageState{}, false},
		{"a refusal marked on a request that ended otherwise", 429, &usageState{shed: true}, false},
		{"a success", 200, &usageState{}, false},
	} {
		if got := shedUsage(c.status, c.u); got != c.want {
			t.Errorf("%s: shedUsage = %t, want %t", c.name, got, c.want)
		}
	}
}

// Regression for the collapse the open-model load test found: every request
// refused for overload wrote its usage record in the handler, so shedding
// load queued one more write on the database that was already the limit.
// Here the usage table is locked, as a saturated database looks to one
// write: a refused request must still be answered and finished at once, and
// its record must reach the table once the database answers again.
func TestOverloadRefusalDoesNotWaitForTheDatabasePostgres(t *testing.T) {
	release := make(chan struct{})
	arrived := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(arrived)
		if !testwait.Hold(t, r, release, "the held upstream call") {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	// Released on every way out, before the upstream closes: a failure
	// below must fail the test, not hang it on the held request.
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	defer free()
	db, url := isolatedPostgresStore(t)
	s := fixture(t, upstream.URL)
	s.SetStore(db, 0)
	c := s.config.Load()
	t.Setenv("TEST_SHED_DATABASE_URL", url)
	c.Storage.DatabaseURLEnv = "TEST_SHED_DATABASE_URL"
	c.Features["usage_analytics"] = true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	// The realtime alert rules must still see the refusal as it happens.
	rule := config.AlertRule{ID: "every", Name: "every", Scope: config.AlertScopeGlobal, Mode: config.AlertModeRealtime, Signal: config.AlertSignalRequests}
	s.alertRules.realtime.Store(&alertRuleSet{requests: []*compiledAlertRule{compileAlertRule(rule.Applied(), nil, time.Time{})}})
	s.inference = newInferenceGate(1, 64<<20, 0)
	body := `{"model":"public","messages":[{"role":"user","content":"x"}]}`
	held := make(chan int, 1)
	go func() { held <- call(s, "POST", "/v1/chat/completions", testToken, body).Code }()
	<-arrived

	ctx := context.Background()
	lock, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close(ctx)
	tx, err := lock.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE gateway_usage_events IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	// The usage write's bound in this fixture is 30 s: a handler that
	// wrote the refused request's record would return only then.
	started := time.Now()
	got := call(s, "POST", "/v1/chat/completions", testToken, body)
	if got.Code != 503 || !strings.Contains(got.Body.String(), "overloaded") {
		t.Fatalf("refusal = %d %s", got.Code, got.Body.String())
	}
	if waited := time.Since(started); waited > 5*time.Second {
		t.Fatalf("the refused request waited %s for the database", waited)
	}
	if metrics := call(s, "GET", "/metrics", "", "").Body.String(); !strings.Contains(metrics, "gateway_usage_write_failures_total 0") {
		t.Fatal("a deferred record was counted as a failed write")
	}
	// The held request has not ended: the one match is the refusal's.
	if n := len(s.alertRules.matches); n != 1 {
		t.Fatalf("the alert rules saw the refusal %d times, want once", n)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	free()
	if code := <-held; code != 200 {
		t.Fatalf("the request holding the slot = %d", code)
	}
	// Deferred, not lost: the refusal is recorded once the table answers.
	counts := func() (refused, served int) {
		if err := lock.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status=503 AND error_code='overloaded'), count(*) FILTER (WHERE status=200) FROM gateway_usage_events`).Scan(&refused, &served); err != nil {
			t.Fatal(err)
		}
		return refused, served
	}
	waitUntil(t, "the refused and the served request's usage records", time.Minute, func() bool {
		refused, served := counts()
		return refused == 1 && served == 1
	})
	// One match per request, however many times the deferred writer tried.
	if n := len(s.alertRules.matches); n != 2 {
		t.Fatalf("alert matches for two requests: %d", n)
	}
}
