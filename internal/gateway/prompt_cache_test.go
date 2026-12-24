package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// cacheChatBody is a canonical request with one mark of each kind, in the
// order the providers require (one-hour entries before five-minute ones):
// a tool (1h), a system part (1h), a user message (default TTL) and a tool
// result part (5m). The unmarked tool and system part stay unmarked.
const cacheChatBody = `{"model":"m","max_tokens":64,
 "tools":[{"type":"function","function":{"name":"one"}},{"type":"function","function":{"name":"two"},"cache_control":{"type":"ephemeral","ttl":"1h"}}],
 "messages":[
  {"role":"system","content":[{"type":"text","text":"rules"},{"type":"text","text":"style","cache_control":{"type":"ephemeral","ttl":"1h"}}]},
  {"role":"user","content":"question","cache_control":{"type":"ephemeral"}},
  {"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"two","arguments":"{}"}}]},
  {"role":"tool","tool_call_id":"call_1","content":[{"type":"text","text":"result","cache_control":{"type":"ephemeral","ttl":"5m"}}]}]}`

func pcBody(t *testing.T, raw string) map[string]json.RawMessage {
	t.Helper()
	var body map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func decodeAny(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func pcJSON(t *testing.T, raw string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestPromptCacheMarksTranslateToMessages(t *testing.T) {
	payload, _, err := anthropicChatRequest(pcBody(t, cacheChatBody), "claude-haiku-5-5", false)
	if err != nil {
		t.Fatal(err)
	}
	got := decodeAny(t, payload)
	for field, want := range map[string]string{
		"tools":    `[{"name":"one","input_schema":{"type":"object","properties":{}}},{"name":"two","input_schema":{"type":"object","properties":{}},"cache_control":{"type":"ephemeral","ttl":"1h"}}]`,
		"system":   `[{"type":"text","text":"rules"},{"type":"text","text":"style","cache_control":{"type":"ephemeral","ttl":"1h"}}]`,
		"messages": `[{"role":"user","content":[{"type":"text","text":"question","cache_control":{"type":"ephemeral"}}]},{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"two","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"result","cache_control":{"type":"ephemeral","ttl":"5m"}}]}]`,
	} {
		if !reflect.DeepEqual(got[field], pcJSON(t, want)) {
			b, _ := json.Marshal(got[field])
			t.Errorf("%s = %s\nwant %s", field, b, want)
		}
	}
	// Without marks a multi-part system message is still one block, as
	// before: the bytes a cache-unaware client sends do not change.
	plain, _, err := anthropicChatRequest(pcBody(t, `{"messages":[{"role":"system","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]},{"role":"user","content":"q"}]}`), "claude-haiku-5-5", false)
	if err != nil || !bytes.Contains(plain, []byte(`"system":[{"text":"a\nb","type":"text"}]`)) || bytes.Contains(plain, []byte("cache_control")) {
		t.Fatalf("unmarked system changed: %s %v", plain, err)
	}
}

func TestPromptCacheMarksTranslateToConverse(t *testing.T) {
	payload, _, err := bedrockRequest(pcBody(t, cacheChatBody), "us.anthropic.claude-haiku-4-5-20251001-v1:0", false)
	if err != nil {
		t.Fatal(err)
	}
	got := decodeAny(t, payload)
	for path, want := range map[string]string{
		"toolConfig.tools": `[{"toolSpec":{"name":"one","inputSchema":{"json":{"type":"object"}}}},{"toolSpec":{"name":"two","inputSchema":{"json":{"type":"object"}}}},{"cachePoint":{"type":"default","ttl":"1h"}}]`,
		"system":           `[{"text":"rules"},{"text":"style"},{"cachePoint":{"type":"default","ttl":"1h"}}]`,
		"messages":         `[{"role":"user","content":[{"text":"question"},{"cachePoint":{"type":"default"}}]},{"role":"assistant","content":[{"toolUse":{"toolUseId":"call_1","name":"two","input":{}}}]},{"role":"user","content":[{"toolResult":{"toolUseId":"call_1","content":[{"text":"result"}]}},{"cachePoint":{"type":"default"}}]}]`,
	} {
		var value any = got
		for _, key := range strings.Split(path, ".") {
			value = value.(map[string]any)[key]
		}
		if !reflect.DeepEqual(value, pcJSON(t, want)) {
			b, _ := json.Marshal(value)
			t.Errorf("%s = %s\nwant %s", path, b, want)
		}
	}
}

func TestPromptCacheMarksRefusedBeforeDispatch(t *testing.T) {
	five := `{"type":"ephemeral"}`
	for name, tc := range map[string]struct{ body, want string }{
		"five points": {`{"messages":[{"role":"system","content":[{"type":"text","text":"a","cache_control":` + five + `},{"type":"text","text":"b","cache_control":` + five + `}]},{"role":"user","content":[{"type":"text","text":"c","cache_control":` + five + `},{"type":"text","text":"d","cache_control":` + five + `}],"cache_control":` + five + `},{"role":"assistant","content":"e","cache_control":` + five + `},{"role":"user","content":"f"}]}`, "at most 4"},
		"1h after 5m": {`{"messages":[{"role":"system","content":[{"type":"text","text":"a","cache_control":` + five + `}]},{"role":"user","content":"b","cache_control":{"type":"ephemeral","ttl":"1h"}}]}`, "ttl 1h must come before"},
		"bad type":    {`{"messages":[{"role":"user","content":"b","cache_control":{"type":"persistent"}}]}`, "cache_control must be"},
		"bad ttl":     {`{"messages":[{"role":"user","content":"b","cache_control":{"type":"ephemeral","ttl":"2h"}}]}`, "cache_control must be"},
		"extra key":   {`{"messages":[{"role":"user","content":"b","cache_control":{"type":"ephemeral","scope":"x"}}]}`, "cache_control must be"},
		"not object":  {`{"messages":[{"role":"user","content":"b","cache_control":"ephemeral"}]}`, "cache_control must be"},
		"empty part":  {`{"messages":[{"role":"user","content":[{"type":"text","text":"","cache_control":` + five + `},{"type":"text","text":"x"}]}]}`, "empty text"},
		"bad tool":    {`{"messages":[{"role":"user","content":"b"}],"tools":[{"type":"function","function":{"name":"f"},"cache_control":{"type":"x"}}]}`, "cache_control must be"},
	} {
		for _, encoder := range []string{"anthropic", "bedrock"} {
			var err error
			if encoder == "anthropic" {
				_, _, err = anthropicChatRequest(pcBody(t, tc.body), "claude-haiku-5-5", false)
			} else {
				_, _, err = bedrockRequest(pcBody(t, tc.body), "anthropic.claude-haiku-5-5", false)
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s on %s: %v, want %q", name, encoder, err, tc.want)
			}
		}
	}
	// null is no mark at all.
	if _, _, err := anthropicChatRequest(pcBody(t, `{"messages":[{"role":"user","content":"b","cache_control":null}]}`), "claude-haiku-5-5", false); err != nil {
		t.Fatal(err)
	}
}

// longConversation is a prompt whose system prompt alone passes a 512-token
// minimum, with a short tool and two earlier turns.
func longConversation(extra string) string {
	system, _ := json.Marshal(strings.Repeat("Follow the house style guide. ", 80))
	return `{"messages":[{"role":"system","content":` + string(system) + `},{"role":"user","content":"first"},{"role":"assistant","content":"answer"},{"role":"user","content":"second"}]` +
		`,"tools":[{"type":"function","function":{"name":"lookup"}}]` + extra + `}`
}

func autoCache(points []string, ttl string, min int) *promptCacheAttempt {
	t := config.Target{Model: "claude-haiku-5-5", PromptCache: &config.PromptCache{Mode: config.PromptCacheAuto, Points: points, TTL: ttl, MinPrefixTokens: min}}
	return promptCacheFor("anthropic", t)
}

func TestPromptCacheAutoPlacesPointsWithinLimits(t *testing.T) {
	// Default points: the tools are too short for 512 tokens on their own,
	// the system prompt makes the prefix long enough, and the history
	// point closes the turn before the final question.
	cache := autoCache(nil, "", 0)
	if cache.minTokens != 512 {
		t.Fatalf("haiku 5.5 minimum %d", cache.minTokens)
	}
	payload, _, err := anthropicChatRequestWith(pcBody(t, longConversation("")), "claude-haiku-5-5", false, cache)
	if err != nil {
		t.Fatal(err)
	}
	got := decodeAny(t, payload)
	mark := map[string]any{"type": "ephemeral", "ttl": "5m"}
	tools := got["tools"].([]any)
	system := got["system"].([]any)
	turns := got["messages"].([]any)
	if tools[0].(map[string]any)["cache_control"] != nil || !reflect.DeepEqual(system[0].(map[string]any)["cache_control"], mark) {
		t.Fatalf("tools/system points: %s", payload)
	}
	if !reflect.DeepEqual(turns[1].(map[string]any)["content"].([]any)[0].(map[string]any)["cache_control"], mark) || bytes.Count(payload, []byte("cache_control")) != 2 || cache.placed != 2 {
		t.Fatalf("history point: placed %d, %s", cache.placed, payload)
	}

	// Every point, one hour: four points, the provider's limit, all 1h.
	cache = autoCache([]string{"last_message", "history", "system", "tools"}, "1h", 1)
	payload, _, err = anthropicChatRequestWith(pcBody(t, longConversation("")), "claude-haiku-5-5", false, cache)
	if err != nil || cache.placed != 4 || bytes.Count(payload, []byte(`"cache_control":{"ttl":"1h","type":"ephemeral"}`)) != 4 {
		t.Fatalf("four points: %d %v %s", cache.placed, err, payload)
	}

	// A prompt below the minimum gets no point; one-turn requests have no
	// history point.
	cache = autoCache(nil, "", 0)
	payload, _, err = anthropicChatRequestWith(pcBody(t, `{"messages":[{"role":"system","content":"short"},{"role":"user","content":"hi"}]}`), "claude-haiku-5-5", false, cache)
	if err != nil || cache.placed != 0 || bytes.Contains(payload, []byte("cache_control")) {
		t.Fatalf("short prompt: %d %v %s", cache.placed, err, payload)
	}

	// The client's own marks win: nothing is added to them.
	cache = autoCache(nil, "", 0)
	marked := strings.Replace(longConversation(""), `{"role":"user","content":"second"}`, `{"role":"user","content":"second","cache_control":{"type":"ephemeral"}}`, 1)
	payload, _, err = anthropicChatRequestWith(pcBody(t, marked), "claude-haiku-5-5", false, cache)
	if err != nil || cache.placed != 0 || bytes.Count(payload, []byte("cache_control")) != 1 {
		t.Fatalf("client marks: %d %v %s", cache.placed, err, payload)
	}

	// Off, or no policy, sends exactly what it sent before.
	before, _, _ := anthropicChatRequest(pcBody(t, longConversation("")), "claude-haiku-5-5", false)
	off := promptCacheFor("anthropic", config.Target{Model: "claude-haiku-5-5", PromptCache: &config.PromptCache{Mode: config.PromptCacheOff, Points: []string{"system"}}})
	if off != nil {
		t.Fatal("off placed points")
	}
	after, _, _ := anthropicChatRequestWith(pcBody(t, longConversation("")), "claude-haiku-5-5", false, off)
	if !bytes.Equal(before, after) || bytes.Contains(before, []byte("cache_control")) {
		t.Fatalf("off changed the request:\n%s\n%s", before, after)
	}
}

func TestPromptCacheAutoOnConverse(t *testing.T) {
	target := config.Target{Model: "us.anthropic.claude-haiku-4-5-20251001-v1:0", PromptCache: &config.PromptCache{Mode: config.PromptCacheAuto, TTL: "1h"}}
	cache := promptCacheFor("bedrock", target)
	if cache == nil || cache.minTokens != 4096 {
		t.Fatalf("Haiku 4.5 on Bedrock: %+v", cache)
	}
	// 4,096 tokens is about 12 KiB at the estimate: this prompt is below.
	payload, _, err := bedrockRequestWith(pcBody(t, longConversation("")), target.Model, false, cache)
	if err != nil || cache.placed != 0 || bytes.Contains(payload, []byte("cachePoint")) {
		t.Fatalf("below the minimum: %d %v", cache.placed, err)
	}
	target.PromptCache.MinPrefixTokens = 100
	cache = promptCacheFor("bedrock", target)
	payload, _, err = bedrockRequestWith(pcBody(t, longConversation("")), target.Model, false, cache)
	if err != nil || cache.placed != 2 {
		t.Fatalf("placed %d %v %s", cache.placed, err, payload)
	}
	got := decodeAny(t, payload)
	point := map[string]any{"cachePoint": map[string]any{"type": "default", "ttl": "1h"}}
	system := got["system"].([]any)
	history := got["messages"].([]any)[1].(map[string]any)["content"].([]any)
	if !reflect.DeepEqual(system[len(system)-1], point) || !reflect.DeepEqual(history[len(history)-1], point) {
		t.Fatalf("converse points: %s", payload)
	}
	// A model the gateway cannot tell is Claude gets no automatic point.
	if promptCacheFor("bedrock", config.Target{Model: "amazon.nova-pro-v1:0", PromptCache: &config.PromptCache{Mode: config.PromptCacheAuto}}) != nil {
		t.Fatal("auto on a non-Claude Bedrock model")
	}
}

func TestPromptCacheRemovedWhereTargetsCannotUseIt(t *testing.T) {
	body := pcBody(t, cacheChatBody)
	claude := config.Target{Model: "anthropic.claude-haiku-5-5"}
	other := config.Target{Model: "model-1"}
	for _, tc := range []struct {
		protocol, ingress string
		target            config.Target
		dropped           bool
	}{
		{"anthropic", "messages", other, false},
		{"bedrock", "chat", claude, false},
		{"bedrock", "chat", other, true},
		{"gemini", "chat", other, true},
		{"cohere", "messages", other, true},
		// A chat client's own field reaches an openai Chat Completions
		// target untouched, as it always did.
		{"openai", "chat", other, false},
		{"openai", "messages", other, true},
		{"openai", "chat", config.Target{Model: "model-1", API: config.TargetAPIResponses}, true},
	} {
		c := &config.Config{Features: map[string]bool{}}
		m := &config.Model{ID: "m", Capabilities: []string{tc.ingress}, Targets: []config.Target{tc.target}}
		out, _, plan := planChatAttempt(c, m, tc.target, tc.protocol, tc.ingress, body)
		carried := bytes.Contains(rawJSON(out), []byte("cache_control"))
		if plan.cacheDropped != tc.dropped || carried == tc.dropped {
			t.Errorf("%s from %s (%s): dropped=%v carried=%v", tc.protocol, tc.ingress, tc.target.Model, plan.cacheDropped, carried)
		}
	}
	// The client's body is never modified.
	if !bytes.Contains(body["messages"], []byte("cache_control")) || !bytes.Contains(body["tools"], []byte("cache_control")) {
		t.Fatal("the client's body lost its marks")
	}
}

// promptCacheServer is translationServer with the target's prompt_cache.
func promptCacheServer(t *testing.T, u *dialectUpstream, ingress, upstream, model string, cache *config.PromptCache) *Server {
	t.Helper()
	s := translationServer(t, u, ingress, upstream)
	c := s.base
	c.Models[0].Targets[0].Model = model
	c.PriceBook[0].ModelID = model
	c.Models[0].Targets[0].PromptCache = cache
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestPromptCacheThroughTheGateway(t *testing.T) {
	u := newDialectUpstream(t)
	messagesBody := `{"model":"m","max_tokens":64,"system":[{"type":"text","text":"rules","cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[{"role":"user","content":"Hi"}],"cache_control":{"type":"ephemeral"}}`

	// Messages ingress to Claude on Bedrock, through the canonical format:
	// the block mark and the automatic (top-level) one, which marks the
	// last block, both arrive; nothing is lossy.
	s := promptCacheServer(t, u, "messages", "bedrock", "anthropic.claude-haiku-5-5", nil)
	got := sendIngress(s, "POST", "/v1/messages", messagesBody)
	call := u.last(t)
	if got.Code != 200 || got.Header().Get("X-Gateway-Translation") != "messages>chat" || strings.Contains(got.Header().Get(translationLossyHeader), "cache_control") ||
		!strings.Contains(call.Raw, `"system":[{"text":"rules"},{"cachePoint":{"ttl":"1h","type":"default"}}]`) ||
		!strings.Contains(call.Raw, `"content":[{"text":"Hi"},{"cachePoint":{"type":"default"}}]`) {
		t.Fatalf("messages>bedrock: %d %q %s", got.Code, got.Header().Get(translationLossyHeader), call.Raw)
	}

	// Messages ingress to an OpenAI target: no mark is sent, and the
	// answer says so.
	s = promptCacheServer(t, u, "messages", "openai", "model-1", nil)
	got = sendIngress(s, "POST", "/v1/messages", messagesBody)
	call = u.last(t)
	if got.Code != 200 || got.Header().Get(translationLossyHeader) != "cache_control" || strings.Contains(call.Raw, "cache_control") {
		t.Fatalf("messages>openai: %d %q %s", got.Code, got.Header().Get(translationLossyHeader), call.Raw)
	}

	// Chat ingress: OpenAI gets the client's body as it was, Gemini loses
	// the mark and says so, Claude receives it.
	chatBody := `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"Hi","cache_control":{"type":"ephemeral"}}]}]}`
	s = promptCacheServer(t, u, "chat", "openai", "model-1", nil)
	got = sendIngress(s, "POST", "/v1/chat/completions", chatBody)
	if call = u.last(t); got.Code != 200 || got.Header().Get(translationLossyHeader) != "" || !strings.Contains(call.Raw, `"cache_control":{"type":"ephemeral"}`) {
		t.Fatalf("chat>openai: %d %q %s", got.Code, got.Header().Get(translationLossyHeader), call.Raw)
	}
	s = promptCacheServer(t, u, "chat", "gemini", "gemini-3-flash", nil)
	got = sendIngress(s, "POST", "/v1/chat/completions", chatBody)
	if call = u.last(t); got.Code != 200 || got.Header().Get(translationLossyHeader) != "cache_control" || strings.Contains(call.Raw, "cache") {
		t.Fatalf("chat>gemini: %d %q %s", got.Code, got.Header().Get(translationLossyHeader), call.Raw)
	}

	// Chat ingress to Claude with automatic points and no client mark.
	long, _ := json.Marshal(strings.Repeat("Follow the house style guide. ", 80))
	s = promptCacheServer(t, u, "chat", "anthropic", "claude-haiku-5-5", &config.PromptCache{Mode: config.PromptCacheAuto, TTL: "1h"})
	got = sendIngress(s, "POST", "/v1/chat/completions", `{"model":"m","messages":[{"role":"system","content":`+string(long)+`},{"role":"user","content":"Hi"}]}`)
	if call = u.last(t); got.Code != 200 || strings.Count(call.Raw, `"cache_control":{"ttl":"1h","type":"ephemeral"}`) != 1 || !strings.Contains(call.Raw, `"system":[{"cache_control"`) {
		t.Fatalf("auto: %d %s", got.Code, call.Raw)
	}

	// A refused mark never reaches the provider.
	before := u.count()
	got = sendIngress(s, "POST", "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"Hi","cache_control":{"type":"ephemeral","ttl":"1d"}}]}`)
	if got.Code != 422 || u.count() != before || !strings.Contains(got.Body.String(), "cache_control must be") {
		t.Fatalf("refusal: %d %s", got.Code, got.Body.String())
	}
}

func TestPromptCacheValuationPricesWritesAndReads(t *testing.T) {
	// The adapter reads the native answer: 10 uncached, 1,000 read, 100
	// written for five minutes and 200 for an hour, 20 output tokens.
	meter := &providerMeter{pinned: "claude-haiku-5-5"}
	anthropicMeasure(meter, []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-haiku-5-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn",
	 "usage":{"input_tokens":10,"cache_read_input_tokens":1000,"cache_creation_input_tokens":300,"cache_creation":{"ephemeral_5m_input_tokens":100,"ephemeral_1h_input_tokens":200},"output_tokens":20}}`))
	_, tokens, ok := meter.result()
	want := config.QuotaTokens{Input: 1310, Output: 20, CacheRead: 1000, CacheWrite: 100, CacheWrite1h: 200}
	if !ok || tokens != want {
		t.Fatalf("meter %+v %v", tokens, ok)
	}
	// Input $1, output $5, read $0.10, write $1.25 (5m) and $2 (1h) per
	// million: 10 + 100 + 125 + 400 + 100 = 735 micro-dollars.
	rate := &store.RateSnapshot{Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "5", CacheReadPerMillion: "0.1", CacheWritePerMillion: "1.25", CacheWrite1hPerMillion: "2"}
	v := store.EvaluateUsage(store.UsageEvent{Status: 200, Tokens: &tokens}, rate, "")
	if v.State != "known" || v.AmountUSD == nil || strings.TrimRight(*v.AmountUSD, "0") != "0.000735" {
		t.Fatalf("valuation %+v", v)
	}
	// Estimate the missing one-hour cache write price at the base input rate.
	rate.CacheWrite1hPerMillion = ""
	if v := store.EvaluateUsage(store.UsageEvent{Status: 200, Tokens: &tokens}, rate, ""); v.State != "estimated" || v.Reason != "nearest_field_estimate" {
		t.Fatalf("missing 1h price %+v", v)
	} else {
		exactAmount(t, v.AmountUSD, "0.000535")
	}
	// Converse reports the split in cacheDetails.
	meter = &providerMeter{pinned: "anthropic.claude-haiku-5-5"}
	bedrockMeasure(meter, []byte(`{"output":{"message":{"role":"assistant","content":[{"text":"ok"}]}},"stopReason":"end_turn",
	 "usage":{"inputTokens":10,"outputTokens":20,"cacheReadInputTokens":1000,"cacheWriteInputTokens":300,"cacheDetails":[{"ttl":"5m","inputTokens":100},{"ttl":"1h","inputTokens":200}],"totalTokens":1330}}`))
	if _, tokens, ok = meter.result(); !ok || tokens != want {
		t.Fatalf("converse meter %+v %v", tokens, ok)
	}
}

func TestPromptCacheQuotaProfileAcceptsMarks(t *testing.T) {
	c := &config.Config{Features: map[string]bool{}}
	parse := func(raw string) map[string]any {
		body, err := quotaJSONObject([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	ok := `{"model":"m","max_tokens":9,"messages":[{"role":"system","content":[{"type":"text","text":"r","cache_control":{"type":"ephemeral","ttl":"1h"}}]},{"role":"user","content":"q","cache_control":{"type":"ephemeral"}},{"role":"tool","tool_call_id":"c","content":"x","cache_control":{"type":"ephemeral"}}],"tools":[{"type":"function","function":{"name":"f"},"cache_control":{"type":"ephemeral"}}]}`
	if _, _, reason := quotaChatRequest(c, parse(ok), true, false); reason != "" {
		t.Fatalf("marked request refused: %s", reason)
	}
	for _, bad := range []string{
		`{"model":"m","max_tokens":9,"messages":[{"role":"user","content":"q","cache_control":{"type":"ephemeral","ttl":"2h"}}]}`,
		`{"model":"m","max_tokens":9,"messages":[{"role":"user","content":[{"type":"text","text":"q","cache_control":{"type":"other"}}]}]}`,
		`{"model":"m","max_tokens":9,"messages":[{"role":"user","content":"q"}],"tools":[{"type":"function","function":{"name":"f"},"cache_control":{"type":"ephemeral","x":1}}]}`,
	} {
		if _, _, reason := quotaChatRequest(c, parse(bad), true, false); reason == "" {
			t.Fatalf("unpriceable mark accepted: %s", bad)
		}
	}
}

// The request event reads the cache writes of a translated Claude
// answer from the canonical usage, as it reads a native one.
func TestPromptCacheWritesReachTheRequestEvent(t *testing.T) {
	for raw, want := range map[string]int64{
		`{"prompt_tokens":14024,"completion_tokens":6,"prompt_tokens_details":{"cached_tokens":0,"cache_creation_tokens":14013}}`: 14013,
		`{"input_tokens":11,"cache_creation_input_tokens":300,"output_tokens":6}`:                                                 300,
		`{"input_tokens":10,"input_tokens_details":{"cached_tokens":4,"cache_write_tokens":6},"output_tokens":5}`:                 6,
	} {
		if _, write := detailTokens(json.RawMessage(raw)); write == nil || *write != want {
			t.Errorf("%s: %v", raw, write)
		}
	}
	if _, write := detailTokens(json.RawMessage(`{"prompt_tokens":10,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":4}}`)); write != nil {
		t.Fatalf("an unreported write became %d", *write)
	}
}

// Regression: on an OpenAI Chat Completions passthrough a mark reaches
// a server whose writes carry no time to live, so a one-hour write would
// settle as a five-minute one. Valuation and the budget profile keep such a
// request out; a Claude target, whose answer splits writes, keeps it in.
func TestPromptCacheMarksPricedOnlyOnClaude(t *testing.T) {
	marked := []byte(`{"model":"m","max_tokens":9,"messages":[{"role":"user","content":"hi","cache_control":{"type":"ephemeral","ttl":"1h"}}]}`)
	openai := &config.Provider{ID: "up", Protocol: "openai"}
	anthropic := &config.Provider{ID: "up", Protocol: "anthropic"}
	bedrock := &config.Provider{ID: "up", Protocol: "bedrock"}
	if !cacheMarksUnpriced(openai, "gpt-5", marked) || cacheMarksUnpriced(anthropic, "claude-haiku-5-5", marked) ||
		cacheMarksUnpriced(bedrock, "anthropic.claude-haiku-5-5", marked) || cacheMarksUnpriced(openai, "gpt-5", []byte(`{"messages":[{"role":"user","content":"cache_control"}]}`)) ||
		!cacheMarksUnpriced(openai, "gpt-5", []byte(`{"input":[{"role":"user","content":[{"type":"input_text","text":"hi","cache_control":{"type":"ephemeral","ttl":"1h"}}]}]}`)) {
		t.Fatal("valuation of cache marks by target")
	}
	for protocol, want := range map[string]string{"openai": "text_messages_only", "anthropic": ""} {
		c := &config.Config{Features: map[string]bool{}, Providers: []config.Provider{{ID: "up", Protocol: protocol, BaseURL: "https://example.org/v1"}}}
		m := &config.Model{ID: "m", Targets: []config.Target{{Provider: "up", Model: "claude-haiku-5-5"}}}
		if _, reason := quotaProfileWire(c, m, "chat", marked, nil); reason != want {
			t.Errorf("%s budget profile: %q, want %q", protocol, reason, want)
		}
	}
	// A translated Messages request to an OpenAI target loses its marks
	// before the call, so its quota payload has none either, policy flag
	// off or on.
	c := &config.Config{Features: map[string]bool{}, Providers: []config.Provider{{ID: "up", Protocol: "openai"}}}
	m := &config.Model{ID: "m", Targets: []config.Target{{Provider: "up", Model: "gpt-5"}}}
	body := pcBody(t, string(marked))
	if got := quotaPolicyPayload(c, m, "messages", false, body, marked); bytes.Contains(got, []byte("cache_control")) {
		t.Fatalf("messages quota payload kept marks: %s", got)
	}
	if got := quotaPolicyPayload(c, m, "chat", false, body, marked); !bytes.Equal(got, marked) {
		t.Fatalf("chat passthrough quota payload changed: %s", got)
	}
}

// Regressions on the Messages ingress: a mark inside a tool result, on
// an assistant text block and on a tool call each keep the nearest point,
// and a mark on empty text is refused.
func TestPromptCacheMessagesMarksKeepTheirPlace(t *testing.T) {
	decode := func(raw string) ([]map[string]any, error) {
		chat, _, err := decodeMessagesRequest(pcBody(t, raw), lossNotes{})
		if err != nil {
			return nil, err
		}
		var messages []map[string]any
		json.Unmarshal(chat["messages"], &messages)
		return messages, nil
	}
	h, five := `{"type":"ephemeral","ttl":"1h"}`, `{"type":"ephemeral"}`
	messages, err := decode(`{"max_tokens":9,"messages":[
	 {"role":"user","content":"q"},
	 {"role":"assistant","content":[{"type":"text","text":"a","cache_control":` + h + `},{"type":"text","text":"b"},{"type":"tool_use","id":"t1","name":"f","input":{},"cache_control":` + five + `}]},
	 {"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"r","cache_control":` + five + `}]}]}]}`)
	if err != nil {
		t.Fatal(err)
	}
	assistant, tool := messages[1], messages[2]
	if !reflect.DeepEqual(assistant["content"], pcJSON(t, `[{"type":"text","text":"a","cache_control":`+h+`},{"type":"text","text":"b"}]`)) ||
		!reflect.DeepEqual(assistant["cache_control"], pcJSON(t, five)) || !reflect.DeepEqual(tool["cache_control"], pcJSON(t, five)) {
		t.Fatalf("marks moved: %v", messages)
	}
	// Through the Messages encoder the 1h mark stays on "a", the 5m one on
	// the tool call: order and count as the client sent them.
	canonical := map[string]json.RawMessage{"messages": rawJSON(messages)}
	payload, _, err := anthropicChatRequest(canonical, "claude-haiku-5-5", false)
	if err != nil || !bytes.Contains(payload, []byte(`{"cache_control":{"ttl":"1h","type":"ephemeral"},"text":"a","type":"text"},{"text":"b","type":"text"},{"cache_control":{"type":"ephemeral"},"id":"t1"`)) {
		t.Fatalf("encoded %v %s", err, payload)
	}
	// Without a mark, the assistant text stays one string, as before.
	if messages, _ = decode(`{"max_tokens":9,"messages":[{"role":"user","content":"q"},{"role":"assistant","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}]}`); messages[1]["content"] != "ab" {
		t.Fatalf("unmarked assistant %v", messages[1])
	}
	for _, raw := range []string{
		`{"max_tokens":9,"system":[{"type":"text","text":"","cache_control":` + five + `}],"messages":[{"role":"user","content":"q"}]}`,
		`{"max_tokens":9,"messages":[{"role":"user","content":[{"type":"text","text":"","cache_control":` + five + `},{"type":"text","text":"q"}]}]}`,
	} {
		if _, err := decode(raw); err == nil || !strings.Contains(err.Error(), "empty text") {
			t.Errorf("empty marked block: %v", err)
		}
	}
	// A message-level mark on a message that ends in empty text, or has no
	// content, is refused by both encoders before the call.
	for _, raw := range []string{
		`{"messages":[{"role":"user","content":[{"type":"text","text":"q"},{"type":"text","text":""}],"cache_control":` + five + `}]}`,
		`{"messages":[{"role":"system","content":"","cache_control":` + five + `},{"role":"user","content":"q"}]}`,
		`{"messages":[{"role":"system","content":[{"type":"text","text":"","cache_control":` + five + `}]},{"role":"user","content":"q"}]}`,
	} {
		_, _, aerr := anthropicChatRequest(pcBody(t, raw), "claude-haiku-5-5", false)
		_, _, berr := bedrockRequest(pcBody(t, raw), "anthropic.claude-haiku-5-5", false)
		if aerr == nil || berr == nil || !strings.Contains(aerr.Error(), "empty") || !strings.Contains(berr.Error(), "empty") {
			t.Errorf("%s: %v / %v", raw, aerr, berr)
		}
	}
}
