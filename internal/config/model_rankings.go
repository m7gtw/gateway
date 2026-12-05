package config

import (
	"encoding/json"
	"errors"
	"time"
)

// ModelRankingsPolicy replaces the two nonsecret fetch/cache controls together.
type ModelRankingsPolicy struct {
	FetchTimeout string `yaml:"fetch_timeout" json:"fetch_timeout"`
	CacheTTL     string `yaml:"cache_ttl" json:"cache_ttl"`
}

func (p *ModelRankingsPolicy) UnmarshalJSON(raw []byte) error {
	fields, err := realtimeObject(raw)
	if err != nil || len(fields) != 2 {
		return errors.New("rankings policy requires two canonical fields")
	}
	var value ModelRankingsPolicy
	for key, rawValue := range fields {
		var dest *string
		switch key {
		case "fetch_timeout":
			dest = &value.FetchTimeout
		case "cache_ttl":
			dest = &value.CacheTTL
		default:
			return errors.New("unknown rankings setting")
		}
		if string(rawValue) == "null" || json.Unmarshal(rawValue, dest) != nil || *dest == "" {
			return errors.New("rankings settings must be nonempty duration strings")
		}
	}
	if err = value.Validate(); err != nil {
		return err
	}
	*p = value
	return nil
}
func (p ModelRankingsPolicy) Validate() error {
	if p.FetchTimeout == "" || p.CacheTTL == "" {
		return errors.New("both model_rankings durations are required")
	}
	for _, v := range []struct {
		raw                string
		fallback, min, max time.Duration
	}{{p.FetchTimeout, 30 * time.Second, time.Second, 2 * time.Minute}, {p.CacheTTL, 15 * time.Minute, time.Minute, 24 * time.Hour}} {
		if v.raw == "" {
			continue
		}
		d, err := time.ParseDuration(v.raw)
		if err != nil || d < v.min || d > v.max {
			return errors.New("model_rankings duration outside supported bounds")
		}
	}
	return nil
}

type ModelRankingsConfig struct {
	FetchTimeout string `yaml:"fetch_timeout" json:"fetch_timeout"`
	CacheTTL     string `yaml:"cache_ttl" json:"cache_ttl"`
	override     *ModelRankingsPolicy
}

func (c ModelRankingsConfig) Validate() error {
	return c.Effective().Validate()
}
func (c ModelRankingsConfig) Effective() ModelRankingsPolicy {
	p := ModelRankingsPolicy{c.FetchTimeout, c.CacheTTL}
	if p.FetchTimeout == "" {
		p.FetchTimeout = "30s"
	}
	if p.CacheTTL == "" {
		p.CacheTTL = "15m"
	}
	return p
}
func (c ModelRankingsConfig) Timeout() time.Duration {
	d, _ := time.ParseDuration(c.Effective().FetchTimeout)
	return d
}
func (c ModelRankingsConfig) TTL() time.Duration {
	d, _ := time.ParseDuration(c.Effective().CacheTTL)
	return d
}
func (c ModelRankingsConfig) Sources() map[string]string {
	m := map[string]string{"fetch_timeout": "default", "cache_ttl": "default"}
	if c.FetchTimeout != "" {
		m["fetch_timeout"] = "yaml"
	}
	if c.CacheTTL != "" {
		m["cache_ttl"] = "yaml"
	}
	if c.override != nil {
		m["fetch_timeout"] = "console"
		m["cache_ttl"] = "console"
	}
	return m
}
func (c ModelRankingsConfig) Override() *ModelRankingsPolicy {
	if c.override == nil {
		return nil
	}
	v := *c.override
	return &v
}
func (c ModelRankingsConfig) Clone() ModelRankingsConfig { c.override = c.Override(); return c }
func (c ModelRankingsConfig) WithPolicy(p *ModelRankingsPolicy) (ModelRankingsConfig, error) {
	c = c.Clone()
	c.override = nil
	if p != nil {
		if err := p.Validate(); err != nil {
			return c, err
		}
		v := *p
		c.FetchTimeout = v.FetchTimeout
		c.CacheTTL = v.CacheTTL
		c.override = &v
	}
	return c, nil
}
