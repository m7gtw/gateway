package gateway

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Readiness ignores the database; gateway_database_up is
// the alert signal. It reads 1 while PostgreSQL answers and 0 once it does not,
// without hanging the scrape.
func TestDatabaseUpMetricFollowsPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s := fixture(t, "http://localhost:12345/v1")
	s.SetStore(db, 0)
	scrape := func() string {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	if body := scrape(); !strings.Contains(body, "\ngateway_database_up 1\n") || !strings.Contains(body, "# TYPE gateway_database_up gauge") {
		t.Fatal("database reachable but not reported up")
	}
	db.Close()
	started := time.Now()
	body := scrape()
	if !strings.Contains(body, "\ngateway_database_up 0\n") {
		t.Fatal("closed database reported up")
	}
	if time.Since(started) > 5*time.Second {
		t.Fatal("scrape hung on the database", time.Since(started))
	}
	ready := httptest.NewRecorder()
	s.Handler().ServeHTTP(ready, httptest.NewRequest("GET", "/health/ready", nil))
	if ready.Code != 200 {
		t.Fatal("readiness must not follow the database", ready.Code)
	}
}
