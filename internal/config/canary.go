package config

import (
	"fmt"
	"net/textproto"
	"slices"
	"time"
)

// CanaryPolicy (canary_routing) splits an alias between its stable
// targets and one canary target. A request's side is drawn once per key,
// session or request (sticky) from a keyed digest, so a key or session
// stays on its side while the percent holds. The stable side never reaches
// the canary or shadow target; the canary side tries the canary first and
// falls back to the stable targets.
type CanaryPolicy struct {
	// Target is the index of the canary target in targets.
	Target int `yaml:"target" json:"target"`
	// Percent is the share of keys, sessions or requests sent to the
	// canary side (0..100).
	Percent int `yaml:"percent" json:"percent"`
	// Sticky is key (default), session (the Header value, else the key) or
	// request (drawn for every request).
	Sticky string `yaml:"sticky,omitempty" json:"sticky,omitempty"`
	// Header names the session header (sticky session only; default
	// X-Gateway-Session-Id).
	Header string `yaml:"header,omitempty" json:"header,omitempty"`
	// Shadow copies requests to a target whose answers are discarded
	// (canary_shadow).
	Shadow *CanaryShadow `yaml:"shadow,omitempty" json:"shadow,omitempty"`
	// AutoRollback sets the canary percent to 0 when the canary target's
	// error rate or latency passes a threshold (canary_auto_rollback).
	AutoRollback *CanaryAutoRollback `yaml:"auto_rollback,omitempty" json:"auto_rollback,omitempty"`
}

// CanaryShadow copies a sample of the alias's stateless requests to a
// target that never serves a caller.
type CanaryShadow struct {
	// Target is the index of the shadow target in targets.
	Target int `yaml:"target" json:"target"`
	// Percent samples the requests copied (1..100; default 100).
	Percent int `yaml:"percent,omitempty" json:"percent,omitempty"`
	// MaxConcurrency bounds the copies in flight for the alias on one
	// replica (1..64; default 4); past it a copy is dropped.
	MaxConcurrency int `yaml:"max_concurrency,omitempty" json:"max_concurrency,omitempty"`
}

// CanaryAutoRollback thresholds, over the canary target's own outcomes in
// the window.
type CanaryAutoRollback struct {
	// MinRequests is the fewest canary outcomes in the window before a
	// decision (5..10000; default 20).
	MinRequests int `yaml:"min_requests,omitempty" json:"min_requests,omitempty"`
	// MaxErrorRate is the failure share that rolls back (0.01..1; default
	// 0.5).
	MaxErrorRate float64 `yaml:"max_error_rate,omitempty" json:"max_error_rate,omitempty"`
	// MaxLatency is the mean header latency that rolls back (1ms..10m;
	// empty: latency is not a trigger).
	MaxLatency string `yaml:"max_latency,omitempty" json:"max_latency,omitempty"`
	// Window is how far back outcomes count (1m..1h; default 5m).
	Window string `yaml:"window,omitempty" json:"window,omitempty"`
	// EvaluationTeams are the teams whose route experiments
	// (route_experiments) may roll this canary back on their evaluator's
	// pass rate; empty, none may. The alias is shared, so the operator
	// names whose quality verdict it trusts (at most 64 team IDs).
	EvaluationTeams []string `yaml:"evaluation_teams,omitempty" json:"evaluation_teams,omitempty"`
}

// TrustsEvaluationOf reports whether a team's route experiments may roll
// the canary back.
func (a *CanaryAutoRollback) TrustsEvaluationOf(team string) bool {
	return a != nil && team != "" && slices.Contains(a.EvaluationTeams, team)
}

const (
	CanaryStickyKey     = "key"
	CanaryStickySession = "session"
	CanaryStickyRequest = "request"
	// MaxCanaryShadowInFlight bounds the shadow copies of every alias
	// together, per replica.
	MaxCanaryShadowInFlight = 64
	// MaxCanaryOutcomes bounds the outcomes kept per alias for the
	// rollback decision.
	MaxCanaryOutcomes = 2048
)

func (p *CanaryPolicy) StickyMode() string {
	if p.Sticky == "" {
		return CanaryStickyKey
	}
	return p.Sticky
}

func (p *CanaryPolicy) HeaderName() string {
	if p.Header == "" {
		return DefaultAffinityHeader
	}
	return textproto.CanonicalMIMEHeaderKey(p.Header)
}

func (s *CanaryShadow) SamplePercent() int {
	if s.Percent == 0 {
		return 100
	}
	return s.Percent
}

func (s *CanaryShadow) Concurrency() int {
	if s.MaxConcurrency == 0 {
		return 4
	}
	return s.MaxConcurrency
}

func (a *CanaryAutoRollback) Minimum() int {
	if a.MinRequests == 0 {
		return 20
	}
	return a.MinRequests
}

func (a *CanaryAutoRollback) ErrorRate() float64 {
	if a.MaxErrorRate == 0 {
		return 0.5
	}
	return a.MaxErrorRate
}

func (a *CanaryAutoRollback) Latency() time.Duration {
	d, _ := time.ParseDuration(a.MaxLatency)
	return d
}

func (a *CanaryAutoRollback) WindowDuration() time.Duration {
	if a.Window == "" {
		return 5 * time.Minute
	}
	d, _ := time.ParseDuration(a.Window)
	return d
}

// CanaryStableTargets reports whether target index i belongs to the stable
// side of m: neither its canary nor its shadow target.
func CanaryStableTarget(m *Model, i int) bool {
	p := m.Canary
	if p == nil {
		return true
	}
	if i == p.Target {
		return false
	}
	return p.Shadow == nil || i != p.Shadow.Target
}

func (c *Config) ValidateCanary() error {
	for _, m := range c.Models {
		p := m.Canary
		if p == nil {
			continue
		}
		if IsWildcardAlias(m.ID) {
			return fmt.Errorf("model %q canary cannot apply to a wildcard alias", m.ID)
		}
		if m.AutoRoute != nil || m.Passthrough != nil {
			return fmt.Errorf("model %q canary cannot combine with auto_route or passthrough", m.ID)
		}
		if p.Target < 0 || p.Target >= len(m.Targets) {
			return fmt.Errorf("model %q canary target must be the index of one of its targets", m.ID)
		}
		if p.Percent < 0 || p.Percent > 100 {
			return fmt.Errorf("model %q canary percent must be 0..100", m.ID)
		}
		switch p.StickyMode() {
		case CanaryStickySession:
			if p.Header != "" && !validAffinityHeader(p.Header) {
				return fmt.Errorf("model %q canary header must be 1..64 letters, digits or dashes and not a credential or hop-by-hop header", m.ID)
			}
		case CanaryStickyKey, CanaryStickyRequest:
			if p.Header != "" {
				return fmt.Errorf("model %q canary header applies only to sticky session", m.ID)
			}
		default:
			return fmt.Errorf("model %q canary sticky must be key, session or request", m.ID)
		}
		if s := p.Shadow; s != nil {
			if s.Target < 0 || s.Target >= len(m.Targets) || s.Target == p.Target {
				return fmt.Errorf("model %q canary shadow target must be the index of another target than the canary", m.ID)
			}
			if s.Percent != 0 && (s.Percent < 1 || s.Percent > 100) || s.MaxConcurrency != 0 && (s.MaxConcurrency < 1 || s.MaxConcurrency > MaxCanaryShadowInFlight) {
				return fmt.Errorf("model %q canary shadow requires percent 1..100 and max_concurrency 1..%d", m.ID, MaxCanaryShadowInFlight)
			}
		}
		// Routing tells targets apart by provider and model: the canary and
		// shadow must not share them with another target, or the stable
		// side would lose its twin too.
		identity := func(t Target) string { return t.Provider + "\x00" + t.Model }
		for i, t := range m.Targets {
			if i != p.Target && identity(t) == identity(m.Targets[p.Target]) || p.Shadow != nil && i != p.Shadow.Target && identity(t) == identity(m.Targets[p.Shadow.Target]) {
				return fmt.Errorf("model %q canary and shadow targets need a provider and model no other target of the alias uses", m.ID)
			}
		}
		stable := 0
		for i := range m.Targets {
			if CanaryStableTarget(&m, i) {
				stable++
			}
		}
		if stable == 0 {
			return fmt.Errorf("model %q canary requires at least one stable target besides the canary and shadow targets", m.ID)
		}
		if a := p.AutoRollback; a != nil {
			if a.MinRequests != 0 && (a.MinRequests < 5 || a.MinRequests > 10000) || a.MaxErrorRate != 0 && (a.MaxErrorRate < 0.01 || a.MaxErrorRate > 1) {
				return fmt.Errorf("model %q canary auto_rollback requires min_requests 5..10000 and max_error_rate 0.01..1", m.ID)
			}
			if a.MaxLatency != "" {
				if d, err := time.ParseDuration(a.MaxLatency); err != nil || d < time.Millisecond || d > 10*time.Minute {
					return fmt.Errorf("model %q canary auto_rollback max_latency must be 1ms..10m", m.ID)
				}
			}
			if a.Window != "" {
				if d, err := time.ParseDuration(a.Window); err != nil || d < time.Minute || d > time.Hour {
					return fmt.Errorf("model %q canary auto_rollback window must be 1m..1h", m.ID)
				}
			}
			if len(a.EvaluationTeams) > MaxSelectableTeams {
				return fmt.Errorf("model %q canary auto_rollback evaluation_teams lists at most %d teams", m.ID, MaxSelectableTeams)
			}
			seen := map[string]bool{}
			for _, team := range a.EvaluationTeams {
				if !ValidTeamID(team) || seen[team] {
					return fmt.Errorf("model %q canary auto_rollback evaluation_teams has an invalid or repeated team %q", m.ID, team)
				}
				seen[team] = true
			}
		}
	}
	return nil
}
