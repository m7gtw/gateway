package gateway

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// A fake provider and a raw client speak real WebSocket frames to the
// gateway, so the relay, the masking and the injected messages are what a
// real peer would see.

const rtWait = 5 * time.Second

type rtPeer struct {
	t      *testing.T
	conn   net.Conn
	r      *wsReader
	w      *wsWriter
	got    chan wsMessage
	closed chan struct{}
	err    error // why the reader stopped; read after closed
}

func newRTPeer(t *testing.T, conn net.Conn, br *bufio.Reader, client bool) *rtPeer {
	p := &rtPeer{t: t, conn: conn, r: newWSReader(br, !client), w: &wsWriter{w: conn, mask: client}, got: make(chan wsMessage, 256), closed: make(chan struct{})}
	p.r.limit = 64 << 20
	go func() {
		defer close(p.closed)
		for {
			m, err := p.r.next()
			if err != nil {
				p.err = err
				return
			}
			p.got <- m
		}
	}()
	t.Cleanup(func() { conn.Close() })
	return p
}

func (p *rtPeer) send(event map[string]any) {
	p.t.Helper()
	payload, err := json.Marshal(event)
	if err != nil {
		p.t.Fatal(err)
	}
	if err := p.w.text(payload); err != nil {
		p.t.Fatal(err)
	}
}

func (p *rtPeer) sendRaw(b []byte) {
	p.t.Helper()
	if err := p.w.write(b); err != nil {
		p.t.Fatal(err)
	}
}

// next returns the next message (text decoded, control frames as
// {"_opcode": n, "_code": close code}).
func (p *rtPeer) next() map[string]any {
	p.t.Helper()
	select {
	case m := <-p.got:
		if m.opcode != wsOpText {
			out := map[string]any{"_opcode": int(m.opcode), "_payload": string(m.payload)}
			if m.opcode == wsOpClose && len(m.payload) >= 2 {
				out["_code"] = int(binary.BigEndian.Uint16(m.payload))
				out["_reason"] = string(m.payload[2:])
			}
			return out
		}
		var e map[string]any
		if err := json.Unmarshal(m.payload, &e); err != nil {
			return map[string]any{"_text": string(m.payload)}
		}
		return e
	case <-time.After(rtWait):
		p.t.Fatal("no message arrived")
	}
	return nil
}

// expect returns the next message and checks its type.
func (p *rtPeer) expect(typ string) map[string]any {
	p.t.Helper()
	e := p.next()
	if e["type"] != typ {
		p.t.Fatalf("got %v, want %s", e, typ)
	}
	return e
}

// quiet checks that nothing arrives for a while.
func (p *rtPeer) quiet(d time.Duration) {
	p.t.Helper()
	select {
	case m := <-p.got:
		p.t.Fatalf("unexpected message %q", m.payload)
	case <-time.After(d):
	}
}

// ended waits for the peer's connection to end.
func (p *rtPeer) ended() {
	p.t.Helper()
	select {
	case <-p.closed:
	case <-time.After(rtWait):
		p.t.Fatal("connection did not end")
	}
}

type rtProvider struct {
	url   string
	conns chan *rtPeer
}

func newRTProvider(t *testing.T) *rtProvider {
	p := &rtProvider{conns: make(chan *rtPeer, 8)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: s3pPLMBiTxaQ9kYGzzhZRbK+xOo=\r\n\r\n")
		buf.Flush()
		p.conns <- newRTPeer(t, conn, buf.Reader, false)
	}))
	t.Cleanup(srv.Close)
	p.url = srv.URL
	return p
}

func (p *rtProvider) accept(t *testing.T) *rtPeer {
	t.Helper()
	select {
	case c := <-p.conns:
		return c
	case <-time.After(rtWait):
		t.Fatal("no session reached the provider")
	}
	return nil
}

// rtConnect opens a session as a raw client and requires a successful upgrade.
func rtConnect(t *testing.T, addr string, provider *rtProvider) (*rtPeer, *rtPeer, string) {
	t.Helper()
	conn, br, status := dialRealtime(t, addr, "/v1/realtime?model=public", testToken)
	if !strings.Contains(status, "101") {
		conn.Close()
		t.Fatalf("realtime upgrade failed: %s", status)
	}
	_ = conn.SetDeadline(time.Time{})
	client := newRTPeer(t, conn, br, true)
	return client, provider.accept(t), status
}

// rtTestServer is a gateway whose only model is a realtime model on the
// fake provider, under a provider ID valid for quota rates.
func rtTestServer(t *testing.T, provider *rtProvider, setup ...func(*Server)) (*Server, string) {
	t.Helper()
	s := fixture(t, provider.url+"/v1")
	c := s.config.Load()
	c.Features["realtime"] = true
	c.Models[0].Capabilities = []string{"chat", "realtime"}
	c.Providers[0].ID = "openai_rt"
	c.Models[0].Targets[0].Provider = "openai_rt"
	addTestTextPrices(c, "openai_rt", c.Models[0].Targets[0].Model)
	s.realtimeState.poll = 20 * time.Millisecond
	s.realtimeState.grace = 300 * time.Millisecond
	for _, f := range setup {
		f(s)
	}
	gateway := httptest.NewServer(s.Handler())
	t.Cleanup(gateway.Close)
	return s, strings.TrimPrefix(gateway.URL, "http://")
}

// rtQuota attaches PostgreSQL and the given quota policy, with an approved
// rate that prices text and audio separately.
func rtQuota(t *testing.T, s *Server, flags []string, policies ...config.QuotaPolicy) (*store.Store, *pgx.Conn) {
	t.Helper()
	db, url := isolatedPostgresStore(t)
	s.SetStore(db, 0)
	c := s.config.Load()
	for _, f := range append([]string{"usage_analytics"}, flags...) {
		c.Features[f] = true
	}
	c.Quotas = config.QuotaConfig{Policies: policies, Rates: []config.QuotaRate{rtRate(c)}}
	return db, reviewQuotaConnection(t, url)
}

func rtRate(c *config.Config) config.QuotaRate {
	return config.QuotaRate{ProviderID: "openai_rt", Model: "upstream-model", Connection: config.QuotaConnection(c.Providers[0]), InputUSDPerMillion: "4", OutputUSDPerMillion: "16", AudioInputUSDPerMillion: "32", AudioOutputUSDPerMillion: "64", Revision: "rt_v1"}
}

// rtUsage is a response.done usage block with a category split.
func rtUsageBlock(textIn, audioIn, cached, textOut, audioOut int) map[string]any {
	return map[string]any{
		"total_tokens": textIn + audioIn + textOut + audioOut, "input_tokens": textIn + audioIn, "output_tokens": textOut + audioOut,
		"input_token_details":  map[string]any{"cached_tokens": cached, "text_tokens": textIn, "audio_tokens": audioIn},
		"output_token_details": map[string]any{"text_tokens": textOut, "audio_tokens": audioOut},
	}
}

func rtDone(id, status string, usage map[string]any) map[string]any {
	return map[string]any{"type": "response.done", "response": map[string]any{"id": id, "status": status, "usage": usage}}
}

func rtCreated(id string) map[string]any {
	return map[string]any{"type": "response.created", "response": map[string]any{"id": id, "status": "in_progress"}}
}

// rtEventually polls a database condition until it holds.
func rtEventually(t *testing.T, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(rtWait)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// rtInt runs a query returning one integer; NULL is -1.
func rtInt(t *testing.T, conn *pgx.Conn, sql string, args ...any) int64 {
	t.Helper()
	var n *int64
	if err := conn.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(sql, err)
	}
	if n == nil {
		return -1
	}
	return *n
}

func rtText(t *testing.T, conn *pgx.Conn, sql string, args ...any) string {
	t.Helper()
	var v *string
	if err := conn.QueryRow(context.Background(), sql, args...).Scan(&v); err != nil {
		t.Fatal(sql, err)
	}
	if v == nil {
		return "<null>"
	}
	return *v
}

func rtSessionsDone(t *testing.T, s *Server) {
	t.Helper()
	rtEventually(t, "sessions to end", func() bool { return s.realtimeState.active.Load() == 0 })
}

// rtDial sends an upgrade and returns the status line and headers.
func rtDial(t *testing.T, addr string) (string, http.Header) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(rtWait))
	conn.Write([]byte("GET /v1/realtime?model=public HTTP/1.1\r\nHost: " + addr + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nAuthorization: Bearer " + testToken + "\r\n\r\n"))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	return resp.Status, resp.Header
}
