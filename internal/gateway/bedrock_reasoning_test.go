package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func converseBody(t *testing.T, raw string) map[string]json.RawMessage {
	t.Helper()
	body := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestBedrockReasoningEffortMapping(t *testing.T) {
	type out struct {
		Inference  map[string]any `json:"inferenceConfig"`
		Additional map[string]any `json:"additionalModelRequestFields"`
	}
	payload, _, err := bedrockRequest(converseBody(t, `{"model":"x","reasoning_effort":"medium","messages":[{"role":"user","content":"hi"}]}`), "us.anthropic.claude-haiku-4-5-20251001-v1:0", false)
	if err != nil {
		t.Fatal(err)
	}
	var o out
	json.Unmarshal(payload, &o)
	thinking, _ := o.Additional["thinking"].(map[string]any)
	// The usual medium budget; max_tokens leaves room to answer.
	if thinking["type"] != "enabled" || thinking["budget_tokens"] != float64(2048) || o.Inference["maxTokens"] != float64(3072) {
		t.Fatalf("claude thinking %s", payload)
	}
	payload, _, err = bedrockRequest(converseBody(t, `{"model":"x","reasoning_effort":"high","messages":[{"role":"user","content":"hi"}]}`), "openai.gpt-oss-20b-1:0", false)
	if err != nil || !strings.Contains(string(payload), `"additionalModelRequestFields":{"reasoning_effort":"high"}`) {
		t.Fatalf("gpt-oss %v %s", err, payload)
	}
	for name, tc := range map[string][2]string{
		"budget leaves no answer": {`{"reasoning_effort":"high","max_tokens":4096,"messages":[{"role":"user","content":"hi"}]}`, "anthropic.claude-haiku-4-5:0"},
		"thinking needs temp 1":   {`{"reasoning_effort":"low","temperature":0.2,"messages":[{"role":"user","content":"hi"}]}`, "anthropic.claude-haiku-4-5:0"},
		"unknown effort":          {`{"reasoning_effort":"max","messages":[{"role":"user","content":"hi"}]}`, "anthropic.claude-haiku-4-5:0"},
		"family without switch":   {`{"reasoning_effort":"low","messages":[{"role":"user","content":"hi"}]}`, "amazon.nova-micro-v1:0"},
	} {
		if _, _, err := bedrockRequest(converseBody(t, tc[0]), tc[1], false); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}

func TestBedrockReasoningContentIsKept(t *testing.T) {
	resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"output":{"message":{"role":"assistant","content":[
		{"reasoningContent":{"reasoningText":{"text":"User greets; ","signature":"sig"}}},
		{"reasoningContent":{"reasoningText":{"text":"reply briefly."}}},
		{"text":"Olá!"}]}},"stopReason":"end_turn","usage":{"inputTokens":5,"outputTokens":9}}`))}
	out, err := bedrockResponse(resp, "alias", false, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(out.Body)
	var parsed struct {
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				Reasoning string `json:"reasoning_content"`
			} `json:"message"`
		} `json:"choices"`
	}
	json.Unmarshal(body, &parsed)
	if m := parsed.Choices[0].Message; m.Content != "Olá!" || m.Reasoning != "User greets; reply briefly." {
		t.Fatalf("message %s", body)
	}
	var stream bytes.Buffer
	frames := append(eventFrame("messageStart", `{"role":"assistant"}`), eventFrame("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"reasoningContent":{"text":"think"}}}`)...)
	frames = append(frames, eventFrame("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"reasoningContent":{"signature":"sig"}}}`)...)
	frames = append(frames, eventFrame("contentBlockDelta", `{"contentBlockIndex":1,"delta":{"text":"Olá"}}`)...)
	frames = append(frames, eventFrame("messageStop", `{"stopReason":"end_turn"}`)...)
	if err := translateEventStream(bytes.NewReader(frames), &stream, "alias", false, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stream.String(), `"reasoning_content":"think"`) || !strings.Contains(stream.String(), `"content":"Olá"`) || strings.Count(stream.String(), "reasoning_content") != 1 {
		t.Fatalf("stream %s", stream.String())
	}
}

// A Converse answer cut at max_tokens while the model still reasons
// keeps that reasoning, with finish_reason length, instead of an empty turn.
func TestBedrockReasoningOnlyAnswerCutAtMaxTokens(t *testing.T) {
	resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"output":{"message":{"role":"assistant","content":[
		{"reasoningContent":{"reasoningText":{"text":"Still weighing the options"}}}]}},"stopReason":"max_tokens","usage":{"inputTokens":5,"outputTokens":64}}`))}
	out, err := bedrockResponse(resp, "alias", false, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(out.Body)
	var parsed struct {
		Choices []struct {
			Message struct {
				Reasoning string `json:"reasoning_content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	json.Unmarshal(body, &parsed)
	if c := parsed.Choices[0]; c.Message.Reasoning != "Still weighing the options" || c.FinishReason != "length" {
		t.Fatalf("answer %s", body)
	}
}
