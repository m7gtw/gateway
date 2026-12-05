package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestResiliencyPolicyPostgresParityAndConflicts(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	one, cookie := adminFixture(t)
	one.base.Features["circuit_breaker"] = true
	one.base.Features["resilience_management"] = true
	one.base.Storage.DatabaseURLEnv = "TEST_RESILIENCY_DB"
	t.Setenv("TEST_RESILIENCY_DB", url)
	one.SetStore(db, 0)
	two := New(one.base, one.log)
	two.SetStore(db, 0)
	if err := one.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := two.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	write := func(s *Server, method, body, token, id string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1/admin/resiliency", strings.NewReader(body))
		r.Header.Set("Cookie", cookie)
		r.Header.Set("X-CSRF-Token", token)
		r.Header.Set("X-Request-Id", id)
		out := httptest.NewRecorder()
		s.Handler().ServeHTTP(out, r)
		return out
	}
	version := one.version.Load()
	payload := func(v int64, threshold int, duration string) string {
		return fmt.Sprintf(`{"version":%d,"resiliency":{"circuit_breaker":{"failure_threshold":%d,"open_duration":%q}}}`, v, threshold, duration)
	}
	if got := write(one, "PUT", payload(version, 2, "5s"), "wrong", "csrf-policy"); got.Code != 403 {
		t.Fatalf("CSRF %d", got.Code)
	}
	for _, body := range []string{payload(version, 0, "5s"), payload(version, 2, "999h"), `{"version":0,"resiliency":{}}`, payload(version, 2, "5s") + ` {}`, `{"version":0,"resiliency":{"circuit_breaker":{"failure_threshold":2,"open_duration":"5s","unknown":1}}}`} {
		if got := write(one, "PUT", body, csrf, "invalid-policy"); got.Code != 400 {
			t.Fatalf("validation %s: %d %s", body, got.Code, got.Body.String())
		}
	}
	var wg sync.WaitGroup
	statuses := make(chan int, 2)
	for i, s := range []*Server{one, two} {
		wg.Add(1)
		go func(s *Server, i int) {
			defer wg.Done()
			statuses <- write(s, "PUT", payload(version, 2, "5s"), csrf, fmt.Sprintf("policy-concurrent-%d", i)).Code
		}(s, i)
	}
	wg.Wait()
	close(statuses)
	counts := map[int]int{}
	for status := range statuses {
		counts[status]++
	}
	if counts[204] != 1 || counts[409] != 1 {
		t.Fatalf("concurrent updates %v", counts)
	}
	for _, s := range []*Server{one, two} {
		if err := s.RefreshControl(context.Background()); err != nil {
			t.Fatal(err)
		}
		threshold, duration := s.config.Load().Resiliency.CircuitBreaker.Settings()
		if threshold != 2 || duration.Seconds() != 5 || s.config.Load().ResiliencySource != "console" {
			t.Fatal("replica policy mismatch")
		}
	}
	got := adminGet(one, "/api/v1/admin/resiliency", cookie)
	var view struct {
		Source  string `json:"source"`
		Version int64  `json:"version"`
	}
	if json.Unmarshal(got.Body.Bytes(), &view) != nil || view.Source != "console" || got.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("read source")
	}
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var audits int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_control_audit WHERE action='resiliency.set' AND request_id LIKE 'policy-concurrent-%' AND actor='bootstrap_admin'`).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("audit %d %v", audits, err)
	}
	if got := write(one, "DELETE", fmt.Sprintf(`{"version":%d}`, view.Version), csrf, "policy-revert"); got.Code != 204 {
		t.Fatalf("revert %d %s", got.Code, got.Body.String())
	}
	threshold, duration := one.config.Load().Resiliency.CircuitBreaker.Settings()
	if threshold != 3 || duration.Seconds() != 30 || one.config.Load().ResiliencySource == "console" {
		t.Fatal("YAML not restored")
	}
	for _, role := range []string{"viewer", "operator", "team_admin", "team_viewer", "user", "unknown"} {
		allowed := consoleRouteAllowed(role, &http.Request{Pattern: "PUT /api/admin/resiliency"})
		if allowed != (role == "operator") {
			t.Fatalf("write role %s", role)
		}
	}
	editLiveConfig(one, func(cfg *liveConfig) { cfg.Features["resilience_management"] = false })
	if got := adminGet(one, "/api/v1/admin/resiliency", cookie); got.Code != 404 {
		t.Fatalf("flag %d", got.Code)
	}
	editLiveConfig(one, func(cfg *liveConfig) { cfg.Features["resilience_management"] = true })
	db.Close()
	if got := adminGet(one, "/api/v1/admin/resiliency", cookie); got.Code != 503 {
		t.Fatalf("database %d", got.Code)
	}
}

func TestResiliencyManagementDependency(t *testing.T) {
	c := config.Config{Features: map[string]bool{"resilience_management": true}}
	if c.Validate() == nil {
		t.Fatal("enabled management without dependencies")
	}
}
