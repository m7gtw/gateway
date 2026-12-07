package gateway

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/testwait"
)

// Parallel Titan embedding workers each start a provider attempt on the same
// receipt; the count must be exact and race-free (run with -race).
func TestDurableReceiptCountsParallelTitanAttempts(t *testing.T) {
	s := fixture(t)
	for round := range 20 {
		u := &usageState{durable: &durableReceipt{requestContext: context.Background()}}
		ctx := context.WithValue(context.Background(), usageContextKey{}, u)
		inputs := make([]string, 3*bedrockTitanParallel+round%5)
		for i := range inputs {
			inputs[i] = fmt.Sprintf("text %d", i)
		}
		plan := &bedrockEmbeddingPlan{family: "titan", model: "amazon.titan-embed-text-v2:0", inputs: inputs}
		resp, err := plan.run(ctx, func(ctx context.Context, _ string, _ []byte) (*http.Response, error) {
			// The same call the forward path makes for every invocation.
			s.durableAttemptStarted(ctx)
			h := http.Header{}
			h.Set(bedrockInputTokensHead, "1")
			return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(`{"embedding":[0.5]}`))}, nil
		}, "public", nil)
		if err != nil || resp.StatusCode != 200 {
			t.Fatal(resp, err)
		}
		if u.durable.attempts != len(inputs) {
			t.Fatalf("attempts=%d want %d", u.durable.attempts, len(inputs))
		}
	}
}

// A client that disconnects right after the terminal event cancels the
// upstream request, so the next read fails instead of reaching EOF. The
// provider already ended its answer: the receipt is complete.
func TestDurableStreamCompleteWhenReadFailsAfterTerminal(t *testing.T) {
	s := fixture(t)
	for _, tc := range []struct {
		profile, body string
	}{
		{"chat", "data: {\"choices\":[]}\n\ndata: [DONE]\n\n"},
		{"messages", "data: {\"type\":\"message_stop\"}\n\n"},
		{"responses", "data: {\"type\":\"response.completed\"}\n\n"},
		{"generate_content", "data: {\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\"}]}\n\n"},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			u := &usageState{durable: &durableReceipt{requestContext: context.Background()}}
			r := httptest.NewRequest("POST", "/", nil).WithContext(context.WithValue(context.Background(), usageContextKey{}, u))
			response := &http.Response{StatusCode: 200, Body: io.NopCloser(io.MultiReader(strings.NewReader(tc.body), errReader{context.Canceled}))}
			s.observeDurableResponse(r, response, tc.profile, true)
			if b, err := io.ReadAll(response.Body); string(b) != tc.body || err == nil {
				t.Fatalf("body=%q err=%v", b, err)
			}
			_ = response.Body.Close()
			if !u.durable.responseEnded || u.durable.uncertain {
				t.Fatalf("complete stream marked indeterminate: ended=%v uncertain=%v", u.durable.responseEnded, u.durable.uncertain)
			}
		})
	}
	// Closing after the terminal event, before reading EOF, is complete too.
	u := &usageState{durable: &durableReceipt{requestContext: context.Background()}}
	r := httptest.NewRequest("POST", "/", nil).WithContext(context.WithValue(context.Background(), usageContextKey{}, u))
	response := &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("data: [DONE]\n\ndata: ignored-tail"))}
	s.observeDurableResponse(r, response, "chat", true)
	buf := make([]byte, len("data: [DONE]\n\n"))
	if _, err := io.ReadFull(response.Body, buf); err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if !u.durable.responseEnded || u.durable.uncertain {
		t.Fatal("close after the terminal event marked indeterminate")
	}
}

// Inverse controls: without a validated terminal, the same failures stay
// indeterminate.
func TestDurableStreamWithoutTerminalStaysIndeterminate(t *testing.T) {
	s := fixture(t)
	for name, tc := range map[string]struct {
		body   string
		stream bool
		fail   bool
	}{
		"read error before terminal": {"data: {\"choices\":[]}\n\n", true, true},
		"close before terminal":      {"data: {\"choices\":[]}\n\n", true, false},
		"partial terminal line":      {"data: [DONE]", true, true},
		"json read error":            {`{"id":"x"}`, false, true},
		"json close before EOF":      {`{"id":"x"}`, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			u := &usageState{durable: &durableReceipt{requestContext: context.Background()}}
			r := httptest.NewRequest("POST", "/", nil).WithContext(context.WithValue(context.Background(), usageContextKey{}, u))
			var body io.Reader = strings.NewReader(tc.body)
			if tc.fail {
				body = io.MultiReader(body, errReader{io.ErrUnexpectedEOF})
				response := &http.Response{StatusCode: 200, Body: io.NopCloser(body)}
				s.observeDurableResponse(r, response, "chat", tc.stream)
				_, _ = io.ReadAll(response.Body)
				_ = response.Body.Close()
			} else {
				response := &http.Response{StatusCode: 200, Body: io.NopCloser(body)}
				s.observeDurableResponse(r, response, "chat", tc.stream)
				_, _ = response.Body.Read(make([]byte, 3))
				_ = response.Body.Close()
			}
			if !u.durable.uncertain {
				t.Fatal("unproven end treated as complete")
			}
		})
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

// End to end: the client reads [DONE] and hangs up while the provider has
// not closed its stream yet. The receipt must be completed, not
// indeterminate.
func TestDurableStreamClientLeavesAfterDonePostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")
		http.NewResponseController(w).Flush()
		// The provider keeps the connection open until the gateway cancels.
		testwait.Gone(t, r)
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Features["durable_usage"] = true
	c.Features["usage_analytics"] = true
	s.SetStore(db, 0)
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	conn, err := net.Dial("tcp", strings.TrimPrefix(gateway.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	body := `{"model":"public","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	fmt.Fprintf(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: gw\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", testToken, len(body), body)
	reader := bufio.NewReader(conn)
	receipt := ""
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal("stream ended before [DONE]", err)
		}
		if v, ok := strings.CutPrefix(line, "X-Gateway-Usage-Receipt: "); ok {
			receipt = strings.TrimSpace(v)
		}
		if strings.Contains(line, "[DONE]") {
			break
		}
	}
	_ = conn.Close()
	if receipt == "" {
		t.Fatal("no durable receipt")
	}
	check, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close(context.Background())
	deadline := time.Now().Add(5 * time.Second)
	state := ""
	for time.Now().Before(deadline) {
		if err := check.QueryRow(context.Background(), `SELECT state FROM gateway_durable_usage WHERE internal_event_id=$1`, receipt).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state != "pending" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if state != "completed" {
		t.Fatalf("complete stream recorded as %q", state)
	}
}
