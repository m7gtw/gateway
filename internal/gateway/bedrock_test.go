package gateway

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
)

// eventFrame encodes one AWS event stream message (string headers only).
func eventFrame(eventType string, payload string) []byte {
	var headers bytes.Buffer
	for _, kv := range [][2]string{{":event-type", eventType}, {":content-type", "application/json"}, {":message-type", "event"}} {
		headers.WriteByte(byte(len(kv[0])))
		headers.WriteString(kv[0])
		headers.WriteByte(7)
		binary.Write(&headers, binary.BigEndian, uint16(len(kv[1])))
		headers.WriteString(kv[1])
	}
	total := 12 + headers.Len() + len(payload) + 4
	var msg bytes.Buffer
	binary.Write(&msg, binary.BigEndian, uint32(total))
	binary.Write(&msg, binary.BigEndian, uint32(headers.Len()))
	binary.Write(&msg, binary.BigEndian, crc32.ChecksumIEEE(msg.Bytes()))
	msg.Write(headers.Bytes())
	msg.WriteString(payload)
	binary.Write(&msg, binary.BigEndian, crc32.ChecksumIEEE(msg.Bytes()))
	return msg.Bytes()
}

func TestBedrockRequestTranslation(t *testing.T) {
	body := map[string]json.RawMessage{}
	json.Unmarshal([]byte(`{"model":"anthropic.claude-haiku","max_tokens":50,"temperature":0.2,"stop":"END",
		"messages":[{"role":"system","content":"Be brief."},{"role":"user","content":"Weather in Lisbon?"},{"role":"user","content":[{"type":"text","text":"Use the tool."}]},
		{"role":"assistant","content":null,"tool_calls":[{"id":"t1","type":"function","function":{"name":"weather","arguments":"{\"city\":\"Lisbon\"}"}}]},
		{"role":"tool","tool_call_id":"t1","content":"sunny"}],
		"tools":[{"type":"function","function":{"name":"weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}],"tool_choice":"required"}`), &body)
	payload, path, err := bedrockRequest(body, "anthropic.claude-haiku-4-5:0", false)
	if err != nil {
		t.Fatal(err)
	}
	if path != "/model/anthropic.claude-haiku-4-5:0/converse" {
		t.Fatal(path)
	}
	var out struct {
		System   []map[string]string `json:"system"`
		Messages []struct {
			Role    string           `json:"role"`
			Content []map[string]any `json:"content"`
		} `json:"messages"`
		Inference map[string]any `json:"inferenceConfig"`
		Tools     struct {
			Tools      []map[string]any `json:"tools"`
			ToolChoice map[string]any   `json:"toolChoice"`
		} `json:"toolConfig"`
	}
	json.Unmarshal(payload, &out)
	// Two user turns merge; the assistant tool call and the tool result keep
	// alternation (assistant, then user with toolResult).
	if out.System[0]["text"] != "Be brief." || len(out.Messages) != 3 || out.Messages[0].Role != "user" || len(out.Messages[0].Content) != 2 || out.Messages[1].Content[0]["toolUse"] == nil || out.Messages[2].Content[0]["toolResult"] == nil {
		t.Fatalf("messages: %s", payload)
	}
	if out.Inference["maxTokens"].(float64) != 50 || out.Inference["stopSequences"].([]any)[0] != "END" || out.Tools.ToolChoice["any"] == nil || len(out.Tools.Tools) != 1 {
		t.Fatalf("config: %s", payload)
	}
	for field, value := range map[string]string{"response_format": `{"type":"json_object"}`, "n": "2", "logprobs": "true"} {
		b := map[string]json.RawMessage{"model": json.RawMessage(`"m"`), "messages": json.RawMessage(`[{"role":"user","content":"x"}]`), field: json.RawMessage(value)}
		if _, _, err := bedrockRequest(b, "m", false); err == nil {
			t.Errorf("%s silently dropped", field)
		}
	}
	remote := map[string]json.RawMessage{"messages": json.RawMessage(`[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]}]`)}
	if _, _, err := bedrockRequest(remote, "m", false); err == nil {
		t.Fatal("remote image URL fetched on the caller's behalf")
	}
}

func TestBedrockEventStreamTranslation(t *testing.T) {
	var stream bytes.Buffer
	stream.Write(eventFrame("messageStart", `{"role":"assistant"}`))
	stream.Write(eventFrame("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"Hel"}}`))
	stream.Write(eventFrame("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"lo"}}`))
	stream.Write(eventFrame("messageStop", `{"stopReason":"max_tokens"}`))
	stream.Write(eventFrame("metadata", `{"usage":{"inputTokens":4,"outputTokens":2}}`))
	var out bytes.Buffer
	if err := translateEventStream(&stream, &out, "alias", true, nil); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(text, `"content":"Hel"`) || !strings.Contains(text, `"finish_reason":"length"`) || !strings.Contains(text, `"prompt_tokens":4`) || !strings.HasSuffix(text, "data: [DONE]\n\n") {
		t.Fatal(text)
	}
	corrupt := eventFrame("messageStart", `{}`)
	corrupt[len(corrupt)-1] ^= 0xff
	if _, _, err := readEvent(bufio.NewReader(bytes.NewReader(corrupt))); err == nil {
		t.Fatal("corrupt frame accepted")
	}
}

func TestBedrockEndToEndSigned(t *testing.T) {
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"AccessKeyId": "ASIA", "SecretAccessKey": "s", "Token": "tok", "Expiration": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	}))
	defer agent.Close()
	var paths []string
	bedrock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		check, _ := http.NewRequest(r.Method, "http://"+r.Host+r.URL.RequestURI(), nil)
		at, _ := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
		cloudauth.SignV4(check, body, cloudauth.AWSCredentials{AccessKeyID: "ASIA", SecretAccessKey: "s", SessionToken: "tok"}, "us-east-1", "bedrock", at)
		if check.Header.Get("Authorization") != r.Header.Get("Authorization") {
			w.WriteHeader(403)
			w.Write([]byte(`{"message":"signature mismatch"}`))
			return
		}
		paths = append(paths, r.URL.EscapedPath())
		if strings.HasSuffix(r.URL.Path, "/converse-stream") {
			w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
			w.Write(eventFrame("messageStart", `{"role":"assistant"}`))
			w.Write(eventFrame("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"Paris"}}`))
			w.Write(eventFrame("messageStop", `{"stopReason":"end_turn"}`))
			w.Write(eventFrame("metadata", `{"usage":{"inputTokens":7,"outputTokens":1}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"output":{"message":{"role":"assistant","content":[{"text":"Paris"}]}},"stopReason":"end_turn","usage":{"inputTokens":7,"outputTokens":1}}`))
	}))
	defer bedrock.Close()
	s := fixture(t, bedrock.URL)
	c := s.config.Load()
	p := &c.Providers[0]
	p.Protocol, p.APIKeyEnv = "bedrock", ""
	p.Auth = &config.ProviderAuth{Type: "aws_sigv4", Region: "us-east-1", Credential: "container"}
	c.Models[0].Targets[0].Model = "anthropic.claude-haiku-4-5:0"
	addTestTextPrices(c, c.Providers[0].ID, c.Models[0].Targets[0].Model)
	env := map[string]string{"AWS_CONTAINER_CREDENTIALS_FULL_URI": agent.URL}
	s.cloudAuth.env = cloudauth.Env{Getenv: func(k string) string { return env[k] }}
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"Capital of France?"}]}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"content":"Paris"`) || !strings.Contains(got.Body.String(), `"prompt_tokens":7`) {
		t.Fatal(got.Code, got.Body.String())
	}
	got = call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"Capital of France?"}]}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"content":"Paris"`) || !strings.Contains(got.Body.String(), "[DONE]") || got.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatal("stream", got.Code, got.Header(), got.Body.String())
	}
	if len(paths) != 2 || paths[0] != "/model/anthropic.claude-haiku-4-5:0/converse" {
		t.Fatal("paths", paths)
	}
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","n":2,"messages":[{"role":"user","content":"x"}]}`); got.Code != 422 {
		t.Fatal("unsupported field", got.Code)
	}
}

// bedrockRequest converts a Chat Completions body to a Converse request and
// returns the body and the path for the model.
func bedrockRequest(body map[string]json.RawMessage, model string, stream bool) ([]byte, string, error) {
	return bedrockRequestWith(body, model, stream, nil)
}

// bedrockRequestWith is bedrockRequest with the target's automatic cache
// placement; nil places none. The client's cache_control marks become
// cachePoint blocks on a Claude model, the only Converse family the gateway
// carries them for; on any other model the caller removed them already.
func bedrockRequestWith(body map[string]json.RawMessage, model string, stream bool, cache *promptCacheAttempt) ([]byte, string, error) {
	return bedrockRequestImages(body, model, stream, cache, imageOptions{}, false)
}

// FuzzBedrockEventStream feeds the Bedrock translator arbitrary event
// streams: raw bytes (preludes, lengths and checksums as they come), and
// frames built from arbitrary header blocks and payloads with valid
// checksums, so the header parser and the event decoding are reached too.
// The translator returns instead of panicking, and what it writes is whole
// Chat Completions events.
func FuzzBedrockEventStream(f *testing.F) {
	// A record is a header block and a payload, each behind its length.
	record := func(frame []byte) []byte {
		headersLen := binary.BigEndian.Uint32(frame[4:8])
		headers, payload := frame[12:12+headersLen], frame[12+headersLen:len(frame)-4]
		out := []byte{byte(len(headers))}
		out = append(out, headers...)
		out = binary.BigEndian.AppendUint16(out, uint16(len(payload)))
		return append(out, payload...)
	}
	valid := [][]byte{
		eventFrame("messageStart", `{"role":"assistant"}`),
		eventFrame("contentBlockStart", `{"contentBlockIndex":1,"start":{"toolUse":{"toolUseId":"t1","name":"weather"}}}`),
		eventFrame("contentBlockDelta", `{"contentBlockIndex":1,"delta":{"toolUse":{"input":"{\"city\":"}}}`),
		eventFrame("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"Hel"}}`),
		eventFrame("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"reasoningContent":{"text":"hmm"}}}`),
		eventFrame("messageStop", `{"stopReason":"tool_use"}`),
		eventFrame("metadata", `{"usage":{"inputTokens":4,"outputTokens":2}}`),
	}
	var raw, records []byte
	for _, frame := range valid {
		raw = append(raw, frame...)
		records = append(records, record(frame)...)
	}
	f.Add(raw, false, true)
	f.Add(records, true, true)
	f.Add(records[:len(records)/2], true, false)
	f.Add(append(raw[:len(raw)-1:len(raw)-1], raw[len(raw)-1]^0xff), false, false)
	f.Fuzz(func(t *testing.T, data []byte, framed, includeUsage bool) {
		stream := data
		if framed {
			stream = nil
			for len(data) > 0 {
				n := min(int(data[0]), len(data)-1)
				headers := data[1 : 1+n]
				data = data[1+n:]
				m := 0
				if len(data) >= 2 {
					m = min(int(binary.BigEndian.Uint16(data)), len(data)-2)
					data = data[2:]
				} else {
					data = nil
				}
				payload := data[:m]
				data = data[m:]
				stream = append(stream, fuzzEventFrame(headers, payload)...)
			}
		}
		var out bytes.Buffer
		_ = translateEventStream(bytes.NewReader(stream), &out, "m", includeUsage, &providerMeter{pinned: "m"})
		checkChatEvents(t, "bedrock", out.String())
	})
}

// fuzzEventFrame is an event stream message around any header block and
// payload, with a correct prelude and both checksums.
func fuzzEventFrame(headers, payload []byte) []byte {
	total := 12 + len(headers) + len(payload) + 4
	msg := binary.BigEndian.AppendUint32(nil, uint32(total))
	msg = binary.BigEndian.AppendUint32(msg, uint32(len(headers)))
	msg = binary.BigEndian.AppendUint32(msg, crc32.ChecksumIEEE(msg))
	msg = append(append(msg, headers...), payload...)
	return binary.BigEndian.AppendUint32(msg, crc32.ChecksumIEEE(msg))
}
