package evalcomments

import (
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// Who may be mentioned on a thread (threadReaders, behind GET
// /api/admin/evals/mentionable and a new comment's mentions) is a console
// step: the console users' read had a fixed 3 s and now follows
// storage.database.admin_timeout (AdminStoreContext). With a table the read
// joins held 3.6 s, the fixture's generous admin_timeout (30 s) admits it;
// the fixed 3 s answered 503.
func TestEvalCommentsStepsFollowTheDatabaseBoundsPostgres(t *testing.T) {
	s, _, admin := gatewaytest.OwnershipFixture(t, gateway.New, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	gatewaytest.Running(s).Features["evals"] = true
	// The read of the console users joins the SCIM users: holding them
	// holds the read, and nothing the session check reads.
	released := gatewaytest.HoldTables(t, 3600*time.Millisecond, "gateway_scim_users")
	start := time.Now()
	got := gatewaytest.AdminRequest(s, "GET", "/api/admin/evals/mentionable?team_id=platform&target_type=request", admin, csrf, "")
	took := time.Since(start)
	<-released
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"data"`) {
		t.Fatal("the console users held 3.6 s under a 30 s admin_timeout", got.Code, got.Body.String(), took)
	}
	if took < 3*time.Second {
		t.Fatal("the read did not wait for the held table", took)
	}
}
