package config

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

const ProviderNoProxyMaxItems = 64
const ProviderNoProxyMaxBytes = 256

var errProviderNetwork = errors.New("invalid provider network policy or unavailable admitted material")

type ProviderNetwork struct {
	CAFileEnv         string   `yaml:"ca_file_env,omitempty" json:"ca_file_env,omitempty"`
	ClientCertFileEnv string   `yaml:"client_cert_file_env,omitempty" json:"client_cert_file_env,omitempty"`
	ClientKeyFileEnv  string   `yaml:"client_key_file_env,omitempty" json:"client_key_file_env,omitempty"`
	ProxyURLEnv       string   `yaml:"proxy_url_env,omitempty" json:"proxy_url_env,omitempty"`
	NoProxy           []string `yaml:"no_proxy,omitempty" json:"no_proxy,omitempty"`
	// ProxyPool requires a named proxy pool: every request goes
	// through one of its members or is refused, never direct. Exclusive
	// with proxy_url_env and no_proxy.
	ProxyPool string `yaml:"proxy_pool,omitempty" json:"proxy_pool,omitempty"`
	capture   *providerNetworkCapture
}
type providerNetworkCapture struct {
	policy   [32]byte
	identity [32]byte
	tls      *tls.Config
	proxy    *url.URL
	rules    []providerProxyRule
	pool     *CapturedProxyPool
}

// CapturedPool returns the pool this profile requires, captured with it.
func (p *ProviderNetwork) CapturedPool() (*CapturedProxyPool, bool) {
	if p == nil || p.capture == nil || p.capture.pool == nil || p.capture.policy != providerNetworkFingerprint(p) {
		return nil, false
	}
	v := *p.capture.pool
	return &v, true
}

type providerProxyRule struct {
	host, port string
	suffix     bool
	addr       netip.Addr
	prefix     netip.Prefix
}
type providerNetworkGrants map[string]map[string][]string

var providerNetworkSlots = []string{"ca_file_env", "client_cert_file_env", "client_key_file_env", "proxy_url_env"}

func providerNetworkRefs(p *ProviderNetwork) []string {
	if p == nil {
		return []string{"", "", "", ""}
	}
	return []string{p.CAFileEnv, p.ClientCertFileEnv, p.ClientKeyFileEnv, p.ProxyURLEnv}
}
func CloneProviderNetwork(p *ProviderNetwork) *ProviderNetwork {
	if p == nil {
		return nil
	}
	v := *p
	if p.NoProxy != nil {
		v.NoProxy = append([]string{}, p.NoProxy...)
	}
	return &v
}
func NormalizeProviderNetwork(p *ProviderNetwork) (*ProviderNetwork, error) {
	if p == nil {
		return nil, nil
	}
	v := CloneProviderNetwork(p)
	for _, ref := range providerNetworkRefs(v) {
		if ref != "" && !networkEnvName.MatchString(ref) {
			return nil, errProviderNetwork
		}
	}
	if (v.ClientCertFileEnv == "") != (v.ClientKeyFileEnv == "") {
		return nil, errProviderNetwork
	}
	// A required pool never connects directly: no single proxy beside it
	// and no bypass list.
	if v.ProxyPool != "" && (!proxyPoolID.MatchString(v.ProxyPool) || v.ProxyURLEnv != "" || len(v.NoProxy) > 0) {
		return nil, errProviderNetwork
	}
	if len(v.NoProxy) > ProviderNoProxyMaxItems {
		return nil, errProviderNetwork
	}
	seen := map[string]bool{}
	for i, raw := range v.NoProxy {
		normalized, _, err := parseProviderProxyRule(raw)
		if err != nil || seen[normalized] {
			return nil, errProviderNetwork
		}
		seen[normalized] = true
		v.NoProxy[i] = normalized
	}
	return v, nil
}
func providerNetworkFingerprint(p *ProviderNetwork) [32]byte {
	raw, _ := json.Marshal(p)
	return sha256.Sum256(raw)
}
func validProviderDNS(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}
func parseProviderProxyRule(raw string) (string, providerProxyRule, error) {
	var r providerProxyRule
	if raw == "" || len(raw) > ProviderNoProxyMaxBytes || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "@?#*\\") {
		return "", r, errProviderNetwork
	}
	if strings.Contains(raw, "/") {
		p, err := netip.ParsePrefix(raw)
		if err != nil || p.Addr().Zone() != "" || p.Addr().Is4In6() || p != p.Masked() || raw != p.String() {
			return "", r, errProviderNetwork
		}
		r.prefix = p
		return p.String(), r, nil
	}
	if addr, err := netip.ParseAddr(raw); err == nil && addr.Zone() == "" {
		r.addr = addr.Unmap()
		return r.addr.String(), r, nil
	}
	host := raw
	if strings.Contains(raw, ":") {
		var err error
		host, r.port, err = net.SplitHostPort(raw)
		if err != nil || r.port == "" {
			return "", r, errProviderNetwork
		}
		for _, c := range r.port {
			if c < '0' || c > '9' {
				return "", r, errProviderNetwork
			}
		}
		port, err := strconv.Atoi(r.port)
		if err != nil || port < 1 || port > 65535 {
			return "", r, errProviderNetwork
		}
		r.port = strconv.Itoa(port)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return "", r, errProviderNetwork
		}
		r.addr = addr.Unmap()
		host = r.addr.String()
	} else {
		host = strings.ToLower(host)
		r.suffix = strings.HasPrefix(host, ".")
		if r.suffix {
			host = strings.TrimPrefix(host, ".")
		}
		if !validProviderDNS(host) {
			return "", r, errProviderNetwork
		}
		r.host = host
		if r.suffix {
			host = "." + host
		}
	}
	normalized := host
	if r.port != "" {
		normalized = net.JoinHostPort(host, r.port)
	}
	return normalized, r, nil
}
func (r providerProxyRule) matches(u *url.URL) bool {
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	port := u.Port()
	if port != "" {
		if numeric, err := strconv.Atoi(port); err == nil && numeric >= 1 && numeric <= 65535 {
			port = strconv.Itoa(numeric)
		} else {
			return false
		}
	}
	if port == "" {
		if u.Scheme == "https" || u.Scheme == "wss" {
			port = "443"
		} else {
			port = "80"
		}
	}
	if r.port != "" && r.port != port {
		return false
	}
	addr, err := netip.ParseAddr(host)
	if err == nil && addr.Zone() == "" {
		addr = addr.Unmap()
		if r.addr.IsValid() {
			return addr == r.addr
		}
		if r.prefix.IsValid() {
			return r.prefix.Contains(addr)
		}
	}
	if r.addr.IsValid() || r.prefix.IsValid() {
		return false
	}
	if r.suffix {
		return host != r.host && strings.HasSuffix(host, "."+r.host)
	}
	return host == r.host
}
func (p *ProviderNetwork) Capture() error {
	normalized, err := NormalizeProviderNetwork(p)
	if err != nil {
		return err
	}
	if p == nil {
		return nil
	}
	*p = *normalized
	n := Network{CAFileEnv: p.CAFileEnv, ClientCertFileEnv: p.ClientCertFileEnv, ClientKeyFileEnv: p.ClientKeyFileEnv, ProxyURLEnv: p.ProxyURLEnv}
	tc, tlsIdentity, err := n.tlsConfigIdentity()
	if err != nil {
		return errProviderNetwork
	}
	var proxy *url.URL
	if p.ProxyURLEnv != "" {
		proxy, err = url.Parse(Secret(p.ProxyURLEnv))
		if err != nil || (proxy.Scheme != "http" && proxy.Scheme != "https") || proxy.Hostname() == "" || proxy.Opaque != "" || (proxy.Path != "" && proxy.Path != "/") || proxy.RawQuery != "" || proxy.Fragment != "" {
			return errProviderNetwork
		}
		if proxy.Port() != "" {
			port, err := strconv.Atoi(proxy.Port())
			if err != nil || port < 1 || port > 65535 {
				return errProviderNetwork
			}
		}
	}
	rules := make([]providerProxyRule, 0, len(p.NoProxy))
	for _, raw := range p.NoProxy {
		_, rule, err := parseProviderProxyRule(raw)
		if err != nil {
			return err
		}
		rules = append(rules, rule)
	}
	identity := sha256.New()
	identity.Write(tlsIdentity[:])
	identity.Write([]byte{0})
	if proxy != nil {
		identity.Write([]byte(proxy.String()))
	}
	policy := providerNetworkFingerprint(p)
	identity.Write(policy[:])
	var stamp [32]byte
	copy(stamp[:], identity.Sum(nil))
	p.capture = &providerNetworkCapture{policy: policy, identity: stamp, tls: tc, proxy: proxy, rules: rules}
	return nil
}

// CapturedTLS returns owned TLS configuration, never mounted paths/material.
func (p *ProviderNetwork) CapturedTLS() (*tls.Config, error) {
	if p == nil || p.capture == nil || p.capture.policy != providerNetworkFingerprint(p) {
		return nil, errProviderNetwork
	}
	return p.capture.tls.Clone(), nil
}
func (p *ProviderNetwork) Proxy(req *http.Request) (*url.URL, error) {
	if p == nil || p.capture == nil || p.capture.policy != providerNetworkFingerprint(p) {
		return nil, errProviderNetwork
	}
	if pool := p.capture.pool; pool != nil {
		// The pool transport fixes each member's proxy itself. This answer
		// only tells the privacy boundary whether a proxy with user
		// information may carry the request: any authenticated member.
		for _, u := range pool.URLs {
			if u.User != nil {
				v := *u
				return &v, nil
			}
		}
		v := *pool.URLs[0]
		return &v, nil
	}
	if p.capture.proxy == nil {
		return nil, nil
	}
	for _, rule := range p.capture.rules {
		if rule.matches(req.URL) {
			return nil, nil
		}
	}
	v := *p.capture.proxy
	return &v, nil
}
func (p *ProviderNetwork) SameCapture(other *ProviderNetwork) bool {
	return p != nil && other != nil && p.capture != nil && p.capture == other.capture && p.capture.policy == providerNetworkFingerprint(p) && other.capture.policy == providerNetworkFingerprint(other)
}
func (c *Config) CaptureProviderNetworkGrants() {
	if c.providerNetworkRefs != nil {
		return
	}
	grants := providerNetworkGrants{}
	global := &ProviderNetwork{CAFileEnv: c.Network.CAFileEnv, ClientCertFileEnv: c.Network.ClientCertFileEnv, ClientKeyFileEnv: c.Network.ClientKeyFileEnv, ProxyURLEnv: c.Network.ProxyURLEnv}
	globalRefs := providerNetworkRefs(global)
	grants[""] = map[string][]string{}
	for i, slot := range providerNetworkSlots {
		if globalRefs[i] != "" {
			grants[""][slot] = []string{globalRefs[i]}
		}
	}
	for _, p := range c.Providers {
		slots := map[string][]string{}
		refs := providerNetworkRefs(p.Network)
		for i, slot := range providerNetworkSlots {
			if refs[i] != "" {
				slots[slot] = []string{refs[i]}
			}
		}
		if p.Network != nil && p.Network.ProxyPool != "" {
			// A boot profile admits its own pool for this provider.
			slots["proxy_pool"] = []string{p.Network.ProxyPool}
		}
		grants[p.ID] = slots
	}
	c.providerNetworkRefs = grants
}
func CloneProviderNetworkTrust(from, to *Config) {
	to.providerNetworkRefs = from.providerNetworkRefs
	to.ProxyPools = cloneProxyPools(from.ProxyPools)
	for i := range to.Providers {
		for _, p := range from.Providers {
			if to.Providers[i].ID == p.ID {
				to.Providers[i].Network = CloneProviderNetwork(p.Network)
				break
			}
		}
	}
}
func (c *Config) AdmittedProviderNetworkRefs(id string) map[string][]string {
	out := map[string][]string{}
	for _, slot := range providerNetworkSlots {
		out[slot] = []string{}
		for _, owner := range []string{id, ""} {
			for _, ref := range c.providerNetworkRefs[owner][slot] {
				found := false
				for _, old := range out[slot] {
					found = found || old == ref
				}
				if !found {
					out[slot] = append(out[slot], ref)
				}
			}
		}
	}
	return out
}
func (c *Config) ValidateProviderNetworkRefs(id string, p *ProviderNetwork) error {
	if _, err := NormalizeProviderNetwork(p); err != nil {
		return err
	}
	refs := providerNetworkRefs(p)
	admitted := c.AdmittedProviderNetworkRefs(id)
	for i, slot := range providerNetworkSlots {
		if refs[i] == "" {
			continue
		}
		found := false
		for _, ref := range admitted[slot] {
			found = found || ref == refs[i]
		}
		if !found {
			return errProviderNetwork
		}
	}
	if p != nil && p.ProxyPool != "" {
		declared, admitted := false, false
		for _, pool := range c.ProxyPools {
			declared = declared || pool.ID == p.ProxyPool
		}
		for _, pool := range c.AdmittedProxyPools(id) {
			admitted = admitted || pool == p.ProxyPool
		}
		if !declared || !admitted {
			return errProviderNetwork
		}
	}
	return nil
}
func (c *Config) CaptureProviderNetworks() error {
	for i := range c.Providers {
		p := &c.Providers[i]
		if err := c.ValidateProviderNetworkRefs(p.ID, p.Network); err != nil {
			return err
		}
		if p.Network != nil {
			p.Network = CloneProviderNetwork(p.Network)
			if err := p.Network.Capture(); err != nil {
				return err
			}
			if p.Network.ProxyPool != "" {
				pool, ok := c.CapturedProxyPool(p.Network.ProxyPool)
				if !ok {
					return errProviderNetwork
				}
				// The pool's members can select another upstream account:
				// they join the private capture identity used by caches.
				identity := sha256.New()
				identity.Write(p.Network.capture.identity[:])
				identity.Write(pool.Identity[:])
				copy(p.Network.capture.identity[:], identity.Sum(nil))
				p.Network.capture.pool = &pool
			}
		}
	}
	return nil
}
func (p *ProviderNetwork) UnmarshalJSON(raw []byte) error {
	v, err := decodePromptJSON(raw)
	if err != nil {
		return errProviderNetwork
	}
	fields, ok := v.(map[string]any)
	if !ok {
		return errProviderNetwork
	}
	for k, v := range fields {
		switch k {
		case "ca_file_env", "client_cert_file_env", "client_key_file_env", "proxy_url_env", "proxy_pool":
			if _, ok := v.(string); !ok {
				return errProviderNetwork
			}
		case "no_proxy":
			a, ok := v.([]any)
			if !ok {
				return errProviderNetwork
			}
			for _, item := range a {
				if _, ok := item.(string); !ok {
					return errProviderNetwork
				}
			}
		default:
			return errProviderNetwork
		}
	}
	type plain ProviderNetwork
	var p2 plain
	if json.Unmarshal(raw, &p2) != nil {
		return errProviderNetwork
	}
	normalized, err := NormalizeProviderNetwork((*ProviderNetwork)(&p2))
	if err != nil {
		return err
	}
	*p = *normalized
	return nil
}
func validateProviderNetworkYAML(doc *yaml.Node) error {
	var root map[string]promptYAMLField
	if doc.Decode(&root) != nil {
		return errProviderNetwork
	}
	providers := root["providers"].node
	if providers == nil || providers.Kind != yaml.SequenceNode {
		return nil
	}
	for _, p := range providers.Content {
		var fields map[string]promptYAMLField
		if p.Decode(&fields) != nil {
			return errProviderNetwork
		}
		n := fields["network"].node
		if n == nil || n.Tag == "!!null" {
			continue
		}
		if n.Kind != yaml.MappingNode {
			return errProviderNetwork
		}
		var members map[string]promptYAMLField
		if n.Decode(&members) != nil {
			return errProviderNetwork
		}
		for k, f := range members {
			v := f.node
			if v == nil {
				return errProviderNetwork
			}
			switch k {
			case "ca_file_env", "client_cert_file_env", "client_key_file_env", "proxy_url_env", "proxy_pool":
				if v.Kind != yaml.ScalarNode || v.Tag != "!!str" {
					return errProviderNetwork
				}
			case "no_proxy":
				if v.Kind != yaml.SequenceNode {
					return errProviderNetwork
				}
				for _, i := range v.Content {
					if i.Kind != yaml.ScalarNode || i.Tag != "!!str" {
						return errProviderNetwork
					}
				}
			default:
				return errProviderNetwork
			}
		}
	}
	return nil
}

// ProviderNetworkPolicyFacts is safe configured policy, not a health assertion.
// It never includes reference names, destinations, paths or resolved material.
type ProviderNetworkPolicyFacts struct {
	Configured         bool   `json:"configured"`
	Source             string `json:"source"`
	InheritsGlobal     bool   `json:"inherits_global"`
	CAConfigured       bool   `json:"ca_configured"`
	MTLSConfigured     bool   `json:"mtls_configured"`
	ProxyConfigured    bool   `json:"proxy_configured"`
	NoProxyRules       int    `json:"no_proxy_rules"`
	OperationalEnabled bool   `json:"operational_enabled"`
}

func (c *Config) ProviderNetworkPolicy(p Provider) ProviderNetworkPolicyFacts {
	v := ProviderNetworkPolicyFacts{InheritsGlobal: p.Network == nil, OperationalEnabled: p.Network == nil || c.Features["provider_network"]}
	n := p.Network
	if n == nil {
		n = &ProviderNetwork{CAFileEnv: c.Network.CAFileEnv, ClientCertFileEnv: c.Network.ClientCertFileEnv, ClientKeyFileEnv: c.Network.ClientKeyFileEnv, ProxyURLEnv: c.Network.ProxyURLEnv}
		v.Source = "global"
		for _, ref := range providerNetworkRefs(n) {
			if ref != "" {
				v.Source = "global"
			}
		}
	} else {
		v.Configured = true
		v.Source = p.Source
		if v.Source != "console" {
			v.Source = "yaml"
		}
	}
	v.CAConfigured = n.CAFileEnv != ""
	v.MTLSConfigured = n.ClientCertFileEnv != "" && n.ClientKeyFileEnv != ""
	v.ProxyConfigured = n.ProxyURLEnv != "" || n.ProxyPool != ""
	v.NoProxyRules = len(n.NoProxy)
	return v
}

// NetworkCaptureIdentity is private cache binding, never a public status field.
func (p *ProviderNetwork) NetworkCaptureIdentity() ([32]byte, error) {
	if _, err := p.CapturedTLS(); err != nil {
		return [32]byte{}, err
	}
	return p.capture.identity, nil
}
