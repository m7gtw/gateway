package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// fakeSMTP is a minimal plaintext SMTP server for loopback tests. rcptReply
// lets a test answer RCPT with a temporary or permanent failure.
type fakeSMTP struct {
	ln        net.Listener
	mu        sync.Mutex
	rcptReply string
	messages  []string
}

func newFakeSMTP(t *testing.T) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSMTP{ln: ln, rcptReply: "250 ok"}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(conn)
		}
	}()
	return f
}

func (f *fakeSMTP) setRcpt(reply string) { f.mu.Lock(); f.rcptReply = reply; f.mu.Unlock() }

func (f *fakeSMTP) serve(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	write := func(s string) { conn.Write([]byte(s + "\r\n")) }
	write("220 fake")
	var data strings.Builder
	inData := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		if inData {
			if line == ".\r\n" {
				inData = false
				f.mu.Lock()
				f.messages = append(f.messages, data.String())
				f.mu.Unlock()
				write("250 queued")
				continue
			}
			data.WriteString(line)
			continue
		}
		cmd := strings.ToUpper(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
			write("250 fake")
		case strings.HasPrefix(cmd, "MAIL"):
			write("250 ok")
		case strings.HasPrefix(cmd, "RCPT"):
			f.mu.Lock()
			reply := f.rcptReply
			f.mu.Unlock()
			write(reply)
		case cmd == "DATA":
			inData = true
			write("354 go")
		case cmd == "QUIT":
			write("221 bye")
			return
		default:
			write("250 ok")
		}
	}
}

func TestEmailAlertChannel(t *testing.T) {
	smtpServer := newFakeSMTP(t)
	s := fixture(t, "http://localhost:12345/v1")
	_, port, _ := net.SplitHostPort(smtpServer.ln.Addr().String())
	target := "smtp://127.0.0.1:" + port + "?from=gateway@example.com&to=ops@example.com,finops@example.com"
	t.Setenv("TEST_EMAIL_URL", target)
	ch := config.AlertChannel{ID: "mail", Name: "Mail", Kind: "email", URLEnv: "TEST_EMAIL_URL", Events: []string{"quota_budget_threshold"}}
	s.base.Alerting = config.AlertingConfig{AllowLoopbackHTTP: true, Channels: []config.AlertChannel{ch}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	send := func() alertResult {
		return s.sendAlert(ctx, s.config.Load(), ch, alertPayload{Event: "test", DeliveryID: "test:mail:1"})
	}
	if got := send(); !got.Delivered {
		t.Fatalf("delivery %+v", got)
	}
	smtpServer.mu.Lock()
	msg := smtpServer.messages[0]
	smtpServer.mu.Unlock()
	for _, want := range []string{"To: ops@example.com, finops@example.com", "X-Gateway-Event: test", "test alert"} {
		if !strings.Contains(msg, want) {
			t.Fatal("message", want, msg)
		}
	}
	smtpServer.setRcpt("451 try later")
	if got := send(); got.Delivered || got.Permanent || got.ErrorClass != "upstream_retryable" || got.HTTPStatus != 451 {
		t.Fatalf("4xx %+v", got)
	}
	smtpServer.setRcpt("550 no such user")
	if got := send(); got.Permanent != true || got.ErrorClass != "upstream_rejected" {
		t.Fatalf("5xx %+v", got)
	}
	smtpServer.setRcpt("250 ok")
	// Without the loopback allowance a server lacking STARTTLS is refused,
	// and the guard refuses the loopback destination before connecting.
	s.base.Alerting.AllowLoopbackHTTP = false
	if got := send(); got.ErrorClass != "destination_rejected" {
		t.Fatalf("loopback without allowance %+v", got)
	}
	for _, bad := range []string{"smtp://host:25", "https://h.example.com?from=a@b.c&to=d@e.f", "smtp://h.example.com:587?from=bad&to=d@e.f", "smtp://h.example.com?from=a@b.c&to=d@e.f"} {
		if _, err := config.ParseEmailDestination(bad); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	if headerSafe("a\r\nBcc: x@y") != "a  Bcc: x@y" {
		t.Fatal("header injection")
	}
}

func TestPagerDutyAlertChannel(t *testing.T) {
	receiver := &alertReceiver{}
	hook := httptest.NewServer(receiver)
	defer hook.Close()
	s := fixture(t, "http://localhost:12345/v1")
	key := "R0123456789abcdef0123456789abcde"
	t.Setenv("TEST_PD_URL", hook.URL+"/v2/enqueue?routing_key="+key)
	ch := config.AlertChannel{ID: "pd", Name: "PD", Kind: "pagerduty", URLEnv: "TEST_PD_URL", Events: []string{"mcp_health_failed"}}
	s.base.Alerting = config.AlertingConfig{AllowLoopbackHTTP: true, Channels: []config.AlertChannel{ch}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	got := s.sendAlert(ctx, s.config.Load(), ch, alertPayload{Event: "mcp_health_failed", DeliveryID: "pd:aevt_1", Operational: &store.AlertEvent{Event: "mcp_health_failed", Subject: "internal", Detail: json.RawMessage(`{"error_class":"timeout"}`)}})
	if !got.Delivered {
		t.Fatalf("%+v", got)
	}
	receiver.mu.Lock()
	defer receiver.mu.Unlock()
	req, body := receiver.requests[0], string(receiver.bodies[0])
	if req.URL.RawQuery != "" || strings.Contains(req.URL.String(), key) {
		t.Fatal("routing key left in the URL", req.URL.String())
	}
	for _, want := range []string{`"routing_key":"` + key + `"`, `"event_action":"trigger"`, `"dedup_key":"pd:aevt_1"`, `"severity":"error"`, "failed its health check"} {
		if !strings.Contains(body, want) {
			t.Fatal("missing", want, body)
		}
	}
	for _, bad := range []string{"https://events.pagerduty.com/v2/enqueue", "https://events.pagerduty.com/v2/enqueue?routing_key=short"} {
		if s.base.Alerting.ValidateChannelURL("pagerduty", bad) == nil {
			t.Fatal("accepted", bad)
		}
	}
}
