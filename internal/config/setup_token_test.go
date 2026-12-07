package config

import (
	"strings"
	"testing"
)

// randomLooking is 48 characters over 16 symbols, built at run time.
func randomLooking() string { return strings.Repeat("0f1e2d3c4b5a6978", 3) }

func TestSetupTokenProblem(t *testing.T) {
	for name, tc := range map[string]struct {
		token string
		want  string // a fragment of the problem; "" accepts
	}{
		"platform hexadecimal":  {randomLooking(), ""},
		"exactly the minimum":   {randomLooking()[:SetupTokenMinLength], ""},
		"base64 with symbols":   {"Zm9v+YmFy/QUJD" + randomLooking()[:30] + "=", ""},
		"one short":             {randomLooking()[:SetupTokenMinLength-1], "fewer than 32"},
		"empty":                 {"", "fewer than 32"},
		"a placeholder":         {"unset", "fewer than 32"},
		"one character":         {strings.Repeat("a", 64), "repeats 1 different"},
		"a short pattern":       {strings.Repeat("abc123", 8), "repeats 6 different"},
		"nine different":        {strings.Repeat("abcdefghi", 5), "repeats 9 different"},
		"a space":               {randomLooking()[:20] + " " + randomLooking()[:20], "a space"},
		"a line break":          {randomLooking() + "\n", "a space"},
		"outside ASCII":         {randomLooking() + "é", "a space"},
		"over the maximum":      {strings.Repeat(randomLooking(), 11), "more than 512"},
		"exactly the maximum":   {strings.Repeat(randomLooking(), 11)[:SetupTokenMaxLength], ""},
		"ten different is fine": {strings.Repeat("abcdefghij", 4), ""},
	} {
		got := SetupTokenProblem(tc.token)
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
		if len(tc.token) >= 8 && strings.Contains(got, tc.token) {
			t.Errorf("%s: the problem repeats the value", name)
		}
	}
}

// The shipped configuration starts with a setup token and no admin token
// hash, refuses a weak token with a message that names the variable and
// not the value, and says what to set when it has neither.
func TestShippedConfigurationStartsWithASetupTokenAlone(t *testing.T) {
	shippedEnvironment(t)
	t.Setenv("GATEWAY_UI_ADMIN_SHA256", "")
	t.Setenv("GATEWAY_SETUP_TOKEN", randomLooking())
	c, err := loadShipped(t)
	if err != nil {
		t.Fatalf("a setup token alone must start the gateway: %v", err)
	}
	if !c.Features["setup_token"] || c.Admin.SetupTokenEnv != "GATEWAY_SETUP_TOKEN" || !c.SetupTokenConfigured() || c.SharedAdminTokenConfigured() {
		t.Fatalf("shipped setup token settings: %+v", c.Admin)
	}

	weak := strings.Repeat("ab", 20)
	t.Setenv("GATEWAY_SETUP_TOKEN", weak)
	if _, err = loadShipped(t); err == nil || !strings.Contains(err.Error(), "setup token in GATEWAY_SETUP_TOKEN is too weak") || !strings.Contains(err.Error(), "32 characters or more") || strings.Contains(err.Error(), weak) {
		t.Fatalf("a weak setup token: %v", err)
	}
	// A weak token stops the start even when an admin token exists: it
	// would be the weakest credential the day the hash is removed.
	t.Setenv("GATEWAY_UI_ADMIN_SHA256", strings.Repeat("a", 64))
	if _, err = loadShipped(t); err == nil || !strings.Contains(err.Error(), "too weak") {
		t.Fatalf("a weak setup token beside an admin token: %v", err)
	}

	// Neither credential: the configuration loads, because a spent setup
	// token may be removed from the environment; the boot then asks the
	// database, and refuses a gateway that never had an administrator with
	// this error, which names both variables.
	t.Setenv("GATEWAY_SETUP_TOKEN", "")
	t.Setenv("GATEWAY_UI_ADMIN_SHA256", "")
	if c, err = loadShipped(t); err != nil || c.SetupTokenConfigured() || c.SharedAdminTokenConfigured() {
		t.Fatalf("neither credential: %v", err)
	}
	if err = c.NoAdministratorCredential(); !strings.Contains(err.Error(), "GATEWAY_SETUP_TOKEN") || !strings.Contains(err.Error(), "GATEWAY_UI_ADMIN_SHA256") {
		t.Fatalf("the refusal must name both variables: %v", err)
	}
	// With the flag off nothing changed: no admin token hash, no start.
	c.Features["setup_token"] = false
	if err = c.Validate(); err == nil || !strings.Contains(err.Error(), "ui admin token SHA-256 secret missing or invalid") {
		t.Fatalf("flag off without an admin token hash: %v", err)
	}
	// The hash-based path is unchanged, with or without a setup token.
	t.Setenv("GATEWAY_UI_ADMIN_SHA256", strings.Repeat("a", 64))
	if c, err = loadShipped(t); err != nil || c.SetupTokenConfigured() || !c.SharedAdminTokenConfigured() {
		t.Fatalf("admin token hash alone: %v", err)
	}
	t.Setenv("GATEWAY_UI_ADMIN_SHA256", "not-a-hash")
	t.Setenv("GATEWAY_SETUP_TOKEN", randomLooking())
	if _, err = loadShipped(t); err == nil || !strings.Contains(err.Error(), "ui admin token SHA-256 secret missing or invalid") {
		t.Fatalf("a malformed admin hash is refused whatever the setup token: %v", err)
	}
}

func TestSetupTokenFlagRequirements(t *testing.T) {
	shippedEnvironment(t)
	t.Setenv("GATEWAY_SETUP_TOKEN", randomLooking())
	c, err := loadShipped(t)
	if err != nil {
		t.Fatal(err)
	}
	if !RuntimeMutableFeature("setup_token") {
		t.Fatal("setup_token is switched from the console like any operator control")
	}
	c.Admin.SetupTokenEnv = ""
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "setup_token requires ui, console_users and admin.setup_token_env") {
		t.Fatalf("no variable name: %v", err)
	}
	c.Admin.SetupTokenEnv = "GATEWAY_SETUP_TOKEN"
	c.Features["setup_token"] = false
	if c.SetupTokenConfigured() {
		t.Fatal("the flag off leaves the token unused")
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("flag off: %v", err)
	}
	// Off, the token is not read: a weak one is not an error.
	t.Setenv("GATEWAY_SETUP_TOKEN", "weak")
	if err := c.Validate(); err != nil {
		t.Fatalf("flag off with a weak value: %v", err)
	}
}
