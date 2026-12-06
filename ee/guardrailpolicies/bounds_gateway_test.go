package guardrailpolicies

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// A guardrail policy write (savePolicies) had a fixed 5 s bound; it now
// follows storage.database.admin_timeout (its own 5 s or the configured
// bound, the larger). With the fixture's generous 30 s admin bound, a
// policy table held 5.6 s behind a lock still takes the write: the fixed
// 5 s refused it with 503.
func TestGuardrailPolicyStepsFollowTheDatabaseBoundsPostgres(t *testing.T) {
	s, _, admin := gatewaytest.OwnershipFixture(t, gateway.New, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	// A control refresh rebuilds the configuration from the base: set both.
	for _, c := range []*config.Config{gatewaytest.Base(s), gatewaytest.Running(s)} {
		c.Features["guardrails"], c.Features["guardrail_management"], c.Features["guardrail_policies"] = true, true, true
	}
	list := gatewaytest.AdminRequest(s, "GET", "/api/admin/guardrail-policies", admin, csrf, "")
	var out struct{ Version int64 }
	if list.Code != 200 || json.Unmarshal(list.Body.Bytes(), &out) != nil {
		t.Fatal("list", list.Code, list.Body.String())
	}
	released := gatewaytest.HoldTables(t, 5600*time.Millisecond, "gateway_guardrail_policy_overrides")
	start := time.Now()
	got := gatewaytest.AdminRequest(s, "POST", "/api/admin/guardrail-policies/templates/injection-secrets/apply", admin, csrf, `{"version":`+strconv.FormatInt(out.Version, 10)+`,"teams":["platform"]}`)
	took := time.Since(start)
	<-released
	if got.Code != 200 {
		t.Fatal("a policy write held 5.6 s under a 30 s admin bound", got.Code, got.Body.String(), took)
	}
	if took < 5*time.Second {
		t.Fatal("the write did not wait for the lock: the test proves nothing", took)
	}
	if list = gatewaytest.AdminRequest(s, "GET", "/api/admin/guardrail-policies", admin, csrf, ""); !strings.Contains(list.Body.String(), `"id":"injection-secrets"`) {
		t.Fatal("the policy was not stored", list.Body.String())
	}
}
