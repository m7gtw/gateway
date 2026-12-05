package gateway

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Root cause of the intermittent TestClientSourceMetadataPostgres
// failure: audit rows carry the database clock, and the default window
// ended at this process's clock, so a mutation committed a moment ago was
// hidden whenever the database clock ran ahead (measured 10-250µs here, more
// under load). A row stamped two seconds ahead stands in for that skew.
func TestAuditDefaultWindowIncludesRowsFromAnAheadDatabaseClockPostgres(t *testing.T) {
	s, _, admin := ownershipFixture(t, "http://localhost:12345/v1")
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["audit_explorer"] = true })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, `INSERT INTO gateway_control_audit(occurred_at,action,target_id,actor,request_id,version) VALUES(clock_timestamp()+interval '2 seconds','clock.ahead','target','tester','req-clock',1)`); err != nil {
		t.Fatal(err)
	}
	if got := adminGet(s, "/api/admin/audit?limit=100", admin); got.Code != 200 || !strings.Contains(got.Body.String(), "clock.ahead") {
		t.Fatalf("default window hid a just-committed row: %d %s", got.Code, got.Body.String())
	}
	// An explicit upper bound is still honored.
	to := url.QueryEscape(time.Now().Add(-time.Minute).UTC().Format(time.RFC3339))
	if got := adminGet(s, "/api/admin/audit?limit=100&to="+to, admin); got.Code != 200 || strings.Contains(got.Body.String(), "clock.ahead") {
		t.Fatalf("explicit to ignored: %d %s", got.Code, got.Body.String())
	}
}
