package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

// ExternalAuthorization is the decision service the gateway asks about
// every request that counts in a key's limits (external_authorization,
// Enterprise). The service can only refuse a request the gateway's own
// policies already admitted; it never grants one. The block is boot trust:
// a network destination and a secret reference, set in YAML only.
type ExternalAuthorization struct {
	// Endpoint is the full URL of the decision, called with POST. For an
	// Open Policy Agent server it is the Data API path of the rule, for
	// example https://opa.internal:8181/v1/data/m7gtw/authz/allow.
	Endpoint string `yaml:"endpoint,omitempty" json:"endpoint,omitempty"`
	// Timeout bounds one decision (10ms..5s; default 200ms). A decision
	// that does not arrive in time refuses the request.
	Timeout string `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	// BearerTokenEnv names the environment variable holding a bearer token
	// sent to the service; empty sends none.
	BearerTokenEnv string `yaml:"bearer_token_env,omitempty" json:"bearer_token_env,omitempty"`
}

const (
	DefaultExternalAuthorizationTimeout = 200 * time.Millisecond
	MinExternalAuthorizationTimeout     = 10 * time.Millisecond
	MaxExternalAuthorizationTimeout     = 5 * time.Second
)

// TimeoutDuration is the effective bound of one decision; validation
// guarantees the range.
func (e ExternalAuthorization) TimeoutDuration() time.Duration {
	if d, err := time.ParseDuration(e.Timeout); err == nil && d >= MinExternalAuthorizationTimeout && d <= MaxExternalAuthorizationTimeout {
		return d
	}
	return DefaultExternalAuthorizationTimeout
}

// validateExternalAuthorization checks the block whenever it is set, and
// requires it with the flag on: a gateway told to ask a service that is not
// configured does not start, so it can never serve unasked.
func (c *Config) validateExternalAuthorization() error {
	e := c.ExternalAuthorization
	if e == (ExternalAuthorization{}) {
		if c.Features["external_authorization"] {
			return errors.New("external_authorization requires external_authorization.endpoint")
		}
		return nil
	}
	u, err := url.Parse(e.Endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" || len(e.Endpoint) > 2048 || strings.ContainsAny(e.Endpoint, "\r\n\\ ") {
		return errors.New("external_authorization.endpoint must be an absolute URL without credentials or a fragment")
	}
	ip := net.ParseIP(u.Hostname())
	loopback := u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		// A decision in clear text across a network could be forged by
		// whoever sits on it; a sidecar on loopback has no such path.
		return errors.New("external_authorization.endpoint must use https, or http to a loopback address (a sidecar)")
	}
	if e.Timeout != "" {
		if d, err := time.ParseDuration(e.Timeout); err != nil || d < MinExternalAuthorizationTimeout || d > MaxExternalAuthorizationTimeout {
			return fmt.Errorf("external_authorization.timeout must be a duration from %s to %s", MinExternalAuthorizationTimeout, MaxExternalAuthorizationTimeout)
		}
	}
	if e.BearerTokenEnv != "" && !mcpEnvName.MatchString(e.BearerTokenEnv) {
		return errors.New("external_authorization.bearer_token_env must be an environment variable name")
	}
	return nil
}
