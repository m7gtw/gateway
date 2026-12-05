package config

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// CORS (server.cors) lets browser applications on other origins call
// the inference API (/v1/* and /v1beta/*). It is off until allowed_origins
// names at least one origin, and never applies to the console or the admin
// API, which keep their same-origin session, CSRF and CSP protections.
type CORS struct {
	AllowedOrigins   []string `yaml:"allowed_origins"`
	AllowedHeaders   []string `yaml:"allowed_headers"`
	MaxAge           string   `yaml:"max_age"`
	AllowCredentials bool     `yaml:"allow_credentials"`
}

const (
	// DefaultCORSMaxAge is how long a browser may reuse a preflight answer.
	DefaultCORSMaxAge = 10 * time.Minute
	MaxCORSMaxAge     = 24 * time.Hour
	maxCORSEntries    = 100
)

// DefaultCORSHeaders are the request headers a browser may send when
// allowed_headers is empty: the gateway key, the documented client headers
// of the inference API, and what the official OpenAI, Anthropic and Google
// SDKs send from a browser (the X-Stainless-* telemetry of the first two,
// Anthropic's browser opt-in, the Google client tag). An entry ending in
// "-*" matches every header with that prefix.
var DefaultCORSHeaders = []string{
	"Authorization", "Content-Type", "X-Request-Id", "Traceparent", "Idempotency-Key",
	"X-Gateway-End-User", "X-Gateway-Session-Id", "X-Gateway-Feedback-Key", "X-Gateway-Tags", "X-Gateway-Cache", "X-Gateway-Timeout-Ms",
	"X-Api-Key", "Anthropic-Version", "Anthropic-Beta", "Anthropic-Dangerous-Direct-Browser-Access",
	"X-Goog-Api-Key", "X-Goog-Api-Client", "Openai-Beta", "Openai-Organization", "Openai-Project", "X-Stainless-*",
}

// CORSMethods are the methods of the inference API.
var CORSMethods = []string{http.MethodGet, http.MethodPost, http.MethodDelete}

// Enabled reports whether any origin is allowed.
func (c CORS) Enabled() bool { return len(c.AllowedOrigins) > 0 }

// Clone deep-copies the lists.
func (c CORS) Clone() CORS {
	c.AllowedOrigins = append([]string(nil), c.AllowedOrigins...)
	c.AllowedHeaders = append([]string(nil), c.AllowedHeaders...)
	return c
}

// Wildcard reports whether every origin is allowed ("*").
func (c CORS) Wildcard() bool {
	for _, o := range c.AllowedOrigins {
		if o == "*" {
			return true
		}
	}
	return false
}

// AllowsOrigin matches an Origin header exactly (scheme, host and port,
// case-insensitively), or any origin under "*".
func (c CORS) AllowsOrigin(origin string) bool {
	if origin == "" || origin == "null" {
		return false
	}
	for _, o := range c.AllowedOrigins {
		if o == "*" || strings.EqualFold(o, origin) {
			return true
		}
	}
	return false
}

// Headers is the allowed request headers: allowed_headers, or the defaults.
func (c CORS) Headers() []string {
	if len(c.AllowedHeaders) > 0 {
		return c.AllowedHeaders
	}
	return DefaultCORSHeaders
}

// AllowsHeader reports whether a browser may send the request header: an
// exact name, or a "Prefix-*" entry.
func (c CORS) AllowsHeader(name string) bool {
	for _, h := range c.Headers() {
		if prefix, ok := strings.CutSuffix(h, "*"); ok {
			if len(name) > len(prefix) && strings.EqualFold(name[:len(prefix)], prefix) {
				return true
			}
			continue
		}
		if strings.EqualFold(h, name) {
			return true
		}
	}
	return false
}

// MaxAgeDuration is the applied preflight cache time.
func (c CORS) MaxAgeDuration() time.Duration {
	if c.MaxAge == "" {
		return DefaultCORSMaxAge
	}
	d, _ := time.ParseDuration(c.MaxAge)
	return d
}

// corsHeaderName is an HTTP token, as a request header name must be, or a
// prefix of at least two characters ending in "-*".
func corsHeaderName(v string) bool {
	if prefix, ok := strings.CutSuffix(v, "-*"); ok {
		v = prefix
		if len(v) < 2 {
			return false
		}
	}
	if v == "" || len(v) > 64 {
		return false
	}
	for _, r := range v {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// Validate checks server.cors whatever it enables.
func (c CORS) Validate() error {
	if len(c.AllowedOrigins) > maxCORSEntries || len(c.AllowedHeaders) > maxCORSEntries {
		return errors.New("server.cors allows at most 100 origins and 100 headers")
	}
	for _, o := range c.AllowedOrigins {
		if o == "*" {
			if len(c.AllowedOrigins) != 1 {
				return errors.New("server.cors.allowed_origins: \"*\" must be the only entry")
			}
			if c.AllowCredentials {
				return errors.New("server.cors: \"*\" cannot be combined with allow_credentials; list the origins instead")
			}
			continue
		}
		u, err := url.Parse(o)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || strings.Contains(o, "*") || strings.HasSuffix(o, "/") {
			return errors.New("server.cors.allowed_origins entries must be \"*\" or an origin such as https://app.example.com, without path, query, wildcard or trailing slash")
		}
	}
	for _, h := range c.AllowedHeaders {
		if !corsHeaderName(h) {
			return errors.New("server.cors.allowed_headers entries must be header names, or a prefix ending in -* such as X-Stainless-*")
		}
	}
	if c.MaxAge != "" {
		d, err := time.ParseDuration(c.MaxAge)
		if err != nil || d < 0 || d > MaxCORSMaxAge {
			return errors.New("server.cors.max_age must be a duration from 0s to 24h")
		}
	}
	return nil
}
