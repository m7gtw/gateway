package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func responsesUpstream(status int, contentType, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{contentType}}, Body: io.NopCloser(strings.NewReader(body))}
}

// The Responses encoder refuses what the Responses API cannot honor, keeps
// what it can, and never asks the provider to store a chat conversation
// unless the client did.
func TestResponsesChatRequest(t *testing.T) {
	for field, raw := range map[string]string{"stop": `"END"`, "n": `2`, "logprobs": `true`, "seed": `1`, "frequency_penalty": `0.1`, "modalities": `["audio"]`} {
		body := bodyOf(t, `{"model":"m","messages":[{"role":"user","content":"x"}],"`+field+`":`+raw+`}`)
		if _, err := responsesChatRequest(body, "gpt", false); err == nil || !strings.Contains(err.Error(), field) {
			t.Errorf("%s accepted: %v", field, err)
		}
	}
	for name, body := range map[string]string{
		"custom tool":         `{"model":"m","messages":[{"role":"user","content":"x"}],"tools":[{"type":"custom","custom":{"name":"c"}}]}`,
		"choice without tool": `{"model":"m","messages":[{"role":"user","content":"x"}],"tool_choice":"required"}`,
		"audio part":          `{"model":"m","messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"x"}}]}]}`,
		"assistant image":     `{"model":"m","messages":[{"role":"assistant","content":[{"type":"image_url","image_url":{"url":"x"}}]}]}`,
		"tool without id":     `{"model":"m","messages":[{"role":"tool","content":"x"}]}`,
		"bad role":            `{"model":"m","messages":[{"role":"function","content":"x"}]}`,
		"no messages":         `{"model":"m","messages":[]}`,
		"zero max":            `{"model":"m","messages":[{"role":"user","content":"x"}],"max_tokens":0}`,
		"unknown format":      `{"model":"m","messages":[{"role":"user","content":"x"}],"response_format":{"type":"grammar"}}`,
	} {
		if _, err := responsesChatRequest(bodyOf(t, body), "gpt", false); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	out, err := responsesChatRequest(bodyOf(t, `{"model":"m","stream":true,"stream_options":{"include_usage":true},"store":true,"user":"u","max_tokens":5,
		"messages":[{"role":"user","content":"x"},{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":""}}]},{"role":"tool","tool_call_id":"c1","content":[{"type":"text","text":"ok"}]}],
		"tools":[{"type":"function","function":{"name":"f"}}]}`), "gpt", true)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	json.Unmarshal(out, &got)
	input, _ := json.Marshal(got["input"])
	if got["stream"] != true || got["store"] != true || got["max_output_tokens"] != 5.0 || got["user"] != "u" || got["stream_options"] != nil ||
		string(input) != `[{"content":[{"text":"x","type":"input_text"}],"role":"user","type":"message"},{"arguments":"{}","call_id":"c1","name":"f","type":"function_call"},{"call_id":"c1","output":"ok","type":"function_call_output"}]` {
		t.Fatalf("%s", out)
	}
	if tools, _ := json.Marshal(got["tools"]); string(tools) != `[{"name":"f","strict":false,"type":"function"}]` {
		t.Fatalf("tools %s", tools)
	}
	plain, _ := responsesChatRequest(bodyOf(t, `{"model":"m","messages":[{"role":"user","content":"x"}]}`), "gpt", false)
	if !strings.Contains(string(plain), `"store":false`) || strings.Contains(string(plain), `"stream"`) {
		t.Fatalf("defaults %s", plain)
	}
}

func TestResponsesChatResponse(t *testing.T) {
	body := `{"id":"resp_9","object":"response","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},
		"output":[{"type":"reasoning","id":"rs","summary":[{"type":"summary_text","text":"Plan."}],"content":[{"type":"reasoning_text","text":" Raw."}]},
		{"type":"message","id":"m","role":"assistant","content":[{"type":"output_text","text":"Partial"},{"type":"refusal","refusal":"No."}]}],
		"usage":{"input_tokens":20,"input_tokens_details":{"cached_tokens":8},"output_tokens":9,"output_tokens_details":{"reasoning_tokens":3},"total_tokens":29}}`
	resp, err := responsesChatResponse(responsesUpstream(200, "application/json", body), "alias", false, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	for _, want := range []string{`"finish_reason":"length"`, `"content":"Partial"`, `"refusal":"No."`, `"reasoning_content":"Plan. Raw."`, `"cached_tokens":8`, `"reasoning_tokens":3`, `"prompt_tokens":20`, `"model":"alias"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("lacks %s: %s", want, raw)
		}
	}
	failed := `{"id":"r","object":"response","status":"failed","error":{"code":"server_error","message":"model crashed"},"output":[]}`
	resp, err = responsesChatResponse(responsesUpstream(200, "application/json", failed), "alias", false, false, nil)
	if err != nil || resp.StatusCode != 502 {
		t.Fatalf("a failed response passed as success: %v %v", resp, err)
	}
	if raw, _ := io.ReadAll(resp.Body); !strings.Contains(string(raw), "model crashed") {
		t.Fatalf("%s", raw)
	}
	if _, err := responsesChatResponse(responsesUpstream(200, "application/json", `{"object":"chat.completion"}`), "alias", false, false, nil); err == nil {
		t.Fatal("a non-Responses body passed")
	}
	if resp, _ := responsesChatResponse(responsesUpstream(400, "application/json", `{"error":{"message":"bad"}}`), "alias", false, false, nil); resp.StatusCode != 400 {
		t.Fatal("an error answer was rewritten as success")
	}
}

func TestResponsesStreamTranslation(t *testing.T) {
	// Arguments that arrive only on the finished item, and a refusal.
	stream := `event: response.created
data: {"type":"response.created","response":{"id":"resp_s","object":"response","status":"in_progress"}}

data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc","call_id":"call_9","name":"f","arguments":""}}

data: {"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc","call_id":"call_9","name":"f","arguments":"{\"a\":1}"}}

data: {"type":"response.refusal.delta","delta":"no"}

data: {"type":"response.reasoning_summary_text.delta","delta":"why"}

data: {"type":"response.completed","response":{"id":"resp_s","object":"response","status":"completed","usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}
`
	var dst bytes.Buffer
	if err := translateResponsesStream(strings.NewReader(stream), &dst, "alias", true, nil); err != nil {
		t.Fatal(err)
	}
	out := dst.String()
	for _, want := range []string{`"id":"call_9"`, `"arguments":"{\"a\":1}"`, `"refusal":"no"`, `"reasoning_content":"why"`, `"finish_reason":"tool_calls"`, `"prompt_tokens":3`, "data: [DONE]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("lacks %s: %s", want, out)
		}
	}
	for name, broken := range map[string]string{
		"error event":   "data: {\"type\":\"response.output_text.delta\",\"delta\":\"a\"}\n\ndata: {\"type\":\"error\",\"message\":\"x\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{}}\n",
		"failed":        "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\"}}\n",
		"no terminal":   "data: {\"type\":\"response.output_text.delta\",\"delta\":\"a\"}\n",
		"empty":         "",
		"terminal null": "data: {\"type\":\"response.completed\"}\n",
	} {
		dst.Reset()
		if err := translateResponsesStream(strings.NewReader(broken), &dst, "alias", true, nil); err == nil || strings.Contains(dst.String(), "[DONE]") {
			t.Fatalf("%s ended cleanly: %s", name, dst.String())
		}
	}
}

// responsesChatRequest converts a Chat Completions body to a Responses body.
// store is false unless the client asked for it: a chat client does not
// expect the provider to keep the conversation, and Responses keeps it by
// default.
func responsesChatRequest(body map[string]json.RawMessage, model string, stream bool) ([]byte, error) {
	return responsesChatRequestWith(body, model, stream, false)
}
