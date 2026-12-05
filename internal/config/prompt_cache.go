package config

import (
	"fmt"
	"strings"
)

// Prompt caching for Claude targets. A Claude model reads a cached
// prompt prefix only up to a point the request marks; an OpenAI-format
// client does not mark any, so targets[].prompt_cache lets the gateway place
// the points itself. The client's own cache_control is carried whatever the
// mode (https://m7gtw.com/docs/features/prompt-caching/).

// Prompt cache modes of targets[].prompt_cache.mode.
const (
	PromptCacheOff  = "off"
	PromptCacheAuto = "auto"
)

// Automatic cache point positions, in prompt order: the end of the tool
// definitions, the end of the system prompt, the end of the conversation
// before the final turn, and the end of the final turn.
const (
	PromptCachePointTools       = "tools"
	PromptCachePointSystem      = "system"
	PromptCachePointHistory     = "history"
	PromptCachePointLastMessage = "last_message"
)

// PromptCacheMaxPoints is the number of cache points a Claude request may
// carry, on the Anthropic API and on Amazon Bedrock alike.
const PromptCacheMaxPoints = 4

// promptCacheMaxPrefixTokens bounds min_prefix_tokens.
const promptCacheMaxPrefixTokens = 1_000_000

// PromptCache is targets[].prompt_cache.
type PromptCache struct {
	// Mode is off (the default) or auto.
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`
	// TTL of the automatic points: 5m (the default) or 1h.
	TTL string `yaml:"ttl,omitempty" json:"ttl,omitempty"`
	// Points are the automatic positions; empty means tools, system and
	// history.
	Points []string `yaml:"points,omitempty" json:"points,omitempty"`
	// MinPrefixTokens replaces the model's documented minimum cacheable
	// prefix; 0 derives it from the model ID.
	MinPrefixTokens int `yaml:"min_prefix_tokens,omitempty" json:"min_prefix_tokens,omitempty"`
}

// Auto reports whether the gateway places cache points for this target.
func (p *PromptCache) Auto() bool {
	return p != nil && p.Mode == PromptCacheAuto
}

// EffectiveTTL is the TTL of the automatic points.
func (p *PromptCache) EffectiveTTL() string {
	if p == nil || p.TTL == "" {
		return "5m"
	}
	return p.TTL
}

// EffectivePoints are the automatic positions, in prompt order.
func (p *PromptCache) EffectivePoints() []string {
	chosen := map[string]bool{}
	if p == nil || len(p.Points) == 0 {
		chosen[PromptCachePointTools], chosen[PromptCachePointSystem], chosen[PromptCachePointHistory] = true, true, true
	} else {
		for _, point := range p.Points {
			chosen[point] = true
		}
	}
	out := []string{}
	for _, point := range []string{PromptCachePointTools, PromptCachePointSystem, PromptCachePointHistory, PromptCachePointLastMessage} {
		if chosen[point] {
			out = append(out, point)
		}
	}
	return out
}

// validatePromptCache checks targets[].prompt_cache: Claude targets only,
// on the Anthropic Messages API or Amazon Bedrock, for text-generation
// aliases.
func validatePromptCache(m Model, t Target, protocol string) error {
	p := t.PromptCache
	if p == nil {
		return nil
	}
	where := fmt.Sprintf("model %q target %q: prompt_cache", m.ID, t.Provider)
	if protocol != "anthropic" && protocol != "bedrock" {
		return fmt.Errorf("%s applies to anthropic and bedrock targets", where)
	}
	for _, capability := range m.Capabilities {
		if capability != "chat" && capability != "messages" && capability != "responses" && capability != "generate_content" {
			return fmt.Errorf("%s applies only to chat, messages, responses and generate_content aliases", where)
		}
	}
	if p.Mode != "" && p.Mode != PromptCacheOff && p.Mode != PromptCacheAuto {
		return fmt.Errorf("%s.mode must be off or auto", where)
	}
	if p.TTL != "" && p.TTL != "5m" && p.TTL != "1h" {
		return fmt.Errorf("%s.ttl must be 5m or 1h", where)
	}
	seen := map[string]bool{}
	for _, point := range p.Points {
		switch point {
		case PromptCachePointTools, PromptCachePointSystem, PromptCachePointHistory, PromptCachePointLastMessage:
		default:
			return fmt.Errorf("%s.points must be tools, system, history or last_message", where)
		}
		if seen[point] {
			return fmt.Errorf("%s.points repeats %s", where, point)
		}
		seen[point] = true
	}
	if p.MinPrefixTokens < 0 || p.MinPrefixTokens > promptCacheMaxPrefixTokens {
		return fmt.Errorf("%s.min_prefix_tokens must be 0-%d", where, promptCacheMaxPrefixTokens)
	}
	if protocol == "bedrock" && p.Auto() && !BedrockClaudeModel(t.Model) {
		return fmt.Errorf("%s auto needs a Claude model on Bedrock (anthropic.claude-*); %q is not one", where, t.Model)
	}
	return nil
}

// BedrockClaudeModel reports a Bedrock model ID, inference profile or ARN
// that names an Anthropic Claude model.
func BedrockClaudeModel(model string) bool {
	return strings.Contains(model, "anthropic.claude")
}

// claudeCacheMinimums are the documented minimum cacheable prefixes, in
// tokens, by Claude model family, on the Claude API
// (https://platform.claude.com/docs/en/build-with-claude/prompt-caching,
// "Cache limitations") and on Amazon Bedrock
// (https://docs.aws.amazon.com/bedrock/latest/userguide/prompt-caching.html,
// "Supported models, Regions, and explicit caching limits"), both read on
// 2026-11-08. The two agree except Claude Opus 4.7: 2,048 on the Claude API,
// 4,096 on Bedrock. A family matches the model ID exactly, or followed by a
// date or a version suffix, so opus-5 never matches opus-5-5.
var claudeCacheMinimums = []struct {
	family         string
	minimum, onAWS int
}{
	{"fable-5-1", 512, 512}, {"mythos-5-1", 512, 512}, {"opus-5-5", 512, 512}, {"sonnet-5-5", 512, 512}, {"haiku-5-5", 512, 512},
	{"fable-5", 512, 512}, {"mythos-5", 512, 512}, {"opus-5", 512, 512},
	{"mythos-preview", 2048, 2048}, {"opus-4-7", 2048, 4096},
	{"opus-4-6", 4096, 4096}, {"opus-4-5", 4096, 4096}, {"haiku-4-5", 4096, 4096},
	{"opus-4-8", 1024, 1024}, {"sonnet-5", 1024, 1024}, {"sonnet-4-6", 1024, 1024}, {"sonnet-4-5", 1024, 1024},
	{"opus-4-1", 1024, 1024}, {"opus-4", 1024, 1024}, {"sonnet-4", 1024, 1024},
}

// PromptCacheUnknownMinimum is the minimum assumed for a model the table does
// not list: the largest documented one, so a point is never placed on a
// prefix too short for any Claude model.
const PromptCacheUnknownMinimum = 4096

// ClaudeCacheMinimum is the minimum cacheable prefix of a Claude model, in
// tokens, and whether the table knows the model. bedrock selects the
// Bedrock value.
func ClaudeCacheMinimum(model string, bedrock bool) (int, bool) {
	id := strings.ToLower(model)
	if i := strings.LastIndex(id, "claude-"); i >= 0 {
		id = id[i+len("claude-"):]
	} else {
		return PromptCacheUnknownMinimum, false
	}
	for _, f := range claudeCacheMinimums {
		rest, ok := strings.CutPrefix(id, f.family)
		if !ok || !modelSuffix(rest) {
			continue
		}
		if bedrock {
			return f.onAWS, true
		}
		return f.minimum, true
	}
	return PromptCacheUnknownMinimum, false
}

// modelSuffix accepts what follows a family in a model ID: nothing, a date
// (-20251101), a Bedrock version (-v1:0, :0), a Vertex version (@20251101)
// or a context window tag ([1m]).
func modelSuffix(rest string) bool {
	if rest == "" || rest[0] == '@' || rest[0] == ':' || rest[0] == '[' || strings.HasPrefix(rest, "-v") {
		return true
	}
	if len(rest) >= 9 && rest[0] == '-' {
		for _, c := range rest[1:9] {
			if c < '0' || c > '9' {
				return false
			}
		}
		return len(rest) == 9 || rest[9] == '-' || rest[9] == ':' || rest[9] == '['
	}
	return false
}

// EffectiveMinPrefixTokens is the minimum prefix an automatic point needs:
// min_prefix_tokens when set, else the model's documented minimum.
func (p *PromptCache) EffectiveMinPrefixTokens(model string, bedrock bool) int {
	if p != nil && p.MinPrefixTokens > 0 {
		return p.MinPrefixTokens
	}
	n, _ := ClaudeCacheMinimum(model, bedrock)
	return n
}
