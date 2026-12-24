package config

import (
	"sort"
	"time"

	"github.com/m7gtw/gateway/internal/license"
)

// Enterprise features need an available licence. In a build whose vendor
// trust catalog holds a key, an Enterprise flag requested while no licence or
// trial is available is inactive in the running configuration only: it
// reports "Needs an Enterprise licence", and the YAML and the stored
// overrides keep the operator's choice, so the flag comes back when a key is
// activated. A source build, with the empty trust catalog, enforces nothing:
// no key could ever be verified there.
func SuspendUnlicensedEnterprise(c *Config, now time.Time) []string {
	return suspendEnterprise(c, license.TrustConfigured(), func() bool { return c.LicenseView(now).EnterpriseAvailable })
}

// EnterpriseSuspensionDue says the running configuration still has an
// Enterprise flag on although no licence is available any more: a key or
// trial expired after it was published.
func EnterpriseSuspensionDue(c *Config, now time.Time) bool {
	if c == nil || !license.TrustConfigured() || c.LicenseView(now).EnterpriseAvailable {
		return false
	}
	for id, on := range c.Features {
		if on && FeatureEdition(id) == "enterprise" {
			return true
		}
	}
	return false
}

func suspendEnterprise(c *Config, enforce bool, available func() bool) []string {
	if c == nil || !enforce || available() {
		return nil
	}
	var out []string
	for id := range c.Features {
		if c.FeatureRequested(id) && FeatureEdition(id) == "enterprise" {
			c.Features[id] = true
			c.deferFeatures(true, "Needs an Enterprise licence", "operate/licensing/", id)
			out = append(out, id)
		}
	}
	if len(out) > 0 {
		c.deferUnavailableDependencies()
	}
	sort.Strings(out)
	return out
}
