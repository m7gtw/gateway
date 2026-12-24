package config

import (
	"errors"
	"github.com/m7gtw/gateway/internal/license"
	"time"
)

// LicenseConfig is private boot/control state. The signed token never enters exports.
type LicenseConfig struct {
	Key      string `yaml:"key" json:"-"`
	KeyEnv   string `yaml:"key_env" json:"-"`
	Source   string `yaml:"-" json:"-"`
	resolved string
	captured bool
	Trial    license.TrialState `yaml:"-" json:"-"`
}

func (l LicenseConfig) Token() string {
	if l.captured {
		return l.resolved
	}
	if l.Key != "" {
		return l.Key
	}
	if l.KeyEnv != "" {
		return Secret(l.KeyEnv)
	}
	return ""
}
func (c *Config) ValidateLicense() error {
	if _, err := CompiledEnterpriseCatalog(); err != nil {
		return err
	}
	if len(c.License.Key) > 8192 || len(c.License.KeyEnv) > 128 || (c.License.Key != "" && c.License.KeyEnv != "") {
		return errors.New("license requires one bounded key or key_env")
	}
	if c.Features["enterprise_trial"] && !c.Features["enterprise_license"] {
		return errors.New("enterprise_trial requires enterprise_license")
	}
	if c.Features["license_management"] {
		if !c.Features["enterprise_license"] || !c.Features["ui"] {
			return errors.New("license_management requires enterprise_license and ui")
		}
		if !c.providerEncryptionKeyValid() {
			return errors.New("license_management requires a 32-byte control encryption key in hex or base64")
		}
	}
	if c.Features["enterprise_license"] && !c.License.captured {
		c.License.resolved = c.License.Token()
		c.License.captured = true
	}
	if c.Features["enterprise_license"] && c.License.Token() != "" {
		claims, e := license.Verify(c.License.Token())
		if e != nil {
			return license.ErrInvalid
		}
		if claims.Kind == "trial" && !c.Features["enterprise_trial"] {
			return errors.New("trial activation requires enterprise_trial")
		}
	}
	return nil
}
func (c *Config) LicenseView(now time.Time) license.View {
	if !c.Features["enterprise_license"] {
		return license.Inspect("", "", false, now)
	}
	return license.InspectTrial(c.License.Token(), c.License.Source, true, now, c.License.Trial)
}
