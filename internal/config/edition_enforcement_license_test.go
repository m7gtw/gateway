package config

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/license"
)

// TestEnterpriseSuspensionFollowsTheLicence owns contract C4, on the real
// path: a build with a vendor key, a licence it signed, its expiry, and a
// source build without keys.
func TestEnterpriseSuspensionFollowsTheLicence(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"version": 1, "keys": map[string]string{"vendor": base64.RawURLEncoding.EncodeToString(pub)}})
	now := time.Now()
	token, err := license.Sign(license.Claims{Version: 1, KeyID: "vendor", LicenseID: "acme", Kind: "enterprise", NotBefore: now.Add(-time.Hour).Unix(), ExpiresAt: now.Add(time.Hour).Unix()}, priv)
	if err != nil {
		t.Fatal(err)
	}
	mk := func(withKey bool) *Config {
		c := &Config{Features: map[string]bool{"enterprise_license": withKey, "evals": true, "scim": true, "alert_rules": true}}
		if withKey {
			c.License.Key = token
		}
		return c
	}
	// A source build: the empty catalog enforces nothing.
	if off := SuspendUnlicensedEnterprise(mk(false), now); off != nil {
		t.Fatal("no vendor key, yet suspended", off)
	}
	restore := license.UseTrustForTest(raw)
	defer restore()
	c := mk(true)
	if off := SuspendUnlicensedEnterprise(c, now); off != nil || !c.Features["evals"] {
		t.Fatal("a valid licence keeps the Enterprise features", off)
	}
	if EnterpriseSuspensionDue(c, now) {
		t.Fatal("nothing is due under a valid licence")
	}
	// Two hours later the key has expired: the running copy is due, and a
	// rebuilt one loses the Enterprise features and keeps the Community ones.
	later := now.Add(2 * time.Hour)
	if !EnterpriseSuspensionDue(c, later) {
		t.Fatal("an expired key must make the suspension due")
	}
	if off := SuspendUnlicensedEnterprise(c, later); len(off) != 2 || c.Features["evals"] || c.Features["scim"] || !c.Features["alert_rules"] {
		t.Fatal("expired key", off, c.Features)
	}
	c = mk(false)
	if off := SuspendUnlicensedEnterprise(c, now); len(off) != 2 || !c.Features["alert_rules"] {
		t.Fatal("no licence", off, c.Features)
	}
}
