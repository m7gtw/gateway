package config

import (
	"fmt"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"net/url"
	"strings"
	"time"
)

// ProviderMetricsConfig (provider_metrics_scrape) tunes the worker
// that scrapes the Prometheus metrics a self-hosted model server publishes
// (providers[].metrics_path) and re-exports them next to the gateway's own.
// Every field is optional; the worker reads it on each cycle, so a change
// applies without a restart.
type ProviderMetricsConfig struct {
	// Interval is how often each provider is scraped (5s..5m; default 15s).
	Interval string `yaml:"interval,omitempty" json:"interval,omitempty"`
	// Timeout bounds one scrape (100ms..30s; default 2s; at most Interval).
	Timeout string `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	// MaxSeries is the most series kept from one provider's scrape
	// (50..5000; default 500). A family that does not fit is dropped whole.
	MaxSeries int `yaml:"max_series,omitempty" json:"max_series,omitempty"`
	// Allow lists the metric name prefixes kept (1..16; default vllm: and
	// llamacpp:). Everything else the server publishes is ignored.
	Allow []string `yaml:"allow,omitempty" json:"allow,omitempty"`
}

const (
	// MaxProviderMetricsTargets bounds the providers that declare a
	// metrics_path: with MaxSeries it bounds the series the gateway adds.
	MaxProviderMetricsTargets    = 64
	defaultProviderMetricsSeries = 500
	maxProviderMetricsAllow      = 16
)

var (
	defaultProviderMetricsAllow = []string{"vllm:", "llamacpp:"}
	providerMetricsPrefix       = lazyregexp.New(`^[a-zA-Z_:][a-zA-Z0-9_:]{0,63}$`)
	providerMetricsPath         = lazyregexp.New(`^/[A-Za-z0-9._~/-]{0,255}$`)
)

func (m ProviderMetricsConfig) IntervalDuration() time.Duration {
	d, _ := boundedDuration(m.Interval, 15*time.Second, 5*time.Second, 5*time.Minute)
	return d
}

func (m ProviderMetricsConfig) TimeoutDuration() time.Duration {
	d, _ := boundedDuration(m.Timeout, 2*time.Second, 100*time.Millisecond, 30*time.Second)
	return min(d, m.IntervalDuration())
}

func (m ProviderMetricsConfig) SeriesLimit() int {
	if m.MaxSeries == 0 {
		return defaultProviderMetricsSeries
	}
	return m.MaxSeries
}

// AllowedPrefixes returns a copy the caller may keep.
func (m ProviderMetricsConfig) AllowedPrefixes() []string {
	if len(m.Allow) == 0 {
		return append([]string(nil), defaultProviderMetricsAllow...)
	}
	return append([]string(nil), m.Allow...)
}

// ValidateProviderMetrics checks the worker's bounds and every provider's
// metrics_path, even with the flag off.
func (c *Config) ValidateProviderMetrics() error {
	m := c.ProviderMetrics
	interval, ok := boundedDuration(m.Interval, 15*time.Second, 5*time.Second, 5*time.Minute)
	if !ok {
		return fmt.Errorf("provider_metrics.interval must be a duration from 5s to 5m")
	}
	timeout, ok := boundedDuration(m.Timeout, 2*time.Second, 100*time.Millisecond, 30*time.Second)
	if !ok {
		return fmt.Errorf("provider_metrics.timeout must be a duration from 100ms to 30s")
	}
	if m.Timeout != "" && timeout > interval {
		return fmt.Errorf("provider_metrics.timeout must not exceed provider_metrics.interval")
	}
	if m.MaxSeries != 0 && (m.MaxSeries < 50 || m.MaxSeries > 5000) {
		return fmt.Errorf("provider_metrics.max_series must be from 50 to 5000")
	}
	if len(m.Allow) > maxProviderMetricsAllow {
		return fmt.Errorf("provider_metrics.allow takes at most %d prefixes", maxProviderMetricsAllow)
	}
	seen := map[string]bool{}
	for _, prefix := range m.Allow {
		if !providerMetricsPrefix.MatchString(prefix) {
			return fmt.Errorf("provider_metrics.allow %q is not a metric name prefix of 1 to 64 characters", prefix)
		}
		// The gateway's own namespace is never taken from a scraped server.
		if strings.HasPrefix(prefix, "gateway_") || strings.HasPrefix("gateway_", prefix) {
			return fmt.Errorf("provider_metrics.allow %q would admit the gateway's own gateway_ series", prefix)
		}
		if seen[prefix] {
			return fmt.Errorf("provider_metrics.allow lists %q twice", prefix)
		}
		seen[prefix] = true
	}
	targets := 0
	for _, p := range c.Providers {
		if err := ValidateProviderMetricsTarget(p); err != nil {
			return err
		}
		if p.MetricsPath != "" {
			targets++
		}
	}
	if targets > MaxProviderMetricsTargets {
		return fmt.Errorf("at most %d providers may declare metrics_path", MaxProviderMetricsTargets)
	}
	return nil
}

// ValidateProviderMetricsTarget checks one provider's metrics_path and
// metrics_credential. The path is resolved against the origin of base_url,
// never another host, so it may not carry a scheme, a host, a query, a
// fragment or a parent segment. The credential may only be sent by a
// connection that authenticates with one static bearer secret: a cloud
// identity, a signed request or a credential pool is never sent to a
// metrics endpoint.
func ValidateProviderMetricsTarget(p Provider) error {
	if p.MetricsPath == "" {
		if p.MetricsCredential {
			return fmt.Errorf("provider %q: metrics_credential needs metrics_path", p.ID)
		}
		return nil
	}
	if !providerMetricsPath.MatchString(p.MetricsPath) || strings.Contains(p.MetricsPath, "//") {
		return fmt.Errorf("provider %q: metrics_path must be an absolute path of at most 256 letters, digits and ._~/- characters, such as /metrics", p.ID)
	}
	for _, segment := range strings.Split(p.MetricsPath, "/") {
		if segment == "." || segment == ".." {
			return fmt.Errorf("provider %q: metrics_path must not contain . or .. segments", p.ID)
		}
	}
	if _, err := ProviderMetricsURL(p); err != nil {
		return fmt.Errorf("provider %q: metrics_path needs an http or https base_url with a host", p.ID)
	}
	if p.MetricsCredential && (p.AuthType() != "bearer" || !p.UsesStaticSecret() || p.HasCredentialPool()) {
		return fmt.Errorf("provider %q: metrics_credential needs bearer authentication with one static secret and no credential pool", p.ID)
	}
	return nil
}

// ProviderMetricsURL is where the provider's metrics are scraped: the
// origin of base_url (scheme, host and port) followed by metrics_path. The
// path of base_url (/v1) is left out, because model servers publish their
// metrics at the root.
func ProviderMetricsURL(p Provider) (string, error) {
	u, err := url.Parse(p.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("base_url is not an http or https origin")
	}
	return u.Scheme + "://" + u.Host + p.MetricsPath, nil
}
