package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

func TestSessionRotationSharedCookiePreservesCurrentTokenBindingCSRFAndExpiry(t *testing.T) {
	old, cookie := adminFixture(t)
	c := gatewaytest.RotatedSessionConfig(t, old, old.base, "2099-01-01T00:00:00Z")
	next := New(c, nil)
	defer next.CloseIdleConnections()
	if got := adminGet(next, "/api/v1/admin/session", cookie); got.Code != 200 {
		t.Fatal("old cookie not accepted during explicit overlap", got.Code)
	}
	if got := adminProviderRequest(next, "PUT", "/api/v1/admin/features/request_logs", cookie, "wrong-csrf", `{"version":0,"enabled":true}`); got.Code != 403 {
		t.Fatal("previous verification bypassed CSRF", got.Code)
	}
	if got := adminProviderRequest(next, "PUT", "/api/v1/admin/features/request_logs", cookie, "", `{}`); got.Code != 403 {
		t.Fatal("missing CSRF accepted", got.Code)
	}
	payload := "1.admin.csrf"
	expired := old.signSharedSession(payload, old.base, "admin")
	if got := adminGet(next, "/api/v1/admin/session", adminCookie+"="+expired); got.Code != 401 {
		t.Fatal("previous verification resurrected expired cookie")
	}

	p := "2000000000.admin.csrf"
	if next.signSharedSession(p, c, "admin") == old.signSharedSession(p, old.base, "admin") {
		t.Fatal("new cookie signed with previous key")
	}
	rotatedHash := sha256.Sum256([]byte("different-shared-admin-token"))
	t.Setenv(c.Admin.TokenSHA256Env, hex.EncodeToString(rotatedHash[:]))
	if got := adminGet(next, "/api/v1/admin/session", cookie); got.Code != 401 {
		t.Fatal("previous signing key resurrected rotated shared-token cookie")
	}
	retired := New(gatewaytest.RotatedSessionConfig(t, old, old.base, "2000-01-01T00:00:00Z"), nil)
	defer retired.CloseIdleConnections()
	if got := adminGet(retired, "/api/v1/admin/session", cookie); got.Code != 401 {
		t.Fatal("retired signing key accepted")
	}
}

func TestSessionRotationSignedIDsEphemeralAndColdSemanticCache(t *testing.T) {
	old, _ := adminFixture(t)
	ref := responseRef{Provider: "openai", Upstream: "resp_one", Key: "key_one"}
	conversation := conversationRef{Provider: "openai", Upstream: "conv_one", Owner: "team:one"}
	responseID, conversationID := old.wrapResponseID(ref), old.wrapConversationID(conversation)
	now := time.Now()
	claims := ephemeralClaims{Digest: strings.Repeat("a", 64), Model: "chat", Exp: now.Add(time.Minute).Unix()}
	token := old.mintEphemeral(claims)
	bucket := semanticDigestWith(old.semanticKey(), []byte("same-tenant-scope"))
	sealed := old.sealSemantic(bucket, []byte(`{"choices":[{"message":{"content":"hello"}}]}`), nil)
	c := gatewaytest.RotatedSessionConfig(t, old, old.base, "2099-01-01T00:00:00Z")
	next := New(c, nil)
	defer next.CloseIdleConnections()
	if got, ok := next.unwrapResponseID(responseID); !ok || got != ref {
		t.Fatal("previous response routing ID failed")
	}
	if got, ok := next.unwrapConversationID(conversationID); !ok || got != conversation {
		t.Fatal("previous conversation routing ID failed")
	}
	if _, ok := next.unwrapConversationID(responseID); ok {
		t.Fatal("response ID crossed conversation domain")
	}
	if _, ok := next.unwrapResponseID(conversationID); ok {
		t.Fatal("conversation ID crossed response domain")
	}
	if next.wrapResponseID(ref) == responseID || next.wrapConversationID(conversation) == conversationID {
		t.Fatal("new routing IDs use previous signer")
	}
	if got, ok := next.verifyEphemeral(token, now); !ok || got != claims {
		t.Fatal("previous ephemeral signature failed")
	}
	if _, ok := next.verifyEphemeral(token, time.Unix(claims.Exp, 0)); ok {
		t.Fatal("expired ephemeral credential resurrected")
	}
	if restrictToEphemeral(c, &config.Key{ID: "key_one", Scopes: []string{"route:chat"}, AllowedModels: []string{"chat"}}, claims) != nil {
		t.Fatal("ephemeral token enlarged route scope")
	}
	if bytes.Equal(next.semanticKey(), old.semanticKey()) || semanticDigestWith(next.semanticKey(), []byte("same-tenant-scope")) == bucket {
		t.Fatal("semantic namespace did not go cold")
	}
	if _, _, ok := next.openSemantic(bucket, sealed); ok {
		t.Fatal("semantic cache tried historical session key")
	}
	newToken := next.mintEphemeral(claims)
	if _, ok := old.verifyEphemeral(newToken, now); ok {
		t.Fatal("new ephemeral used previous signer")
	}
	retired := New(gatewaytest.RotatedSessionConfig(t, old, old.base, "2000-01-01T00:00:00Z"), nil)
	defer retired.CloseIdleConnections()
	if _, ok := retired.unwrapResponseID(responseID); ok {
		t.Fatal("retired durable response ID accepted")
	}
	if _, ok := retired.unwrapConversationID(conversationID); ok {
		t.Fatal("retired durable conversation ID accepted")
	}
	if _, ok := retired.verifyEphemeral(token, now); ok {
		t.Fatal("retired ephemeral credential accepted")
	}
}

func TestSessionRotationControlCloneRetainsBootProofWhenSecretsChange(t *testing.T) {
	old, _ := adminFixture(t)
	c := gatewaytest.RotatedSessionConfig(t, old, old.base, "2099-01-01T00:00:00Z")
	c.Storage.DatabaseURLEnv = "SESSION_ROTATION_TEST_DB"
	t.Setenv(c.Storage.DatabaseURLEnv, "postgres://test:test@localhost/test")
	beforeCurrent, beforePrevious := c.SessionVerificationKeys(time.Now())[0], c.SessionVerificationKeys(time.Now())[1]
	t.Setenv(c.Admin.SessionKeyEnv, "")
	t.Setenv(c.Admin.SessionPreviousKeyEnv, "changed-short")
	clone, err := cloneConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := clone.ValidateCandidate(); err != nil {
		t.Fatal("unrelated candidate reread session secrets", err)
	}
	after := clone.SessionVerificationKeys(time.Now())
	if len(after) != 2 || !bytes.Equal(beforeCurrent, after[0]) || !bytes.Equal(beforePrevious, after[1]) {
		t.Fatal("control clone lost frozen keyring")
	}
	if clone.SessionKeyringStatus(time.Now()).Source != "yaml" {
		t.Fatal("declared key policy lost source")
	}
}
