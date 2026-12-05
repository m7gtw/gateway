package config

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestLicenseFlagsPrivacyAndImmutableEmptyENV(t *testing.T) {
	if !KnownFeature("enterprise_license") || RuntimeMutableFeature("enterprise_license") || !RuntimeMutableFeature("license_management") {
		t.Fatal("license flag mutability")
	}
	c := Config{Features: map[string]bool{}, License: LicenseConfig{Key: "synthetic-private-key", KeyEnv: ""}}
	raw, _ := json.Marshal(c)
	if strings.Contains(string(raw), "synthetic-private-key") {
		t.Fatal("license leaked")
	}
	if v := c.LicenseView(time.Unix(1, 0)); v.Status != "disabled" || v.EnterpriseAvailable || v.Source != nil {
		t.Fatal(v)
	}
	t.Setenv("TEST_EMPTY_LICENSE", "")
	c.License = LicenseConfig{KeyEnv: "TEST_EMPTY_LICENSE"}
	c.Features["enterprise_license"] = true
	if e := c.ValidateLicense(); e != nil {
		t.Fatal(e)
	}
	t.Setenv("TEST_EMPTY_LICENSE", "new-invalid-key")
	if e := c.ValidateLicense(); e != nil {
		t.Fatal("reread boot environment")
	}
	if c.License.Token() != "" {
		t.Fatal("boot capture changed")
	}
	c.Features["license_management"] = true
	if c.ValidateLicense() == nil {
		t.Fatal("management prerequisites bypassed")
	}
}
func TestLicenseRejectsAmbiguousConfigAndInvalidSignedToken(t *testing.T) {
	for _, l := range []LicenseConfig{{Key: "x", KeyEnv: "ENV"}, {Key: strings.Repeat("x", 8193)}} {
		c := Config{Features: map[string]bool{}, License: l}
		if c.ValidateLicense() == nil {
			t.Fatal("invalid config accepted")
		}
	}
	c := Config{Features: map[string]bool{"enterprise_license": true}, License: LicenseConfig{Key: "invalid"}}
	if c.ValidateLicense() == nil {
		t.Fatal("invalid signature accepted")
	}
}
