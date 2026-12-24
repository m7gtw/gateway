package config

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"
)

func TestDecodeEncryptionKey(t *testing.T) {
	want := make([]byte, 32)
	if _, err := rand.Read(want); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"hexadecimal":                hex.EncodeToString(want),
		"upper-case hexadecimal":     strings.ToUpper(hex.EncodeToString(want)),
		"base64 as Render generates": base64.StdEncoding.EncodeToString(want),
		"base64 without padding":     base64.RawStdEncoding.EncodeToString(want),
		"URL-safe base64":            base64.URLEncoding.EncodeToString(want),
		"URL-safe without padding":   base64.RawURLEncoding.EncodeToString(want),
	} {
		got, err := DecodeEncryptionKey(text)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	short, long := make([]byte, 31), bytes.Repeat([]byte{0xff}, 48)
	for name, text := range map[string]string{
		"empty":                              "",
		"31 bytes in hexadecimal":            hex.EncodeToString(short),
		"31 bytes in base64":                 base64.StdEncoding.EncodeToString(short),
		"33 bytes in base64":                 base64.StdEncoding.EncodeToString(make([]byte, 33)),
		"64 characters that are not hex":     strings.Repeat("zz", 32),
		"48 bytes in base64 (64 characters)": base64.StdEncoding.EncodeToString(long),
		"44 characters that are not base64":  strings.Repeat("*", 44),
		"a key with a line break":            hex.EncodeToString(want) + "\n",
		"a placeholder":                      "PASTE_FROM_platform.env",
	} {
		if key, err := DecodeEncryptionKey(text); err == nil {
			t.Errorf("%s: accepted as a %d-byte key", name, len(key))
		} else if text != "" && strings.Contains(err.Error(), text) {
			t.Errorf("%s: the error repeats the value", name)
		}
	}
}

// The shipped configuration starts with the provider encryption key in
// base64 and builds the same keyring as with its hexadecimal form, and it
// starts without the first client key's digest: that key then authenticates
// nothing and client keys come from the console.
func TestShippedConfigurationAcceptsABase64KeyAndNoClientKey(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	seal := func(text string) []byte {
		t.Helper()
		shippedEnvironment(t)
		t.Setenv("GATEWAY_PROVIDER_ENCRYPTION_KEY", text)
		c, err := loadShipped(t)
		if err != nil {
			t.Fatalf("%d-character key: %v", len(text), err)
		}
		ring, err := c.ProviderSecretRing()
		if err != nil {
			t.Fatal(err)
		}
		return ring.Derive("encryption-key-test")
	}
	if a, b := seal(hex.EncodeToString(key)), seal(base64.StdEncoding.EncodeToString(key)); !bytes.Equal(a, b) {
		t.Fatal("the base64 and hexadecimal forms of one key built different keyrings")
	}
	shippedEnvironment(t)
	t.Setenv("GATEWAY_PROVIDER_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(key[:31]))
	if _, err := loadShipped(t); err == nil || !strings.Contains(err.Error(), "hex or base64") {
		t.Fatalf("a 31-byte base64 key: %v", err)
	}

	shippedEnvironment(t)
	t.Setenv("GATEWAY_CLIENT_KEY_SHA256", "")
	c, err := loadShipped(t)
	if err != nil {
		t.Fatalf("no first client key: %v", err)
	}
	if missing := c.KeysMissingCredential(); len(missing) != 1 || missing[0] != "local-app" {
		t.Fatalf("keys without a credential: %v", missing)
	}
	// A value that is set must still be a digest, and an inline digest
	// cannot be emptied by its variable.
	t.Setenv("GATEWAY_CLIENT_KEY_SHA256", "not-a-digest")
	if _, err := loadShipped(t); err == nil || !strings.Contains(err.Error(), "requires a SHA-256 digest") {
		t.Fatalf("a malformed client key digest: %v", err)
	}
	t.Setenv("GATEWAY_CLIENT_KEY_SHA256", "")
	if len(c.Keys) == 0 || c.Keys[0].ID != "local-app" {
		t.Fatal("shipped bootstrap key fixture is missing")
	}
	c.Keys[0].SHA256 = strings.Repeat("a", 64)
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "use sha256 or sha256_env") {
		t.Fatalf("an inline digest with an empty variable: %v", err)
	}
	// No keys at all is a valid configuration too.
	c.Keys = nil
	if err := c.Validate(); err != nil {
		t.Fatalf("a configuration without keys: %v", err)
	}
}
