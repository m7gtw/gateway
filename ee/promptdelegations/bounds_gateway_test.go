package promptdelegations

import (
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// The prompt delegation policy's database step had a fixed 5 s bound; it
// now follows storage.database.admin_timeout (its own 5 s or the
// configured bound, the larger). With the fixture's generous 30 s admin
// bound, a policy held 5.6 s behind a lock is still read: the fixed 5 s
// refused it with 503.
func TestPromptDelegationStepsFollowTheDatabaseBoundsPostgres(t *testing.T) {
	s, _, admin := gatewaytest.OwnershipFixture(t, gateway.New, "http://127.0.0.1:1")
	released := gatewaytest.HoldTables(t, 5600*time.Millisecond, "gateway_prompt_delegation_policy")
	start := time.Now()
	got := gatewaytest.AdminRequest(s, "GET", "/api/admin/prompt-delegations", admin, "", "")
	took := time.Since(start)
	<-released
	if got.Code != 200 {
		t.Fatal("the policy held 5.6 s under a 30 s admin bound", got.Code, got.Body.String(), took)
	}
	if took < 5*time.Second {
		t.Fatal("the read did not wait for the lock: the test proves nothing", took)
	}
}
