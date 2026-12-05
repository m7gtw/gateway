package config

import (
	"encoding/json"
	"testing"
	"time"
)

func TestModelRankingsSettingsDefaultsStrictPolicyAndClone(t *testing.T) {
	c := ModelRankingsConfig{}
	if c.Validate() != nil || c.Timeout() != 30*time.Second || c.TTL() != 15*time.Minute || c.Sources()["fetch_timeout"] != "default" {
		t.Fatal("defaults")
	}
	for _, raw := range []string{`{}`, `{"fetch_timeout":"","cache_ttl":"15m"}`, `{"fetch_timeout":"30s","cache_ttl":null}`, `{"Fetch_timeout":"30s","cache_ttl":"15m"}`, `{"fetch_timeout":"30s","fetch_timeout":"40s","cache_ttl":"15m"}`, `{"fetch_timeout":"3m","cache_ttl":"15m"}`, `{"fetch_timeout":"30s","cache_ttl":"30s"}`} {
		var p ModelRankingsPolicy
		if json.Unmarshal([]byte(raw), &p) == nil {
			t.Fatal("invalid", raw)
		}
	}
	if (ModelRankingsPolicy{}).Validate() == nil {
		t.Fatal("blank persistence policy")
	}
	p := ModelRankingsPolicy{"1m", "2m"}
	next, e := c.WithPolicy(&p)
	if e != nil || next.Timeout() != time.Minute || next.Sources()["cache_ttl"] != "console" {
		t.Fatal("override")
	}
	copy := next.Clone()
	copy.override.FetchTimeout = "2m"
	if next.Timeout() != time.Minute || next.Override().FetchTimeout != "1m" {
		t.Fatal("mutable clone")
	}
	c.CacheTTL = "0s"
	if c.Validate() == nil {
		t.Fatal("invalid configured TTL")
	}
}
