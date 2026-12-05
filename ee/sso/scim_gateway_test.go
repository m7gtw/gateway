package sso

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// Found against a real IdP: every federated session check used to require the
// static subject map, so SCIM-linked users lost the session right after login.
func TestSCIMLinkedUserKeepsFederatedSessionPostgres(t *testing.T) {
	s, _, _ := ownershipFixture(t, "http://127.0.0.1:1")
	const token = "scim_session_token_with_enough_entropy"
	hash := sha256.Sum256([]byte(token))
	t.Setenv("TEST_SCIM_HASH", hex.EncodeToString(hash[:]))
	c := gatewaytest.Running(s)
	c.Admin.SCIMSHA256Env = "TEST_SCIM_HASH"
	c.Admin.OIDC = &config.OIDC{SubjectUsers: map[string]string{"static-sub": "usr_00000000000000000000000000000000"}}
	c.Features["scim"], c.Features["granular_rbac"] = true, true
	created := gatewaytest.SCIMRequest(s, "POST", "/scim/v2/Users", token, `{"userName":"lia","externalId":"idp-sub-lia"}`)
	var user struct{ ID string }
	json.Unmarshal(created.Body.Bytes(), &user)
	ctx := context.Background()
	if got := moduleOf(s).oidcSubjectUser(ctx, c, "idp-sub-lia"); got != user.ID {
		t.Fatalf("SCIM subject not resolved: %q", got)
	}
	if got := moduleOf(s).oidcSubjectUser(ctx, c, "static-sub"); got != "usr_00000000000000000000000000000000" {
		t.Fatalf("static fallback lost: %q", got)
	}
	if !moduleOf(s).oidcFederatedUser(ctx, c, user.ID) || !moduleOf(s).oidcFederatedUser(ctx, c, "usr_00000000000000000000000000000000") {
		t.Fatal("linked and mapped users must both hold federated sessions")
	}
	if moduleOf(s).oidcFederatedUser(ctx, c, "usr_ffffffffffffffffffffffffffffffff") {
		t.Fatal("unlinked user accepted")
	}
	c.Features["scim"] = false
	if moduleOf(s).oidcFederatedUser(ctx, c, user.ID) || moduleOf(s).oidcSubjectUser(ctx, c, "idp-sub-lia") != "" {
		t.Fatal("SCIM links must not apply with the flag off")
	}
}
