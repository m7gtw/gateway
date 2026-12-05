package gateway

import (
	"bytes"
	"encoding/json"
	"math/rand"
	"net/http/httptest"
	"strings"
	"testing"
)

// canonicalTextStream is a canonical chat stream with reasoning, text, two
// parallel tool calls whose argument deltas interleave, the finish and the
// usage chunk.
const canonicalTextStream = `data: {"id":"c","choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}

data: {"id":"c","choices":[{"index":0,"delta":{"reasoning_content":"Let me think."}}]}

data: {"id":"c","choices":[{"index":0,"delta":{"content":"Héllo, "}}]}

data: {"id":"c","choices":[{"index":0,"delta":{"content":"wörld"}}]}

data: {"id":"c","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"weather","arguments":""}}]}}]}

data: {"id":"c","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"time","arguments":"{\"tz\":"}}]}}]}

data: {"id":"c","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\":\"Recife\"}"}}]}}]}

data: {"id":"c","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"\"UTC\"}"}}]}}]}

data: {"id":"c","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}

data: {"id":"c","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":7,"total_tokens":17,"prompt_tokens_details":{"cached_tokens":4},"completion_tokens_details":{"reasoning_tokens":2}}}

data: [DONE]

`

func codecFor(ingress string) ingressCodec {
	switch ingress {
	case "messages":
		return &messagesCodec{model: "m"}
	case "responses":
		return newResponsesCodec("m", map[string]json.RawMessage{})
	}
	return &geminiCodec{model: "m", thoughts: true}
}

// translateStream runs a canonical stream through the writer of an ingress,
// cut into writes of the given sizes.
func translateStream(t *testing.T, ingress, stream string, cut func(int) int) string {
	t.Helper()
	rec := httptest.NewRecorder()
	tw := newTranslationWriter(rec, codecFor(ingress))
	tw.Header().Set("Content-Type", "text/event-stream")
	tw.WriteHeader(200)
	data := []byte(stream)
	for i := 0; i < len(data); {
		n := cut(i)
		if n < 1 {
			n = 1
		}
		if i+n > len(data) {
			n = len(data) - i
		}
		if _, err := tw.Write(data[i : i+n]); err != nil {
			break
		}
		tw.Flush()
		i += n
	}
	tw.finish()
	return rec.Body.String()
}

type toolSeen struct{ name, args string }

// toolsOf reads every tool call of an ingress stream, by call.
func toolsOf(t *testing.T, ingress, raw string) []toolSeen {
	t.Helper()
	var out []toolSeen
	byIndex := map[float64]int{}
	for _, ev := range sseData(raw) {
		var e map[string]any
		json.Unmarshal([]byte(ev[1]), &e)
		switch ingress {
		case "messages":
			switch e["type"] {
			case "content_block_start":
				if b := e["content_block"].(map[string]any); b["type"] == "tool_use" {
					byIndex[e["index"].(float64)] = len(out)
					out = append(out, toolSeen{name: b["name"].(string)})
				}
			case "content_block_delta":
				d := e["delta"].(map[string]any)
				if d["type"] == "input_json_delta" {
					out[byIndex[e["index"].(float64)]].args += d["partial_json"].(string)
				}
			}
		case "responses":
			if e["type"] == "response.output_item.done" {
				if item := e["item"].(map[string]any); item["type"] == "function_call" {
					out = append(out, toolSeen{name: item["name"].(string), args: item["arguments"].(string)})
				}
			}
		default:
			cands, _ := e["candidates"].([]any)
			for _, c := range cands {
				parts := c.(map[string]any)["content"].(map[string]any)["parts"].([]any)
				for _, p := range parts {
					if fc, ok := p.(map[string]any)["functionCall"].(map[string]any); ok {
						args, _ := json.Marshal(fc["args"])
						out = append(out, toolSeen{name: fc["name"].(string), args: string(args)})
					}
				}
			}
		}
	}
	return out
}

// Every ingress encoder gives the same answer however the canonical stream
// is cut: one byte at a time, inside multi-byte UTF-8, between \r and \n,
// or at random sizes.
func TestTranslatedStreamsSurviveAwkwardSplits(t *testing.T) {
	crlf := strings.ReplaceAll(canonicalTextStream, "\n", "\r\n")
	rng := rand.New(rand.NewSource(7))
	cuts := map[string]func(int) int{
		"whole":  func(int) int { return 1 << 20 },
		"byte":   func(int) int { return 1 },
		"two":    func(int) int { return 2 },
		"prime":  func(int) int { return 7 },
		"random": func(int) int { return 1 + rng.Intn(40) },
	}
	for _, ingress := range []string{"messages", "responses", "generate_content"} {
		var want ingressAnswer
		var wantTools []toolSeen
		for _, source := range []string{canonicalTextStream, crlf} {
			for name, cut := range cuts {
				out := translateStream(t, ingress, source, cut)
				a := readIngress(t, ingress, true, out)
				tools := toolsOf(t, ingress, out)
				if !a.complete || a.errorSeen != "" || a.text != "Héllo, wörld" || a.input != 10 || a.output != 7 || a.cached != 4 {
					t.Fatalf("%s cut %s: %+v\n%s", ingress, name, a, out)
				}
				if len(tools) != 2 || tools[0].name != "weather" || tools[1].name != "time" {
					t.Fatalf("%s cut %s: tools %+v\n%s", ingress, name, tools, out)
				}
				for i, call := range tools {
					var args map[string]string
					if json.Unmarshal([]byte(call.args), &args) != nil || (i == 0 && args["city"] != "Recife") || (i == 1 && args["tz"] != "UTC") {
						t.Fatalf("%s cut %s: interleaved arguments mixed up: %+v", ingress, name, tools)
					}
				}
				if wantTools == nil {
					want, wantTools = a, tools
				} else if a != want {
					t.Fatalf("%s cut %s differs: %+v vs %+v", ingress, name, a, want)
				}
			}
		}
	}
}

// Malformed lines in the canonical stream are skipped, an error object ends
// it with the ingress error event, and an oversized line is refused rather
// than buffered without bound.
func TestTranslatedStreamFaults(t *testing.T) {
	for _, ingress := range []string{"messages", "responses", "generate_content"} {
		junk := "data: {not json\n\n: comment\n\nevent: x\n\n" + canonicalTextStream
		a := readIngress(t, ingress, true, translateStream(t, ingress, junk, func(int) int { return 5 }))
		if !a.complete || a.text != "Héllo, wörld" {
			t.Fatalf("%s: junk lines broke the stream: %+v", ingress, a)
		}
		broken := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hi\"}}]}\n\ndata: {\"error\":{\"message\":\"model overloaded\"}}\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"LEAK\"}}]}\n\ndata: [DONE]\n\n"
		out := translateStream(t, ingress, broken, func(int) int { return 1 << 20 })
		a = readIngress(t, ingress, true, out)
		if a.complete || !strings.Contains(out, "model overloaded") || strings.Contains(out, "LEAK") {
			t.Fatalf("%s: error mid-stream: %s", ingress, out)
		}
		cut := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hi\"}}]}\n\n"
		out = translateStream(t, ingress, cut, func(int) int { return 1 << 20 })
		if a := readIngress(t, ingress, true, out); a.complete || a.errorSeen == "" {
			t.Fatalf("%s: a stream without [DONE] ended cleanly: %s", ingress, out)
		}
		huge := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"" + strings.Repeat("x", translationLineLimit+10)
		rec := httptest.NewRecorder()
		tw := newTranslationWriter(rec, codecFor(ingress))
		tw.Header().Set("Content-Type", "text/event-stream")
		var err error
		for i := 0; i < len(huge) && err == nil; i += 1 << 16 {
			_, err = tw.Write([]byte(huge[i:min(i+1<<16, len(huge))]))
		}
		tw.finish()
		if err == nil || rec.Body.Len() > 4096 || !strings.Contains(rec.Body.String(), "oversized") {
			t.Fatalf("%s: oversized line: err=%v, %d bytes", ingress, err, rec.Body.Len())
		}
	}
}

// Buffered answers: an empty or non-chat body is a 502, an error body is
// reshaped with the provider's message, a gateway problem keeps its shape,
// and an answer over 16 MiB is refused.
func TestTranslatedBufferedAnswers(t *testing.T) {
	run := func(ingress string, status int, body []byte) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		tw := newTranslationWriter(rec, codecFor(ingress))
		tw.Header().Set("Content-Type", "application/json")
		tw.Header().Set("X-Gateway-Provider", "p")
		tw.WriteHeader(status)
		for i := 0; i < len(body); i += 1 << 20 {
			if _, err := tw.Write(body[i:min(i+1<<20, len(body))]); err != nil {
				break
			}
		}
		tw.finish()
		return rec
	}
	for _, ingress := range []string{"messages", "responses", "generate_content"} {
		for _, bad := range []string{"", "null", "{}", `{"choices":[]}`, "<html>oops</html>", `{"choices":[{"message":{"content":5}}]}`} {
			if got := run(ingress, 200, []byte(bad)); got.Code != 502 || !strings.Contains(got.Body.String(), "translation_failed") {
				t.Fatalf("%s %q: %d %s", ingress, bad, got.Code, got.Body.String())
			}
		}
		badArgs := `{"choices":[{"message":{"content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"[1,2"}}]},"finish_reason":"tool_calls"}]}`
		if got := run(ingress, 200, []byte(badArgs)); ingress != "responses" && got.Code != 502 {
			t.Fatalf("%s: tool arguments that are not an object passed: %d %s", ingress, got.Code, got.Body.String())
		}
		problemJSON := `{"error":{"code":"circuit_open","message":"No upstream destination is currently admitted"}}`
		if got := run(ingress, 503, []byte(problemJSON)); got.Code != 503 || strings.TrimSpace(got.Body.String()) != problemJSON {
			t.Fatalf("%s: gateway problem reshaped: %s", ingress, got.Body.String())
		}
		got := run(ingress, 400, []byte(`{"error":{"message":"bad field x","type":"invalid_request_error","param":null,"code":null}}`))
		if got.Code != 400 || !strings.Contains(got.Body.String(), "bad field x") || got.Header().Get("X-Gateway-Provider") != "p" {
			t.Fatalf("%s: provider error: %s", ingress, got.Body.String())
		}
		if got := run(ingress, 500, []byte("\x00\xff garbage")); got.Code != 500 || !strings.Contains(got.Body.String(), "the provider returned an error") {
			t.Fatalf("%s: binary error body: %s", ingress, got.Body.String())
		}
		huge := bytes.Repeat([]byte(" "), translationAnswerLimit+1)
		if got := run(ingress, 200, huge); got.Code != 502 || !strings.Contains(got.Body.String(), "16 MiB") {
			t.Fatalf("%s: huge answer: %d", ingress, got.Code)
		}
	}
}

func TestUpstreamErrorMessageShapes(t *testing.T) {
	cases := map[string][2]string{
		`{"error":{"message":"m1","type":"invalid_request_error","code":"c1"}}`: {"m1", "c1"},
		`{"type":"error","error":{"type":"overloaded_error","message":"m2"}}`:   {"m2", "overloaded_error"},
		`{"error":{"code":429,"message":"m3","status":"RESOURCE_EXHAUSTED"}}`:   {"m3", "RESOURCE_EXHAUSTED"},
		`{"message":"m4"}`: {"m4", ""},
		`{"Message":"m5"}`: {"m5", ""},
		`{"error":"m6"}`:   {"m6", ""},
		`{"object":"error","message":"m7","code":400}`: {"m7", ""},
		`upstream text`: {"upstream text", ""},
		``:              {"the provider returned an error", ""},
	}
	for body, want := range cases {
		if m, c := upstreamErrorMessage([]byte(body)); m != want[0] || c != want[1] {
			t.Errorf("%s: %q %q", body, m, c)
		}
	}
	if len(func() string { m, _ := upstreamErrorMessage([]byte(strings.Repeat("y", 4096))); return m }()) > 512 {
		t.Error("an unbounded error text went to the client")
	}
}
