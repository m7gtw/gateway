package scim

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// The SCIM group list's database step (scimListGroups) had a fixed 3 s
// bound; it now follows storage.database.admin_timeout (its own 3 s or the
// configured bound, the larger). With the fixture's generous 30 s admin
// bound, groups held 3.6 s behind a lock are still listed: the fixed 3 s
// refused the identity provider with 503.
func TestSCIMStepsFollowTheDatabaseBoundsPostgres(t *testing.T) {
	s, _, _ := gatewaytest.OwnershipFixture(t, gateway.New, "http://127.0.0.1:1")
	const token = "scim_bounds_token_with_enough_entropy"
	hash := sha256.Sum256([]byte(token))
	t.Setenv("TEST_SCIM_HASH", hex.EncodeToString(hash[:]))
	c := gatewaytest.Running(s)
	c.Admin.SCIMSHA256Env = "TEST_SCIM_HASH"
	c.Features["scim"], c.Features["scim_groups"] = true, true
	if created := gatewaytest.SCIMRequest(s, "POST", "/scim/v2/Groups", token, `{"displayName":"Platform","externalId":"idp-platform"}`); created.Code != 201 {
		t.Fatal("group", created.Code, created.Body.String())
	}
	released := gatewaytest.HoldTables(t, 3600*time.Millisecond, "gateway_scim_groups")
	start := time.Now()
	got := gatewaytest.SCIMRequest(s, "GET", "/scim/v2/Groups", token, "")
	took := time.Since(start)
	<-released
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"Platform"`) {
		t.Fatal("groups held 3.6 s under a 30 s admin bound", got.Code, got.Body.String(), took)
	}
	if took < 3*time.Second {
		t.Fatal("the read did not wait for the lock: the test proves nothing", took)
	}
}
