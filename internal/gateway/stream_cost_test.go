package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// The in-band cost on a stream's final usage event carries the
// trailer's value, only when it is known, and changes nothing else.
func TestStreamCostInBandMatchesTheTrailer(t *testing.T) {
	s := pricedFixture(t, rateLimitedUpstream(t, nil).URL)
	c := s.config.Load()
	c.Server.ResponseHeaders = config.ResponseHeaders{Cost: true, StreamCost: true}
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	post := func(body string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest("POST", gateway.URL+"/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(raw)
	}
	stream := `{"model":"public","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`
	resp, body := post(stream)
	trailer := resp.Trailer.Get(costHeader)
	if resp.StatusCode != 200 || trailer != "0.000017" {
		t.Fatal(resp.StatusCode, trailer, body)
	}
	want := strings.Replace(openAIChatStream(true, "\n"), `"obfuscation":"y2"}`, `"obfuscation":"y2","gateway_cost_usd":"0.000017"}`, 1)
	if want == openAIChatStream(true, "\n") {
		t.Fatal("fixture shape changed")
	}
	if body != want {
		t.Fatalf("in-band cost:\n got %q\nwant %q", body, want)
	}
	// Exactly one event carries it: the usage-only chunk.
	if strings.Count(body, streamCostMember) != 1 {
		t.Fatal("member repeated", body)
	}
	// With valuation off, the stream has no cost trailer value or member.
	c.Features["usage_valuation"] = false
	resp, body = post(stream)
	if resp.Trailer.Get(costHeader) != "" || strings.Contains(body, streamCostMember) || body != openAIChatStream(true, "\n") {
		t.Fatal("unknown cost sent in band", body)
	}
	// Off: the stream is relayed as before.
	c.Features["usage_valuation"] = true
	c.Server.ResponseHeaders.StreamCost = false
	if _, body = post(stream); strings.Contains(body, streamCostMember) {
		t.Fatal("member with the option off")
	}
}

func TestStreamCostRequiresCost(t *testing.T) {
	c := &config.Config{Server: config.ServerConfig{ResponseHeaders: config.ResponseHeaders{StreamCost: true}}}
	if streamCostWanted(c, httptest.NewRequest("POST", "/v1/chat/completions", nil)) {
		t.Fatal("stream_cost without cost")
	}
}

func costFilter(profile, amount string, known bool) *costTailFilter {
	return newCostTailFilter(profile, func(streamUsageResult, *valuationAttempt) (string, bool) { return amount, known })
}

func runCostFilter(f *costTailFilter, chunks []string, settle bool) string {
	var out strings.Builder
	for _, c := range chunks {
		out.Write(f.feed([]byte(c)))
	}
	if settle {
		f.settle(streamUsageResult{Status: "reported"}, nil)
	}
	out.Write(f.flush())
	return out.String()
}

func TestCostTailFilterDialectsAndFraming(t *testing.T) {
	chat := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\r\n\r\n" +
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1}}\r\n\r\n" +
		"data: [DONE]\r\n\r\n"
	// Split byte by byte: framing and CRLF survive.
	var parts []string
	for _, b := range chat {
		parts = append(parts, string(b))
	}
	got := runCostFilter(costFilter("chat", "0.5", true), parts, true)
	if got != strings.Replace(chat, `"usage":{"prompt_tokens":1}}`, `"usage":{"prompt_tokens":1},"gateway_cost_usd":"0.5"}`, 1) {
		t.Fatalf("chat: %q", got)
	}
	// Not settled (the stream did not end cleanly): released unchanged.
	if got := runCostFilter(costFilter("chat", "0.5", true), []string{chat}, false); got != chat {
		t.Fatalf("unsettled changed: %q", got)
	}
	// Unknown: unchanged.
	if got := runCostFilter(costFilter("chat", "", false), []string{chat}, true); got != chat {
		t.Fatalf("unknown changed: %q", got)
	}
	responses := "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"x\"}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":3}}}\n\n"
	got = runCostFilter(costFilter("responses", "1.25", true), []string{responses}, true)
	var last map[string]any
	lines := strings.Split(strings.TrimSpace(got), "\n")
	if err := json.Unmarshal([]byte(strings.TrimPrefix(lines[len(lines)-1], "data: ")), &last); err != nil || last[streamCostMember] != "1.25" || last["type"] != "response.completed" {
		t.Fatalf("responses: %q", got)
	}
	messages := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":2}}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	got = runCostFilter(costFilter("messages", "2", true), []string{messages}, true)
	if !strings.Contains(got, `"usage":{"output_tokens":5},"gateway_cost_usd":"2"}`) || !strings.HasSuffix(got, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n") || strings.Count(got, streamCostMember) != 1 {
		t.Fatalf("messages: %q", got)
	}
	// Other profiles have no filter.
	if newCostTailFilter("generate_content", nil) != nil {
		t.Fatal("unsupported profile filtered")
	}
}

func TestCostTailFilterBoundsAndLaterUsage(t *testing.T) {
	usage := "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1}}\n\n"
	big := "data: {\"x\":\"" + strings.Repeat("a", streamCostHoldBytes) + "\"}\n\n"
	f := costFilter("chat", "0.5", true)
	out := string(f.feed([]byte(usage + big)))
	// Past the hold bound everything is released unchanged at once.
	if !strings.HasPrefix(out, usage) {
		t.Fatal("hold bound not released")
	}
	f.settle(streamUsageResult{}, nil)
	if rest := string(f.flush()); strings.Contains(out+rest, streamCostMember) {
		t.Fatal("member after the bound")
	}
	// A later usage event replaces the earlier one: only the last carries it.
	second := "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":2}}\n\n"
	got := runCostFilter(costFilter("chat", "0.5", true), []string{usage, second, "data: [DONE]\n\n"}, true)
	if strings.Count(got, streamCostMember) != 1 || !strings.Contains(got, `"prompt_tokens":2},"gateway_cost_usd"`) {
		t.Fatalf("later usage: %q", got)
	}
	// An unfinished event at the end blocks the member.
	got = runCostFilter(costFilter("chat", "0.5", true), []string{usage, "data: {\"partial\""}, true)
	if strings.Contains(got, streamCostMember) || !strings.HasSuffix(got, `data: {"partial"`) {
		t.Fatalf("unfinished: %q", got)
	}
	// A usage chunk split over two data lines is not rewritten.
	split := "data: {\"choices\":[],\ndata: \"usage\":{\"prompt_tokens\":1}}\n\n"
	if got := runCostFilter(costFilter("chat", "0.5", true), []string{split}, true); got != split {
		t.Fatalf("multi-line data rewritten: %q", got)
	}
}

// The observer's preview leaves the request's measurement untouched.
func TestStreamObserverPreviewHasNoSideEffects(t *testing.T) {
	o := newStreamUsageObserver("chat")
	o.valuation = &valuationAttempt{profile: "chat"}
	o.write([]byte(openAIChatStream(true, "\n")))
	result, v := o.preview()
	if result.Status != "reported" || v == o.valuation {
		t.Fatal("preview", result.Status)
	}
	if o.valuation.tokens != nil {
		t.Fatal("preview changed the request's valuation")
	}
	if final := o.finish(""); final.Status != "reported" {
		t.Fatal("finish after preview", final.Status)
	}
}

// Regressions: a cancellation after the terminal event still delivers what
// the cost filter holds; an upstream gateway_cost_usd never reaches the
// client; the response names the in-band cost.
func TestCostTailFilterSurvivesCancelAfterTerminalAndStripsUpstream(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream := "data: {\"id\":\"c\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: {\"id\":\"c\",\"model\":\"m\",\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1},\"gateway_cost_usd\":\"9\"}\n\n" +
		"data: [DONE]\n\n"
	recorder := httptest.NewRecorder()
	// The cancelled request can no longer write: what the filter held is not
	// delivered, and the result says so instead of a delivered terminal.
	result := copyStreamFiltered(ctx, recorder, &cancelAfterReader{data: []byte(stream), cancel: cancel}, "chat", nil, costFilter("chat", "", false))
	if result.Status != "client_write_error" {
		t.Fatalf("result %+v", result)
	}
	if strings.Contains(recorder.Body.String(), "[DONE]") {
		t.Fatalf("delivered after cancel: %q", recorder.Body.String())
	}
	// Released at a clean end, the upstream member is gone.
	f := costFilter("chat", "", false)
	got := string(f.feed([]byte(stream)))
	got += string(f.flush())
	if got != strings.Replace(stream, `,"gateway_cost_usd":"9"`, "", 1) {
		t.Fatalf("upstream member kept: %q", got)
	}
}

func TestStreamCostHeaderNamesTheMember(t *testing.T) {
	s := pricedFixture(t, rateLimitedUpstream(t, nil).URL)
	c := s.config.Load()
	c.Server.ResponseHeaders = config.ResponseHeaders{Cost: true, StreamCost: true}
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if got.Header().Get(streamCostHeader) != streamCostMember {
		t.Fatal("header", got.Header())
	}
	c.Server.ResponseHeaders.StreamCost = false
	if got = call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Header().Get(streamCostHeader) != "" {
		t.Fatal("header with the option off")
	}
}

// Regressions: usage on the finishing chunk carries the member; a usage
// event followed by more content is released at once, unchanged.
func TestCostTailFilterFinishingChunkAndMidStreamUsage(t *testing.T) {
	finishing := "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1}}\n\n"
	got := runCostFilter(costFilter("chat", "0.5", true), []string{finishing, "data: [DONE]\n\n"}, true)
	if !strings.Contains(got, `"usage":{"prompt_tokens":1},"gateway_cost_usd":"0.5"}`) || !strings.HasSuffix(got, "data: [DONE]\n\n") {
		t.Fatalf("finishing chunk: %q", got)
	}
	usage := "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1}}\n\n"
	content := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"}}]}\n\n"
	f := costFilter("chat", "0.5", true)
	if out := string(f.feed([]byte(usage + content))); out != usage+content {
		t.Fatalf("mid-stream usage held content: %q", out)
	}
	messages := "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":2}}\n\n" +
		"event: ping\ndata: {\"type\":\"ping\"}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	if got := runCostFilter(costFilter("messages", "1", true), []string{messages}, true); strings.Count(got, streamCostMember) != 1 || !strings.HasSuffix(got, "{\"type\":\"message_stop\"}\n\n") {
		t.Fatalf("messages closing events: %q", got)
	}
}
