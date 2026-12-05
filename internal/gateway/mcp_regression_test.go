package gateway

import (
	"bufio"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// A saturated execution request must be rejected before touching its body. A
// byte limit is not admission: a client can send the next byte arbitrarily late.
func TestMCPReviewAdmissionBoundsBodyReads(t *testing.T) {
	s, calls, _ := mcpExecutionFixture(t)
	shortAdmissionWait(t)
	for range cap(s.heavyLimit) {
		s.heavyLimit <- struct{}{}
	}
	release := make(chan struct{})
	body := &gatewaytest.ReviewLogoutBody{Started: make(chan struct{}), Release: release, Reader: strings.NewReader(`{"name":"lookup","arguments":{"city":"synthetic"}}`)}
	r := httptest.NewRequest("POST", "/v1/mcp/servers/internal/tools/call", io.NopCloser(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	done := make(chan int, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); w := httptest.NewRecorder(); s.Handler().ServeHTTP(w, r); done <- w.Code }()
	defer func() { close(release); wg.Wait() }()
	select {
	case status := <-done:
		if status != http.StatusServiceUnavailable {
			t.Fatalf("saturated execution status=%d", status)
		}
	case <-body.Started:
		t.Fatal("saturated MCP request entered body read before admission")
	case <-time.After(time.Second):
		t.Fatal("saturated MCP request did not fail promptly")
	}
	if calls.Load() != 0 {
		t.Fatal("rejected MCP execution reached upstream")
	}
}

func TestMCPReviewUnsupportedBodyDeadlineFailsClosed(t *testing.T) {
	s, calls, _ := mcpExecutionFixture(t)
	w := call(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, `{"name":"lookup","arguments":{"city":"synthetic"}}`)
	if w.Code != 503 || calls.Load() != 0 || len(s.heavyLimit) != 0 {
		t.Fatalf("unsupported deadline authorized work: status=%d calls=%d slots=%d", w.Code, calls.Load(), len(s.heavyLimit))
	}
}

// The fixture shortens only the socket deadline after observing the production
// budget, so real TCP reads/cleanup are exercised without waiting thirty seconds.
type mcpReviewShortDeadlineWriter struct {
	http.ResponseWriter
	deadlines chan<- time.Duration
}

func (w mcpReviewShortDeadlineWriter) SetReadDeadline(at time.Time) error {
	if !at.IsZero() && time.Until(at) > time.Second {
		select {
		case w.deadlines <- time.Until(at):
		default:
		}
		at = time.Now().Add(30 * time.Millisecond)
	}
	return http.NewResponseController(w.ResponseWriter).SetReadDeadline(at)
}
func TestMCPReviewRealSocketBodyDeadlineSaturationAndDisconnect(t *testing.T) {
	s, calls, _ := mcpExecutionFixture(t)
	s.log = slog.New(slog.NewJSONHandler(io.Discard, nil))
	shortAdmissionWait(t)
	deadlines := make(chan time.Duration, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.Handler().ServeHTTP(mcpReviewShortDeadlineWriter{w, deadlines}, r)
	}))
	defer server.Close()
	address := strings.TrimPrefix(server.URL, "http://")
	slow := func() (net.Conn, *bufio.Reader) {
		t.Helper()
		conn, err := net.DialTimeout("tcp", address, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = fmt.Fprintf(conn, "POST /v1/mcp/servers/internal/tools/call HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n{", address, testToken); err != nil {
			conn.Close()
			t.Fatal(err)
		}
		return conn, bufio.NewReader(conn)
	}
	for range cap(s.heavyLimit) {
		s.heavyLimit <- struct{}{}
	}
	conn, reader := slow()
	conn.SetReadDeadline(time.Now().Add(time.Second))
	response, err := http.ReadResponse(reader, nil)
	if err != nil {
		conn.Close()
		t.Fatal("saturated partial body did not reject", err)
	}
	if response.StatusCode != 503 || !response.Close {
		t.Fatalf("saturated response status=%d close=%v", response.StatusCode, response.Close)
	}
	io.Copy(io.Discard, response.Body)
	response.Body.Close()
	conn.Close()
	for range cap(s.heavyLimit) {
		<-s.heavyLimit
	}
	conn, reader = slow()
	conn.SetReadDeadline(time.Now().Add(time.Second))
	response, err = http.ReadResponse(reader, nil)
	if err != nil {
		conn.Close()
		t.Fatal("slow socket body did not time out", err)
	}
	if response.StatusCode != 400 || !response.Close {
		t.Fatalf("slow body status=%d close=%v", response.StatusCode, response.Close)
	}
	io.Copy(io.Discard, response.Body)
	response.Body.Close()
	conn.Close()
	select {
	case budget := <-deadlines:
		if budget < 28*time.Second || budget > 31*time.Second {
			t.Fatalf("production read budget=%s", budget)
		}
	default:
		t.Fatal("read deadline was not applied")
	}
	// Client disconnect must release its slot without initializing an MCP session.
	conn, _ = slow()
	select {
	case <-deadlines:
	case <-time.After(time.Second):
		t.Fatal("request was not admitted")
	}
	conn.Close()
	until := time.Now().Add(time.Second)
	for len(s.heavyLimit) > 0 && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	if len(s.heavyLimit) != 0 || calls.Load() != 0 {
		t.Fatalf("incomplete body retained resource: slots=%d upstream=%d", len(s.heavyLimit), calls.Load())
	}
	// Inverse control: a complete authorized body still executes exactly once.
	response, err = server.Client().Do(func() *http.Request {
		r, _ := http.NewRequest("POST", server.URL+"/v1/mcp/servers/internal/tools/call", strings.NewReader(`{"name":"lookup","arguments":{"city":"synthetic"}}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		return r
	}())
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode != 200 || calls.Load() != 4 {
		t.Fatalf("valid body regression status=%d upstream=%d", response.StatusCode, calls.Load())
	}
}

// The queue delays the 503 by the admission wait; the body must
// still stay unread while waiting, which these tests check with a short wait.
func shortAdmissionWait(t *testing.T) {
	old := mcpAdmissionWait
	mcpAdmissionWait = 100 * time.Millisecond
	t.Cleanup(func() { mcpAdmissionWait = old })
}
