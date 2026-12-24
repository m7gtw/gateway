package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func TestDurableHTTPReceiptPrecedesProviderAndFailureClosesAdmissionPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	ctx := context.Background()
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count := calls.Add(1)
		if count == 1 {
			pending, err := db.DurableUsage(ctx, store.DurableUsageFilter{Filter: store.Filter{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}, State: "pending", Limit: 50})
			if err != nil || pending.Coverage.Pending != 1 {
				t.Errorf("provider called without committed receipt: %+v %v", pending, err)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[],"usage":{"prompt_tokens":4,"completion_tokens":2}}`))
	}))
	defer provider.Close()
	s, _ := adminFixture(t)
	c := s.config.Load()
	if len(c.Providers) != 1 {
		t.Fatalf("admin fixture has %d providers, want 1", len(c.Providers))
	}
	c.Providers[0].BaseURL = provider.URL
	c.Features["durable_usage"] = true
	c.Features["usage_valuation"] = true
	s.SetStore(db, 0)
	body := `{"model":"public","messages":[{"role":"user","content":"synthetic-only"}]}`
	got := call(s, "POST", "/v1/chat/completions", testToken, body)
	if got.Code != 200 || calls.Load() != 1 || len(got.Header().Get("X-Gateway-Usage-Receipt")) != 32 {
		t.Fatalf("request=%d calls=%d body=%s", got.Code, calls.Load(), got.Body.String())
	}
	r, err := db.DurableUsage(ctx, store.DurableUsageFilter{Filter: store.Filter{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}, Limit: 50})
	if err != nil || r.Coverage.Completed != 1 || r.Coverage.Pending != 0 {
		t.Fatalf("final receipt=%+v %v", r, err)
	}
	usage, err := db.Analytics(ctx, store.Filter{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)})
	if err != nil || usage.Summary.Requests != 1 || usage.Summary.InputTokens != 4 {
		t.Fatalf("duplicate/missing analytics=%+v %v", usage.Summary, err)
	}
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"unknown","messages":[{"role":"user","content":"synthetic"}]}`); got.Code != 403 {
		t.Fatalf("model validation=%d", got.Code)
	}
	c.Features["manual_price_catalog"] = false
	if refused := call(s, "POST", "/v1/chat/completions", testToken, body); refused.Code != 422 ||
		!strings.Contains(refused.Body.String(), "model_price_required") || refused.Header().Get("X-Gateway-Usage-Receipt") != "" || calls.Load() != 1 {
		t.Fatalf("unpriceable request created a receipt or reached the provider: %d %s", refused.Code, refused.Body.String())
	}
	c.Features["manual_price_catalog"] = true
	r, _ = db.DurableUsage(ctx, store.DurableUsageFilter{Filter: store.Filter{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}, Limit: 50})
	if r.Coverage.Events != 1 {
		t.Fatal("invalid ingress created dispatch receipt")
	}
	// Disabling durability skips the receipt while the database still
	// authorizes the key's ownership chain.
	c.Features["durable_usage"] = false
	c.Features["usage_valuation"] = false
	if got := call(s, "POST", "/v1/chat/completions", testToken, body); got.Code != 200 ||
		got.Header().Get("X-Gateway-Usage-Receipt") != "" || calls.Load() != 2 {
		t.Fatalf("disabled durability with working database: status=%d calls=%d", got.Code, calls.Load())
	}
	db.Close()
	for _, enabled := range []bool{true, false} {
		c.Features["durable_usage"] = enabled
		if got := call(s, "POST", "/v1/chat/completions", testToken, body); got.Code != 503 || calls.Load() != 2 {
			t.Fatalf("durable_usage=%t with closed database: status=%d calls=%d", enabled, got.Code, calls.Load())
		}
	}
}

func TestDurableFinalizationDatabaseFailurePreservesPendingReceiptPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		db.Close()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer provider.Close()
	s := fixture(t, provider.URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["durable_usage"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["usage_analytics"] = true })
	s.SetStore(db, 0)
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"synthetic"}]}`)
	if got.Code != 200 || calls.Load() != 1 {
		t.Fatalf("final persistence altered delivered result=%d", got.Code)
	}
	if held := s.durableLeases.held(); len(held) != 0 {
		t.Fatalf("failed finalization retained renewal: %v", held)
	}
	reopened, err := openTestStore(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	r, err := reopened.DurableUsage(ctx, store.DurableUsageFilter{Filter: store.Filter{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}, Limit: 50})
	if err != nil || r.Coverage.Pending != 1 {
		t.Fatalf("receipt lost after finalization failure: %+v %v", r, err)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `UPDATE gateway_durable_usage SET lease_until=clock_timestamp()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if n, err := reopened.ReconcileDurableUsage(ctx, 500); err != nil || n != 1 || calls.Load() != 1 {
		t.Fatalf("recovery sent provider again: n=%d calls=%d err=%v", n, calls.Load(), err)
	}
}

func TestDurableAdminScopeFiltersAndNoPayloadPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.SetStore(db, 0)
	c := s.config.Load()
	for _, f := range []string{"durable_usage", "console_users", "team_scoped_console"} {
		c.Features[f] = true
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	before := time.Now()
	var databaseNow time.Time
	if err = conn.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&databaseNow); err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	t.Logf("PostgreSQL minus host clock midpoint: %s (query round trip %s)", databaseNow.Sub(before.Add(after.Sub(before)/2)), after.Sub(before))
	// Receipt timestamps use the database clock, while the HTTP default window
	// ends at the host clock. Seed these isolation fixtures well inside that
	// window, so even a small clock offset cannot exclude just-created rows.
	acceptedAt := time.Now().UTC().Add(-time.Hour)
	if err := db.EnsureDeclaredTeams(ctx, c.Keys); err != nil {
		t.Fatal(err)
	}
	for _, team := range []string{"platform", "foreign"} {
		e := valuationEvent(team)
		e.RequestID = "metadata-only"
		if team == "foreign" {
			e.Model = "private-model"
		}
		id := corekit.RandomHex(16)
		if err := db.BeginDurableUsage(ctx, id, e, nil); err != nil {
			t.Fatal(err)
		}
		if err := db.FinalizeDurableUsage(ctx, id, e, nil, false); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, `UPDATE gateway_durable_usage SET accepted_at=$2::timestamptz,lease_until=$2::timestamptz+interval '5 minutes' WHERE internal_event_id=$1`, id, acceptedAt); err != nil {
			t.Fatal(err)
		}
	}
	digest := sha256.Sum256([]byte("durable-scoped-reader"))
	user, err := db.CreateConsoleUser(ctx, "Durable reader", "team_viewer", []string{"platform"}, digest[:], "test", "durable-reader")
	if err != nil {
		t.Fatal(err)
	}
	scoped := adminCookie + "=" + s.signSession(fmt.Sprintf("%d.%s.csrf-durable", time.Now().Add(time.Hour).Unix(), user.ID), c)
	got := adminGet(s, "/api/v1/admin/durable-usage?provider=test&key_id=key&operation=chat&state=completed", scoped)
	var report store.DurableUsageReport
	if err := json.Unmarshal(got.Body.Bytes(), &report); err != nil || got.Code != 200 || report.Coverage.Completed != 1 || strings.Contains(got.Body.String(), "private-model") || strings.Contains(got.Body.String(), "fingerprint") {
		t.Fatalf("scoped=%d %+v %v", got.Code, report, err)
	}
	if got.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("ledger metadata cacheable")
	}
	if got := adminGet(s, "/api/v1/admin/durable-usage?team=foreign", scoped); got.Code != 403 {
		t.Fatalf("foreign team=%d", got.Code)
	}
	for _, q := range []string{"state=invalid", "offset=10001", "state=pending&state=completed", "provider=a&provider=b", "offset=0&offset=1"} {
		if got := adminGet(s, "/api/v1/admin/durable-usage?"+q, cookie); got.Code != 400 {
			t.Fatalf("invalid %s=%d", q, got.Code)
		}
	}
	c.Features["durable_usage"] = false
	if got := adminGet(s, "/api/v1/admin/durable-usage", cookie); got.Code != 404 {
		t.Fatalf("disabled ledger=%d", got.Code)
	}
}
