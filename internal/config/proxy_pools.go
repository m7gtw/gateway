package config

import (
	"crypto/sha256"
	"errors"
	"net/url"
	"strconv"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// ProxyPool is a named set of outbound HTTP(S) proxies a provider network
// profile can require (proxy_pools). Pools are boot trust: their
// members name ENV references captured when the configuration is accepted,
// so a remote writer can select a pool but never add proxy material.
type ProxyPool struct {
	ID      string            `yaml:"id" json:"id"`
	Members []ProxyPoolMember `yaml:"members" json:"members"`
	// Strategy is failover (members in order, the first healthy one
	// first; the default) or round_robin (rotate over healthy members).
	Strategy string `yaml:"strategy,omitempty" json:"strategy,omitempty"`
	// MaxInFlight bounds concurrent requests through the pool; one more is
	// refused at once (not queued). Default 256, 1–10000.
	MaxInFlight int `yaml:"max_in_flight,omitempty" json:"max_in_flight,omitempty"`
	// MaxConnectionsPerMember bounds connections per destination through
	// one member, 1–1024. Zero inherits network.max_connections_per_host.
	MaxConnectionsPerMember int `yaml:"max_connections_per_member,omitempty" json:"max_connections_per_member,omitempty"`
	// Providers lists provider IDs a remote writer may attach to this pool
	// besides those whose boot profile already requires it, as a CA or
	// proxy reference is admitted per provider slot. At most 64.
	Providers []string `yaml:"providers,omitempty" json:"providers,omitempty"`
	// FailureThreshold consecutive connection failures eject a member for
	// CooldownSeconds. Defaults 3 and 30; bounds 1–100 and 1–3600.
	FailureThreshold int `yaml:"failure_threshold,omitempty" json:"failure_threshold,omitempty"`
	CooldownSeconds  int `yaml:"cooldown_seconds,omitempty" json:"cooldown_seconds,omitempty"`
	capture          *proxyPoolCapture
}

// ProxyPoolMember is one proxy: the ENV variable that holds its URL.
type ProxyPoolMember struct {
	ID          string `yaml:"id" json:"id"`
	ProxyURLEnv string `yaml:"proxy_url_env" json:"proxy_url_env"`
}

type proxyPoolCapture struct {
	identity [32]byte
	urls     []*url.URL
}

const (
	ProxyPoolMaxPools   = 32
	ProxyPoolMaxMembers = 16
)

var proxyPoolID = lazyregexp.New(`^[a-z][a-z0-9_-]{1,63}$`)
var errProxyPool = errors.New("invalid proxy pool or unavailable proxy material")

// Effective defaults.
func (p ProxyPool) EffectiveStrategy() string {
	if p.Strategy == "" {
		return "failover"
	}
	return p.Strategy
}
func (p ProxyPool) EffectiveMaxInFlight() int { return defaultInt(p.MaxInFlight, 256) }

// EffectiveMaxConnectionsPerMember is the explicit bound, or inherit (the
// global per-host bound, zero meaning unlimited) when unset.
func (p ProxyPool) EffectiveMaxConnectionsPerMember(inherit int) int {
	return defaultInt(p.MaxConnectionsPerMember, inherit)
}
func (p ProxyPool) EffectiveFailureThreshold() int { return defaultInt(p.FailureThreshold, 3) }
func (p ProxyPool) EffectiveCooldownSeconds() int  { return defaultInt(p.CooldownSeconds, 30) }
func defaultInt(v, d int) int {
	if v == 0 {
		return d
	}
	return v
}

// ValidateProxyPools checks shape and bounds, without resolving material.
func ValidateProxyPools(pools []ProxyPool) error {
	if len(pools) > ProxyPoolMaxPools {
		return errors.New("at most 32 proxy pools")
	}
	ids := map[string]bool{}
	for _, p := range pools {
		if !proxyPoolID.MatchString(p.ID) || ids[p.ID] {
			return errors.New("proxy pool IDs must be unique canonical IDs")
		}
		ids[p.ID] = true
		if len(p.Members) == 0 || len(p.Members) > ProxyPoolMaxMembers {
			return errors.New("proxy pool " + p.ID + " needs 1–16 members")
		}
		members, refs := map[string]bool{}, map[string]bool{}
		for _, m := range p.Members {
			if !proxyPoolID.MatchString(m.ID) || members[m.ID] {
				return errors.New("proxy pool " + p.ID + " member IDs must be unique canonical IDs")
			}
			if !networkEnvName.MatchString(m.ProxyURLEnv) || refs[m.ProxyURLEnv] {
				return errors.New("proxy pool " + p.ID + " members need distinct proxy_url_env names")
			}
			members[m.ID], refs[m.ProxyURLEnv] = true, true
		}
		if len(p.Providers) > 64 {
			return errors.New("proxy pool " + p.ID + " lists at most 64 providers")
		}
		providers := map[string]bool{}
		for _, id := range p.Providers {
			if !proxyPoolID.MatchString(id) || providers[id] {
				return errors.New("proxy pool " + p.ID + " providers must be unique canonical provider IDs")
			}
			providers[id] = true
		}
		if p.Strategy != "" && p.Strategy != "failover" && p.Strategy != "round_robin" {
			return errors.New("proxy pool strategy must be failover or round_robin")
		}
		if p.MaxInFlight < 0 || p.MaxInFlight > 10000 || p.MaxConnectionsPerMember < 0 || p.MaxConnectionsPerMember > 1024 || p.FailureThreshold < 0 || p.FailureThreshold > 100 || p.CooldownSeconds < 0 || p.CooldownSeconds > 3600 {
			return errors.New("proxy pool " + p.ID + " bounds: max_in_flight 1–10000, max_connections_per_member 1–1024, failure_threshold 1–100, cooldown_seconds 1–3600")
		}
	}
	return nil
}

// parseProxyURL applies the provider proxy_url_env contract: http or https,
// a host, optional user information, no path, query or fragment.
func parseProxyURL(raw string) (*url.URL, error) {
	proxy, err := url.Parse(raw)
	if err != nil || (proxy.Scheme != "http" && proxy.Scheme != "https") || proxy.Hostname() == "" || proxy.Opaque != "" || (proxy.Path != "" && proxy.Path != "/") || proxy.RawQuery != "" || proxy.Fragment != "" {
		return nil, errProxyPool
	}
	if proxy.Port() != "" {
		port, err := strconv.Atoi(proxy.Port())
		if err != nil || port < 1 || port > 65535 {
			return nil, errProxyPool
		}
	}
	return proxy, nil
}

// CaptureProxyPools resolves every member's proxy URL once. A missing or
// malformed member rejects the configuration: a pool never starts with a
// silently smaller membership.
func (c *Config) CaptureProxyPools() error {
	if err := ValidateProxyPools(c.ProxyPools); err != nil {
		return err
	}
	for i := range c.ProxyPools {
		p := &c.ProxyPools[i]
		if p.capture != nil {
			continue
		}
		identity := sha256.New()
		identity.Write([]byte(p.ID))
		capture := &proxyPoolCapture{}
		for _, m := range p.Members {
			u, err := parseProxyURL(Secret(m.ProxyURLEnv))
			if err != nil {
				return errors.New("proxy pool " + p.ID + " member " + m.ID + " has no valid proxy URL")
			}
			capture.urls = append(capture.urls, u)
			identity.Write([]byte{0})
			identity.Write([]byte(m.ID + "\x00" + u.String()))
		}
		copy(capture.identity[:], identity.Sum(nil))
		p.capture = capture
	}
	return nil
}

// CapturedProxyPool is the immutable view a transport is built from.
type CapturedProxyPool struct {
	Pool     ProxyPool
	URLs     []*url.URL
	Identity [32]byte
}

// CapturedProxyPool returns an owned copy of pool id's captured members.
func (c *Config) CapturedProxyPool(id string) (CapturedProxyPool, bool) {
	for _, p := range c.ProxyPools {
		if p.ID == id && p.capture != nil {
			out := CapturedProxyPool{Pool: p, Identity: p.capture.identity}
			out.Pool.Members = append([]ProxyPoolMember(nil), p.Members...)
			for _, u := range p.capture.urls {
				v := *u
				out.URLs = append(out.URLs, &v)
			}
			return out, true
		}
	}
	return CapturedProxyPool{}, false
}

// ProxyPoolIDs lists every declared pool.
func (c *Config) ProxyPoolIDs() []string {
	out := []string{}
	for _, p := range c.ProxyPools {
		out = append(out, p.ID)
	}
	return out
}

// AdmittedProxyPools lists the pools provider id may require: the pool its
// boot profile required, and pools that list the provider. Like a CA or
// proxy reference, a pool's members (and their credentials and network
// reach) are never lent to an arbitrary remotely created provider.
func (c *Config) AdmittedProxyPools(id string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, pool := range c.providerNetworkRefs[id]["proxy_pool"] {
		if !seen[pool] {
			seen[pool] = true
			out = append(out, pool)
		}
	}
	for _, p := range c.ProxyPools {
		for _, provider := range p.Providers {
			if provider == id && !seen[p.ID] {
				seen[p.ID] = true
				out = append(out, p.ID)
			}
		}
	}
	return out
}

// cloneProxyPools keeps the boot captures: pools are not editable remotely.
func cloneProxyPools(pools []ProxyPool) []ProxyPool {
	if pools == nil {
		return nil
	}
	out := make([]ProxyPool, len(pools))
	for i, p := range pools {
		out[i] = p
		out[i].Members = append([]ProxyPoolMember(nil), p.Members...)
		out[i].Providers = append([]string(nil), p.Providers...)
	}
	return out
}
