package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
)

// Helpers keep their existing identity and own default-tag admission; parent
// client tags are not silently forwarded. The context is private cache input.
func autoRouteIndexConditionalKey(c *config.Config, m *config.Model, caller *config.Key) (string, bool) {
	base := autoRouteIndexKey(c, m)
	if m.AutoRoute == nil {
		return base, false
	}
	embedding, _ := c.ResolveModel(m.AutoRoute.EmbeddingModel)
	if !config.ModelHasTargetWhen(embedding) {
		return base, false
	}
	var tags map[string]string
	if c.Features["usage_tags"] {
		// The helper captures its tags as its own request: the caller's team
		// and key with the helper alias.
		tags, _ = c.UsageTags.ResolveScoped(usageTagScopeOf(c, caller.Team, caller.ID, embedding.ID), nil, c.Features["usage_tag_defaults"])
	}
	raw, _ := json.Marshal(struct {
		KeyID, TeamID                             string
		Tags                                      map[string]string
		Policy                                    config.UsageTagPolicy
		Conditional, TagsOn, Defaults, LegacyTags bool
		ScopedDefaults                            bool `json:",omitempty"`
	}{caller.ID, caller.Team, tags, c.UsageTags, c.Features["conditional_routing"], c.Features["usage_tags"], c.Features["usage_tag_defaults"], c.Features["tag_routing"], c.Features["usage_tag_scoped_defaults"]})
	h := sha256.New()
	h.Write([]byte(base))
	h.Write([]byte{0})
	h.Write(raw)
	return hex.EncodeToString(h.Sum(nil)), true
}
