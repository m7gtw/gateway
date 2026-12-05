package config

import (
	"fmt"
	"time"
)

// ExactCachePolicy is an opt-in policy for two bounded, non-stream operations.
// Infrastructure limits are deliberately fixed in this first process-local profile.
type ExactCachePolicy struct {
	Enabled bool   `yaml:"enabled" json:"enabled"`
	TTL     string `yaml:"ttl" json:"ttl"`
}

func (p ExactCachePolicy) Duration() time.Duration { return cacheDuration(exactTTLPolicy, p.TTL) }

func (c *Config) ValidateExactCache() error {
	for _, model := range c.Models {
		if model.Cache == nil {
			continue
		}
		if ttl := model.Cache.Duration(); !validCacheDuration(exactTTLPolicy, ttl) {
			return fmt.Errorf("model %q exact cache ttl must be 1s..5m", model.ID)
		}
		if len(model.Targets) != 1 || (!model.Supports("embeddings") && !model.Supports("moderations")) {
			return fmt.Errorf("model %q exact cache requires one target and embeddings or moderations capability", model.ID)
		}
	}
	return nil
}
