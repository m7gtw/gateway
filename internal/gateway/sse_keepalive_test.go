package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testwait"
)

// fakeKeepalive drives an sseKeepalive with a manual clock: tick advances
// the time by d and lets the loop handle one tick, returning the comments
// written so far.
type fakeKeepalive struct {
	k     *sseKeepalive
	rec   *httptest.ResponseRecorder
	at    time.Time
	ticks chan time.Time
}

func newFakeKeepalive(t *testing.T, ctx context.Context, contentType string) *fakeKeepalive {
	t.Helper()
	f := &fakeKeepalive{rec: httptest.NewRecorder(), at: time.Unix(1_000_000, 0), ticks: make(chan time.Time)}
	f.k = newSSEKeepalive(f.rec, ctx, 15*time.Second)
	f.k.now = func() time.Time { return f.at }
	f.k.after = func(time.Duration) <-chan time.Time { return f.ticks }
	f.k.ticked = make(chan int)
	f.rec.Header().Set("Content-Type", contentType)
	t.Cleanup(f.k.stop)
	return f
}

// tick moves the clock while the loop waits, which only the test goroutine
// does, then hands the loop one tick and waits until it handled it.
func (f *fakeKeepalive) tick(t *testing.T, d time.Duration) int {
	t.Helper()
	f.k.mu.Lock()
	f.at = f.at.Add(d)
	f.k.mu.Unlock()
	select {
	case f.ticks <- f.at:
	case <-time.After(10 * time.Second):
		t.Fatal("keepalive loop is not waiting")
	}
	select {
	case n := <-f.k.ticked:
		return n
	case <-time.After(10 * time.Second):
		t.Fatal("keepalive loop did not handle the tick")
	}
	return 0
}

func (f *fakeKeepalive) write(t *testing.T, s string) {
	t.Helper()
	if _, err := f.k.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeKeepalive) body() string {
	f.k.mu.Lock()
	defer f.k.mu.Unlock()
	return f.rec.Body.String()
}

// A comment goes out only after a full interval of silence, and only at an
// event boundary: never inside a line or between the lines of one event.
func TestSSEKeepaliveOnlyAtEventBoundariesAfterSilence(t *testing.T) {
	f := newFakeKeepalive(t, context.Background(), "text/event-stream; charset=utf-8")
	f.k.WriteHeader(200)
	if n := f.tick(t, 14*time.Second); n != 0 {
		t.Fatal("comment before a full interval", n)
	}
	// Before the first event: the silence since the headers counts.
	if n := f.tick(t, time.Second); n != 1 || f.body() != ": keepalive\n\n" {
		t.Fatalf("before the first event: %d %q", n, f.body())
	}
	f.write(t, "data: {\"a\":1}\n\n")
	if n := f.tick(t, 10*time.Second); n != 1 {
		t.Fatal("a write restarts the silence", n)
	}
	if n := f.tick(t, 5*time.Second); n != 2 {
		t.Fatal("between events", n)
	}
	// Inside a line, and between the lines of one event: never.
	f.write(t, "event: delta\ndata: {\"b\"")
	if n := f.tick(t, time.Minute); n != 2 {
		t.Fatal("comment inside a line", n)
	}
	f.write(t, ":2}\n")
	if n := f.tick(t, time.Minute); n != 2 {
		t.Fatal("comment inside an event", n)
	}
	f.write(t, "\n")
	if n := f.tick(t, time.Minute); n != 3 {
		t.Fatal("after the event ended", n)
	}
	// CRLF and CR line endings end events too.
	f.write(t, "data: x\r\n\r\n")
	if n := f.tick(t, time.Minute); n != 4 {
		t.Fatal("after CRLF", n)
	}
	f.write(t, "data: y\r\r")
	if n := f.tick(t, time.Minute); n != 5 {
		t.Fatal("after CR", n)
	}
	want := ": keepalive\n\n" + "data: {\"a\":1}\n\n" + ": keepalive\n\n" + "event: delta\ndata: {\"b\":2}\n\n" + ": keepalive\n\n" + "data: x\r\n\r\n" + ": keepalive\n\n" + "data: y\r\r" + ": keepalive\n\n"
	if f.body() != want {
		t.Fatalf("stream:\n got %q\nwant %q", f.body(), want)
	}
	// After stop nothing is written, and the loop has ended.
	f.k.stop()
	select {
	case <-f.k.finished:
	default:
		t.Fatal("loop still running after stop")
	}
	if f.body() != want {
		t.Fatal("written after stop")
	}
}

// Only a 200 SSE response gets comments; JSON answers, errors and responses
// stopped before their headers never start the loop.
func TestSSEKeepaliveOnlyForSuccessfulEventStreams(t *testing.T) {
	for _, tc := range []struct {
		contentType string
		status      int
	}{
		{"application/json", 200},
		{"text/event-stream", 400},
		{"text/plain", 200},
		{"", 200},
	} {
		f := newFakeKeepalive(t, context.Background(), tc.contentType)
		f.k.WriteHeader(tc.status)
		if f.k.started {
			t.Fatalf("%+v: keepalive started", tc)
		}
		f.k.stop()
	}
	f := newFakeKeepalive(t, context.Background(), "text/event-stream")
	f.k.stop()
	f.k.WriteHeader(200)
	if f.k.started {
		t.Fatal("started after stop")
	}
	// An implicit 200 from the first write starts it like WriteHeader.
	f = newFakeKeepalive(t, context.Background(), "text/event-stream")
	f.write(t, "data: 1\n\n")
	if !f.k.started {
		t.Fatal("implicit 200 did not start the keepalive")
	}
}

// A canceled request ends the loop; a failed comment write ends it too.
func TestSSEKeepaliveEndsOnCancellationAndWriteFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := newFakeKeepalive(t, ctx, "text/event-stream")
	f.k.WriteHeader(200)
	cancel()
	select {
	case <-f.k.finished:
	case <-time.After(10 * time.Second):
		t.Fatal("loop did not end on cancellation")
	}
	if f.body() != "" {
		t.Fatal("written after cancellation")
	}
	failing := &keepaliveFailingWriter{ResponseWriter: httptest.NewRecorder()}
	k := newSSEKeepalive(failing, context.Background(), 15*time.Second)
	at := time.Unix(1_000_000, 0)
	ticks := make(chan time.Time)
	k.now = func() time.Time { return at }
	k.after = func(time.Duration) <-chan time.Time { return ticks }
	failing.Header().Set("Content-Type", "text/event-stream")
	k.WriteHeader(200)
	k.mu.Lock()
	at = at.Add(time.Minute)
	k.mu.Unlock()
	ticks <- at
	select {
	case <-k.finished:
	case <-time.After(10 * time.Second):
		t.Fatal("loop did not end after a failed write")
	}
	k.stop()
}

type keepaliveFailingWriter struct{ http.ResponseWriter }

func (keepaliveFailingWriter) Write([]byte) (int, error) { return 0, errors.New("client gone") }

// The comments reach the client before the first event and between events,
// through the real handler and connection, while the answer itself, its
// Usage filtering and its metering are unchanged.
func TestSSEKeepaliveThroughTheGatewayLeavesStreamAndMeteringUnchanged(t *testing.T) {
	first, second := make(chan struct{}), make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		http.NewResponseController(w).Flush()
		events := strings.SplitAfter(openAIChatStream(includeUsageOf(body), "\n"), "\n\n")
		for i, event := range events {
			switch i {
			case 0:
				// Silent before the first event (a model thinking).
				holdLimit := testwait.NewDeadline(t, r, "first")
				defer holdLimit.Stop()
				select {
				case <-first:
				case <-r.Context().Done():
					return
				case <-holdLimit.C:
				}
			case 1:
				// Silent between events.
				holdLimit2 := testwait.NewDeadline(t, r, "second")
				defer holdLimit2.Stop()
				select {
				case <-second:
				case <-r.Context().Done():
					return
				case <-holdLimit2.C:
				}
			}
			io.WriteString(w, event)
			http.NewResponseController(w).Flush()
		}
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Network.ClientKeepaliveInterval = "1s"
	c.Features["stream_usage"], c.Features["usage_valuation"], c.Features["manual_price_catalog"] = true, true, true
	c.PriceBook = []config.ManualPrice{{ProviderID: "a", ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
	c.Models[0].StreamUsage = config.StreamUsageInject
	drain := attachEvents(t, s)
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	req, _ := http.NewRequest("POST", gateway.URL+"/v1/chat/completions", strings.NewReader(`{"model":"public","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	reader := bufio.NewReader(resp.Body)
	readBlock := func() string {
		t.Helper()
		var out strings.Builder
		for !strings.HasSuffix(out.String(), "\n\n") {
			line, err := reader.ReadString('\n')
			out.WriteString(line)
			if err != nil {
				t.Fatalf("read: %v after %q", err, out.String())
			}
		}
		return out.String()
	}
	client := openAIChatStream(false, "\n")
	events := strings.SplitAfter(client, "\n\n")
	if got := readBlock(); got != ": keepalive\n\n" {
		t.Fatalf("before the first event: %q", got)
	}
	close(first)
	if got := readBlock(); got != events[0] {
		t.Fatalf("first event: %q", got)
	}
	if got := readBlock(); got != ": keepalive\n\n" {
		t.Fatalf("between events: %q", got)
	}
	close(second)
	rest, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	// Further comments can arrive only between whole events.
	if got := strings.ReplaceAll(string(rest), ": keepalive\n\n", ""); got != strings.Join(events[1:], "") {
		t.Fatalf("rest of the stream:\n got %q\nwant %q", got, strings.Join(events[1:], ""))
	}
	gateway.Close()
	all := drain()
	if len(all) != 1 {
		t.Fatalf("events: %d", len(all))
	}
	tokens, cost := all[0]["tokens"].(map[string]any), all[0]["cost"].(map[string]any)
	if tokens["input"] != float64(9) || tokens["output"] != float64(4) || cost["state"] != "known" || all[0]["result"] != "success" {
		t.Fatalf("metering changed: tokens %v cost %v result %v", tokens, cost, all[0]["result"])
	}
	// A buffered answer is not a stream: no comment, byte for byte.
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 200 || strings.Contains(got.Body.String(), "keepalive") {
		t.Fatalf("buffered answer: %d %s", got.Code, got.Body.String())
	}
}

func TestClientKeepaliveIntervalValidation(t *testing.T) {
	for value, ok := range map[string]bool{"": true, "0s": true, "1s": true, "15s": true, "5m": true, "999ms": false, "6m": false, "-1s": false, "soon": false} {
		n := config.Network{ClientKeepaliveInterval: value}
		c := &config.Config{Network: n}
		err := c.ValidateNetwork()
		if (err == nil) != ok || (err != nil && !strings.Contains(err.Error(), "client_keepalive_interval")) {
			t.Fatalf("%q: %v", value, err)
		}
	}
	if (config.Network{ClientKeepaliveInterval: "0s"}).ClientKeepalive() != 0 || (config.Network{ClientKeepaliveInterval: "20s"}).ClientKeepalive() != 20*time.Second || (config.Network{}).ClientKeepaliveSource() != "default" {
		t.Fatal("applied interval")
	}
}
