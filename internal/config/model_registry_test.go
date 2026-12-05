package config

import (
	"encoding/json"
	"testing"
	"time"
)

func TestModelRegistryPolicyDefaultsStrictSourcesAndClone(t *testing.T) {
	c := ModelRegistryConfig{}
	if c.Validate() != nil || c.Timeout() != 30*time.Second || !c.Effective().Sources.CostMap || c.Effective().Sources.ModelsDev {
		t.Fatal("defaults")
	}
	for _, raw := range []string{`{}`, `{"fetch_timeout":"30s","cache_ttl":"15m","sources":{"cost_map":true,"modelsdev": null }}`, `{"fetch_timeout":"30s","cache_ttl":"15m","sources":{"cost_map":false,"modelsdev":true}}`, `{"fetch_timeout":"30s","cache_ttl":"15m","sources":{"cost_map":true,"modelsdev":false,"url":"https://evil"}}`, `{"fetch_timeout":"30s","cache_ttl":"15m","sources":{"cost_map":true,"modelsdev":false,"modelsdev":true}}`} {
		var p ModelRegistryPolicy
		if json.Unmarshal([]byte(raw), &p) == nil {
			t.Fatal("invalid source policy", raw)
		}
	}
	var p ModelRegistryPolicy
	if e := json.Unmarshal([]byte(`{"fetch_timeout":"1m","cache_ttl":"2m","sources":{"cost_map":true,"modelsdev":true}}`), &p); e != nil {
		t.Fatal(e)
	}
	next, e := c.WithPolicy(&p)
	if e != nil || next.PolicySources()["sources"] != "console" || !next.Effective().Sources.ModelsDev {
		t.Fatal("runtime policy")
	}
	copy := next.Clone()
	copy.Sources.ModelsDev = false
	if !next.Effective().Sources.ModelsDev {
		t.Fatal("source policy clone aliased")
	}
	copy.override.Sources.ModelsDev = false
	if !next.Override().Sources.ModelsDev {
		t.Fatal("override clone aliased")
	}
}
