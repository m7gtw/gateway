package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/m7gtw/gateway/internal/config"
)

// promptCacheAttrs adds prompt_cache_points to an upstream_attempt log when
// the target placed automatic points; every other attempt keeps its fields.
func promptCacheAttrs(attrs []slog.Attr, cache *promptCacheAttempt) []slog.Attr {
	if cache == nil || cache.placed == 0 {
		return attrs
	}
	return append(attrs, slog.Int("prompt_cache_points", cache.placed))
}

// Prompt caching through the canonical format. Claude reads a cached
// prompt prefix only up to a point the request marks. The canonical format
// carries the marks as cache_control, the extension OpenAI-compatible SDKs
// already send for Claude models: on a content part, on a message (its last
// block) and on a tool. The Messages encoder writes them as cache_control,
// the Converse encoder as cachePoint blocks; every other target cannot use
// them, so they are removed there and announced in
// X-Gateway-Translation-Lossy. With targets[].prompt_cache.mode auto the
// encoders place points themselves when the client placed none
// (https://m7gtw.com/docs/features/prompt-caching/).

// cacheControl is one validated cache mark; ttl is empty for the provider
// default (five minutes), else 5m or 1h as the client or the target wrote it.
type cacheControl struct {
	ttl string
}

var errCacheControl = errors.New(`cache_control must be {"type": "ephemeral"} with an optional ttl of 5m or 1h`)

// errEmptyCacheMark refuses a mark on empty text, which both providers
// document as uncacheable, or on a message with no content at all.
var errEmptyCacheMark = errors.New("cache_control cannot mark empty text or an empty message")

// parseCacheControl reads a cache_control member; nil for absent or null.
func parseCacheControl(raw json.RawMessage) (*cacheControl, error) {
	if len(raw) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return nil, nil
	}
	var c map[string]json.RawMessage
	if json.Unmarshal(raw, &c) != nil {
		return nil, errCacheControl
	}
	var kind, ttl string
	for key, value := range c {
		switch key {
		case "type":
			if json.Unmarshal(value, &kind) != nil {
				return nil, errCacheControl
			}
		case "ttl":
			if string(bytes.TrimSpace(value)) == "null" {
				continue
			}
			if json.Unmarshal(value, &ttl) != nil || ttl != "5m" && ttl != "1h" {
				return nil, errCacheControl
			}
		default:
			return nil, errCacheControl
		}
	}
	if kind != "ephemeral" {
		return nil, errCacheControl
	}
	return &cacheControl{ttl: ttl}, nil
}

// long says the mark keeps its entry for an hour.
func (c *cacheControl) long() bool { return c.ttl == "1h" }

// anthropic is the Messages cache_control of the mark.
func (c *cacheControl) anthropic() map[string]any {
	out := map[string]any{"type": "ephemeral"}
	if c.ttl != "" {
		out["ttl"] = c.ttl
	}
	return out
}

// converse is the Converse cachePoint block of the mark. Bedrock documents
// ttl only for the one-hour entry and may refuse it on a model with the
// five-minute TTL alone, so five minutes is the default without the field.
func (c *cacheControl) converse() map[string]any {
	point := map[string]any{"type": "default"}
	if c.long() {
		point["ttl"] = "1h"
	}
	return map[string]any{"cachePoint": point}
}

// contentCacheMarks reads the cache_control of each content part, aligned
// with the blocks contentBlocks returns; nil for string content.
func contentCacheMarks(raw json.RawMessage) ([]*cacheControl, error) {
	if len(raw) == 0 || raw[0] != '[' {
		return nil, nil
	}
	var parts []struct {
		CacheControl json.RawMessage `json:"cache_control"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return nil, errors.New("content must be a string or an array of parts")
	}
	marks := make([]*cacheControl, len(parts))
	found := false
	for i, p := range parts {
		mark, err := parseCacheControl(p.CacheControl)
		if err != nil {
			return nil, err
		}
		marks[i], found = mark, found || mark != nil
	}
	if !found {
		return nil, nil
	}
	return marks, nil
}

// lastMark is the last mark of a message: its own, else its parts' last.
func lastMark(message *cacheControl, parts []*cacheControl) *cacheControl {
	if message != nil {
		return message
	}
	var last *cacheControl
	for _, mark := range parts {
		if mark != nil {
			last = mark
		}
	}
	return last
}

// promptCacheCarrier reports a target whose encoder writes cache marks: the
// Messages API, and Claude on Bedrock Converse.
func promptCacheCarrier(protocol, model string) bool {
	return protocol == "anthropic" || protocol == "bedrock" && config.BedrockClaudeModel(model)
}

// withoutPromptCache removes every cache_control the canonical format
// carries (messages, their parts, tools); changed is false, and the body
// the same map, when there was none.
func withoutPromptCache(body map[string]json.RawMessage) (map[string]json.RawMessage, bool) {
	messages, messagesChanged := stripCacheMembers(body["messages"], true)
	tools, toolsChanged := stripCacheMembers(body["tools"], false)
	if !messagesChanged && !toolsChanged {
		return body, false
	}
	out := make(map[string]json.RawMessage, len(body))
	for k, v := range body {
		out[k] = v
	}
	if messagesChanged {
		out["messages"] = messages
	}
	if toolsChanged {
		out["tools"] = tools
	}
	return out, true
}

// stripCacheMembers removes cache_control from each object of an array and,
// with parts, from each part of the objects' content arrays.
func stripCacheMembers(raw json.RawMessage, parts bool) (json.RawMessage, bool) {
	if !bytes.Contains(raw, []byte(`"cache_control"`)) {
		return raw, false
	}
	var items []map[string]json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return raw, false
	}
	changed := false
	for _, item := range items {
		if _, ok := item["cache_control"]; ok {
			delete(item, "cache_control")
			changed = true
		}
		content := item["content"]
		if !parts || len(content) == 0 || content[0] != '[' {
			continue
		}
		var list []map[string]json.RawMessage
		if json.Unmarshal(content, &list) != nil {
			continue
		}
		partChanged := false
		for _, part := range list {
			if _, ok := part["cache_control"]; ok {
				delete(part, "cache_control")
				partChanged = true
			}
		}
		if partChanged {
			item["content"] = rawJSON(list)
			changed = true
		}
	}
	if !changed {
		return raw, false
	}
	return rawJSON(items), true
}

// promptCacheSource is the body an attempt starts from: the client's, or
// one without cache marks when the target cannot use them. A chat client's
// own field still reaches an openai Chat Completions target untouched, as
// before; the Responses API decision then sees it.
func promptCacheSource(protocol string, t config.Target, ingress string, body map[string]json.RawMessage) (map[string]json.RawMessage, bool) {
	if promptCacheCarrier(protocol, t.Model) || ingress == "chat" && protocol == "openai" {
		return body, false
	}
	return withoutPromptCache(body)
}

// setTranslationLossy reports the decoder's approximations plus, when this
// attempt removed cache marks, cache_control; a later attempt that carries
// them clears it.
func setTranslationLossy(w http.ResponseWriter, notes lossNotes, cacheDropped bool) {
	if !cacheDropped {
		if len(notes) == 0 {
			w.Header().Del(translationLossyHeader)
			return
		}
		w.Header().Set(translationLossyHeader, notes.header())
		return
	}
	all := lossNotes{"cache_control": true}
	for name := range notes {
		all[name] = true
	}
	w.Header().Set(translationLossyHeader, all.header())
}

const translationLossyHeader = "X-Gateway-Translation-Lossy"

// promptCacheAttempt is the automatic placement of one attempt; nil when the
// target's mode is off. placed reports how many points the encoder added.
type promptCacheAttempt struct {
	mark      *cacheControl
	points    []string
	minTokens int
	placed    int
}

// promptCacheFor is the automatic placement of target t, or nil.
func promptCacheFor(protocol string, t config.Target) *promptCacheAttempt {
	p := t.PromptCache
	if !p.Auto() || !promptCacheCarrier(protocol, t.Model) {
		return nil
	}
	return &promptCacheAttempt{mark: &cacheControl{ttl: p.EffectiveTTL()}, points: p.EffectivePoints(), minTokens: p.EffectiveMinPrefixTokens(t.Model, protocol == "bedrock")}
}

// cacheEstimate bounds the tokens of a serialized prefix from above, so a
// point is skipped only when the prefix is surely too short: a token is
// rarely fewer than three bytes of UTF-8 JSON, while most English text runs
// near four. A point placed on a prefix that is in fact too short costs
// nothing: the provider answers uncached, without error.
func cacheEstimate(size int) int {
	return (size + 2) / 3
}

// cacheLayout is a request in prompt order (tools, system, then turns), by
// serialized size, for the automatic placement.
type cacheLayout struct {
	tools, system int
	hasTools      bool
	hasSystem     bool
	turns         []int
}

// cachePlacement is where the automatic points go: after the tools, after
// the system prompt and after the listed turns (in order).
type cachePlacement struct {
	tools, system bool
	turns         []int
}

// place picks the automatic points: each named position that exists and
// whose whole prefix, up to and including it, reaches the minimum. eligible
// says whether a turn's last block can carry a mark.
func (a *promptCacheAttempt) place(l cacheLayout, eligible func(turn int) bool) cachePlacement {
	var out cachePlacement
	prefix := func(turn int) int {
		n := l.tools + l.system
		for i := 0; i <= turn && i < len(l.turns); i++ {
			n += l.turns[i]
		}
		return n
	}
	for _, point := range a.points {
		switch point {
		case config.PromptCachePointTools:
			out.tools = l.hasTools && cacheEstimate(l.tools) >= a.minTokens
		case config.PromptCachePointSystem:
			out.system = l.hasSystem && cacheEstimate(l.tools+l.system) >= a.minTokens
		case config.PromptCachePointHistory, config.PromptCachePointLastMessage:
			turn := len(l.turns) - 1
			if point == config.PromptCachePointHistory {
				turn--
			}
			if turn >= 0 && eligible(turn) && cacheEstimate(prefix(turn)) >= a.minTokens {
				out.turns = append(out.turns, turn)
			}
		}
	}
	return out
}

// checkCacheMarks enforces the provider rules on the marks of a request in
// prompt order before any call: at most four, and no one-hour entry after a
// five-minute one (both documented as refused).
func checkCacheMarks(marks []*cacheControl) error {
	if len(marks) > config.PromptCacheMaxPoints {
		return fmt.Errorf("cache_control marks at most %d points per request; this request has %d", config.PromptCacheMaxPoints, len(marks))
	}
	short := false
	for _, mark := range marks {
		if mark.long() && short {
			return errors.New("cache_control with ttl 1h must come before every 5-minute mark (tools, then system, then messages)")
		}
		short = short || !mark.long()
	}
	return nil
}

func jsonSize(v any) int {
	b, _ := json.Marshal(v)
	return len(b)
}

// converseCachePoints checks a Converse request's cachePoint blocks in prompt
// order (toolConfig.tools, system, messages) and, when the client placed
// none, inserts the target's automatic points after the blocks they close.
func converseCachePoints(out map[string]any, cache *promptCacheAttempt) error {
	var tools []map[string]any
	toolConfig, _ := out["toolConfig"].(map[string]any)
	if toolConfig != nil {
		tools, _ = toolConfig["tools"].([]map[string]any)
	}
	system, _ := out["system"].([]map[string]any)
	turns, _ := out["messages"].([]map[string]any)
	var marks []*cacheControl
	collect := func(blocks []map[string]any) {
		for _, b := range blocks {
			if point, ok := b["cachePoint"].(map[string]any); ok {
				ttl, _ := point["ttl"].(string)
				marks = append(marks, &cacheControl{ttl: ttl})
			}
		}
	}
	collect(tools)
	collect(system)
	for _, turn := range turns {
		collect(turn["content"].([]map[string]any))
	}
	if err := checkCacheMarks(marks); err != nil {
		return err
	}
	if cache == nil || len(marks) > 0 {
		return nil
	}
	layout := cacheLayout{hasTools: len(tools) > 0, hasSystem: len(system) > 0}
	if layout.hasTools {
		layout.tools = jsonSize(tools)
	}
	if layout.hasSystem {
		layout.system = jsonSize(system)
	}
	for _, turn := range turns {
		layout.turns = append(layout.turns, jsonSize(turn["content"]))
	}
	eligible := func(turn int) bool {
		content := turns[turn]["content"].([]map[string]any)
		text, isText := content[len(content)-1]["text"].(string)
		return !isText || text != ""
	}
	placement := cache.place(layout, eligible)
	if placement.tools {
		toolConfig["tools"] = append(tools, cache.mark.converse())
		cache.placed++
	}
	if placement.system {
		out["system"] = append(system, cache.mark.converse())
		cache.placed++
	}
	for _, turn := range placement.turns {
		turns[turn]["content"] = append(turns[turn]["content"].([]map[string]any), cache.mark.converse())
		cache.placed++
	}
	return nil
}
