package bench

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Every dialect, JSON and stream, against the mock: no failures, the
// output tokens the dialect reported, and a first token in the stream.
func TestDialectsAgainstMockReportUsageAndTTFT(t *testing.T) {
	srv := httptest.NewServer(MockHandler(MockOptions{TTFT: 20 * time.Millisecond, Interval: 2 * time.Millisecond, Tokens: 5}))
	defer srv.Close()
	for _, api := range []string{APIChat, APIResponses, APIMessages} {
		for _, stream := range []bool{false, true} {
			r, err := Run(context.Background(), []Target{{Name: api, BaseURL: srv.URL + "/v1", Model: "m", API: api}},
				Options{Requests: 3, Concurrency: 1, Rounds: 1, MaxTokens: 5, Prompt: "x", Stream: stream})
			if err != nil {
				t.Fatal(err)
			}
			st := r.Results[0]
			if st.Errors != 0 || st.LatencyMS["p50"] < 28 {
				t.Fatalf("%s stream=%t: %+v", api, stream, st)
			}
			// 5 tokens per call: the dialect's usage was read, not guessed.
			if got := st.OutputTokensSec * float64(r.Results[0].Requests) / st.RequestsPerSec; got < 14.5 || got > 15.5 {
				t.Fatalf("%s stream=%t: %.1f tokens over 3 calls, want 15", api, stream, got)
			}
			if stream && (st.TTFTMS["p50"] < 20 || st.TTFTMS["p50"] > st.LatencyMS["p50"]) {
				t.Fatalf("%s: ttft %.1f latency %.1f", api, st.TTFTMS["p50"], st.LatencyMS["p50"])
			}
		}
	}
}

// The request each dialect sends: its path, its own output ceiling field
// and, for Messages, the version header.
func TestDialectRequests(t *testing.T) {
	seen := map[string]map[string]any{}
	headers := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		seen[r.URL.Path] = body
		headers[r.URL.Path] = r.Header.Get("anthropic-version")
		w.WriteHeader(500)
	}))
	defer srv.Close()
	for _, api := range []string{"", APIResponses, APIMessages} {
		_, _ = Run(context.Background(), []Target{{Name: "t", BaseURL: srv.URL + "/v1/", Model: "m", API: api}},
			Options{Requests: 1, Concurrency: 1, Rounds: 1, MaxTokens: 7, Prompt: "hi", Stream: true})
	}
	chat, responses, messages := seen["/v1/chat/completions"], seen["/v1/responses"], seen["/v1/messages"]
	if chat["max_tokens"] != 7.0 || chat["stream_options"] == nil || chat["messages"] == nil {
		t.Fatalf("chat %v", chat)
	}
	if responses["input"] != "hi" || responses["max_output_tokens"] != 7.0 || responses["store"] != false || responses["stream"] != true || responses["messages"] != nil {
		t.Fatalf("responses %v", responses)
	}
	if messages["max_tokens"] != 7.0 || messages["messages"] == nil || messages["stream_options"] != nil || headers["/v1/messages"] != "2023-06-01" {
		t.Fatalf("messages %v %v", messages, headers)
	}
	if _, err := Run(context.Background(), []Target{{Name: "t", BaseURL: srv.URL, Model: "m", API: "gemini"}},
		Options{Requests: 1, Concurrency: 1, Rounds: 1, MaxTokens: 1, Prompt: "x"}); err == nil {
		t.Fatal("unknown api accepted")
	}
}

// A stream cut before the dialect's terminal event, or one that reports an
// error event, is a failure: a gateway that drops the end of an answer
// must not look faster.
func TestStreamWithoutTerminalEventIsAFailure(t *testing.T) {
	cases := map[string]struct{ api, body, want string }{
		"chat cut":          {APIChat, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n", "incomplete stream"},
		"responses cut":     {APIResponses, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n", "incomplete stream"},
		"responses failed":  {APIResponses, "data: {\"type\":\"response.failed\",\"response\":{}}\n\n", "stream response.failed"},
		"messages cut":      {APIMessages, "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n", "incomplete stream"},
		"messages error":    {APIMessages, "data: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n", "stream error"},
		"messages complete": {APIMessages, "data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":3}}\n\ndata: {\"type\":\"message_stop\"}\n\n", ""},
		// The output ceiling ends a Responses stream with response.incomplete:
		// complete, as Chat's "length"; any other reason is a failure.
		"responses ceiling":    {APIResponses, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\ndata: {\"type\":\"response.incomplete\",\"response\":{\"incomplete_details\":{\"reason\":\"max_output_tokens\"},\"usage\":{\"output_tokens\":16}}}\n\n", ""},
		"responses filtered":   {APIResponses, "data: {\"type\":\"response.incomplete\",\"response\":{\"incomplete_details\":{\"reason\":\"content_filter\"}}}\n\n", "stream response.incomplete"},
		"chat error then done": {APIChat, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: {\"error\":{\"message\":\"boom\"}}\n\ndata: [DONE]\n\n", "stream error"},
		"chat empty":           {APIChat, "data: [DONE]\n\n", "empty stream"},
		// The type from the event: line when the data leaves it out.
		"messages event line": {APIMessages, "event: content_block_delta\ndata: {\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\nevent: message_stop\ndata: {}\n\n", ""},
	}
	for name, c := range cases {
		res := readStream(c.api, strings.NewReader(c.body), time.Now())
		if res.failure != c.want {
			t.Errorf("%s: failure %q, want %q", name, res.failure, c.want)
		}
	}
	if n, f := readJSON(APIResponses, strings.NewReader(`{"object":"response","status":"incomplete","usage":{"output_tokens":2}}`)); f != "incomplete response" || n != 0 {
		t.Errorf("incomplete Responses JSON: %d %q", n, f)
	}
	if _, f := readJSON(APIChat, strings.NewReader(`not json`)); f != "invalid body" {
		t.Errorf("broken chat JSON: %q", f)
	}
	if n, f := readJSON(APIResponses, strings.NewReader(`{"object":"response","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"usage":{"output_tokens":16}}`)); f != "" || n != 16 {
		t.Errorf("Responses at the output ceiling: %d %q", n, f)
	}
	for body, want := range map[string]string{`{"error":{"message":"x"}}`: "error body", `{"usage":{"completion_tokens":3}}`: "incomplete response", `{"error":null,"choices":[{}],"usage":{"completion_tokens":3}}`: ""} {
		if _, f := readJSON(APIChat, strings.NewReader(body)); f != want {
			t.Errorf("chat %s: %q, want %q", body, f, want)
		}
	}
}

// Overhead is measured against the target's own baseline when it names one.
func TestPerTargetBaseline(t *testing.T) {
	srv := httptest.NewServer(MockHandler(MockOptions{Tokens: 1}))
	defer srv.Close()
	slow := httptest.NewServer(MockHandler(MockOptions{TTFT: 15 * time.Millisecond, Tokens: 1}))
	defer slow.Close()
	r, err := Run(context.Background(), []Target{
		{Name: "direct chat", BaseURL: srv.URL + "/v1", Model: "m"},
		{Name: "direct messages", BaseURL: slow.URL + "/v1", Model: "m", API: APIMessages},
		{Name: "gw messages", BaseURL: slow.URL + "/v1", Model: "m", API: APIMessages, Baseline: "direct messages"},
		{Name: "gw chat", BaseURL: slow.URL + "/v1", Model: "m"},
	}, Options{Requests: 4, Concurrency: 1, Rounds: 1, MaxTokens: 1, Prompt: "x", Baseline: "direct chat"})
	if err != nil {
		t.Fatal(err)
	}
	gwMessages, gwChat := r.Results[2].OverheadP50MS, r.Results[3].OverheadP50MS
	if r.Results[0].OverheadP50MS != nil || gwMessages == nil || *gwMessages > 10 || gwChat == nil || *gwChat < 10 {
		t.Fatalf("overheads: messages %v chat %v", gwMessages, gwChat)
	}
	// A baseline that names no target is refused; one with no successful
	// call gives no overhead instead of the full latency.
	if _, err := Run(context.Background(), []Target{{Name: "a", BaseURL: srv.URL + "/v1", Model: "m", Baseline: "nobody"}},
		Options{Requests: 1, Concurrency: 1, Rounds: 1, MaxTokens: 1, Prompt: "x"}); err == nil {
		t.Fatal("unknown baseline accepted")
	}
	r, _ = Run(context.Background(), []Target{
		{Name: "down", BaseURL: srv.URL + "/missing", Model: "m"},
		{Name: "gw", BaseURL: srv.URL + "/v1", Model: "m"},
	}, Options{Requests: 2, Concurrency: 1, Rounds: 1, MaxTokens: 1, Prompt: "x", Baseline: "down"})
	if r.Results[0].Errors != 2 || r.Results[1].OverheadP50MS != nil {
		t.Fatalf("failed baseline: %+v", r.Results)
	}
}

type rawEvent struct{ name, data string }

// events reads an SSE body into events, checking that every event ends
// with the given terminator.
func events(t *testing.T, body io.Reader, end string) []rawEvent {
	t.Helper()
	raw, _ := io.ReadAll(body)
	text := string(raw)
	if !strings.HasSuffix(text, end) {
		t.Fatalf("stream does not end with %q: %q", end, text[max(0, len(text)-40):])
	}
	var out []rawEvent
	for _, block := range strings.Split(strings.TrimSuffix(text, end), end) {
		var ev rawEvent
		sc := bufio.NewScanner(strings.NewReader(block))
		for sc.Scan() {
			line := strings.TrimRight(sc.Text(), "\r")
			if v, ok := strings.CutPrefix(line, "event: "); ok {
				ev.name = v
			} else if v, ok := strings.CutPrefix(line, "data: "); ok {
				ev.data = v
			} else if line != "" {
				t.Fatalf("unexpected line %q", line)
			}
		}
		out = append(out, ev)
	}
	return out
}

func post(t *testing.T, url, body string) *http.Response {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func typeOf(t *testing.T, data string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(data), &m); err != nil {
		t.Fatalf("event data %q: %v", data, err)
	}
	return m
}

// The Anthropic Messages stream: event names match their type, input usage
// in message_start, cumulative output usage and the stop reason in
// message_delta, then message_stop.
func TestMockMessagesStreamFraming(t *testing.T) {
	srv := httptest.NewServer(MockHandler(MockOptions{Tokens: 3}))
	defer srv.Close()
	resp := post(t, srv.URL+"/v1/messages", `{"model":"claude-x","stream":true,"max_tokens":3,"messages":[]}`)
	evs := events(t, resp.Body, "\n\n")
	var names []string
	for _, ev := range evs {
		m := typeOf(t, ev.data)
		if m["type"] != ev.name {
			t.Fatalf("event %q carries type %v", ev.name, m["type"])
		}
		names = append(names, ev.name)
	}
	want := "message_start content_block_start ping content_block_delta content_block_delta content_block_delta content_block_stop message_delta message_stop"
	if strings.Join(names, " ") != want {
		t.Fatalf("events %v", names)
	}
	start := typeOf(t, evs[0].data)["message"].(map[string]any)
	usage := start["usage"].(map[string]any)
	if start["model"] != "claude-x" || usage["input_tokens"] != 8.0 || usage["service_tier"] != "standard" {
		t.Fatalf("message_start %v", start)
	}
	delta := typeOf(t, evs[7].data)
	if delta["usage"].(map[string]any)["output_tokens"] != 3.0 || delta["delta"].(map[string]any)["stop_reason"] != "end_turn" {
		t.Fatalf("message_delta %v", delta)
	}
	var msg map[string]any
	_ = json.NewDecoder(post(t, srv.URL+"/v1/messages", `{"model":"claude-x","max_tokens":3,"messages":[]}`).Body).Decode(&msg)
	if msg["type"] != "message" || msg["stop_reason"] != "end_turn" || msg["usage"].(map[string]any)["output_tokens"] != 3.0 {
		t.Fatalf("message %v", msg)
	}
}

// The Responses stream: increasing sequence numbers, text deltas, and the
// usage in response.completed, which ends it.
func TestMockResponsesStreamFraming(t *testing.T) {
	srv := httptest.NewServer(MockHandler(MockOptions{Tokens: 2}))
	defer srv.Close()
	evs := events(t, post(t, srv.URL+"/v1/responses", `{"model":"gpt-x","stream":true,"input":"x"}`).Body, "\n\n")
	var names []string
	for i, ev := range evs {
		m := typeOf(t, ev.data)
		if m["type"] != ev.name || m["sequence_number"] != float64(i) {
			t.Fatalf("event %d %q: %v", i, ev.name, m)
		}
		names = append(names, ev.name)
	}
	want := "response.created response.in_progress response.output_item.added response.content_part.added response.output_text.delta response.output_text.delta response.output_text.done response.content_part.done response.output_item.done response.completed"
	if strings.Join(names, " ") != want {
		t.Fatalf("events %v", names)
	}
	done := typeOf(t, evs[len(evs)-1].data)["response"].(map[string]any)
	usage := done["usage"].(map[string]any)
	if done["status"] != "completed" || done["model"] != "gpt-x" || usage["output_tokens"] != 2.0 || usage["input_tokens"] != 8.0 || usage["total_tokens"] != 10.0 {
		t.Fatalf("response.completed %v", done)
	}
	var obj map[string]any
	_ = json.NewDecoder(post(t, srv.URL+"/v1/responses", `{"model":"gpt-x","input":"x"}`).Body).Decode(&obj)
	if obj["object"] != "response" || obj["status"] != "completed" || obj["usage"].(map[string]any)["output_tokens"] != 2.0 {
		t.Fatalf("response %v", obj)
	}
}

// Gemini: data-only events ended by CRLF CRLF as Google sends them, running
// usageMetadata, and the finish reason with the final counts on the last
// chunk; the model comes from the path and the JSON-array stream is refused.
func TestMockGeminiFramingAndUsage(t *testing.T) {
	srv := httptest.NewServer(MockHandler(MockOptions{Tokens: 3}))
	defer srv.Close()
	body := `{"contents":[{"role":"user","parts":[{"text":"x"}]}]}`
	evs := events(t, post(t, srv.URL+"/v1beta/models/gemini-x:streamGenerateContent?alt=sse", body).Body, "\r\n\r\n")
	if len(evs) != 3 {
		t.Fatalf("%d events", len(evs))
	}
	for i, ev := range evs {
		m := typeOf(t, ev.data)
		usage := m["usageMetadata"].(map[string]any)
		candidate := m["candidates"].([]any)[0].(map[string]any)
		_, finished := candidate["finishReason"]
		if ev.name != "" || m["modelVersion"] != "gemini-x" || usage["candidatesTokenCount"] != float64(i+1) || usage["totalTokenCount"] != float64(9+i) || finished != (i == 2) {
			t.Fatalf("chunk %d: %v", i, m)
		}
	}
	var one map[string]any
	_ = json.NewDecoder(post(t, srv.URL+"/v1beta/models/gemini-x:generateContent", body).Body).Decode(&one)
	if one["usageMetadata"].(map[string]any)["candidatesTokenCount"] != 3.0 || one["candidates"].([]any)[0].(map[string]any)["finishReason"] != "STOP" {
		t.Fatalf("generateContent %v", one)
	}
	if resp := post(t, srv.URL+"/v1beta/models/gemini-x:streamGenerateContent", body); resp.StatusCode != 400 {
		t.Fatalf("JSON-array stream: %d", resp.StatusCode)
	}
	if resp := post(t, srv.URL+"/v1beta/models/gemini-x:countTokens", body); resp.StatusCode != 404 {
		t.Fatalf("other method: %d", resp.StatusCode)
	}
}

// The realistic profile in a Gemini path segment: "@" and "," cannot be
// sent there, so "name--ttft--interval" selects the same timing.
func TestMockPathSafeTiming(t *testing.T) {
	m := mock{opts: MockOptions{TTFT: time.Second}, tokens: 1}
	for model, want := range map[string][2]time.Duration{
		"m@300ms,20ms": {300 * time.Millisecond, 20 * time.Millisecond}, "m--300ms--20ms": {300 * time.Millisecond, 20 * time.Millisecond},
		"m": {time.Second, 0}, "m--bad--20ms": {time.Second, 0}, "gemini-2.5-flash": {time.Second, 0},
		// Caller input bounded: no profile above a minute or below zero.
		"m--1000h--1ms": {time.Second, 0}, "m@-1s,1ms": {time.Second, 0},
	} {
		if ttft, gap := m.timing(model); ttft != want[0] || gap != want[1] {
			t.Errorf("%s: %s %s", model, ttft, gap)
		}
	}
	srv := httptest.NewServer(MockHandler(MockOptions{Tokens: 3}))
	defer srv.Close()
	start := time.Now()
	resp := post(t, srv.URL+"/v1beta/models/m--40ms--10ms:streamGenerateContent?alt=sse", `{"contents":[]}`)
	_, _ = io.ReadAll(resp.Body)
	if elapsed := time.Since(start); elapsed < 60*time.Millisecond {
		t.Fatalf("path profile ignored: %s", elapsed)
	}
}
