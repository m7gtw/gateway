package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

// A YAML key whose digest comes from sha256_env follows the current
// value (environment, <NAME>_FILE or secret manager), so rotating it there
// takes effect without a restart; a value that disappears matches nothing.
func TestYAMLKeyDigestFollowsItsSecret(t *testing.T) {
	digest := func(token string) string {
		sum := sha256.Sum256([]byte(token))
		return hex.EncodeToString(sum[:])
	}
	oldToken, newToken := "gw_rotation_old_token_with_entropy_1234", "gw_rotation_new_token_with_entropy_5678"
	t.Setenv("ROTATION_CLIENT_HASH", digest(oldToken))
	s := fixture(t, "http://localhost:12345/v1")
	k := &s.config.Load().Keys[0]
	k.SHA256, k.SHA256Env = digest(oldToken), "ROTATION_CLIENT_HASH"
	if got := call(s, "GET", "/v1/models", oldToken, ""); got.Code != 200 {
		t.Fatal("current secret refused", got.Code)
	}
	t.Setenv("ROTATION_CLIENT_HASH", digest(newToken))
	s.forgetUnknownKeys()
	if got := call(s, "GET", "/v1/models", newToken, ""); got.Code != 200 {
		t.Fatal("rotated secret refused", got.Code)
	}
	if got := call(s, "GET", "/v1/models", oldToken, ""); got.Code != 401 {
		t.Fatal("old secret still accepted after rotation", got.Code)
	}
	t.Setenv("ROTATION_CLIENT_HASH", "")
	if got := call(s, "GET", "/v1/models", newToken, ""); got.Code != 401 {
		t.Fatal("a removed secret still authenticates", got.Code)
	}
}
