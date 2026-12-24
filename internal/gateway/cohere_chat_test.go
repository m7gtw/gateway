package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func cohereBody(t *testing.T, raw string) map[string]json.RawMessage {
	t.Helper()
	var body map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestCohereChatRequestTranslation(t *testing.T) {
	payload, path, err := cohereChatRequest(cohereBody(t, `{"model":"alias","max_completion_tokens":50,"temperature":0.2,"top_p":0.9,"seed":7,"stop":"END","reasoning_effort":"low",
		"response_format":{"type":"json_schema","json_schema":{"name":"c","schema":{"type":"object"}}},"documents":[{"data":{"text":"doc"}}],"store":false,
		"tools":[{"type":"function","function":{"name":"w","description":"weather","parameters":{"type":"object"}}}],"tool_choice":"required",
		"messages":[{"role":"developer","content":"be brief"},{"role":"user","content":[{"type":"text","text":"hi"}]},
		{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"w","arguments":"{\"city\":\"Paris\"}"}}]},
		{"role":"tool","tool_call_id":"c1","content":"sunny"}]}`), "command-a-03-2025", true)
	if err != nil || path != "/chat" {
		t.Fatal(err, path)
	}
	var got map[string]any
	_ = json.Unmarshal(payload, &got)
	msgs := got["messages"].([]any)
	if len(msgs) != 4 || msgs[0].(map[string]any)["role"] != "system" || msgs[1].(map[string]any)["content"] != "hi" || msgs[3].(map[string]any)["tool_call_id"] != "c1" {
		t.Fatalf("messages %v", msgs)
	}
	call := msgs[2].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)
	if call["function"].(map[string]any)["arguments"] != `{"city":"Paris"}` || msgs[2].(map[string]any)["content"] != nil {
		t.Fatalf("assistant tool call %v", msgs[2])
	}
	if got["model"] != "command-a-03-2025" || got["stream"] != true || got["max_tokens"] != 50.0 || got["p"] != 0.9 || got["seed"] != 7.0 || got["tool_choice"] != "REQUIRED" {
		t.Fatalf("params %v", got)
	}
	if got["stop_sequences"].([]any)[0] != "END" || got["thinking"].(map[string]any)["token_budget"] != 1024.0 || got["response_format"].(map[string]any)["type"] != "json_object" || got["documents"] == nil {
		t.Fatalf("mapped fields %v", got)
	}
	if _, ok := got["top_p"]; ok {
		t.Fatal("top_p sent under its OpenAI name")
	}
	for raw, want := range map[string]string{
		`{"messages":[{"role":"user","content":"x"}],"logprobs":true}`: "logprobs is not supported",
		`{"messages":[{"role":"user","content":"x"}],"tool_choice":{"type":"function","function":{"name":"w"}},"tools":[{"type":"function","function":{"name":"w"}}]}`: "not a named function",
		`{"messages":[{"role":"user","content":"x"}],"parallel_tool_calls":false}`:                                                                                     "parallel_tool_calls false",
		`{"messages":[{"role":"user","content":"x"}],"tool_choice":"required"}`:                                                                                        "tool_choice needs tools",
		`{"messages":[{"role":"user","content":"x"}],"store":true}`:                                                                                                    "store is not supported",
		`{"messages":[{"role":"tool","content":"x"}]}`:                                                                                                                 "tool_call_id",
		`{"messages":[{"role":"user","content":"x"}],"reasoning_effort":"max"}`:                                                                                        "low, medium or high",
	} {
		if _, _, err := cohereChatRequest(cohereBody(t, raw), "m", false); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v", raw, err)
		}
	}
}

func cohereResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestCohereChatResponseTranslation(t *testing.T) {
	resp, err := cohereChatResponse(cohereResponse(200, `{"id":"r1","finish_reason":"TOOL_CALL","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"},{"type":"text","text":"Checking."}],
		"tool_calls":[{"id":"tc1","type":"function","function":{"name":"w","arguments":"{\"city\":\"Rome\"}"}}],"citations":[{"start":0,"end":3}]},
		"usage":{"billed_units":{"input_tokens":3,"output_tokens":9},"tokens":{"input_tokens":498,"output_tokens":10},"cached_tokens":448}}`), "alias", false, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Model   string `json:"model"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content   string           `json:"content"`
				Reasoning string           `json:"reasoning_content"`
				ToolCalls []cohereToolCall `json:"tool_calls"`
				Citations json.RawMessage  `json:"citations"`
			} `json:"message"`
		} `json:"choices"`
		Usage map[string]any `json:"usage"`
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(raw, &got)
	m := got.Choices[0].Message
	if got.Model != "alias" || got.Choices[0].FinishReason != "tool_calls" || m.Content != "Checking." || m.Reasoning != "hmm" || m.ToolCalls[0].Function.Name != "w" || len(m.Citations) == 0 {
		t.Fatalf("%s", raw)
	}
	// Billed tokens, and no cached_tokens: Cohere's count includes its own template.
	if got.Usage["prompt_tokens"] != 3.0 || got.Usage["completion_tokens"] != 9.0 || got.Usage["prompt_tokens_details"] != nil {
		t.Fatalf("usage %v", got.Usage)
	}
	if r, _ := cohereChatResponse(cohereResponse(429, `{"message":"rate"}`), "alias", false, false, nil); r.StatusCode != 429 {
		t.Fatal("provider error rewritten")
	}
	if _, err := cohereChatResponse(cohereResponse(200, `{"unexpected":true}`), "alias", false, false, nil); err == nil {
		t.Fatal("unexpected body accepted")
	}
}

// Captured from api.cohere.com/v2/chat on 2026-10-27: message-start carries
// content and tool_calls as empty lists.
const cohereTextStream = `event: message-start
data: {"id":"s1","type":"message-start","delta":{"message":{"role":"assistant","content":[],"tool_plan":"","tool_calls":[],"citations":[]}}}

event: content-start
data: {"type":"content-start","index":0,"delta":{"message":{"content":{"type":"text","text":""}}}}

event: content-delta
data: {"type":"content-delta","index":0,"delta":{"message":{"content":{"text":"Hi"}}}}

event: content-delta
data: {"type":"content-delta","index":0,"delta":{"message":{"content":{"text":"!"}}}}

event: content-end
data: {"type":"content-end","index":0}

event: message-end
data: {"type":"message-end","delta":{"finish_reason":"MAX_TOKENS","usage":{"billed_units":{"input_tokens":3,"output_tokens":9},"tokens":{"input_tokens":498,"output_tokens":10},"cached_tokens":448}}}

data: [DONE]
`

func readChunks(t *testing.T, raw string) (text, finish string, usage map[string]any, tools map[int][2]string, done bool) {
	t.Helper()
	tools = map[int][2]string{}
	for _, line := range strings.Split(raw, "\n") {
		if line == "data: [DONE]" {
			done = true
			continue
		}
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var c struct {
			Choices []struct {
				Delta struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						Index    int `json:"index"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
			Usage map[string]any `json:"usage"`
		}
		if err := json.Unmarshal([]byte(line[6:]), &c); err != nil {
			t.Fatal(line, err)
		}
		if c.Usage != nil {
			usage = c.Usage
		}
		for _, ch := range c.Choices {
			text += ch.Delta.Content
			for _, tc := range ch.Delta.ToolCalls {
				prev := tools[tc.Index]
				tools[tc.Index] = [2]string{prev[0] + tc.Function.Name, prev[1] + tc.Function.Arguments}
			}
			if ch.FinishReason != nil {
				finish = *ch.FinishReason
			}
		}
	}
	return
}

func TestCohereStreamTranslation(t *testing.T) {
	var out bytes.Buffer
	if err := translateCohereStream(strings.NewReader(cohereTextStream), &out, "alias", true, nil); err != nil {
		t.Fatal(err)
	}
	text, finish, usage, _, done := readChunks(t, out.String())
	if text != "Hi!" || finish != "length" || !done || usage["prompt_tokens"] != 3.0 || usage["completion_tokens"] != 9.0 {
		t.Fatalf("%q %q %v %v", text, finish, usage, done)
	}
	tools := `data: {"id":"s2","type":"message-start","delta":{"message":{"role":"assistant","content":[],"tool_calls":[]}}}

data: {"type":"tool-plan-delta","delta":{"message":{"tool_plan":"I will check"}}}

data: {"type":"tool-call-start","index":0,"delta":{"message":{"tool_calls":{"id":"tc1","type":"function","function":{"name":"w","arguments":""}}}}}

data: {"type":"tool-call-delta","index":0,"delta":{"message":{"tool_calls":{"function":{"arguments":"{\"city\":"}}}}}

data: {"type":"tool-call-delta","index":0,"delta":{"message":{"tool_calls":{"function":{"arguments":"\"Paris\"}"}}}}}

data: {"type":"tool-call-end","index":0}

data: {"type":"message-end","delta":{"finish_reason":"TOOL_CALL","usage":{"billed_units":{"input_tokens":20,"output_tokens":5}}}}
`
	out.Reset()
	if err := translateCohereStream(strings.NewReader(tools), &out, "alias", false, nil); err != nil {
		t.Fatal(err)
	}
	_, finish, usage, calls, done := readChunks(t, out.String())
	if finish != "tool_calls" || !done || usage != nil || len(calls) != 1 || calls[0] != [2]string{"w", `{"city":"Paris"}`} {
		t.Fatalf("%q %v %v", finish, calls, usage)
	}
	// A stream cut before message-end, or ending in ERROR, never gets [DONE].
	for _, raw := range []string{strings.Split(cohereTextStream, "event: message-end")[0], strings.Replace(cohereTextStream, `"MAX_TOKENS"`, `"ERROR"`, 1)} {
		out.Reset()
		if err := translateCohereStream(strings.NewReader(raw), &out, "alias", false, nil); err == nil || strings.Contains(out.String(), "[DONE]") {
			t.Fatalf("truncated stream accepted: %v", err)
		}
	}
}

func TestCohereEmbeddingsBatchAndShape(t *testing.T) {
	inputs := make([]string, 100)
	for i := range inputs {
		inputs[i] = fmt.Sprintf("text %d", i)
	}
	raw, _ := json.Marshal(map[string]any{"model": "alias", "input": inputs, "dimensions": 256, "input_type": "search_query"})
	plan, err := planCohereEmbeddings(cohereBody(t, string(raw)), "embed-v4.0")
	if err != nil {
		t.Fatal(err)
	}
	var calls []map[string]any
	resp, err := plan.run(context.Background(), func(_ context.Context, path string, payload []byte) (*http.Response, error) {
		var req map[string]any
		_ = json.Unmarshal(payload, &req)
		req["path"] = path
		calls = append(calls, req)
		texts := req["texts"].([]any)
		vectors := make([][]float64, len(texts))
		for i, tx := range texts {
			var n float64
			fmt.Sscanf(tx.(string), "text %f", &n)
			vectors[i] = []float64{n, 1}
		}
		body, _ := json.Marshal(map[string]any{"embeddings": map[string]any{"float": vectors}, "meta": map[string]any{"billed_units": map[string]int{"input_tokens": len(texts)}}})
		return cohereResponse(200, string(body)), nil
	}, "alias", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || len(calls[0]["texts"].([]any)) != 96 || calls[0]["path"] != "/embed" || calls[0]["input_type"] != "search_query" || calls[0]["output_dimension"] != 256.0 {
		t.Fatalf("calls %v", calls)
	}
	var got struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
		Usage map[string]int `json:"usage"`
	}
	body, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(body, &got)
	if len(got.Data) != 100 || got.Data[99].Embedding[0] != 99 || got.Data[97].Index != 97 || got.Usage["prompt_tokens"] != 100 {
		t.Fatalf("answer %d %v", len(got.Data), got.Usage)
	}
	for raw, want := range map[string]string{
		`{"input":[1,2,3]}`:                                 "token arrays",
		`{"input":"x","dimensions":300}`:                    "dimensions",
		`{"input":"x","input_type":"query"}`:                "input_type",
		`{"input":"x","user":"u","encoding_format":"int8"}`: "encoding_format",
	} {
		if _, err := planCohereEmbeddings(cohereBody(t, raw), "embed-v4.0"); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	if _, err := planCohereEmbeddings(cohereBody(t, `{"input":"x","dimensions":256}`), "embed-english-v3.0"); err == nil {
		t.Fatal("dimensions accepted on a v3 model")
	}
}

// Cost map embedding entries bill input only and often omit the output rate.
func TestCostMapEmbeddingRatesArePriced(t *testing.T) {
	in, out, ok := textTokenRates(catalogModel{Source: "cost_map", Mode: "embedding", Pricing: json.RawMessage(`{"input_cost_per_token":1.2e-07}`)})
	if !ok || in != "0.12" || out != "0" {
		t.Fatal(in, out, ok)
	}
	if _, out, ok := textTokenRates(catalogModel{Source: "cost_map", Mode: "embedding", Pricing: json.RawMessage(`{"input_cost_per_token":1e-07,"output_cost_per_token":0.0}`)}); !ok || out != "0" {
		t.Fatal(out, ok)
	}
	// Rerank is billed per query, not per token: still unpriced.
	if _, _, ok := textTokenRates(catalogModel{Source: "cost_map", Mode: "rerank", Pricing: json.RawMessage(`{"input_cost_per_token":0,"input_cost_per_query":0.002}`)}); ok {
		t.Fatal("rerank priced per token")
	}
	if _, _, ok := textTokenRates(catalogModel{Source: "cost_map", Mode: "embedding", Pricing: json.RawMessage(`{}`)}); ok {
		t.Fatal("embedding without an input rate priced")
	}
}
