package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testwait"
)

// openAIChatStream is a Chat Completions stream as the OpenAI API sends
// it: with include_usage, every chunk carries "usage":null and a last
// chunk with "choices":[] carries the usage; without it, neither exists.
func openAIChatStream(includeUsage bool, eol string) string {
	usageNull := ""
	if includeUsage {
		usageNull = `,"usage":null`
	}
	chunk := func(choices string) string {
		return `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"upstream-model","service_tier":"default","system_fingerprint":"fp_1","choices":` + choices + usageNull + `,"obfuscation":"x1"}` + eol + eol
	}
	out := chunk(`[{"index":0,"delta":{"role":"assistant","content":"","refusal":null},"logprobs":null,"finish_reason":null}]`) +
		chunk(`[{"index":0,"delta":{"content":"Hel"},"logprobs":null,"finish_reason":null}]`) +
		chunk(`[{"index":0,"delta":{"content":"lo"},"logprobs":null,"finish_reason":null}]`) +
		chunk(`[{"index":0,"delta":{},"logprobs":null,"finish_reason":"stop"}]`)
	if includeUsage {
		out += `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"upstream-model","service_tier":"default","system_fingerprint":"fp_1","choices":[],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13,"prompt_tokens_details":{"cached_tokens":0,"audio_tokens":0},"completion_tokens_details":{"reasoning_tokens":0,"audio_tokens":0}},"obfuscation":"y2"}` + eol + eol
	}
	return out + "data: [DONE]" + eol + eol
}

// filtered runs data through a usage filter in pieces of step bytes.
func filtered(data string, step int) (string, *usageChunkFilter) {
	f := newUsageChunkFilter()
	var out []byte
	for len(data) > 0 {
		n := min(step, len(data))
		out = append(out, f.feed([]byte(data[:n]))...)
		data = data[n:]
	}
	return string(append(out, f.flush()...)), f
}

func TestUsageChunkFilterGivesTheStreamWithoutUsage(t *testing.T) {
	for _, eol := range []string{"\n", "\r\n", "\r"} {
		in, want := openAIChatStream(true, eol), openAIChatStream(false, eol)
		for step := 1; step <= len(in); step++ {
			got, f := filtered(in, step)
			if got != want {
				t.Fatalf("eol %q step %d:\n got %q\nwant %q", eol, step, got, want)
			}
			if f.dropped != 1 || f.stripped != 4 {
				t.Fatalf("eol %q step %d: dropped %d stripped %d", eol, step, f.dropped, f.stripped)
			}
		}
		// A provider that ignores include_usage keeps its stream byte for byte.
		if got, f := filtered(want, 5); got != want || f.dropped+f.stripped != 0 {
			t.Fatalf("eol %q: stream without usage changed", eol)
		}
	}
	// The observer still reads the usage the client does not see.
	if result := observedStream([]byte(openAIChatStream(true, "\n")), "chat", 3); result.Status != "reported" || *result.InputTokens != 9 || *result.OutputTokens != 4 {
		t.Fatalf("observer: %+v", result)
	}
}

func TestUsageChunkFilterLeavesEverythingElse(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		// Some providers put the usage on the chunk that finishes the
		// choices: the chunk stays, without its usage.
		"usage on the finishing chunk": {
			"data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":2}}\n\n",
			"data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"},
		"usage first":          {"data: {\"usage\":null,\"id\":\"c\",\"choices\":[{}]}\n\n", "data: {\"id\":\"c\",\"choices\":[{}]}\n\n"},
		"usage only member":    {"data: {\"usage\":null}\n\n", "data: {}\n\n"},
		"spaced JSON":          {"data:  { \"id\" : \"c\" , \"usage\" : null , \"choices\" : [ {} ] } \n\n", "data:  { \"id\" : \"c\" , \"choices\" : [ {} ] } \n\n"},
		"escaped key":          {"data: {\"id\":\"c\",\"us\\u0061ge\":null,\"choices\":[{}]}\n\n", "data: {\"id\":\"c\",\"choices\":[{}]}\n\n"},
		"nested usage kept":    {"data: {\"id\":\"c\",\"choices\":[{\"delta\":{\"usage\":1}}]}\n\n", "data: {\"id\":\"c\",\"choices\":[{\"delta\":{\"usage\":1}}]}\n\n"},
		"usage in a string":    {"data: {\"id\":\"c\",\"choices\":[{\"delta\":{\"content\":\"\\\"usage\\\":null,\"}}]}\n\n", "data: {\"id\":\"c\",\"choices\":[{\"delta\":{\"content\":\"\\\"usage\\\":null,\"}}]}\n\n"},
		"two usage members":    {"data: {\"usage\":null,\"id\":\"c\",\"usage\":null,\"choices\":[{}]}\n\n", "data: {\"id\":\"c\",\"choices\":[{}]}\n\n"},
		"comment and id":       {": keepalive\n\nid: 7\nevent: message\ndata: {\"id\":\"c\",\"choices\":[{}],\"usage\":null}\nretry: 10\n\n", ": keepalive\n\nid: 7\nevent: message\ndata: {\"id\":\"c\",\"choices\":[{}]}\nretry: 10\n\n"},
		"no space after colon": {"data:{\"id\":\"c\",\"choices\":[],\"usage\":{\"prompt_tokens\":1}}\n\ndata:[DONE]\n\n", "data:[DONE]\n\n"},
		// Not JSON, not an object, or not valid: forwarded as received.
		"invalid JSON":    {"data: {\"usage\":{\"prompt_tokens\":1},\"choices\":[]\n\n", "data: {\"usage\":{\"prompt_tokens\":1},\"choices\":[]\n\n"},
		"array data":      {"data: [{\"usage\":null}]\n\n", "data: [{\"usage\":null}]\n\n"},
		"error event":     {"data: {\"error\":{\"message\":\"x\"}}\n\n", "data: {\"error\":{\"message\":\"x\"}}\n\n"},
		"empty data":      {"data:\n\n", "data:\n\n"},
		"blank lines":     {"\n\n\ndata: [DONE]\n\n", "\n\n\ndata: [DONE]\n\n"},
		"unfinished tail": {"data: {\"id\":\"c\",\"choices\":[],\"usage\":{\"prompt_tokens\":1}}\n", "data: {\"id\":\"c\",\"choices\":[],\"usage\":{\"prompt_tokens\":1}}\n"},
		// A usage-only chunk is dropped even when its JSON spans lines; a
		// null usage on such a chunk stays, since rewriting it would
		// change its framing.
		"multi-line usage chunk": {"data: {\"choices\":[],\ndata: \"usage\":{\"prompt_tokens\":1}}\n\ndata: [DONE]\n\n", "data: [DONE]\n\n"},
		"multi-line null usage":  {"data: {\"choices\":[{}],\ndata: \"usage\":null}\n\n", "data: {\"choices\":[{}],\ndata: \"usage\":null}\n\n"},
		// An empty choices list with a null usage is not a usage chunk.
		"empty choices null usage": {"data: {\"choices\":[],\"usage\":null,\"prompt_filter_results\":[]}\n\n", "data: {\"choices\":[],\"prompt_filter_results\":[]}\n\n"},
		"empty choices no usage":   {"data: {\"choices\":[],\"prompt_filter_results\":[]}\n\n", "data: {\"choices\":[],\"prompt_filter_results\":[]}\n\n"},
		"spaced empty choices":     {"data: {\"choices\":[ ],\"usage\":{\"prompt_tokens\":1}}\n\n", ""},
		// A compatible backend may leave the usage chunk's choices out or
		// null: a client indexing choices[0] fails on it just the same.
		"usage chunk without choices":   {"data: {\"id\":\"c\",\"usage\":{\"prompt_tokens\":1}}\n\ndata: [DONE]\n\n", "data: [DONE]\n\n"},
		"usage chunk with null choices": {"data: {\"id\":\"c\",\"choices\":null,\"usage\":{\"prompt_tokens\":1}}\n\n", ""},
		// The stream's first line may start with a byte order mark.
		"byte order mark": {"\xef\xbb\xbfdata: {\"id\":\"c\",\"choices\":[{}],\"usage\":null}\n\n", "\xef\xbb\xbfdata: {\"id\":\"c\",\"choices\":[{}]}\n\n"},
		// A repeated member counts by its last value, as the observer reads it.
		"repeated usage, last null": {"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1},\"usage\":null}\n\n", "data: {\"choices\":[]}\n\n"},
		"repeated usage, last set":  {"data: {\"choices\":[],\"usage\":null,\"usage\":{\"prompt_tokens\":1}}\n\n", ""},
	} {
		for _, step := range []int{1, 3, len(tc.in)} {
			if got, _ := filtered(tc.in, step); got != tc.want {
				t.Errorf("%s step %d:\n got %q\nwant %q", name, step, got, tc.want)
			}
		}
	}
}

// SSE dispatches an event at the CR of its blank line: the filter decides
// it there too, so no complete event waits for the LF of a CRLF.
func TestUsageChunkFilterHoldsNoCompleteEvent(t *testing.T) {
	f := newUsageChunkFilter()
	usage := "data: {\"id\":\"c\",\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1}}\r\n\r"
	if got := f.feed([]byte(usage)); len(got) != 0 {
		t.Fatalf("usage chunk forwarded: %q", got)
	}
	// The LF of the dropped event goes with it.
	if got := string(f.feed([]byte("\ndata: [DONE]\r\n\r"))); got != "data: [DONE]\r\n\r" || len(f.event) != 0 {
		t.Fatalf("held or changed: %q, holding %q", got, f.event)
	}
	if got := string(f.feed([]byte("\n"))); got != "\n" {
		t.Fatalf("LF of a forwarded event: %q", got)
	}
	// A cancellation right after that read still finds the stream reported:
	// nothing is left to write.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream := "data: {\"id\":\"c\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"},\"finish_reason\":\"stop\"}],\"usage\":null}\r\n\r\n" + usage + "\ndata: [DONE]\r\n\r"
	recorder := httptest.NewRecorder()
	result := copyStreamFiltered(ctx, recorder, &cancelAfterReader{data: []byte(stream), cancel: cancel}, "chat", nil, newUsageChunkFilter())
	if result.Status != "reported" || result.Termination != "done" {
		t.Fatalf("cancelled after the end: %+v", result)
	}
	if want := "data: {\"id\":\"c\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"},\"finish_reason\":\"stop\"}]}\r\n\r\ndata: [DONE]\r\n\r"; recorder.Body.String() != want {
		t.Fatalf("client stream %q", recorder.Body.String())
	}
}

// cancelAfterReader returns its data in one read, then cancels the context
// and fails, like a provider body whose request context ended.
type cancelAfterReader struct {
	data   []byte
	cancel context.CancelFunc
}

func (r *cancelAfterReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		r.cancel()
		return 0, context.Canceled
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func TestUsageChunkFilterForwardsAnOversizedEventAsItArrives(t *testing.T) {
	big := "data: {\"id\":\"c\",\"choices\":[{\"delta\":{\"content\":\"" + strings.Repeat("a", streamUsageMaxEventBytes+10) + "\"}}],\"usage\":null}\n\n"
	usage := "data: {\"id\":\"c\",\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1}}\n\n"
	in := big + usage + "data: [DONE]\n\n"
	f := newUsageChunkFilter()
	var out []byte
	held := 0
	for i := 0; i < len(in); i += 4096 {
		out = append(out, f.feed([]byte(in[i:min(i+4096, len(in))]))...)
		held = max(held, len(f.event))
	}
	out = append(out, f.flush()...)
	// The oversized event passes untouched, the filter never holds more
	// than its bound, and the next usage chunk is still removed.
	if string(out) != big+"data: [DONE]\n\n" || held > streamUsageMaxEventBytes+1 {
		t.Fatalf("oversized event: %d bytes out, held %d", len(out), held)
	}
}

func TestInjectedStreamOptions(t *testing.T) {
	for name, tc := range map[string]struct {
		body, want string
		ok         bool
	}{
		"absent":                {`{}`, `{"include_usage":true}`, true},
		"null":                  {`{"stream_options":null}`, `{"include_usage":true}`, true},
		"empty object":          {`{"stream_options":{}}`, `{"include_usage":true}`, true},
		"false":                 {`{"stream_options":{"include_usage":false}}`, `{"include_usage":true}`, true},
		"null usage":            {`{"stream_options":{"include_usage":null}}`, `{"include_usage":true}`, true},
		"other members kept":    {`{"stream_options":{"include_obfuscation":false}}`, `{"include_obfuscation":false,"include_usage":true}`, true},
		"client asked":          {`{"stream_options":{"include_usage":true}}`, ``, false},
		"not a boolean":         {`{"stream_options":{"include_usage":"yes"}}`, ``, false},
		"not an object":         {`{"stream_options":"usage"}`, ``, false},
		"array":                 {`{"stream_options":[]}`, ``, false},
		"spaced client request": {`{"stream_options":{"include_usage": true }}`, ``, false},
	} {
		var body map[string]json.RawMessage
		if err := json.Unmarshal([]byte(tc.body), &body); err != nil {
			t.Fatal(err)
		}
		got, ok := injectedStreamOptions(body)
		if ok != tc.ok || ok && string(got) != tc.want {
			t.Errorf("%s: %s %v", name, got, ok)
		}
		out := withInjectedStreamUsage(body)
		if !tc.ok && fmt.Sprint(out) != fmt.Sprint(body) {
			t.Errorf("%s: body changed", name)
		}
		if tc.ok && (string(out["stream_options"]) != tc.want || fmt.Sprint(body) == fmt.Sprint(out) && tc.body != `{"stream_options":{"include_usage":true}}`) {
			t.Errorf("%s: injected body %s", name, out["stream_options"])
		}
	}
	// The client's own body is never changed.
	body := map[string]json.RawMessage{"stream_options": json.RawMessage(`{"include_usage":false}`)}
	withInjectedStreamUsage(body)
	if string(body["stream_options"]) != `{"include_usage":false}` {
		t.Fatal("client body mutated")
	}
}

// usageHonoringUpstream is a Chat Completions provider that streams its
// usage only when asked, like the OpenAI API, unless it ignores the
// option. It records each request's stream_options.
type usageHonoringUpstream struct {
	srv     *httptest.Server
	mu      sync.Mutex
	options []string
	bodies  []map[string]json.RawMessage
	ignore  bool
	// model is the model the answer names; upstream-model by default.
	model string
}

func newUsageHonoringUpstream(t *testing.T) *usageHonoringUpstream {
	u := &usageHonoringUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		u.mu.Lock()
		u.options = append(u.options, string(body["stream_options"]))
		u.bodies = append(u.bodies, body)
		ignore, model := u.ignore, u.model
		u.mu.Unlock()
		if string(body["stream"]) != "true" {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"id":"c","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"Hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13}}`)
			return
		}
		include := !ignore && includeUsageOf(body)
		w.Header().Set("Content-Type", "text/event-stream")
		data := openAIChatStream(include, "\n")
		if model != "" {
			data = strings.ReplaceAll(data, "upstream-model", model)
		}
		for _, event := range strings.SplitAfter(data, "\n\n") {
			io.WriteString(w, event)
			http.NewResponseController(w).Flush()
		}
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *usageHonoringUpstream) lastOptions() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.options) == 0 {
		return "<no call>"
	}
	return u.options[len(u.options)-1]
}

func TestStreamUsageInjectMetersWhatTheClientDoesNotSee(t *testing.T) {
	u := newUsageHonoringUpstream(t)
	s := fixture(t, u.srv.URL)
	c := s.config.Load()
	c.Features["stream_usage"], c.Features["usage_valuation"], c.Features["manual_price_catalog"] = true, true, true
	c.PriceBook = []config.ManualPrice{{ProviderID: "a", ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
	var logs lockedBuffer
	s.log = slog.New(slog.NewJSONHandler(&logs, nil))
	drain := attachEvents(t, s)
	const prompt = `"messages":[{"role":"user","content":"hi"}]`
	for _, step := range []struct {
		name, mode, body, upstream, client string
		tokens                             bool
	}{
		// Before: the client's choice decides, and an unasked stream has no tokens.
		{"client mode, no usage asked", "", `{"model":"public","stream":true,` + prompt + `}`, "", openAIChatStream(false, "\n"), false},
		// inject: the provider is asked, the client gets the same stream.
		{"inject, no usage asked", "inject", `{"model":"public","stream":true,` + prompt + `}`, `{"include_usage":true}`, openAIChatStream(false, "\n"), true},
		{"inject, usage false", "inject", `{"model":"public","stream":true,"stream_options":{"include_usage":false,"include_obfuscation":true},` + prompt + `}`, `{"include_obfuscation":true,"include_usage":true}`, openAIChatStream(false, "\n"), true},
		// A client that asked keeps exactly what it asked for.
		{"inject, usage asked", "inject", `{"model":"public","stream":true,"stream_options":{"include_usage":true},` + prompt + `}`, `{"include_usage":true}`, openAIChatStream(true, "\n"), true},
		{"client mode, usage asked", "client", `{"model":"public","stream":true,"stream_options":{"include_usage":true},` + prompt + `}`, `{"include_usage":true}`, openAIChatStream(true, "\n"), true},
	} {
		c.Models[0].StreamUsage = step.mode
		got := call(s, "POST", "/v1/chat/completions", testToken, step.body)
		if got.Code != 200 || got.Body.String() != step.client {
			t.Fatalf("%s: %d\n got %q\nwant %q", step.name, got.Code, got.Body.String(), step.client)
		}
		if options := u.lastOptions(); options != step.upstream {
			t.Fatalf("%s: provider received stream_options %q, want %q", step.name, options, step.upstream)
		}
	}
	events := drain()
	if len(events) != 5 {
		t.Fatalf("events: %d", len(events))
	}
	for i, e := range events {
		tokens, cost := e["tokens"].(map[string]any), e["cost"].(map[string]any)
		measured := i != 0
		if measured && (tokens["input"] != float64(9) || tokens["output"] != float64(4) || cost["state"] != "known" || e["result"] != "success" || e["truncated"] != false) {
			t.Fatalf("event %d: tokens %v cost %v", i, tokens, cost)
		}
		if !measured && (tokens["input"] != nil || tokens["output"] != nil || cost["state"] != "estimated" || cost["amount"] == nil) {
			t.Fatalf("unmeasured event %d: tokens %v cost %v", i, tokens, cost)
		}
	}
	// The log says the usage was injected and what the client was spared,
	// only for the requests that injected it.
	if n := strings.Count(logs.text(), `"usage_injected":{"chunks_removed":1,"members_removed":4}`); n != 2 {
		t.Fatalf("injected log records: %d\n%s", n, logs.text())
	}
}

func TestStreamUsageInjectAppliesOnlyToStreamsUnderTheFlag(t *testing.T) {
	u := newUsageHonoringUpstream(t)
	s := fixture(t, u.srv.URL)
	c := s.config.Load()
	c.Models[0].StreamUsage = "inject"
	// Without stream_usage nothing reads the usage: nothing is asked.
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 200 || got.Body.String() != openAIChatStream(false, "\n") || u.lastOptions() != "" {
		t.Fatalf("flag off: %d %q options %q", got.Code, got.Body.String(), u.lastOptions())
	}
	// An answer that is not a stream always has its usage.
	c.Features["stream_usage"] = true
	got = call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 200 || u.lastOptions() != "" {
		t.Fatalf("non-stream: %d options %q", got.Code, u.lastOptions())
	}
	// A client value the gateway cannot complete is the client's request.
	call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","stream":true,"stream_options":{"include_usage":"yes"},"messages":[{"role":"user","content":"hi"}]}`)
	if u.lastOptions() != `{"include_usage":"yes"}` {
		t.Fatalf("client value replaced: %q", u.lastOptions())
	}
}

func TestStreamUsageInjectWithAProviderThatIgnoresTheOption(t *testing.T) {
	u := newUsageHonoringUpstream(t)
	u.ignore = true
	s := fixture(t, u.srv.URL)
	c := s.config.Load()
	c.Features["stream_usage"] = true
	c.Models[0].StreamUsage = "inject"
	var logs lockedBuffer
	s.log = slog.New(slog.NewJSONHandler(&logs, nil))
	drain := attachEvents(t, s)
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 200 || got.Body.String() != openAIChatStream(false, "\n") || u.lastOptions() != `{"include_usage":true}` {
		t.Fatalf("ignoring provider: %d %q", got.Code, got.Body.String())
	}
	// Nothing was reported, so nothing is known: never zero.
	e := oneEvent(t, drain())
	if tokens := e["tokens"].(map[string]any); tokens["input"] != nil || tokens["output"] != nil {
		t.Fatalf("tokens invented: %v", tokens)
	}
	if !strings.Contains(logs.text(), `"measurement":"missing"`) || !strings.Contains(logs.text(), `"chunks_removed":0`) {
		t.Fatalf("log: %s", logs.text())
	}
}

// A translated provider streams its usage whatever the client asked; with
// inject, its translator emits the usage chunk the observer meters, and the
// client still gets no usage chunk.
func TestStreamUsageInjectOnATranslatedTarget(t *testing.T) {
	// A translator names chunks with a fresh ID and the current second.
	created := regexp.MustCompile(`"created":\d+|"id":"chatcmpl-[0-9a-f]+"`)
	for _, upstream := range []string{"anthropic", "gemini", "bedrock", "cohere", "openai-responses"} {
		u := newDialectUpstream(t)
		var bodies []string
		var tokens []any
		for _, mode := range []string{"", "inject"} {
			s := translationServer(t, u, "chat", upstream)
			s.base.Features["stream_usage"] = true
			s.base.Models[0].StreamUsage = mode
			drain := attachEvents(t, s)
			got := sendIngress(s, "POST", "/v1/chat/completions", `{"model":"m","stream":true,"messages":[{"role":"user","content":"Hi"}]}`)
			if got.Code != 200 || !strings.HasSuffix(got.Body.String(), "data: [DONE]\n\n") {
				t.Fatalf("%s %q: %d %s", upstream, mode, got.Code, got.Body.String())
			}
			if strings.Contains(got.Body.String(), `"usage"`) {
				t.Fatalf("%s %q: the client received a usage: %s", upstream, mode, got.Body.String())
			}
			bodies = append(bodies, created.ReplaceAllString(got.Body.String(), `-`))
			tokens = append(tokens, oneEvent(t, drain())["tokens"].(map[string]any)["input"])
		}
		if bodies[0] != bodies[1] {
			t.Fatalf("%s: the client stream changed:\n%s\n%s", upstream, bodies[0], bodies[1])
		}
		// Before: the provider's usage was read only for a budget or a
		// valuation; the request itself recorded no tokens.
		if tokens[0] != nil || tokens[1] != float64(10) {
			t.Fatalf("%s: tokens %v", upstream, tokens)
		}
	}
}

func TestStreamUsageInjectCancellationEndsTheStream(t *testing.T) {
	started := make(chan struct{})
	upstreamDone := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(upstreamDone)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hel\"}}],\"usage\":null}\n\n")
		// Half an event: the filter holds it while the client leaves.
		io.WriteString(w, "data: {\"id\":\"c\",\"choices\":[{\"index\":0,")
		http.NewResponseController(w).Flush()
		close(started)
		testwait.Gone(t, r)
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Features["stream_usage"] = true
	c.Models[0].StreamUsage = "inject"
	var logs lockedBuffer
	s.log = slog.New(slog.NewJSONHandler(&logs, nil))
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, "POST", gateway.URL+"/v1/chat/completions", strings.NewReader(`{"model":"public","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	request.Header.Set("Authorization", "Bearer "+testToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	first := make([]byte, 256)
	n, _ := response.Body.Read(first)
	if want := "data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hel\"}}]}\n\n"; string(first[:n]) != want {
		t.Fatalf("first event %q", first[:n])
	}
	<-started
	cancel()
	response.Body.Close()
	select {
	case <-upstreamDone:
	case <-time.After(10 * time.Second):
		t.Fatal("the provider call outlived the client")
	}
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(logs.text(), `"msg":"stream_usage"`) {
		if time.Now().After(deadline) {
			t.Fatalf("stream did not end: %s", logs.text())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(logs.text(), `"measurement":"cancelled"`) {
		t.Fatalf("cancelled stream: %s", logs.text())
	}
}

// A provider read error after a held half event: the client receives the
// half event as before, then the interruption event.
func TestStreamUsageInjectReadErrorDeliversWhatWasHeld(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", "1000")
		io.WriteString(w, "data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hel\"}}],\"usage\":null}\n\ndata: {\"id\"")
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Features["stream_usage"] = true
	c.Models[0].StreamUsage = "inject"
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	want := "data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hel\"}}]}\n\ndata: {\"id\"" + string(streamInterruption("chat"))
	if got.Body.String() != want {
		t.Fatalf("read error:\n got %q\nwant %q", got.Body.String(), want)
	}
}

// Under a budget, an inject alias admits exactly the stream_options the
// injection completes, plus include_obfuscation, which changes padding.
func TestQuotaAdmitsTheStreamsInjectionCompletes(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"quota_streaming": true, "stream_usage": true}}
	for options, want := range map[string]bool{
		``:                       true,
		`,"stream_options":null`: true,
		`,"stream_options":{}`:   true,
		`,"stream_options":{"include_usage":false}`:                             true,
		`,"stream_options":{"include_usage":null}`:                              true,
		`,"stream_options":{"include_usage":true}`:                              true,
		`,"stream_options":{"include_usage":false,"include_obfuscation":false}`: true,
		`,"stream_options":{"include_usage":"yes"}`:                             false,
		`,"stream_options":{"include_obfuscation":"no"}`:                        false,
		`,"stream_options":{"continuous_usage_stats":true}`:                     false,
		`,"stream_options":[]`:                                                  false,
	} {
		body := decodeNumbers(t, `{"stream":true`+options+`}`)
		if got := quotaStreamAllowed(c, body, true, true); got != want {
			t.Errorf("inject %s: %v", options, got)
		}
		// Without inject only the client's own request for the usage counts.
		if got := quotaStreamAllowed(c, body, true); got != (options == `,"stream_options":{"include_usage":true}`) {
			t.Errorf("client %s: %v", options, got)
		}
		var raw map[string]json.RawMessage
		_ = json.Unmarshal([]byte(`{"stream":true`+options+`}`), &raw)
		// Every admitted value is one the gateway completes or the client
		// asked for: admission never assumes a usage nobody requested.
		if _, injects := injectedStreamOptions(raw); want && !injects && !includeUsageOf(raw) {
			t.Errorf("%s admitted without usage", options)
		}
	}
}
