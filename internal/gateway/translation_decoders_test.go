package gateway

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func bodyOf(t *testing.T, raw string) map[string]json.RawMessage {
	t.Helper()
	var body map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

// decodeResponsesRequest decodes without file parts, as the ingress does
// while gemini_file_inputs is off.
func decodeResponsesRequest(body map[string]json.RawMessage, notes lossNotes) (map[string]json.RawMessage, bool, error) {
	return decodeResponsesRequestFiles(body, notes, false)
}

func canonicalJSON(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	json.Unmarshal(b, &out)
	return out
}

// Golden decodes (testdata/translation): each ingress request decodes to
// exactly the canonical request beside it.
func TestIngressDecodersGolden(t *testing.T) {
	files, _ := filepath.Glob("testdata/translation/*.request.json")
	if len(files) < 3 {
		t.Fatalf("golden files missing: %v", files)
	}
	for _, file := range files {
		raw, _ := os.ReadFile(file)
		want, err := os.ReadFile(strings.TrimSuffix(file, ".request.json") + ".canonical.json")
		if err != nil && os.Getenv("TRANSLATION_GOLDEN_UPDATE") != "1" {
			t.Fatal(err)
		}
		name := filepath.Base(file)
		notes := lossNotes{}
		var got map[string]json.RawMessage
		switch {
		case strings.HasPrefix(name, "messages"):
			got, _, err = decodeMessagesRequest(bodyOf(t, string(raw)), notes)
		case strings.HasPrefix(name, "responses"):
			got, _, err = decodeResponsesRequest(bodyOf(t, string(raw)), notes)
		default:
			got, _, err = decodeGeminiRequest(bodyOf(t, string(raw)), notes)
		}
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if os.Getenv("TRANSLATION_GOLDEN_UPDATE") == "1" {
			doc := canonicalJSON(t, got).(map[string]any)
			doc["_lossy"] = notes.header()
			b, _ := json.MarshalIndent(doc, "", "  ")
			if err := os.WriteFile(strings.TrimSuffix(file, ".request.json")+".canonical.json", append(b, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
			continue
		}
		var wantDoc map[string]any
		if err := json.Unmarshal(want, &wantDoc); err != nil {
			t.Fatalf("%s golden: %v", name, err)
		}
		wantLossy, _ := wantDoc["_lossy"].(string)
		delete(wantDoc, "_lossy")
		if gotDoc := canonicalJSON(t, got); !reflect.DeepEqual(gotDoc, canonicalJSON(t, wantDoc)) {
			b, _ := json.MarshalIndent(gotDoc, "", "  ")
			t.Fatalf("%s decoded to\n%s", name, b)
		}
		if notes.header() != wantLossy {
			t.Fatalf("%s lossy %q, want %q", name, notes.header(), wantLossy)
		}
	}
}

// Round trip through the canonical format back to the same dialect: the
// Anthropic encoder rebuilds the Messages request, the Gemini encoder the
// GenerateContent request, the Responses encoder the Responses request,
// with every supported field intact.
func TestIngressRoundTrips(t *testing.T) {
	t.Run("messages", func(t *testing.T) {
		in := `{"model":"m","max_tokens":300,"system":"Be brief.","stop_sequences":["END"],"temperature":0.3,
			"tools":[{"name":"weather","description":"Weather","input_schema":{"type":"object","properties":{"city":{"type":"string"}}}}],
			"tool_choice":{"type":"tool","name":"weather","disable_parallel_tool_use":true},
			"metadata":{"user_id":"u-1"},
			"messages":[{"role":"user","content":[{"type":"text","text":"Weather?"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]},
				{"role":"assistant","content":[{"type":"text","text":"Checking."},{"type":"tool_use","id":"toolu_1","name":"weather","input":{"city":"Recife"}}]},
				{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"Sunny"},{"type":"text","text":"Thanks"}]}]}`
		chat, _, err := decodeMessagesRequest(bodyOf(t, in), lossNotes{})
		if err != nil {
			t.Fatal(err)
		}
		out, _, err := anthropicChatRequest(chat, "claude", false)
		if err != nil {
			t.Fatal(err)
		}
		var back map[string]any
		json.Unmarshal(out, &back)
		original := canonicalJSON(t, bodyOf(t, in))
		o := original.(map[string]any)
		for _, field := range []string{"max_tokens", "stop_sequences", "temperature", "tools", "metadata"} {
			if !reflect.DeepEqual(back[field], o[field]) {
				t.Errorf("%s: %v != %v", field, back[field], o[field])
			}
		}
		if !reflect.DeepEqual(back["tool_choice"], map[string]any{"type": "tool", "name": "weather", "disable_parallel_tool_use": true}) {
			t.Errorf("tool_choice %v", back["tool_choice"])
		}
		if !reflect.DeepEqual(back["system"], []any{map[string]any{"type": "text", "text": "Be brief."}}) {
			t.Errorf("system %v", back["system"])
		}
		want := canonicalJSON(t, []any{
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "Weather?"}, map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="}}}},
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "Checking."}, map[string]any{"type": "tool_use", "id": "toolu_1", "name": "weather", "input": map[string]any{"city": "Recife"}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_1", "content": "Sunny"}, map[string]any{"type": "text", "text": "Thanks"}}},
		})
		if !reflect.DeepEqual(back["messages"], want) {
			b, _ := json.Marshal(back["messages"])
			t.Errorf("messages %s", b)
		}
	})
	t.Run("generate_content", func(t *testing.T) {
		in := `{"system_instruction":{"parts":[{"text":"Be brief."}]},
			"generation_config":{"temperature":0.2,"max_output_tokens":99,"stop_sequences":["END"],"response_mime_type":"application/json"},
			"tools":[{"function_declarations":[{"name":"weather","parameters":{"type":"OBJECT","properties":{"city":{"type":"STRING"}}}}]}],
			"contents":[{"role":"user","parts":[{"text":"Weather?"}]},
				{"role":"model","parts":[{"functionCall":{"name":"weather","args":{"city":"Recife"}}}]},
				{"role":"user","parts":[{"functionResponse":{"name":"weather","response":{"sky":"Sunny"}}}]}]}`
		chat, _, err := decodeGeminiRequest(bodyOf(t, in), lossNotes{})
		if err != nil {
			t.Fatal(err)
		}
		out, _, err := geminiChatRequest(chat, "gemini-2.5-flash", false)
		if err != nil {
			t.Fatal(err)
		}
		var back struct {
			System struct {
				Parts []map[string]any `json:"parts"`
			} `json:"systemInstruction"`
			Config   map[string]any `json:"generationConfig"`
			Contents []struct {
				Role  string           `json:"role"`
				Parts []map[string]any `json:"parts"`
			} `json:"contents"`
			Tools []struct {
				Decls []map[string]any `json:"functionDeclarations"`
			} `json:"tools"`
		}
		json.Unmarshal(out, &back)
		if back.System.Parts[0]["text"] != "Be brief." || back.Config["temperature"] != 0.2 || back.Config["maxOutputTokens"] != 99.0 || back.Config["responseMimeType"] != "application/json" {
			t.Fatalf("config %s", out)
		}
		if len(back.Contents) != 3 || back.Contents[1].Role != "model" || back.Contents[1].Parts[0]["functionCall"].(map[string]any)["name"] != "weather" ||
			back.Contents[2].Parts[0]["functionResponse"].(map[string]any)["name"] != "weather" {
			t.Fatalf("contents %s", out)
		}
		params, _ := json.Marshal(back.Tools[0].Decls[0]["parametersJsonSchema"])
		if !strings.Contains(strings.ToLower(string(params)), `"city":{"type":"string"}`) {
			t.Fatalf("tool schema %s", params)
		}
	})
	t.Run("responses", func(t *testing.T) {
		in := `{"model":"m","instructions":"Be brief.","max_output_tokens":120,"temperature":0.5,"parallel_tool_calls":false,
			"text":{"format":{"type":"json_schema","name":"answer","schema":{"type":"object"},"strict":true}},"reasoning":{"effort":"low"},
			"tools":[{"type":"function","name":"weather","parameters":{"type":"object"},"strict":false}],"tool_choice":{"type":"function","name":"weather"},
			"input":[{"role":"user","content":[{"type":"input_text","text":"Weather?"},{"type":"input_image","image_url":"https://example.org/a.png","detail":"low"}]},
				{"type":"function_call","call_id":"call_1","name":"weather","arguments":"{\"city\":\"Recife\"}"},
				{"type":"function_call_output","call_id":"call_1","output":"Sunny"}]}`
		chat, _, err := decodeResponsesRequest(bodyOf(t, in), lossNotes{})
		if err != nil {
			t.Fatal(err)
		}
		out, err := responsesChatRequest(chat, "gpt-5", false)
		if err != nil {
			t.Fatal(err)
		}
		var back map[string]any
		json.Unmarshal(out, &back)
		o := canonicalJSON(t, bodyOf(t, in)).(map[string]any)
		for _, field := range []string{"max_output_tokens", "temperature", "parallel_tool_calls", "text", "reasoning", "tools", "tool_choice"} {
			if !reflect.DeepEqual(back[field], o[field]) {
				t.Errorf("%s: %v != %v", field, back[field], o[field])
			}
		}
		if back["store"] != false {
			t.Error("the translation asked the provider to store the response")
		}
		want := canonicalJSON(t, []any{
			map[string]any{"type": "message", "role": "system", "content": []any{map[string]any{"type": "input_text", "text": "Be brief."}}},
			map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Weather?"}, map[string]any{"type": "input_image", "image_url": "https://example.org/a.png", "detail": "low"}}},
			map[string]any{"type": "function_call", "call_id": "call_1", "name": "weather", "arguments": `{"city":"Recife"}`},
			map[string]any{"type": "function_call_output", "call_id": "call_1", "output": "Sunny"},
		})
		if !reflect.DeepEqual(back["input"], want) {
			b, _ := json.Marshal(back["input"])
			t.Errorf("input %s", b)
		}
	})
}

// Fields with no canonical equivalent are refused with 422 before any call,
// invalid bodies with 400, never dropped.
func TestIngressDecoderRefusals(t *testing.T) {
	status := func(err error) int {
		var ie *ingressError
		if errors.As(err, &ie) {
			return ie.status
		}
		return 0
	}
	msg := func(extra string) string {
		return `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"Hi"}]` + extra + `}`
	}
	for extra, want := range map[string]int{
		`,"top_k":5`: 422, `,"container":"c"`: 422, `,"mcp_servers":[]`: 422,
		`,"tools":[{"type":"web_search_20250305","name":"web_search"}]`: 422,
		`,"thinking":{"type":"sometimes"}`:                              422,
		`,"metadata":{"user_id":"u","tenant":"t"}`:                      422,
		`,"tool_choice":{"type":"maybe"}`:                               400,
		`,"stream":"yes"`:                                               400,
		`,"stop_sequences":"END"`:                                       400,
		`,"system":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"x"}}]`: 400,
	} {
		if _, _, err := decodeMessagesRequest(bodyOf(t, msg(extra)), lossNotes{}); status(err) != want {
			t.Errorf("messages %s: %v", extra, err)
		}
	}
	for content, want := range map[string]int{
		`[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"x"}}]`:                                             422,
		`[{"type":"image","source":{"type":"file","file_id":"f"}}]`:                                                                              422,
		`[{"type":"tool_result","tool_use_id":"t","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"x"}}]}]`: 422,
		`[{"type":"tool_result","content":"x"}]`:                                                                                                 400,
		`{"not":"content"}`:                                                                                                                      400,
		`[{"type":"server_tool_use","id":"x"}]`:                                                                                                  422,
	} {
		body := `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":` + content + `}]}`
		if _, _, err := decodeMessagesRequest(bodyOf(t, body), lossNotes{}); status(err) != want {
			t.Errorf("messages content %s: %v", content, err)
		}
	}
	if _, _, err := decodeMessagesRequest(bodyOf(t, `{"model":"m","max_tokens":0,"messages":[{"role":"user","content":"x"}]}`), lossNotes{}); status(err) != 400 {
		t.Errorf("max_tokens 0: %v", err)
	}
	resp := func(extra string) string { return `{"model":"m","input":"Hi"` + extra + `}` }
	for extra, want := range map[string]int{
		`,"store":true`: 422, `,"background":true`: 422, `,"previous_response_id":"resp_1"`: 422, `,"conversation":"conv_1"`: 422,
		`,"prompt":{"id":"p"}`: 422, `,"truncation":"auto"`: 422, `,"max_tool_calls":3`: 422,
		`,"tools":[{"type":"web_search"}]`:              422,
		`,"tools":[{"type":"code_interpreter"}]`:        422,
		`,"tool_choice":{"type":"allowed_tools"}`:       422,
		`,"text":{"format":{"type":"grammar"}}`:         422,
		`,"store":"yes"`:                                400,
		`,"max_output_tokens":0`:                        400,
		`,"input":[{"type":"item_reference","id":"x"}]`: 422,
	} {
		body := resp(extra)
		if strings.HasPrefix(extra, `,"input"`) {
			body = `{"model":"m"` + extra + `}`
		}
		if _, _, err := decodeResponsesRequest(bodyOf(t, body), lossNotes{}); status(err) != want {
			t.Errorf("responses %s: %v", extra, err)
		}
	}
	for input, want := range map[string]int{
		`[{"role":"user","content":[{"type":"input_file","file_id":"f"}]}]`:  422,
		`[{"role":"user","content":[{"type":"input_image","file_id":"f"}]}]`: 422,
		`[{"role":"robot","content":"x"}]`:                                   400,
		`[{"type":"function_call","name":"f"}]`:                              400,
		`[]`:                                                                 400,
		`""`:                                                                 400,
		`5`:                                                                  400,
	} {
		if _, _, err := decodeResponsesRequest(bodyOf(t, `{"model":"m","input":`+input+`}`), lossNotes{}); status(err) != want {
			t.Errorf("responses input %s: %v", input, err)
		}
	}
	gem := func(extra string) string {
		return `{"contents":[{"role":"user","parts":[{"text":"Hi"}]}]` + extra + `}`
	}
	for extra, want := range map[string]int{
		`,"cachedContent":"c"`:                                         422,
		`,"generationConfig":{"topK":3}`:                               422,
		`,"generationConfig":{"candidateCount":2}`:                     422,
		`,"generationConfig":{"responseModalities":["IMAGE"]}`:         422,
		`,"generationConfig":{"responseMimeType":"text/x.enum"}`:       422,
		`,"tools":[{"googleSearch":{}}]`:                               422,
		`,"tools":[{"code_execution":{}}]`:                             422,
		`,"toolConfig":{"functionCallingConfig":{"mode":"VALIDATED"}}`: 422,
		`,"generationConfig":{"maxOutputTokens":-1}`:                   400,
		`,"systemInstruction":"text"`:                                  400,
		`,"generationConfig":{"temperature":1,"temperature_x":2}`:      422,
	} {
		if _, _, err := decodeGeminiRequest(bodyOf(t, gem(extra)), lossNotes{}); status(err) != want {
			t.Errorf("gemini %s: %v", extra, err)
		}
	}
	for parts, want := range map[string]int{
		`[{"inlineData":{"mimeType":"application/pdf","data":"x"}}]`:       422,
		`[{"fileData":{"mimeType":"image/png","fileUri":"gs://b/a.png"}}]`: 422,
		`[{"executableCode":{"code":"1"}}]`:                                422,
		`[{"functionResponse":{"name":"never_called","response":{}}}]`:     400,
	} {
		if _, _, err := decodeGeminiRequest(bodyOf(t, `{"contents":[{"role":"user","parts":`+parts+`}]}`), lossNotes{}); status(err) != want {
			t.Errorf("gemini parts %s: %v", parts, err)
		}
	}
	// The same field given in both spellings is ambiguous.
	if _, _, err := decodeGeminiRequest(bodyOf(t, `{"contents":[{"parts":[{"text":"a"}]}],"generationConfig":{},"generation_config":{}}`), lossNotes{}); status(err) != 400 {
		t.Errorf("duplicate spelling: %v", err)
	}
}

// Gemini matches function responses to calls by name, in order, when it
// sends no IDs; two calls of the same function keep their pairing.
func TestGeminiDecoderPairsCallsByName(t *testing.T) {
	in := `{"contents":[{"role":"user","parts":[{"text":"Two cities"}]},
		{"role":"model","parts":[{"functionCall":{"name":"weather","args":{"city":"A"}}},{"functionCall":{"name":"weather","args":{"city":"B"}}}]},
		{"role":"user","parts":[{"functionResponse":{"name":"weather","response":{"city":"A"}}},{"functionResponse":{"name":"weather","response":{"city":"B"}}}]}]}`
	chat, _, err := decodeGeminiRequest(bodyOf(t, in), lossNotes{})
	if err != nil {
		t.Fatal(err)
	}
	var messages []openaiMessage
	json.Unmarshal(chat["messages"], &messages)
	if len(messages) != 4 || len(messages[1].ToolCalls) != 2 {
		t.Fatalf("%s", chat["messages"])
	}
	for i, call := range messages[1].ToolCalls {
		answer := messages[2+i]
		if answer.ToolCallID != call.ID || !strings.Contains(string(answer.Content), []string{"A", "B"}[i]) || !strings.Contains(call.Function.Arguments, []string{"A", "B"}[i]) {
			t.Fatalf("pairing %d: %+v / %+v", i, call, answer)
		}
	}
	// A third answer has no call left to answer.
	extra := strings.Replace(in, `{"functionResponse":{"name":"weather","response":{"city":"B"}}}]`, `{"functionResponse":{"name":"weather","response":{"city":"B"}}},{"functionResponse":{"name":"weather","response":{}}}]`, 1)
	if _, _, err := decodeGeminiRequest(bodyOf(t, extra), lossNotes{}); err == nil {
		t.Fatal("an unmatched function response passed")
	}
}

func TestGeminiSchemaConversion(t *testing.T) {
	out, err := geminiSchema(json.RawMessage(`{"type":"OBJECT","propertyOrdering":["a"],"properties":{"a":{"type":"STRING","nullable":true,"enum":["x"]},"type":{"type":"ARRAY","items":{"type":"INTEGER"}}},"anyOf":[{"type":"NUMBER"}],"required":["a"]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"anyOf":[{"type":"number"}],"properties":{"a":{"enum":["x"],"type":["string","null"]},"type":{"items":{"type":"integer"},"type":"array"}},"required":["a"],"type":"object"}`
	if string(out) != want {
		t.Fatalf("%s", out)
	}
}
