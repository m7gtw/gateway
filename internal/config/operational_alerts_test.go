package config

import (
	"slices"
	"testing"
	"time"
)

// Defaults, bounds and the alert_channels dependency of the
// operational alert events.
func TestOperationalAlertsDefaultsAndBounds(t *testing.T) {
	a := OperationalAlerts{}.Applied()
	if a.Interval != time.Minute || a.Cooldown != 15*time.Minute || a.ProviderErrorRatio != 0.2 || a.ProviderMinAttempts != 20 || a.ProviderSlowP95 != 30*time.Second {
		t.Fatal("defaults changed", a)
	}
	for _, ok := range []OperationalAlerts{{}, {Interval: "10s", Cooldown: "1m", ProviderSlowP95: "1s", ProviderErrorRatio: 0.01, ProviderMinAttempts: 1}, {Interval: "15m", Cooldown: "24h", ProviderSlowP95: "2m", ProviderErrorRatio: 1, ProviderMinAttempts: MaxProviderMinAttempts}} {
		if err := ok.validate(); err != nil {
			t.Fatal(ok, err)
		}
	}
	for _, bad := range []OperationalAlerts{{Interval: "9s"}, {Interval: "16m"}, {Interval: "soon"}, {Cooldown: "59s"}, {Cooldown: "25h"}, {ProviderSlowP95: "500ms"}, {ProviderSlowP95: "121s"}, {ProviderErrorRatio: 0.001}, {ProviderErrorRatio: 1.5}, {ProviderErrorRatio: -1}, {ProviderMinAttempts: -1}, {ProviderMinAttempts: MaxProviderMinAttempts + 1}} {
		if bad.validate() == nil {
			t.Fatal("accepted", bad)
		}
	}
	c := &Config{Features: map[string]bool{"operational_alerts": true}}
	if c.validateAlerting() == nil {
		t.Fatal("operational_alerts accepted without alert_channels")
	}
	c.Features["alert_channels"] = true
	if err := c.validateAlerting(); err != nil {
		t.Fatal(err)
	}
	for _, e := range OperationalAlertEvents {
		if !slices.Contains(AlertEvents, e) {
			t.Fatal("operational event is not deliverable", e)
		}
	}
	if !KnownFeature("operational_alerts") || editionDefault("operational_alerts") {
		t.Fatal("operational_alerts must be a known flag, off by default")
	}
}
