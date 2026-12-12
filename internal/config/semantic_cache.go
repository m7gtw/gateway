package config

import (
	"fmt"
	"time"
)

// SemanticCachePolicy caches chat answers of one alias. Without
// an embedding model it is an exact cache; with one, the last user message
// is also matched by meaning, and the threshold has no default because
// absolute similarity depends on the embedding model.
type SemanticCachePolicy struct {
	Enabled        bool    `yaml:"enabled" json:"enabled"`
	TTL            string  `yaml:"ttl" json:"ttl"`
	EmbeddingModel string  `yaml:"embedding_model,omitempty" json:"embedding_model,omitempty"`
	Threshold      float64 `yaml:"threshold,omitempty" json:"threshold,omitempty"`
	// Scope is key (default) or team: who may receive an answer stored by
	// another request. Never wider than a team.
	Scope         string `yaml:"scope,omitempty" json:"scope,omitempty"`
	MaxInputChars int    `yaml:"max_input_chars,omitempty" json:"max_input_chars,omitempty"`
	// Share widens who receives a stored answer past the team:
	// organization (every team of the caller's organization) or all (every
	// organization). Applied only with features.chat_cache_cross_tenant;
	// otherwise scope decides.
	Share string `yaml:"share,omitempty" json:"share,omitempty"`
}

// CacheGroupRule is the rule a cache group name follows, as the gateway
// words it wherever it refuses one.
const CacheGroupRule = "1 to 100 characters of letters, digits, '.', '_', '/' and '-'"

// ValidCacheGroup reports whether name is a cache group name (cache_groups).
// The set is small on purpose: a name is sent in a header, kept on a key
// and written in a purge URL, and must mean the same in all three.
func ValidCacheGroup(name string) bool {
	if len(name) < 1 || len(name) > 100 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '/' || c == '-') {
			return false
		}
	}
	return true
}

func (p SemanticCachePolicy) Duration() time.Duration { return cacheDuration(semanticTTLPolicy, p.TTL) }

func (p SemanticCachePolicy) EffectiveScope() string {
	return cacheEnum(semanticScopePolicy, p.Scope)
}
func (p SemanticCachePolicy) EffectiveMaxInputChars() int {
	return cacheInteger(semanticInputPolicy, p.MaxInputChars)
}

func (c *Config) ValidateSemanticCache() error {
	byID := map[string]*Model{}
	for i := range c.Models {
		byID[c.Models[i].ID] = &c.Models[i]
	}
	for _, m := range c.Models {
		p := m.SemanticCache
		if p == nil {
			continue
		}
		if m.AutoRoute != nil || !m.Supports("chat") {
			return fmt.Errorf("model %q semantic cache requires a chat alias that is not auto-routed; put the policy on the routed aliases", m.ID)
		}
		if ttl := p.Duration(); !validCacheDuration(semanticTTLPolicy, ttl) {
			return fmt.Errorf("model %q semantic cache ttl must be 1s..24h", m.ID)
		}
		if !validCacheEnum(semanticScopePolicy, p.EffectiveScope()) {
			return fmt.Errorf("model %q semantic cache scope must be key or team", m.ID)
		}
		if p.Share != "" && p.Share != "organization" && p.Share != "all" {
			return fmt.Errorf("model %q semantic cache share must be organization or all", m.ID)
		}
		if !validCacheInteger(semanticInputPolicy, p.EffectiveMaxInputChars()) {
			return fmt.Errorf("model %q semantic cache max_input_chars must be up to 8000", m.ID)
		}
		if p.EmbeddingModel == "" {
			if !validSemanticThreshold(p.Threshold, false) {
				return fmt.Errorf("model %q semantic cache threshold needs an embedding_model", m.ID)
			}
			continue
		}
		if e := byID[p.EmbeddingModel]; e == nil || e.AutoRoute != nil || IsWildcardAlias(p.EmbeddingModel) || !e.Supports("embeddings") {
			return fmt.Errorf("model %q semantic cache embedding_model %q must be an embeddings alias", m.ID, p.EmbeddingModel)
		}
		if !validSemanticThreshold(p.Threshold, true) {
			return fmt.Errorf("model %q semantic cache threshold must be between 0.5 and 1", m.ID)
		}
	}
	return nil
}
