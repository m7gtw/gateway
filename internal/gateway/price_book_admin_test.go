package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

func TestPriceBookManagementPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, cookie := adminFixture(t)
	s.base.Features["manual_price_catalog"] = true
	s.base.Features["price_book_management"] = true
	s.base.Storage.DatabaseURLEnv = "PRICE_BOOK_TEST_DATABASE_URL"
	t.Setenv("PRICE_BOOK_TEST_DATABASE_URL", databaseURL)
	original := config.ManualPrice{ProviderID: "provider-test", ModelID: "org/model", InputPerMillion: "0.15", OutputPerMillion: "0.6", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}
	s.base.PriceBook = []config.ManualPrice{original}
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	write := func(server *Server, method string, version int64, prices []config.ManualPrice, csrfValue string) *httptest.ResponseRecorder {
		input := map[string]any{"version": version}
		if method == "PUT" {
			input["prices"] = prices
		}
		body, _ := json.Marshal(input)
		return adminProviderRequest(server, method, "/api/v1/admin/price-book", cookie, csrfValue, string(body))
	}
	read := adminGet(s, "/api/v1/admin/price-book", cookie)
	if read.Code != 200 || !strings.Contains(read.Body.String(), `"source":"yaml"`) {
		t.Fatalf("base %d %s", read.Code, read.Body.String())
	}
	if got := write(s, "PUT", 0, []config.ManualPrice{original}, "wrong"); got.Code != 403 {
		t.Fatalf("CSRF %d", got.Code)
	}
	invalid := original
	invalid.InputPerMillion = "-1"
	if got := write(s, "PUT", 0, []config.ManualPrice{invalid}, csrf); got.Code != 422 {
		t.Fatalf("invalid %d %s", got.Code, got.Body.String())
	}
	if got := write(s, "PUT", 0, []config.ManualPrice{original, original}, csrf); got.Code != 422 {
		t.Fatalf("duplicate %d", got.Code)
	}
	changed := original
	changed.InputPerMillion = "0.25"
	created := write(s, "PUT", 0, []config.ManualPrice{changed}, csrf)
	if created.Code != 200 {
		t.Fatalf("replace %d %s", created.Code, created.Body.String())
	}
	if got := write(s, "PUT", 0, []config.ManualPrice{original}, csrf); got.Code != 409 {
		t.Fatalf("conflict %d", got.Code)
	}
	replica := New(s.base, s.log)
	replica.SetStore(db, 0)
	if err := replica.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	if got := replica.config.Load().PriceBook[0].InputPerMillion; got != "0.25" {
		t.Fatalf("replica rate %s", got)
	}
	revision := adminGet(s, "/api/v1/admin/price-book/history/1", cookie)
	if revision.Code != 200 || !strings.Contains(revision.Body.String(), `"input_per_million":"0.25"`) {
		t.Fatalf("revision %d %s", revision.Code, revision.Body.String())
	}
	// The global control version admits exactly one replacement across instances.
	start := s.version.Load()
	results := make(chan int, 2)
	var wg sync.WaitGroup
	for _, server := range []*Server{s, replica} {
		wg.Add(1)
		go func(server *Server) {
			defer wg.Done()
			results <- write(server, "PUT", start, []config.ManualPrice{original}, csrf).Code
		}(server)
	}
	wg.Wait()
	close(results)
	counts := map[int]int{}
	for code := range results {
		counts[code]++
	}
	if counts[200] != 1 || counts[409] != 1 {
		t.Fatalf("concurrent %v", counts)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	revert := write(s, "DELETE", s.version.Load(), nil, csrf)
	if revert.Code != 200 {
		t.Fatalf("revert %d %s", revert.Code, revert.Body.String())
	}
	if s.config.Load().PriceBookSource != "" || s.config.Load().PriceBook[0].InputPerMillion != "0.15" {
		t.Fatal("revert failed")
	}
	// A previously committed revision remains available after replacement/revert.
	revision = adminGet(s, "/api/v1/admin/price-book/history/1", cookie)
	if !strings.Contains(revision.Body.String(), `"input_per_million":"0.25"`) {
		t.Fatal("history rewritten")
	}
	history := adminGet(s, "/api/v1/admin/price-book/history?limit=1", cookie)
	if history.Code != 200 || !strings.Contains(history.Body.String(), `"has_more":true`) {
		t.Fatalf("pagination %d %s", history.Code, history.Body.String())
	}
	for _, query := range []string{"limit=0", "limit=101", "before_version=-1", "before_version=bad"} {
		if got := adminGet(s, "/api/v1/admin/price-book/history?"+query, cookie); got.Code != 400 {
			t.Fatalf("query %s %d", query, got.Code)
		}
	}
	if got := adminGet(s, "/api/v1/admin/price-book/history/999999", cookie); got.Code != 404 {
		t.Fatalf("missing revision %d", got.Code)
	}
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var requestID string
	if err := conn.QueryRow(ctx, `SELECT request_id FROM gateway_control_audit WHERE action='price_book.replace' AND version=1`).Scan(&requestID); err != nil || requestID != created.Header().Get("X-Request-Id") {
		t.Fatalf("audit %s %v", requestID, err)
	}
	// Empty is explicit and differs from reverting to a non-empty YAML book.
	empty := write(s, "PUT", s.version.Load(), []config.ManualPrice{}, csrf)
	if empty.Code != 200 || len(s.config.Load().PriceBook) != 0 || s.config.Load().PriceBookSource != "console" {
		t.Fatalf("empty override %d", empty.Code)
	}
}

func TestPriceBookAuthorizationAndFlags(t *testing.T) {
	s, cookie := adminFixture(t)
	// The route is registered and operationally denied before storage is consulted.
	if got := adminGet(s, "/api/v1/admin/price-book", cookie); got.Code != 404 {
		t.Fatalf("flag %d", got.Code)
	}
	for _, role := range []string{"operator", "user", "team_admin", "team_viewer", "unknown"} {
		for _, path := range []string{"GET /api/admin/price-book", "PUT /api/admin/price-book", "GET /api/admin/price-book/history"} {
			if consoleRouteAllowed(role, &http.Request{Pattern: path}) {
				t.Fatalf("%s authorized %s", role, path)
			}
		}
	}
	if !consoleRouteAllowed("viewer", &http.Request{Pattern: "GET /api/admin/price-book"}) || consoleRouteAllowed("viewer", &http.Request{Pattern: "PUT /api/admin/price-book"}) {
		t.Fatal("viewer permissions")
	}
	s.base.Features["price_book_management"] = true
	if got := adminGet(s, "/api/v1/admin/price-book", cookie); got.Code != 503 {
		t.Fatalf("storage %d", got.Code)
	}
}

func TestPriceBookPersistenceFailsClosed(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.base.Features["manual_price_catalog"] = true
	s.base.Features["price_book_management"] = true
	s.base.Storage.DatabaseURLEnv = "PRICE_BOOK_FAIL_DATABASE"
	t.Setenv("PRICE_BOOK_FAIL_DATABASE", url)
	s.SetStore(db, 0)
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	db.Close()
	body := fmt.Sprintf(`{"version":%d,"prices":[]}`, s.version.Load())
	got := adminProviderRequest(s, "PUT", "/api/v1/admin/price-book", cookie, strings.Split(cookie, ".")[1], body)
	if got.Code != 503 {
		t.Fatalf("closed DB %d", got.Code)
	}
}
