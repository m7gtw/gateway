package config

import (
	"fmt"
	"time"
)

// RealtimeConfig bounds realtime WebSocket sessions. Every field
// is optional; a zero value takes the default below. It is boot
// configuration: a session reads it once, when it connects.
type RealtimeConfig struct {
	metadata domainOrigins
	runtime  *RealtimePolicy
	// MaxSession is the longest a session may stay open, as a Go duration.
	MaxSession string `yaml:"max_session,omitempty"`
	// MaxSessionsPerKey bounds the sessions one key holds open at once,
	// across every replica sharing the database. Ephemeral tokens count
	// against the key that issued them.
	MaxSessionsPerKey int `yaml:"max_sessions_per_key,omitempty"`
	// KeySessionLimits overrides MaxSessionsPerKey for specific key IDs.
	KeySessionLimits map[string]int `yaml:"key_session_limits,omitempty"`
	// DefaultMaxOutputTokens sizes the output part of a response's quota
	// reservation when neither the session nor the response sets a numeric
	// output limit ("inf" or absent).
	DefaultMaxOutputTokens int64 `yaml:"default_max_output_tokens,omitempty"`
}

const (
	DefaultRealtimeMaxSession       = 30 * time.Minute
	DefaultRealtimeSessionsPerKey   = 100
	DefaultRealtimeMaxOutputTokens  = 4096
	realtimeMinSession              = time.Minute
	realtimeMaxSession              = 24 * time.Hour
	realtimeMaxSessionsPerKey       = 100_000
	realtimeMaxKeySessionLimits     = 1024
	realtimeMaxOutputTokensCeiling  = 100_000
	realtimeKeySessionLimitIDLength = 256
)

// SessionCeiling is the configured session duration, or the default.
func (r RealtimeConfig) SessionCeiling() time.Duration {
	r = r.selected()
	if d, err := applicationDuration(realtimeSessionPolicy, r.MaxSession); err == nil && r.MaxSession != "" {
		return d
	}
	return applicationPolicies[realtimeSessionPolicy].durationDefault
}

// SessionLimit is the number of concurrent sessions keyID may hold.
func (r RealtimeConfig) SessionLimit(keyID string) int {
	r = r.selected()
	if n, ok := r.KeySessionLimits[keyID]; ok {
		return n
	}
	return int(applicationPositiveInteger(realtimeSessionsPolicy, int64(r.MaxSessionsPerKey)))
}

// MaxOutputTokens is the output a response may produce when nothing in the
// session caps it.
func (r RealtimeConfig) MaxOutputTokens() int64 {
	r = r.selected()
	return applicationPositiveInteger(realtimeOutputPolicy, r.DefaultMaxOutputTokens)
}

func (r RealtimeConfig) Validate() error {
	if r.MaxSession != "" {
		d, err := applicationDuration(realtimeSessionPolicy, r.MaxSession)
		if err != nil || !validApplicationDuration(realtimeSessionPolicy, d) {
			return fmt.Errorf("realtime.max_session must be a duration between %s and %s", realtimeMinSession, realtimeMaxSession)
		}
	}
	if r.MaxSessionsPerKey < 0 || !validApplicationInteger(realtimeSessionsPolicy, applicationInteger(realtimeSessionsPolicy, int64(r.MaxSessionsPerKey))) {
		return fmt.Errorf("realtime.max_sessions_per_key must be 1–%d", realtimeMaxSessionsPerKey)
	}
	if len(r.KeySessionLimits) > realtimeMaxKeySessionLimits {
		return fmt.Errorf("realtime.key_session_limits accepts at most %d keys", realtimeMaxKeySessionLimits)
	}
	for id, n := range r.KeySessionLimits {
		if id == "" || len(id) > realtimeKeySessionLimitIDLength || !validApplicationInteger(realtimeSessionsPolicy, int64(n)) {
			return fmt.Errorf("realtime.key_session_limits needs key IDs with a limit of 1–%d", realtimeMaxSessionsPerKey)
		}
	}
	if r.DefaultMaxOutputTokens < 0 || !validApplicationInteger(realtimeOutputPolicy, applicationInteger(realtimeOutputPolicy, r.DefaultMaxOutputTokens)) {
		return fmt.Errorf("realtime.default_max_output_tokens must be 1–%d", realtimeMaxOutputTokensCeiling)
	}
	if r.runtime != nil {
		return r.runtime.Validate()
	}
	return nil
}
