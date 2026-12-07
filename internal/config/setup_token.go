package config

import "fmt"

// The setup token (setup_token flag, admin.setup_token_env) is a secret the
// deploy platform generates. While the gateway has no administrator, the
// console's first-visit screen takes it once to create the first one.

const (
	// SetupTokenMinLength and SetupTokenMaxLength bound the token. A
	// platform-generated value (32 random bytes as hexadecimal or base64)
	// is 43 characters or more.
	SetupTokenMinLength = 32
	SetupTokenMaxLength = 512
	// setupTokenMinDistinct refuses a repeated character or a short
	// pattern typed to fill the length. 32 random hexadecimal characters
	// have fewer than 10 different ones about once in ten thousand.
	setupTokenMinDistinct = 10
)

// SetupTokenProblem says why a value cannot be a setup token, or "" when it
// can. The answer never contains the value.
func SetupTokenProblem(token string) string {
	if len(token) < SetupTokenMinLength {
		return fmt.Sprintf("it has %d characters, fewer than %d", len(token), SetupTokenMinLength)
	}
	if len(token) > SetupTokenMaxLength {
		return fmt.Sprintf("it has more than %d characters", SetupTokenMaxLength)
	}
	var seen [128]bool
	distinct := 0
	for i := 0; i < len(token); i++ {
		b := token[i]
		if b <= ' ' || b >= 0x7f {
			return "it has a space, a control character or a character outside printable ASCII"
		}
		if !seen[b] {
			seen[b] = true
			distinct++
		}
	}
	if distinct < setupTokenMinDistinct {
		return fmt.Sprintf("it repeats %d different characters, fewer than %d", distinct, setupTokenMinDistinct)
	}
	return ""
}

// SetupTokenConfigured reports whether the setup_token flag is on and its
// variable holds a usable token.
func (c *Config) SetupTokenConfigured() bool {
	if !c.Features["setup_token"] || !c.Features["ui"] || !c.Features["console_users"] {
		return false
	}
	token := Secret(c.Admin.SetupTokenEnv)
	return token != "" && SetupTokenProblem(token) == ""
}

// SharedAdminTokenConfigured reports whether the shared admin token's hash
// is present: an administrator credential that exists before any setup.
func (c *Config) SharedAdminTokenConfigured() bool {
	return len(Secret(c.Admin.TokenSHA256Env)) == 64
}

// NoAdministratorCredential is the startup error of a gateway whose
// console nobody could ever open: no shared admin token, no usable setup
// token and, in the database, no administrator and no completed setup.
func (c *Config) NoAdministratorCredential() error {
	return fmt.Errorf("ui has no administrator credential: set %s to a random secret of %d characters or more (used once, on the console's first visit), or %s to the SHA-256 of an admin token", c.Admin.SetupTokenEnv, SetupTokenMinLength, c.Admin.TokenSHA256Env)
}
