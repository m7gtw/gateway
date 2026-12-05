package gateway

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// agentShape reads the recording of a real coding-agent task through the
// gateway: each call is the request the client sent and what the
// provider answered (stream events, or one JSON body), with every text,
// name, schema and identifier replaced by a placeholder. Only the shape
// is the client's and the provider's.
func agentShape(t *testing.T, file string, calls int) (requests, streams, answers map[int]string) {
	t.Helper()
	f, err := os.Open("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	requests, streams, answers = map[int]string{}, map[int]string{}, map[int]string{}
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var line struct {
			Call int             `json:"call"`
			Kind string          `json:"kind"`
			Body json.RawMessage `json:"body"`
		}
		if err := json.Unmarshal(lines.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		switch line.Kind {
		case "request":
			requests[line.Call] = string(line.Body)
		case "event":
			data := string(line.Body)
			if data == `"[DONE]"` {
				data = "[DONE]"
			}
			streams[line.Call] += sseEvent("", data)
		case "response":
			answers[line.Call] = string(line.Body)
		default:
			t.Fatalf("recording line kind %q", line.Kind)
		}
	}
	if len(requests) != calls || len(streams)+len(answers) != calls {
		t.Fatalf("recording %s: %d requests, %d streams, %d answers", file, len(requests), len(streams), len(answers))
	}
	return requests, streams, answers
}

// agentStream measures one recorded stream the way a budgeted call is:
// the budget's measurement and the valuation's, which must agree.
func agentStream(t *testing.T, profile, model, stream string, responseModels ...string) (budget, valued config.QuotaTokens) {
	t.Helper()
	q, v := agentObserve(profile, model, stream, responseModels...)
	if !q.responseValid || q.measured == nil || v.reason != "" || v.tokens == nil {
		t.Fatalf("budget valid=%v, valuation reason %q", q.responseValid, v.reason)
	}
	return *q.measured, *v.tokens
}

// agentObserve runs one stream through the budget's observation and the
// valuation's, and returns both for the caller to judge.
func agentObserve(profile, model, stream string, responseModels ...string) (*quotaRequest, *valuationAttempt) {
	q := &quotaRequest{profile: profile, reservation: &store.QuotaReservation{UpstreamModel: model, Rate: &config.QuotaRate{Model: model, ResponseModels: responseModels}}}
	o := newStreamUsageObserver(profile)
	o.quota = &quotaStreamObservation{request: q}
	rate := &store.RateSnapshot{ModelID: model, Unit: "per_million_text_tokens", InputPerMillion: "0.1", OutputPerMillion: "0.5", CacheReadPerMillion: "0.01", CacheWritePerMillion: "0.125", CacheWrite1hPerMillion: "0.2"}
	o.valuation = &valuationAttempt{rate: rate, snapshot: func(dated string) (*store.RateSnapshot, string) {
		snapshot := *rate
		snapshot.ModelID = dated
		return &snapshot, ""
	}}
	o.write([]byte(stream))
	o.finish("")
	return q, o.valuation
}

// agentUnmeasured holds each edit of a measured stream to an answer that
// neither the budget nor the valuation takes as proven.
func agentUnmeasured(t *testing.T, profile, model, stream string, edits map[string][2]string, responseModels ...string) {
	t.Helper()
	for name, edit := range edits {
		changed := strings.Replace(stream, edit[0], edit[1], 1)
		if changed == stream {
			t.Fatalf("%s: the case does not change the stream", name)
		}
		q, v := agentObserve(profile, model, changed, responseModels...)
		if q.responseValid {
			t.Errorf("%s: the budget measured it", name)
		}
		if v.reason == "" && v.tokens != nil {
			t.Errorf("%s: the valuation measured it", name)
		}
	}
}

// agentRefused holds each edit of an admitted request to a refusal: what
// the profile cannot bound stays out, one variant at a time.
func agentRefused(t *testing.T, request string, admit func(string) string, edits map[string][2]string) {
	t.Helper()
	for name, edit := range edits {
		changed := strings.Replace(request, edit[0], edit[1], 1)
		if changed == request {
			t.Fatalf("%s: the case does not change the request", name)
		}
		if admit(changed) == "" {
			t.Errorf("%s: admitted", name)
		}
	}
}

// Codex CLI under a budget (codex-cli 0.163.0, gpt-5.4-mini over the
// Responses API, 2026-11-27, web search disabled in the client). The client
// sends no output limit: the request is refused as sent and admitted with
// the limit the target's max_output_tokens gives it. Both calls of the
// recorded task are then measured at the tokens the valuation prices.
func TestCodexIsAdmittedAndMeasuredUnderABudget(t *testing.T) {
	requests, streams, _ := agentShape(t, "codex_responses_shape.jsonl", 2)
	cfg := validatorQuotaConfig()
	admit := func(request string) string {
		body := decodeNumbers(t, request)
		body["max_output_tokens"] = json.Number("4096")
		output, _, reason := quotaResponsesRequest(cfg, body)
		if reason == "" && output != 4096 {
			t.Fatalf("output %d", output)
		}
		return reason
	}
	want := map[int]config.QuotaTokens{
		1: {Input: 7415, Output: 114, ServiceTier: "default"},
		2: {Input: 7575, Output: 5, CacheRead: 7296, ServiceTier: "default"},
	}
	for call := 1; call <= 2; call++ {
		if _, _, reason := quotaResponsesRequest(cfg, decodeNumbers(t, requests[call])); reason != "output_limit_required" {
			t.Fatalf("call %d without a limit: reason %q", call, reason)
		}
		if reason := admit(requests[call]); reason != "" {
			t.Fatalf("call %d: budget reason %q", call, reason)
		}
		if got := valuationRequestProfile("responses", []byte(requests[call]), false); got != "" {
			t.Fatalf("call %d: valuation reason %q", call, got)
		}
		budget, valued := agentStream(t, "responses", "gpt-5.4-mini", streams[call], "gpt-5.4-mini-2026-03-17")
		if budget != want[call] || valued != want[call] {
			t.Errorf("call %d: budget %+v, valuation %+v, want %+v", call, budget, valued, want[call])
		}
	}
	// A namespace's members are framed like top-level function tools.
	_, grouped, _ := quotaResponsesRequest(cfg, func() map[string]any {
		b := decodeNumbers(t, requests[1])
		b["max_output_tokens"] = json.Number("4096")
		return b
	}())
	if tools := decodeNumbers(t, requests[1])["tools"].([]any); grouped.items < len(tools)+5 {
		t.Errorf("framed items %d for %d tools and a namespace of five", grouped.items, len(tools))
	}
	agentRefused(t, requests[2], admit, map[string][2]string{
		"the client's web search":              {`"tools":[`, `"tools":[{"type":"web_search","external_web_access":false},`},
		"a namespace inside a namespace":       {`"tools":[{"description":"d","name":"tool_6"`, `"tools":[{"type":"namespace","name":"inner","tools":[{"type":"function","name":"f","parameters":{"type":"object"}}]},{"description":"d","name":"tool_6"`},
		"a hosted tool inside a namespace":     {`"tools":[{"description":"d","name":"tool_6"`, `"tools":[{"type":"web_search"},{"description":"d","name":"tool_6"`},
		"metadata that is not flat":            {`"client_metadata":{`, `"client_metadata":{"nested":{"a":"b"},`},
		"log probabilities sent back":          {`"logprobs":[]`, `"logprobs":[{"token":"x","logprob":-0.1}]`},
		"a phase on a user message":            {`"role":"user"`, `"role":"user","phase":"commentary"`},
		"an unknown phase":                     {`"phase":"commentary"`, `"phase":"analysis"`},
		"stored state":                         {`"store":false`, `"store":false,"previous_response_id":"resp_1"`},
		"a reasoning summary no one documents": {`"summary":"auto"`, `"summary":"everything"`},
	})
	// A namespace's members count toward the tool ceiling of the settings.
	if _, tools, _ := quotaShape("responses", decodeNumbers(t, requests[1])); tools != len(decodeNumbers(t, requests[1])["tools"].([]any))+5 {
		t.Errorf("tools counted for the settings: %d", tools)
	}
}

// Gemini CLI under a budget (@google/gemini-cli 0.71.1 in API key
// mode, gemini-3.5-flash-lite on Vertex AI, 2026-11-27). The client sends
// no output limit of its own: the recording was made with the limit its
// settings give the model (modelConfigs.customOverrides), and the same
// request without it is refused. Thoughts shown in the stream are output.
func TestGeminiCLIIsAdmittedAndMeasuredUnderABudget(t *testing.T) {
	requests, streams, _ := agentShape(t, "gemini_cli_generate_shape.jsonl", 2)
	admit := func(request string) string {
		output, _, reason := quotaGeminiRequest(decodeNumbers(t, request))
		if reason == "" && output != 4096 {
			t.Fatalf("output %d", output)
		}
		return reason
	}
	want := map[int]config.QuotaTokens{
		1: {Input: 10034, Output: 534},
		2: {Input: 10591, Output: 29, CacheRead: 9458},
	}
	for call := 1; call <= 2; call++ {
		if reason := admit(requests[call]); reason != "" {
			t.Fatalf("call %d: budget reason %q", call, reason)
		}
		if got := valuationRequestProfile("generate_content", []byte(requests[call]), false); got != "" {
			t.Fatalf("call %d: valuation reason %q", call, got)
		}
		budget, valued := agentStream(t, "generate_content", "gemini-3.5-flash-lite", streams[call])
		if budget != want[call] || valued != want[call] {
			t.Errorf("call %d: budget %+v, valuation %+v, want %+v", call, budget, valued, want[call])
		}
	}
	agentRefused(t, requests[2], admit, map[string][2]string{
		"no output limit":            {`"maxOutputTokens":4096,`, ``},
		"an unknown thinking level":  {`"thinkingLevel":"HIGH"`, `"thinkingLevel":"EXTREME"`},
		"an unknown thinking field":  {`"includeThoughts":true`, `"includeThoughts":true,"thinkingMode":"deep"`},
		"a thinking budget in words": {`"includeThoughts":true`, `"includeThoughts":true,"thinkingBudget":"all"`},
		"a built-in tool":            {`"tools":[`, `"tools":[{"googleSearch":{}},`},
		"a thought the client wrote": {`{"text":"x"}`, `{"text":"x","thought":true}`},
	})
	// A chunk that names only the tier is not a count: the counts must
	// still come, the tiers must agree, and a mark on a thought is a flag.
	agentUnmeasured(t, "generate_content", "gemini-3.5-flash-lite", streams[2], map[string][2]string{
		"no counts on the last chunk": {`"usageMetadata":{"cacheTokensDetails"`, `"usageMetadata":{"trafficType":"ON_DEMAND"},"dropped":{"cacheTokensDetails"`},
		"a tier named twice":          {`"usageMetadata":{"trafficType":"ON_DEMAND"}`, `"usageMetadata":{"trafficType":"ON_DEMAND_FLEX"}`},
		"an unknown tier":             {`"usageMetadata":{"trafficType":"ON_DEMAND"}`, `"usageMetadata":{"trafficType":"SOMETHING_NEW"}`},
	})
	agentUnmeasured(t, "generate_content", "gemini-3.5-flash-lite", streams[1], map[string][2]string{
		"a thought mark that is no flag": {`"thought":true`, `"thought":"yes"`},
	})
	// Plain on-demand traffic names no tier by itself: a finishing chunk
	// that adds the tier is measured at it, not refused as a conflict.
	tiered := strings.Replace(streams[1], `"totalTokenCount":10568,"trafficType":"ON_DEMAND"`, `"serviceTier":"priority","totalTokenCount":10568,"trafficType":"ON_DEMAND"`, 1)
	if tiered == streams[1] {
		t.Fatal("the tier case does not change the stream")
	}
	if q, v := agentObserve("generate_content", "gemini-3.5-flash-lite", tiered); !q.responseValid || q.measured == nil || q.measured.ServiceTier != "priority" || v.reason != "" || v.tokens == nil || v.tokens.ServiceTier != "priority" {
		t.Errorf("a tier named on the finishing chunk: budget valid=%v %+v, valuation reason %q %+v", q.responseValid, q.measured, v.reason, v.tokens)
	}
}

// OpenCode under a budget on the Messages API (opencode-ai 1.19.6,
// claude-haiku-5-5, 2026-11-27): its title call and the two calls of the
// task. Beyond what Claude Code sends, it binds thinking blocks to the
// conversation (block_binding) and streams tool inputs eagerly.
func TestOpenCodeMessagesIsAdmittedAndMeasuredUnderABudget(t *testing.T) {
	requests, streams, _ := agentShape(t, "opencode_messages_shape.jsonl", 3)
	cfg := validatorQuotaConfig()
	admit := func(request string) string {
		output, _, reason := quotaMessagesRequest(cfg, decodeNumbers(t, request))
		if reason == "" && output != 32000 {
			t.Fatalf("output %d", output)
		}
		return reason
	}
	want := map[int]config.QuotaTokens{
		1: {Input: 815, Output: 11, CacheWrite: 811},
		2: {Input: 10493, Output: 80, CacheWrite: 10489},
		3: {Input: 10587, Output: 3, CacheRead: 10489, CacheWrite: 96},
	}
	for call := 1; call <= 3; call++ {
		if reason := admit(requests[call]); reason != "" {
			t.Fatalf("call %d: budget reason %q", call, reason)
		}
		if got := valuationRequestProfile("messages", []byte(requests[call]), false); got != "" {
			t.Fatalf("call %d: valuation reason %q", call, got)
		}
		budget, valued := agentStream(t, "messages", "claude-haiku-5-5", streams[call])
		if budget != want[call] || valued != want[call] {
			t.Errorf("call %d: budget %+v, valuation %+v, want %+v", call, budget, valued, want[call])
		}
	}
	agentRefused(t, requests[2], admit, map[string][2]string{
		"an unknown binding behavior": {`"prefix_mismatch_behavior":"drop_block"`, `"prefix_mismatch_behavior":"rewrite"`},
		"an unknown binding field":    {`"prefix_mismatch_behavior":"drop_block"`, `"prefix_mismatch_behavior":"drop_block","scope":"account"`},
		"eager streaming in words":    {`"eager_input_streaming":true`, `"eager_input_streaming":"always"`},
	})
}

// OpenCode under a budget on Chat Completions (opencode-ai 1.19.6
// through its OpenAI-compatible provider, gpt-5.4-mini, 2026-11-27). It
// sends max_tokens with a reasoning effort, which the profile refuses on
// an OpenAI-compatible target (a model may reason past max_tokens): the
// target's request_overrides rename the limit, as the recording was made.
func TestOpenCodeChatIsAdmittedUnderABudget(t *testing.T) {
	requests, streams, _ := agentShape(t, "opencode_chat_shape.jsonl", 3)
	cfg := validatorQuotaConfig()
	admit := func(request string) string {
		body := decodeNumbers(t, request)
		delete(body, "max_tokens")
		body["max_completion_tokens"] = json.Number("4096")
		output, estimate, reason := quotaChatRequest(cfg, body, false, false)
		if reason == "" && (output != 4096 || !estimate.completionLimit) {
			t.Fatalf("output %d, completion limit %v", output, estimate.completionLimit)
		}
		return reason
	}
	for call := 1; call <= 3; call++ {
		if _, estimate, reason := quotaChatRequest(cfg, decodeNumbers(t, requests[call]), false, false); reason != "" || estimate.completionLimit {
			t.Fatalf("call %d as sent: reason %q, completion limit %v", call, reason, estimate.completionLimit)
		}
		if reason := admit(requests[call]); reason != "" {
			t.Fatalf("call %d: budget reason %q", call, reason)
		}
		if got := valuationRequestProfile("chat", []byte(requests[call]), false); got != "" {
			t.Fatalf("call %d: valuation reason %q", call, got)
		}
	}
	// The title call has no tools and no effort: it is served by Chat
	// Completions itself and measured from the stream the client reads.
	// The task's calls go to the Responses API (api: auto) and are
	// measured by the adapter from the provider's own answer.
	want := config.QuotaTokens{Input: 545, Output: 6, ServiceTier: "default"}
	if budget, valued := agentStream(t, "chat", "gpt-5.4-mini", streams[1], "gpt-5.4-mini-2026-03-17"); budget != want || valued != want {
		t.Errorf("title call: budget %+v, valuation %+v, want %+v", budget, valued, want)
	}
}

// Pi under a budget (@mariozechner/pi-coding-agent 0.73.1,
// 2026-11-27) on its three APIs. Each recording is one task of two calls.
// pi sends an output limit on every call; on Messages its tools stream
// their input eagerly, and on Responses it hands the reasoning item back
// as it came, with its empty content list.
func TestPiIsAdmittedAndMeasuredUnderABudget(t *testing.T) {
	cfg := validatorQuotaConfig()
	t.Run("messages", func(t *testing.T) {
		requests, streams, _ := agentShape(t, "pi_messages_shape.jsonl", 2)
		want := map[int]config.QuotaTokens{
			1: {Input: 2126, Output: 78, CacheWrite: 2122},
			2: {Input: 2234, Output: 3, CacheRead: 2122, CacheWrite: 110},
		}
		for call := 1; call <= 2; call++ {
			if output, _, reason := quotaMessagesRequest(cfg, decodeNumbers(t, requests[call])); reason != "" || output != 8192 {
				t.Fatalf("call %d: budget reason %q, output %d", call, reason, output)
			}
			if got := valuationRequestProfile("messages", []byte(requests[call]), false); got != "" {
				t.Fatalf("call %d: valuation reason %q", call, got)
			}
			if budget, valued := agentStream(t, "messages", "claude-haiku-5-5", streams[call]); budget != want[call] || valued != want[call] {
				t.Errorf("call %d: budget %+v, valuation %+v, want %+v", call, budget, valued, want[call])
			}
		}
	})
	t.Run("responses", func(t *testing.T) {
		requests, streams, _ := agentShape(t, "pi_responses_shape.jsonl", 2)
		admit := func(request string) string {
			output, _, reason := quotaResponsesRequest(cfg, decodeNumbers(t, request))
			if reason == "" && output != 8192 {
				t.Fatalf("output %d", output)
			}
			return reason
		}
		want := map[int]config.QuotaTokens{
			1: {Input: 1021, Output: 44, ServiceTier: "default"},
			2: {Input: 1083, Output: 5, ServiceTier: "default"},
		}
		for call := 1; call <= 2; call++ {
			if reason := admit(requests[call]); reason != "" {
				t.Fatalf("call %d: budget reason %q", call, reason)
			}
			if got := valuationRequestProfile("responses", []byte(requests[call]), false); got != "" {
				t.Fatalf("call %d: valuation reason %q", call, got)
			}
			if budget, valued := agentStream(t, "responses", "gpt-5.4-mini", streams[call], "gpt-5.4-mini-2026-03-17"); budget != want[call] || valued != want[call] {
				t.Errorf("call %d: budget %+v, valuation %+v, want %+v", call, budget, valued, want[call])
			}
		}
		agentRefused(t, requests[2], admit, map[string][2]string{
			"reasoning text handed back":        {`{"content":[],"encrypted_content"`, `{"content":[{"type":"reasoning_text","text":"x"}],"encrypted_content"`},
			"reasoning by its ID alone":         {`"encrypted_content":"c2ln",`, ``},
			"reasoning content that is no list": {`{"content":[],"encrypted_content"`, `{"content":"x","encrypted_content"`},
		})
	})
	t.Run("chat", func(t *testing.T) {
		// Recorded on an alias whose target is api: auto, so both calls
		// (function tools with an effort) went to the Responses API and
		// were measured by the adapter; the requests are held to the
		// chat profile as pi sent them.
		requests, _, _ := agentShape(t, "pi_chat_shape.jsonl", 2)
		for call := 1; call <= 2; call++ {
			output, estimate, reason := quotaChatRequest(cfg, decodeNumbers(t, requests[call]), true, false)
			if reason != "" || output != 8192 || !estimate.completionLimit {
				t.Fatalf("call %d: budget reason %q, output %d, completion limit %v", call, reason, output, estimate.completionLimit)
			}
			if got := valuationRequestProfile("chat", []byte(requests[call]), false); got != "" {
				t.Fatalf("call %d: valuation reason %q", call, got)
			}
		}
	})
}

// Grok CLI under a budget (@xai-official/grok 1.0.92 with custom
// models, 2026-11-27) on its three backends. The recordings were made with
// max_completion_tokens set on the client's model; without it the client
// asks for 128,000 output tokens, which is reserved as asked.
func TestGrokCLIIsAdmittedAndMeasuredUnderABudget(t *testing.T) {
	cfg := validatorQuotaConfig()
	t.Run("messages", func(t *testing.T) {
		// The title call (a forced tool, on the client's own helper model
		// name) and two calls of the task. The turn summary the headless
		// client starts as it exits is cut before it ends, and is not in
		// the recording: a cut stream proves no usage.
		requests, streams, _ := agentShape(t, "grok_cli_messages_shape.jsonl", 3)
		admit := func(request string) string {
			_, _, reason := quotaMessagesRequest(cfg, decodeNumbers(t, request))
			return reason
		}
		want := map[int]config.QuotaTokens{
			1: {Input: 705, Output: 50, CacheWrite: 686},
			2: {Input: 16639, Output: 123, CacheWrite: 16635},
			3: {Input: 16776, Output: 3, CacheRead: 16635, CacheWrite: 139},
		}
		for call := 1; call <= 3; call++ {
			if reason := admit(requests[call]); reason != "" {
				t.Fatalf("call %d: budget reason %q", call, reason)
			}
			if got := valuationRequestProfile("messages", []byte(requests[call]), false); got != "" {
				t.Fatalf("call %d: valuation reason %q", call, got)
			}
			if budget, valued := agentStream(t, "messages", "claude-haiku-5-5", streams[call]); budget != want[call] || valued != want[call] {
				t.Errorf("call %d: budget %+v, valuation %+v, want %+v", call, budget, valued, want[call])
			}
		}
		// The client's own default limit is reserved as it is asked.
		if output, _, reason := quotaMessagesRequest(cfg, decodeNumbers(t, strings.Replace(requests[2], `"max_tokens":8192`, `"max_tokens":128000`, 1))); reason != "" || output != 128000 {
			t.Errorf("the client's default limit: reason %q, output %d", reason, output)
		}
	})
	t.Run("responses", func(t *testing.T) {
		requests, streams, _ := agentShape(t, "grok_cli_responses_shape.jsonl", 2)
		want := map[int]config.QuotaTokens{
			1: {Input: 9023, Output: 28, ServiceTier: "default"},
			2: {Input: 9074, Output: 5, CacheRead: 8960, ServiceTier: "default"},
		}
		for call := 1; call <= 2; call++ {
			if output, _, reason := quotaResponsesRequest(cfg, decodeNumbers(t, requests[call])); reason != "" || output != 8192 {
				t.Fatalf("call %d: budget reason %q, output %d", call, reason, output)
			}
			if got := valuationRequestProfile("responses", []byte(requests[call]), false); got != "" {
				t.Fatalf("call %d: valuation reason %q", call, got)
			}
			if budget, valued := agentStream(t, "responses", "gpt-5.4-mini", streams[call], "gpt-5.4-mini-2026-03-17"); budget != want[call] || valued != want[call] {
				t.Errorf("call %d: budget %+v, valuation %+v, want %+v", call, budget, valued, want[call])
			}
		}
	})
	t.Run("chat", func(t *testing.T) {
		// Two calls of the task. The assistant message handed back names
		// the model that wrote it (model_id).
		requests, streams, _ := agentShape(t, "grok_cli_chat_shape.jsonl", 2)
		admit := func(request string) string {
			output, _, reason := quotaChatRequest(cfg, decodeNumbers(t, request), false, false)
			if reason == "" && output != 8192 {
				t.Fatalf("output %d", output)
			}
			return reason
		}
		want := map[int]config.QuotaTokens{
			1: {Input: 9146, Output: 27, CacheRead: 4608, ServiceTier: "default"},
			2: {Input: 9196, Output: 4, CacheRead: 9088, ServiceTier: "default"},
		}
		for call := 1; call <= 2; call++ {
			if reason := admit(requests[call]); reason != "" {
				t.Fatalf("call %d: budget reason %q", call, reason)
			}
			if got := valuationRequestProfile("chat", []byte(requests[call]), false); got != "" {
				t.Fatalf("call %d: valuation reason %q", call, got)
			}
			if budget, valued := agentStream(t, "chat", "gpt-5.4-mini", streams[call], "gpt-5.4-mini-2026-03-17"); budget != want[call] || valued != want[call] {
				t.Errorf("call %d: budget %+v, valuation %+v, want %+v", call, budget, valued, want[call])
			}
		}
		agentRefused(t, requests[2], admit, map[string][2]string{
			"a model label that is no text": {`"model_id":"x"`, `"model_id":{"provider":"x"}`},
			"a model label on a user turn":  {`"role":"user"`, `"role":"user","model_id":"x"`},
		})
	})
}

// An open point with Claude Code, reproduced with the Claude
// Code CLI 2.1.330 (claude-haiku-5-5, tool search on, 2026-11-27). After
// its tool search, the tool result the client sends back holds a
// tool_reference block naming a tool the request declares with
// defer_loading; the provider then loads that definition into the context.
// The same recording shows two things the CLI sends that the SDK recording
// did not: an effort on the system turn, and 128,000 as its output limit,
// which is reserved as asked (no fixed cap; the bound is the setting and
// the maximum the approved rate declares).
func TestClaudeCodeToolSearchIsAdmittedAndMeasuredUnderABudget(t *testing.T) {
	requests, streams, _ := agentShape(t, "claude_code_tool_search_shape.jsonl", 2)
	cfg := validatorQuotaConfig()
	admit := func(request string) string {
		output, _, reason := quotaMessagesRequest(cfg, decodeNumbers(t, request))
		if reason == "" && output != 128000 {
			t.Fatalf("output %d", output)
		}
		return reason
	}
	want := map[int]config.QuotaTokens{
		1: {Input: 18109, Output: 81, CacheRead: 18107},
		2: {Input: 18872, Output: 3, CacheRead: 18107, CacheWrite: 763},
	}
	for call := 1; call <= 2; call++ {
		if reason := admit(requests[call]); reason != "" {
			t.Fatalf("call %d: budget reason %q", call, reason)
		}
		if got := valuationRequestProfile("messages", []byte(requests[call]), false); got != "" {
			t.Fatalf("call %d: valuation reason %q", call, got)
		}
		if budget, valued := agentStream(t, "messages", "claude-haiku-5-5", streams[call]); budget != want[call] || valued != want[call] {
			t.Errorf("call %d: budget %+v, valuation %+v, want %+v", call, budget, valued, want[call])
		}
	}
	// A reference is another copy of the declared definition in the
	// reservation: one more item and that tool's schema bytes.
	_, plain, plainReason := quotaMessagesRequest(cfg, decodeNumbers(t, strings.Replace(requests[2], `{"tool_name":"tool_5","type":"tool_reference"}`, `{"text":"x","type":"text"}`, 1)))
	_, referenced, reason := quotaMessagesRequest(cfg, decodeNumbers(t, requests[2]))
	if plainReason != "" || reason != "" || referenced.items != plain.items+1 || referenced.schemaBytes <= plain.schemaBytes {
		t.Errorf("reference bound: reasons %q %q, items %d -> %d, schema bytes %d -> %d", plainReason, reason, plain.items, referenced.items, plain.schemaBytes, referenced.schemaBytes)
	}
	agentRefused(t, requests[2], admit, map[string][2]string{
		"a reference to a tool the request does not declare": {`"tool_name":"tool_5"`, `"tool_name":"mcp__server__tool"`},
		"a reference with another field":                     {`"tool_name":"tool_5"`, `"tool_name":"tool_5","server":"x"`},
		"a reference without a name":                         {`"tool_name":"tool_5",`, ``},
		"a reference outside a tool result":                  {`{"text":"x","type":"text"}`, `{"tool_name":"tool_5","type":"tool_reference"}`},
		"a tool result with nothing in it":                   {`[{"tool_name":"tool_5","type":"tool_reference"}]`, `[]`},
		"an effort on a user turn":                           {`"role":"user"`, `"role":"user","output_config":{"effort":"medium"}`},
		"a format on the system turn":                        {`"output_config":{"effort":"medium"},"role":"system"`, `"output_config":{"effort":"medium","format":{"type":"json_schema","schema":{"type":"object"}}},"role":"system"`},
		"a task budget on the system turn":                   {`"output_config":{"effort":"medium"},"role":"system"`, `"output_config":{"task_budget":{"type":"tokens","total":20000}},"role":"system"`},
	})
}
