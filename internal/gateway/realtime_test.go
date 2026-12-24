package gateway

import (
	"bufio"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// wsUpstream answers the upgrade with 101 and echoes bytes back, uppercased,
// recording what reached it.
func wsUpstream(t *testing.T, got chan<- *http.Request) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		buf.Flush()
		line, _ := buf.ReadString('\n')
		conn.Write([]byte(strings.ToUpper(line)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func dialRealtime(t *testing.T, addr, path, token string) (net.Conn, *bufio.Reader, string) {
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	req := "GET " + path + " HTTP/1.1\r\nHost: " + addr + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Extensions: permessage-deflate; client_max_window_bits\r\nAuthorization: Bearer " + token + "\r\n\r\n"
	conn.Write([]byte(req))
	r := bufio.NewReader(conn)
	status, _ := r.ReadString('\n')
	for {
		line, err := r.ReadString('\n')
		if err != nil || line == "\r\n" {
			break
		}
	}
	return conn, r, status
}

func TestRealtimeUpgradesThroughTheGatewayWithTheProviderCredential(t *testing.T) {
	got := make(chan *http.Request, 4)
	upstream := wsUpstream(t, got)
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features["realtime"] = true
	c.Models[0].Capabilities = []string{"chat", "realtime"}
	logged := &lockedBuffer{}
	s.log = slog.New(slog.NewJSONHandler(logged, nil))
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	addr := strings.TrimPrefix(gateway.URL, "http://")
	conn, r, status := dialRealtime(t, addr, "/v1/realtime?model=public", testToken)
	defer conn.Close()
	if !strings.Contains(status, "101") {
		t.Fatal("upgrade", status)
	}
	in := <-got
	if in.URL.Path != "/v1/realtime" || in.URL.Query().Get("model") != "upstream-model" || in.Header.Get("Authorization") != "Bearer upstream-secret" || strings.Contains(in.Header.Get("Authorization"), testToken) || in.Header.Get("Sec-WebSocket-Extensions") != "" || in.Header.Get("traceparent") == "" || in.Header.Get("X-Request-Id") == "" {
		t.Fatal("upstream request", in.URL, in.Header)
	}
	conn.Write([]byte("session.update\n"))
	echo, err := r.ReadString('\n')
	if err != nil || echo != "SESSION.UPDATE\n" {
		t.Fatal("frames", echo, err)
	}
	conn.Close()
	for i := 0; i < 50 && !strings.Contains(logged.text(), `"route":"GET /v1/realtime"`); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(logged.text(), `"status":101`) {
		t.Fatal("upgraded session not logged as 101", logged.text())
	}
	// With a header-auth provider the caller's Authorization would otherwise
	// travel on untouched.
	c.Providers[0].Auth = &config.ProviderAuth{Type: "header", Header: "api-key"}
	c5, _, st := dialRealtime(t, addr, "/v1/realtime?model=public", testToken)
	c5.Close()
	if !strings.Contains(st, "101") {
		t.Fatal("header-auth upgrade", st)
	}
	in = <-got
	if in.Header.Get("Authorization") != "" || in.Header.Get("api-key") != "upstream-secret" {
		t.Fatal("caller credential leaked", st, in.Header)
	}
	c.Providers[0].Auth = nil
	// Access is checked before any upgrade reaches the provider.
	for path, want := range map[string]string{
		"/v1/realtime?model=missing": "403",
		"/v1/realtime":               "400",
	} {
		c2, _, st := dialRealtime(t, addr, path, testToken)
		c2.Close()
		if !strings.Contains(st, want) {
			t.Errorf("%s: %s", path, st)
		}
	}
	c.Models[0].Capabilities = []string{"chat"}
	if c3, _, st := dialRealtime(t, addr, "/v1/realtime?model=public", testToken); !strings.Contains(st, "422") {
		t.Fatal("capability", st)
	} else {
		c3.Close()
	}
	if plain := call(s, "GET", "/v1/realtime?model=public", testToken, ""); plain.Code != 400 && plain.Code != 422 {
		t.Fatal("non-upgrade request", plain.Code)
	}
	c.Features["realtime"] = false
	if c4, _, st := dialRealtime(t, addr, "/v1/realtime?model=public", testToken); !strings.Contains(st, "404") {
		t.Fatal("flag off", st)
	} else {
		c4.Close()
	}
	select {
	case extra := <-got:
		t.Fatal("refused request reached the provider", extra.URL)
	default:
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) text() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
