package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"time"
)

type ModelRegistrySources struct {
	CostMap   bool `yaml:"cost_map" json:"cost_map"`
	ModelsDev bool `yaml:"modelsdev" json:"modelsdev"`
}

func (p *ModelRegistrySources) UnmarshalJSON(raw []byte) error {
	m, e := realtimeObject(raw)
	if e != nil || len(m) != 2 {
		return errors.New("registry sources require cost_map and modelsdev booleans")
	}
	var v ModelRegistrySources
	for k, r := range m {
		var target *bool
		switch k {
		case "cost_map":
			target = &v.CostMap
		case "modelsdev":
			target = &v.ModelsDev
		default:
			return errors.New("unknown registry source")
		}
		if bytes.Equal(bytes.TrimSpace(r), []byte("null")) || json.Unmarshal(r, target) != nil {
			return errors.New("registry source must be boolean")
		}
	}
	if !v.CostMap {
		return errors.New("cost_map is the required registry identity source")
	}
	*p = v
	return nil
}

type ModelRegistryPolicy struct {
	FetchTimeout string               `json:"fetch_timeout"`
	CacheTTL     string               `json:"cache_ttl"`
	Sources      ModelRegistrySources `json:"sources"`
}

func (p *ModelRegistryPolicy) UnmarshalJSON(raw []byte) error {
	m, e := realtimeObject(raw)
	if e != nil || len(m) != 3 {
		return errors.New("registry policy requires three canonical fields")
	}
	var v ModelRegistryPolicy
	for k, r := range m {
		if bytes.Equal(bytes.TrimSpace(r), []byte("null")) {
			return errors.New("null registry setting")
		}
		switch k {
		case "fetch_timeout":
			e = json.Unmarshal(r, &v.FetchTimeout)
		case "cache_ttl":
			e = json.Unmarshal(r, &v.CacheTTL)
		case "sources":
			e = json.Unmarshal(r, &v.Sources)
		default:
			return errors.New("unknown registry setting")
		}
		if e != nil {
			return errors.New("invalid registry setting")
		}
	}
	if e = v.Validate(); e != nil {
		return e
	}
	*p = v
	return nil
}
func (p ModelRegistryPolicy) Validate() error {
	if !p.Sources.CostMap {
		return errors.New("registry requires cost_map source")
	}
	return (ModelRankingsPolicy{FetchTimeout: p.FetchTimeout, CacheTTL: p.CacheTTL}).Validate()
}

type ModelRegistryConfig struct {
	FetchTimeout string                `yaml:"fetch_timeout" json:"fetch_timeout"`
	CacheTTL     string                `yaml:"cache_ttl" json:"cache_ttl"`
	Sources      *ModelRegistrySources `yaml:"sources" json:"sources"`
	override     *ModelRegistryPolicy
}

func (c ModelRegistryConfig) Effective() ModelRegistryPolicy {
	p := ModelRegistryPolicy{FetchTimeout: c.FetchTimeout, CacheTTL: c.CacheTTL, Sources: ModelRegistrySources{CostMap: true}}
	if p.FetchTimeout == "" {
		p.FetchTimeout = "30s"
	}
	if p.CacheTTL == "" {
		p.CacheTTL = "15m"
	}
	if c.Sources != nil {
		p.Sources = *c.Sources
	}
	return p
}
func (c ModelRegistryConfig) Validate() error { return c.Effective().Validate() }
func (c ModelRegistryConfig) Timeout() time.Duration {
	v, _ := time.ParseDuration(c.Effective().FetchTimeout)
	return v
}
func (c ModelRegistryConfig) TTL() time.Duration {
	v, _ := time.ParseDuration(c.Effective().CacheTTL)
	return v
}
func (c ModelRegistryConfig) PolicySources() map[string]string {
	m := map[string]string{"fetch_timeout": "default", "cache_ttl": "default", "sources": "default"}
	if c.FetchTimeout != "" {
		m["fetch_timeout"] = "yaml"
	}
	if c.CacheTTL != "" {
		m["cache_ttl"] = "yaml"
	}
	if c.Sources != nil {
		m["sources"] = "yaml"
	}
	if c.override != nil {
		for k := range m {
			m[k] = "console"
		}
	}
	return m
}
func (c ModelRegistryConfig) Override() *ModelRegistryPolicy {
	if c.override == nil {
		return nil
	}
	v := *c.override
	return &v
}
func (c ModelRegistryConfig) Clone() ModelRegistryConfig {
	if c.Sources != nil {
		v := *c.Sources
		c.Sources = &v
	}
	c.override = c.Override()
	return c
}
func (c ModelRegistryConfig) WithPolicy(p *ModelRegistryPolicy) (ModelRegistryConfig, error) {
	c = c.Clone()
	c.override = nil
	if p != nil {
		if e := p.Validate(); e != nil {
			return c, e
		}
		v := *p
		c.FetchTimeout = v.FetchTimeout
		c.CacheTTL = v.CacheTTL
		c.Sources = &v.Sources
		c.override = &v
	}
	return c, nil
}
