package config

import (
	"encoding/json"
	"testing"
)

func TestProxyPoolValidationAndCapture(t *testing.T) {
	t.Setenv("PROXY_POOL_A", "http://user:secret@proxy-a.example:3128")
	t.Setenv("PROXY_POOL_B", "https://proxy-b.example")
	t.Setenv("PROXY_POOL_BAD", "socks5://proxy.example:1080")
	good := []ProxyPool{{ID: "egress", Members: []ProxyPoolMember{{ID: "ma", ProxyURLEnv: "PROXY_POOL_A"}, {ID: "mb", ProxyURLEnv: "PROXY_POOL_B"}}}}
	for name, pools := range map[string][]ProxyPool{
		"no members":    {{ID: "egress"}},
		"dup member":    {{ID: "egress", Members: []ProxyPoolMember{{ID: "ma", ProxyURLEnv: "PROXY_POOL_A"}, {ID: "ma", ProxyURLEnv: "PROXY_POOL_B"}}}},
		"shared env":    {{ID: "egress", Members: []ProxyPoolMember{{ID: "ma", ProxyURLEnv: "PROXY_POOL_A"}, {ID: "mb", ProxyURLEnv: "PROXY_POOL_A"}}}},
		"bad strategy":  {{ID: "egress", Strategy: "random", Members: good[0].Members}},
		"bad bound":     {{ID: "egress", MaxInFlight: 10001, Members: good[0].Members}},
		"dup pool":      {good[0], good[0]},
		"bad id":        {{ID: "Egress", Members: good[0].Members}},
		"negative cool": {{ID: "egress", CooldownSeconds: -1, Members: good[0].Members}},
	} {
		if ValidateProxyPools(pools) == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	// A member without a valid URL rejects the whole configuration: a pool
	// never starts smaller than declared.
	c := &Config{ProxyPools: []ProxyPool{{ID: "egress", Members: []ProxyPoolMember{{ID: "ma", ProxyURLEnv: "PROXY_POOL_A"}, {ID: "mbad", ProxyURLEnv: "PROXY_POOL_BAD"}}}}}
	if c.CaptureProxyPools() == nil {
		t.Fatal("unsupported proxy scheme captured")
	}
	c = &Config{ProxyPools: append([]ProxyPool(nil), good...), Providers: []Provider{{ID: "p", Network: &ProviderNetwork{ProxyPool: "egress"}}}}
	c.CaptureProviderNetworkGrants()
	if err := c.CaptureProxyPools(); err != nil {
		t.Fatal(err)
	}
	if err := c.CaptureProviderNetworks(); err != nil {
		t.Fatal(err)
	}
	pool, ok := c.Providers[0].Network.CapturedPool()
	if !ok || len(pool.URLs) != 2 || pool.Pool.EffectiveStrategy() != "failover" || pool.Pool.EffectiveMaxInFlight() != 256 {
		t.Fatalf("captured pool %+v", pool)
	}
	// The privacy boundary sees the authenticated member.
	if u, err := c.Providers[0].Network.Proxy(nil); err != nil || u.User == nil {
		t.Fatal("authenticated member not reported", u, err)
	}
	// An unknown pool, or a pool beside a single proxy or a bypass list, is
	// refused: a required pool has no direct path.
	for _, n := range []*ProviderNetwork{{ProxyPool: "missing"}, {ProxyPool: "egress", ProxyURLEnv: "PROXY_POOL_A"}, {ProxyPool: "egress", NoProxy: []string{"api.example.com"}}} {
		bad := &Config{ProxyPools: c.ProxyPools, Providers: []Provider{{ID: "p", Network: n}}}
		if bad.CaptureProviderNetworks() == nil {
			t.Fatalf("profile %+v accepted", n)
		}
	}
	// A pool is admitted per provider, like a reference slot: another
	// provider (a remotely created one, say) may require it only when the
	// pool lists it.
	if err := c.ValidateProviderNetworkRefs("other", &ProviderNetwork{ProxyPool: "egress"}); err == nil {
		t.Fatal("pool lent to a provider it does not admit")
	}
	c.ProxyPools[0].Providers = []string{"other"}
	if err := c.ValidateProviderNetworkRefs("other", &ProviderNetwork{ProxyPool: "egress"}); err != nil {
		t.Fatal("listed provider refused", err)
	}
	var decoded ProviderNetwork
	if err := json.Unmarshal([]byte(`{"proxy_pool":"egress","ca_file_env":"X"}`), &decoded); err != nil || decoded.ProxyPool != "egress" {
		t.Fatal("proxy_pool JSON", err)
	}
	if json.Unmarshal([]byte(`{"proxy_pool":7}`), &decoded) == nil {
		t.Fatal("typed proxy_pool accepted a number")
	}
	// Pools are boot trust and survive control clones with their captures.
	next := &Config{}
	CloneProviderNetworkTrust(c, next)
	if _, ok := next.CapturedProxyPool("egress"); !ok {
		t.Fatal("pool capture lost across a control clone")
	}
}
