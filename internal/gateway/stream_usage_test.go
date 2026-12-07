package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/testwait"
)

func streamFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/stream-usage/" + name + "-tools.sse")
	if err != nil {
		t.Fatal(err)
	}
	return data
}
func observedStream(data []byte, profile string, step int) streamUsageResult {
	o := newStreamUsageObserver(profile)
	for len(data) > 0 {
		n := step
		if n > len(data) {
			n = len(data)
		}
		o.write(data[:n])
		data = data[n:]
	}
	return o.finish("")
}
func requireStreamReport(t *testing.T, result streamUsageResult, input, output int64) {
	t.Helper()
	if result.Status != "reported" || result.InputTokens == nil || result.OutputTokens == nil || *result.InputTokens != input || *result.OutputTokens != output {
		t.Fatalf("unexpected measurement: %+v", result)
	}
}
func sseEvent(kind, data string) string {
	event := ""
	if kind != "" {
		event = "event: " + kind + "\n"
	}
	return event + "data: " + data + "\n\n"
}

func TestStreamUsageProfilesPreserveBytesAndDoNotSumDuplicates(t *testing.T) {
	for _, test := range []struct {
		name, profile string
		input, output int64
	}{{"chat", "chat", 12, 7}, {"responses", "responses", 3, 9}, {"messages", "messages", 11, 5}, {"gemini", "generate_content", 8, 6}} {
		t.Run(test.name, func(t *testing.T) {
			data := streamFixture(t, test.name)
			for _, step := range []int{1, 2, 7, 32 << 10} {
				requireStreamReport(t, observedStream(data, test.profile, step), test.input, test.output)
			}
			recorder := httptest.NewRecorder()
			result := copyStreamWithUsage(context.Background(), recorder, bytes.NewReader(data), test.profile, nil)
			requireStreamReport(t, result, test.input, test.output)
			if !bytes.Equal(recorder.Body.Bytes(), data) {
				t.Fatal("SSE bytes/tools/unicode changed")
			}
			if !recorder.Flushed {
				t.Fatal("stream not flushed")
			}
		})
	}
}

func TestStreamUsageFramingBOMCRLFAndMultipleDataLines(t *testing.T) {
	data := "\xef\xbb\xbf: keepalive\r\nid: ignored\r\nretry: 500\r\n\r\ndata: {\r\ndata: \"choices\": [],\r\ndata: \"usage\": {\"prompt_tokens\":0,\"completion_tokens\":0}\r\ndata: }\r\n\r\ndata: [DONE]\r\n\r\n"
	for _, newline := range []string{"\r\n", "\r", "\n"} {
		version := strings.ReplaceAll(data, "\r\n", newline)
		requireStreamReport(t, observedStream([]byte(version), "chat", 1), 0, 0)
	}
}

func TestStreamUsageMissingMalformedAndIncompleteNeverBecomeZero(t *testing.T) {
	validChat := string(streamFixture(t, "chat"))
	tests := []struct{ name, profile, data, status string }{
		{"usage not requested", "chat", sseEvent("", `{"choices":[{"delta":{"content":"text"},"finish_reason":"stop"}],"usage":null}`) + sseEvent("", "[DONE]"), "missing"},
		{"missing terminal", "chat", strings.TrimSuffix(validChat, sseEvent("", "[DONE]")), "incomplete"},
		{"unfinished event", "chat", strings.TrimSuffix(validChat, "\n\n"), "incomplete"},
		{"malformed JSON", "chat", sseEvent("", `{"choices":`) + sseEvent("", "[DONE]"), "invalid"},
		{"negative", "chat", sseEvent("", `{"choices":[],"usage":{"prompt_tokens":-1,"completion_tokens":1}}`) + sseEvent("", "[DONE]"), "invalid"},
		{"fraction", "chat", sseEvent("", `{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1.5}}`) + sseEvent("", "[DONE]"), "invalid"},
		{"overflow", "chat", sseEvent("", `{"choices":[],"usage":{"prompt_tokens":9223372036854775808,"completion_tokens":1}}`) + sseEvent("", "[DONE]"), "invalid"},
		{"partial counter", "chat", sseEvent("", `{"choices":[],"usage":{"prompt_tokens":1}}`) + sseEvent("", "[DONE]"), "missing"},
		{"nonterminal usage", "chat", sseEvent("", `{"choices":[{}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`) + sseEvent("", "[DONE]"), "invalid"},
		{"counter disagreement", "chat", strings.Replace(validChat, `"prompt_tokens":12`, `"prompt_tokens":13`, 1), "invalid"},
		{"provider error", "chat", strings.TrimSuffix(validChat, sseEvent("", "[DONE]")) + sseEvent("error", `{"error":{"message":"synthetic sensitive error"}}`), "provider_error"},
		{"unknown profile", "unknown", validChat, "unsupported"},
		{"messages no stop", "messages", strings.TrimSuffix(string(streamFixture(t, "messages")), sseEvent("message_stop", `{"type":"message_stop"}`)), "incomplete"},
		{"messages no start", "messages", sseEvent("message_delta", `{"type":"message_delta","usage":{"output_tokens":3}}`) + sseEvent("message_stop", `{"type":"message_stop"}`), "invalid"},
		{"event mismatch", "messages", sseEvent("message_stop", `{"type":"message_start","message":{"id":"one"}}`), "invalid"},
		{"gemini unspecified finish", "generate_content", sseEvent("", `{"candidates":[{"index":0,"finishReason":"FINISH_REASON_UNSPECIFIED"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2}}`), "incomplete"},
		{"gemini unspecified block", "generate_content", sseEvent("", `{"promptFeedback":{"blockReason":"BLOCK_REASON_UNSPECIFIED"},"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":0}}`), "incomplete"},
		{"gemini duplicate candidates", "generate_content", sseEvent("", `{"candidates":[{"index":0,"finishReason":"STOP"},{"index":0}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2}}`), "invalid"},
		{"gemini no finish", "generate_content", sseEvent("", `{"candidates":[{"index":0}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2}}`), "incomplete"},
		{"gemini unfinished candidate", "generate_content", sseEvent("", `{"candidates":[{"index":0,"finishReason":"STOP"},{"index":1}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2}}`), "incomplete"},
		{"gemini blocked missing output", "generate_content", sseEvent("", `{"promptFeedback":{"blockReason":"SAFETY"},"usageMetadata":{"promptTokenCount":4}}`), "missing"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := observedStream([]byte(test.data), test.profile, 3)
			if result.Status != test.status || result.InputTokens != nil || result.OutputTokens != nil {
				t.Fatalf("expected %s; got %+v", test.status, result)
			}
			recorder := httptest.NewRecorder()
			copyStreamWithUsage(context.Background(), recorder, strings.NewReader(test.data), test.profile, nil)
			if recorder.Body.String() != test.data {
				t.Fatal("observation failure altered stream")
			}
		})
	}
}

func TestStreamUsageTerminalResponsesAndAnthropicFinalSnapshot(t *testing.T) {
	for _, status := range []string{"completed", "incomplete", "failed"} {
		kind := "response." + status
		for _, withUsage := range []bool{true, false} {
			usage := `null`
			if withUsage {
				usage = `{"input_tokens":7,"output_tokens":2}`
			}
			data := sseEvent(kind, fmt.Sprintf(`{"type":%q,"response":{"id":"resp-one","status":%q,"usage":%s}}`, kind, status, usage))
			result := observedStream([]byte(data), "responses", 2)
			if withUsage {
				requireStreamReport(t, result, 7, 2)
				if result.Termination != kind {
					t.Fatal("generation termination lost")
				}
			} else if result.Status != "missing" || result.InputTokens != nil || result.OutputTokens != nil {
				t.Fatal("missing terminal usage fabricated")
			}
		}
	}
	data := string(streamFixture(t, "messages"))
	data = strings.ReplaceAll(data, `"output_tokens":5`, `"input_tokens":19,"output_tokens":5`)
	requireStreamReport(t, observedStream([]byte(data), "messages", 5), 19, 5)
	decreasing := strings.Replace(data, `"output_tokens":5`, `"output_tokens":1`, 1)
	if got := observedStream([]byte(decreasing), "messages", 9); got.Status != "invalid" {
		t.Fatal("cumulative regression accepted")
	}
}

func TestStreamUsageBoundsDoNotBlockPassthrough(t *testing.T) {
	oversized := sseEvent("", `{"choices":[{"delta":{"content":"`+strings.Repeat("x", streamUsageMaxEventBytes)+`"}}]}`) + sseEvent("", "[DONE]")
	recorder := httptest.NewRecorder()
	result := copyStreamWithUsage(context.Background(), recorder, strings.NewReader(oversized), "chat", nil)
	// A long text is cut as it is observed: the event is read, and
	// this stream simply reports no usage.
	if result.Status != "missing" || recorder.Body.String() != oversized {
		t.Fatalf("long event altered passthrough or measurement: %s", result.Status)
	}
	// An event that is long in structure, not in text, still passes the bound.
	oversized = sseEvent("", `{"choices":[{"delta":{"content":"x"}}],"extra":[`+strings.Repeat(`"x",`, streamUsageMaxEventBytes/4)+`"x"]}`) + sseEvent("", "[DONE]")
	recorder = httptest.NewRecorder()
	result = copyStreamWithUsage(context.Background(), recorder, strings.NewReader(oversized), "chat", nil)
	if result.Status != "limit_exceeded" || recorder.Body.String() != oversized {
		t.Fatal("oversized event altered passthrough or measurement")
	}
	o := newStreamUsageObserver("chat")
	o.write(bytes.Repeat([]byte("x"), streamUsageMaxObservedBytes+1))
	if o.finish("").Status != "limit_exceeded" || o.line != nil || o.data != nil {
		t.Fatal("observation byte limit not enforced")
	}
	o = newStreamUsageObserver("chat")
	o.events = streamUsageMaxEvents
	o.write([]byte(sseEvent("", `{}`)))
	if o.finish("").Status != "limit_exceeded" {
		t.Fatal("event count limit not enforced")
	}
}

type streamFailReader struct{ body *bytes.Reader }

func (r streamFailReader) Read(p []byte) (int, error) {
	n, e := r.body.Read(p)
	if e == io.EOF {
		return n, io.ErrUnexpectedEOF
	}
	return n, e
}

type streamFailWriter struct{ header http.Header }

func (w *streamFailWriter) Header() http.Header { return w.header }
func (w *streamFailWriter) WriteHeader(int)     {}
func (w *streamFailWriter) Write([]byte) (int, error) {
	return 0, errors.New("synthetic disconnected client")
}
func TestStreamUsageErrorsAfterUsageDiscardCounters(t *testing.T) {
	data := streamFixture(t, "chat")
	result := copyStreamWithUsage(context.Background(), httptest.NewRecorder(), streamFailReader{bytes.NewReader(data)}, "chat", nil)
	if result.Status != "read_error" || result.InputTokens != nil {
		t.Fatal("read failure reported final usage")
	}
	result = copyStreamWithUsage(context.Background(), &streamFailWriter{header: make(http.Header)}, bytes.NewReader(data), "chat", nil)
	if result.Status != "client_write_error" || result.InputTokens != nil {
		t.Fatal("client failure reported final usage")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	recorder := httptest.NewRecorder()
	result = copyStreamWithUsage(ctx, recorder, bytes.NewReader(data), "chat", nil)
	if result.Status != "cancelled" || recorder.Body.Len() != 0 {
		t.Fatal("canceled request consumed stream")
	}
}

type streamCountingReader struct {
	data  *bytes.Reader
	reads atomic.Int32
}

func (r *streamCountingReader) Read(p []byte) (int, error) { r.reads.Add(1); return r.data.Read(p) }

type streamBlockingWriter struct {
	*httptest.ResponseRecorder
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *streamBlockingWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.entered); <-w.release })
	return w.ResponseRecorder.Write(p)
}
func TestStreamUsageHasBackpressureWithoutReadAhead(t *testing.T) {
	reader := &streamCountingReader{data: bytes.NewReader(streamFixture(t, "chat"))}
	writer := &streamBlockingWriter{ResponseRecorder: httptest.NewRecorder(), entered: make(chan struct{}), release: make(chan struct{})}
	done := make(chan streamUsageResult, 1)
	go func() { done <- copyStreamWithUsage(context.Background(), writer, reader, "chat", nil) }()
	select {
	case <-writer.entered:
	case <-time.After(time.Second):
		t.Fatal("writer not reached")
	}
	if reader.reads.Load() != 1 {
		t.Fatal("reader advanced while client was blocked")
	}
	close(writer.release)
	select {
	case result := <-done:
		requireStreamReport(t, result, 12, 7)
	case <-time.After(time.Second):
		t.Fatal("blocked writer did not recover")
	}
}

func TestStreamUsageCancellationUnblocksHTTPTransport(t *testing.T) {
	providerCanceled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, sseEvent("", `{"choices":[{"delta":{"content":"partial"}}]}`))
		http.NewResponseController(w).Flush()
		testwait.Gone(t, r)
		close(providerCanceled)
	}))
	defer upstream.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, "GET", upstream.URL, nil)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	writer := &streamBlockingWriter{ResponseRecorder: httptest.NewRecorder(), entered: make(chan struct{}), release: make(chan struct{})}
	done := make(chan streamUsageResult, 1)
	go func() { done <- copyStreamWithUsage(ctx, writer, response.Body, "chat", nil) }()
	select {
	case <-writer.entered:
	case <-time.After(time.Second):
		t.Fatal("first chunk not forwarded")
	}
	close(writer.release)
	cancel()
	select {
	case result := <-done:
		if result.Status != "cancelled" || result.InputTokens != nil {
			t.Fatal("canceled stream measured as complete")
		}
	case <-time.After(time.Second):
		t.Fatal("transport read did not cancel")
	}
	select {
	case <-providerCanceled:
	case <-time.After(time.Second):
		t.Fatal("provider did not observe cancellation")
	}
}

func FuzzStreamUsagePassthrough(f *testing.F) {
	f.Add([]byte("data: [DONE]\n\n"))
	f.Add([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 512<<10 {
			t.Skip()
		}
		recorder := httptest.NewRecorder()
		result := copyStreamWithUsage(context.Background(), recorder, bytes.NewReader(data), "chat", nil)
		if !bytes.Equal(recorder.Body.Bytes(), data) {
			t.Fatal("observer changed bytes")
		}
		if result.Status != "reported" && (result.InputTokens != nil || result.OutputTokens != nil) {
			t.Fatal("unreported measurement contains counters")
		}
		if encoded, err := json.Marshal(result); err != nil || bytes.Contains(encoded, []byte("synthetic-private")) {
			t.Fatal("invalid measurement metadata")
		}
	})
}
