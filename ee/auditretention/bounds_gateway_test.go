package auditretention

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// An audit retention change (changeAuditRetention) had a fixed 5 s bound;
// it now follows storage.database.admin_timeout (its own 5 s or the
// configured bound, the larger). With the fixture's generous 30 s admin
// bound, a policy row held 5.6 s behind a lock still takes the change: the
// fixed 5 s refused it with 503.
func TestAuditRetentionStepsFollowTheDatabaseBoundsPostgres(t *testing.T) {
	s, _, admin := gatewaytest.OwnershipFixture(t, gateway.New, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	gatewaytest.Running(s).Features["audit_retention"] = true
	read := gatewaytest.AdminRequest(s, "GET", "/api/admin/audit-retention", admin, csrf, "")
	var view struct {
		BaseFingerprint string                      `json:"base_fingerprint"`
		Version         int64                       `json:"version"`
		Effective       config.AuditRetentionPolicy `json:"effective"`
	}
	if read.Code != 200 || json.Unmarshal(read.Body.Bytes(), &view) != nil {
		t.Fatal("read", read.Code, read.Body.String())
	}
	policy := view.Effective
	// Preserve-forever (0) becomes the shortest retention the contract allows.
	policy.RetainDays = policy.MinimumDays
	body, _ := json.Marshal(map[string]any{"base_fingerprint": view.BaseFingerprint, "version": view.Version, "policy": policy, "confirm_delete_expired_audit": true})
	released := gatewaytest.HoldTables(t, 5600*time.Millisecond, "gateway_audit_retention")
	start := time.Now()
	got := gatewaytest.AdminRequest(s, "PUT", "/api/admin/audit-retention", admin, csrf, string(body))
	took := time.Since(start)
	<-released
	if got.Code != 204 {
		t.Fatal("a retention change held 5.6 s under a 30 s admin bound", got.Code, got.Body.String(), took)
	}
	if took < 5*time.Second {
		t.Fatal("the change did not wait for the lock: the test proves nothing", took)
	}
	read = gatewaytest.AdminRequest(s, "GET", "/api/admin/audit-retention", admin, csrf, "")
	if !strings.Contains(read.Body.String(), `"source":"console"`) {
		t.Fatal("the change was not stored", read.Body.String())
	}
}
