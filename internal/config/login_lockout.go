package config

import (
	"fmt"
	"time"
)

// LoginLockout is admin.login_lockout: after max_failures failed
// console token sign-ins from one client address within window, that
// address cannot sign in with a token for lockout, even with the right one.
// Read at startup like every admin.* field. max_failures: 0 turns it off.
type LoginLockout struct {
	MaxFailures *int   `yaml:"max_failures,omitempty"`
	Window      string `yaml:"window,omitempty"`
	Lockout     string `yaml:"lockout,omitempty"`
}

// Defaults and bounds of admin.login_lockout. Ten failures in ten minutes
// is far above a person mistyping a pasted token and far below an online
// guess. The window starts at the first failure, so a guesser that stays
// under the limit gets at most nine attempts per ten minutes (about 1,300 a
// day per address and replica), and one that reaches it waits fifteen
// minutes; a locked-out person waits a short break.
const (
	DefaultLoginLockoutMaxFailures = 10
	DefaultLoginLockoutWindow      = 10 * time.Minute
	DefaultLoginLockoutDuration    = 15 * time.Minute
	minLoginLockoutFailures        = 3
	maxLoginLockoutFailures        = 1000
	minLoginLockoutPeriod          = time.Minute
	maxLoginLockoutPeriod          = 24 * time.Hour
)

// LoginLockoutPolicy is the effective admin.login_lockout.
type LoginLockoutPolicy struct {
	MaxFailures int
	Window      time.Duration
	Lockout     time.Duration
	Source      string // default or yaml
}

// Enabled reports whether failed sign-ins lead to a lockout.
func (p LoginLockoutPolicy) Enabled() bool { return p.MaxFailures > 0 }

// LoginLockoutPolicy returns the effective policy, with defaults for the
// fields left out. Validation has already refused anything out of bounds.
func (a Admin) LoginLockoutPolicy() LoginLockoutPolicy {
	p := LoginLockoutPolicy{MaxFailures: DefaultLoginLockoutMaxFailures, Window: DefaultLoginLockoutWindow, Lockout: DefaultLoginLockoutDuration, Source: "default"}
	l := a.LoginLockout
	if l == nil {
		return p
	}
	p.Source = "yaml"
	if l.MaxFailures != nil {
		p.MaxFailures = *l.MaxFailures
	}
	if d, err := time.ParseDuration(l.Window); err == nil && l.Window != "" {
		p.Window = d
	}
	if d, err := time.ParseDuration(l.Lockout); err == nil && l.Lockout != "" {
		p.Lockout = d
	}
	return p
}

func validateLoginLockout(l *LoginLockout) error {
	if l == nil {
		return nil
	}
	if l.MaxFailures != nil && *l.MaxFailures != 0 && (*l.MaxFailures < minLoginLockoutFailures || *l.MaxFailures > maxLoginLockoutFailures) {
		return fmt.Errorf("admin.login_lockout.max_failures must be 0 (off) or %d-%d", minLoginLockoutFailures, maxLoginLockoutFailures)
	}
	for _, field := range []struct{ name, value string }{{"window", l.Window}, {"lockout", l.Lockout}} {
		if field.value == "" {
			continue
		}
		d, err := time.ParseDuration(field.value)
		if err != nil || d < minLoginLockoutPeriod || d > maxLoginLockoutPeriod {
			return fmt.Errorf("admin.login_lockout.%s must be a duration from 1m to 24h", field.name)
		}
	}
	return nil
}
