package config

import (
	"testing"
	"time"
)

func TestLoginLockoutPolicyDefaultsAndBounds(t *testing.T) {
	p := Admin{}.LoginLockoutPolicy()
	if p.MaxFailures != 10 || p.Window != 10*time.Minute || p.Lockout != 15*time.Minute || p.Source != "default" || !p.Enabled() {
		t.Fatalf("defaults %+v", p)
	}
	five := 5
	p = Admin{LoginLockout: &LoginLockout{MaxFailures: &five, Lockout: "1h"}}.LoginLockoutPolicy()
	if p.MaxFailures != 5 || p.Window != 10*time.Minute || p.Lockout != time.Hour || p.Source != "yaml" {
		t.Fatalf("partial %+v", p)
	}
	zero := 0
	if (Admin{LoginLockout: &LoginLockout{MaxFailures: &zero}}).LoginLockoutPolicy().Enabled() {
		t.Fatal("max_failures 0 is not off")
	}
	for _, ok := range []*LoginLockout{nil, {}, {MaxFailures: &zero}, {Window: "1m", Lockout: "24h"}} {
		if err := validateLoginLockout(ok); err != nil {
			t.Fatalf("%+v refused: %v", ok, err)
		}
	}
	two, many := 2, 1001
	for _, bad := range []*LoginLockout{{MaxFailures: &two}, {MaxFailures: &many}, {Window: "59s"}, {Lockout: "25h"}, {Window: "ten minutes"}, {Lockout: "-5m"}} {
		if validateLoginLockout(bad) == nil {
			t.Fatalf("%+v accepted", bad)
		}
	}
}
