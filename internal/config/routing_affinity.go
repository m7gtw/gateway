package config

import (
	"fmt"
	"net/textproto"
	"time"
)

// RoutingAffinityPolicy (routing_affinity) keeps the requests of one
// session or one key on the alias target that last answered them, while
// that target stays eligible. It only reorders the first choice: admission,
// budgets, ceilings, circuit breakers and fallbacks apply as before.
type RoutingAffinityPolicy struct {
	// Mode is session (the value of Header) or key (the authenticated key).
	Mode string `yaml:"mode" json:"mode"`
	// Header names the request header that carries the session identifier
	// (session mode only; default X-Gateway-Session-Id).
	Header string `yaml:"header,omitempty" json:"header,omitempty"`
	// TTL is how long a pin lives after its last use (1m..24h; default 1h).
	TTL string `yaml:"ttl,omitempty" json:"ttl,omitempty"`
	// MaxEntries bounds the pins this alias keeps per replica (100..100000;
	// default 10000); past it the least recently used pin is evicted.
	MaxEntries int `yaml:"max_entries,omitempty" json:"max_entries,omitempty"`
}

const (
	AffinityModeSession       = "session"
	AffinityModeKey           = "key"
	DefaultAffinityHeader     = "X-Gateway-Session-Id"
	DefaultAffinityTTL        = time.Hour
	DefaultAffinityMaxEntries = 10000
	// MaxAffinityEntriesTotal bounds the pins of every alias together, per
	// replica.
	MaxAffinityEntriesTotal = 200000
	// MaxAffinitySessionBytes is the longest session value that pins; a
	// longer one routes as if it were absent.
	MaxAffinitySessionBytes = 256
)

// affinityForbiddenHeaders carry credentials or hop-by-hop state: a session
// identifier must never be read from them.
var affinityForbiddenHeaders = map[string]bool{
	"Authorization": true, "Proxy-Authorization": true, "Cookie": true, "Set-Cookie": true,
	"X-Api-Key": true, "Api-Key": true, "X-Goog-Api-Key": true, "Anthropic-Api-Key": true,
	"Connection": true, "Host": true, "Content-Length": true, "Transfer-Encoding": true,
}

// HeaderName is the canonical session header.
func (p RoutingAffinityPolicy) HeaderName() string {
	if p.Header == "" {
		return DefaultAffinityHeader
	}
	return textproto.CanonicalMIMEHeaderKey(p.Header)
}

// TTLDuration is the parsed TTL; validation guarantees the bounds.
func (p RoutingAffinityPolicy) TTLDuration() time.Duration {
	if p.TTL == "" {
		return DefaultAffinityTTL
	}
	d, err := time.ParseDuration(p.TTL)
	if err != nil {
		return DefaultAffinityTTL
	}
	return d
}

// Capacity is the effective per-replica pin bound.
func (p RoutingAffinityPolicy) Capacity() int {
	if p.MaxEntries == 0 {
		return DefaultAffinityMaxEntries
	}
	return p.MaxEntries
}

func validAffinityHeader(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return !affinityForbiddenHeaders[textproto.CanonicalMIMEHeaderKey(name)]
}

func (c *Config) ValidateRoutingAffinity() error {
	total := 0
	for _, m := range c.Models {
		p := m.Affinity
		if p == nil {
			continue
		}
		if IsWildcardAlias(m.ID) {
			// A wildcard serves client-chosen names: pins would split per
			// name and grow with them.
			return fmt.Errorf("model %q affinity cannot apply to a wildcard alias", m.ID)
		}
		switch p.Mode {
		case AffinityModeSession:
			if p.Header != "" && !validAffinityHeader(p.Header) {
				return fmt.Errorf("model %q affinity header must be 1..64 letters, digits or dashes and not a credential or hop-by-hop header", m.ID)
			}
		case AffinityModeKey:
			if p.Header != "" {
				return fmt.Errorf("model %q affinity header applies only to mode session", m.ID)
			}
		default:
			return fmt.Errorf("model %q affinity mode must be session or key", m.ID)
		}
		if p.TTL != "" {
			d, err := time.ParseDuration(p.TTL)
			if err != nil || d < time.Minute || d > 24*time.Hour {
				return fmt.Errorf("model %q affinity ttl must be a duration from 1m to 24h", m.ID)
			}
		}
		if p.MaxEntries != 0 && (p.MaxEntries < 100 || p.MaxEntries > 100000) {
			return fmt.Errorf("model %q affinity max_entries must be 100..100000", m.ID)
		}
		if len(m.Targets) < 2 {
			return fmt.Errorf("model %q affinity requires at least two targets", m.ID)
		}
		if m.AutoRoute != nil {
			return fmt.Errorf("model %q affinity cannot combine with auto_route", m.ID)
		}
		if total += p.Capacity(); total > MaxAffinityEntriesTotal {
			return fmt.Errorf("affinity max_entries of every alias together exceed %d", MaxAffinityEntriesTotal)
		}
	}
	return nil
}
