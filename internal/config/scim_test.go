package config

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestSCIMRequiresDistinctProvisioningToken(t *testing.T) {
	h := sha256.Sum256([]byte("client-secret"))
	adminHash := sha256.Sum256([]byte("admin-token"))
	scimHash := sha256.Sum256([]byte("scim-token"))
	t.Setenv("TEST_SCIM_PROVIDER_KEY", "secret")
	t.Setenv("TEST_SCIM_ADMIN_HASH", hex.EncodeToString(adminHash[:]))
	t.Setenv("TEST_SCIM_SESSION", "a-session-key-with-more-than-32-bytes")
	t.Setenv("TEST_SCIM_DATABASE_URL", "postgres://localhost/gateway")
	t.Setenv("TEST_SCIM_HASH", hex.EncodeToString(scimHash[:]))
	c := &Config{Version: 1, Features: map[string]bool{"ui": true, "console_users": true, "scim": true}, Admin: Admin{TokenSHA256Env: "TEST_SCIM_ADMIN_HASH", SessionKeyEnv: "TEST_SCIM_SESSION", SCIMSHA256Env: "TEST_SCIM_HASH"}, Storage: Storage{DatabaseURLEnv: "TEST_SCIM_DATABASE_URL"}, Keys: fixtureKeys(Key{ID: "k", Principal: "app", Kind: "virtual", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"known"}}), Providers: []Provider{{ID: "p", Protocol: "openai", BaseURL: "https://example.org/v1", APIKeyEnv: "TEST_SCIM_PROVIDER_KEY"}}, Models: []Model{{ID: "known", Targets: []Target{{Provider: "p", Model: "upstream"}}}}}
	// Provisioned users get role user, which only exists under granular RBAC.
	if c.Validate() == nil {
		t.Fatal("scim accepted without granular_rbac")
	}
	c.Features["granular_rbac"] = true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_SCIM_HASH", hex.EncodeToString(adminHash[:]))
	if c.Validate() == nil {
		t.Fatal("scim accepted the admin token as provisioning token")
	}
	t.Setenv("TEST_SCIM_HASH", "not-hex")
	if c.Validate() == nil {
		t.Fatal("invalid provisioning hash accepted")
	}
	t.Setenv("TEST_SCIM_HASH", hex.EncodeToString(scimHash[:]))
	c.Admin.SCIMSHA256Env = ""
	if err := c.Validate(); err != nil || c.FeatureOn("scim") || c.FeatureRequirements()["scim"].Detail == "" {
		t.Fatal("scim must wait for its token env", err)
	}
}

// With SCIM the IdP links subjects by externalId, so OIDC may start with an
// empty static map; without SCIM an empty map would lock everyone out.
func TestOIDCAcceptsEmptySubjectMapOnlyWithSCIM(t *testing.T) {
	c := oidcTestConfig(t)
	c.Admin.OIDC.SubjectUsers = nil
	if c.validateOIDC() == nil {
		t.Fatal("empty subject map accepted without scim")
	}
	c.Features["scim"] = true
	if err := c.validateOIDC(); err != nil {
		t.Fatal(err)
	}
}

func TestAnalyticsRollupReadsRequiresRollups(t *testing.T) {
	h := sha256.Sum256([]byte("client-secret"))
	t.Setenv("TEST_ROLLUP_PROVIDER_KEY", "secret")
	c := &Config{Version: 1, Features: map[string]bool{"analytics_rollup_reads": true}, Keys: fixtureKeys(Key{ID: "k", Principal: "app", Kind: "virtual", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"known"}}), Providers: []Provider{{ID: "p", Protocol: "openai", BaseURL: "https://example.org/v1", APIKeyEnv: "TEST_ROLLUP_PROVIDER_KEY"}}, Models: []Model{{ID: "known", Targets: []Target{{Provider: "p", Model: "upstream"}}}}}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "analytics_rollup_reads requires analytics_rollups") {
		t.Fatalf("missing dependency accepted: %v", err)
	}
}
