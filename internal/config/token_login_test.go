package config

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func tokenLoginYAML(admin, features string) string {
	return `version: 1
features:
  ui: true
` + features + `admin:
  token_sha256_env: TOKEN_LOGIN_ADMIN_HASH
  session_key_env: TOKEN_LOGIN_SESSION_KEY
` + admin + `keys:
  - id: local
    kind: virtual
    principal: application
    team: platform
    sha256_env: TOKEN_LOGIN_KEY_HASH
    allowed_models: [model]
providers:
  - id: upstream
    protocol: openai
    base_url: https://provider.example.test/v1
    api_key_env: TOKEN_LOGIN_PROVIDER
models:
  - id: model
    targets:
      - provider: upstream
        model: upstream-model
`
}

func TestTokenLoginDefaultsAndStartupGuard(t *testing.T) {
	hash := sha256.Sum256([]byte("gw_admin_synthetic_token_login_test"))
	t.Setenv("TOKEN_LOGIN_ADMIN_HASH", hex.EncodeToString(hash[:]))
	t.Setenv("TOKEN_LOGIN_SESSION_KEY", strings.Repeat("s", 40))
	t.Setenv("TOKEN_LOGIN_KEY_HASH", strings.Repeat("ab", 32))
	t.Setenv("TOKEN_LOGIN_PROVIDER", "synthetic")
	t.Setenv(DefaultDatabaseURLEnv, "postgres://gateway@127.0.0.1:5432/gateway")

	c, err := LoadRaw([]byte(tokenLoginYAML("", "")))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Admin.TokenLoginEnabled() || c.Admin.TokenLoginSource() != "default" || strings.Join(c.ConsoleLoginMethods(), ",") != "token,personal_token" {
		t.Fatalf("default = %v %s %v", c.Admin.TokenLoginEnabled(), c.Admin.TokenLoginSource(), c.ConsoleLoginMethods())
	}
	// admin.token_bearer is an opt-in operator control: off when omitted.
	if c.Admin.TokenBearerEnabled() || c.Admin.TokenBearerSource() != "default" {
		t.Fatalf("token_bearer default = %v %s", c.Admin.TokenBearerEnabled(), c.Admin.TokenBearerSource())
	}
	c, err = LoadRaw([]byte(tokenLoginYAML("  token_login: true\n  token_bearer: true\n", "")))
	if err != nil || !c.Admin.TokenLoginEnabled() || c.Admin.TokenLoginSource() != "yaml" || !c.Admin.TokenBearerEnabled() || c.Admin.TokenBearerSource() != "yaml" {
		t.Fatalf("explicit true = %v %v", c, err)
	}
	c, err = LoadRaw([]byte(tokenLoginYAML("  token_bearer: false\n", "")))
	if err != nil || c.Admin.TokenBearerEnabled() || c.Admin.TokenBearerSource() != "yaml" {
		t.Fatalf("explicit token_bearer false = %v %v", c, err)
	}

	// Without another way in, the gateway refuses to start and names the
	// ways out; it never starts with a console nobody can open.
	_, err = LoadRaw([]byte(tokenLoginYAML("  token_login: false\n", "  console_users: false\n")))
	if err == nil {
		t.Fatal("token_login false without console users was accepted")
	}
	for _, want := range []string{"admin.token_login: false", "console_users", "oidc_login", "saml_login", "admin.token_login: true"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("startup refusal %q does not name %q", err, want)
		}
	}

	// Named users are a way in; the setting is then accepted and the shared
	// token disappears from the console methods.
	c, err = LoadRaw([]byte(tokenLoginYAML("  token_login: false\n", "  console_users: true\n")))
	if err != nil {
		t.Fatal(err)
	}
	if c.Admin.TokenLoginEnabled() || c.Admin.TokenLoginSource() != "yaml" || strings.Join(c.ConsoleLoginMethods(), ",") != "personal_token" {
		t.Fatalf("named users = %v %s %v", c.Admin.TokenLoginEnabled(), c.Admin.TokenLoginSource(), c.ConsoleLoginMethods())
	}

	// Without the console the switch has nothing to lock.
	noUI := strings.Replace(tokenLoginYAML("  token_login: false\n", ""), "  ui: true\n", "  ui: false\n", 1)
	if _, err = LoadRaw([]byte(noUI)); err != nil {
		t.Fatalf("token_login false with ui off = %v", err)
	}
}
