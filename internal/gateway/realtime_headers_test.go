package gateway

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// The provider's answer to the realtime dial, refused or upgraded, reaches
// the client with the headers an HTTP route relays and no other: not its
// cookies, its account or request identifiers, its edge's headers, nor a
// rate-limit budget the operator did not turn on.
func TestRealtimeDialRelaysOnlyAllowedProviderHeaders(t *testing.T) {
	private := map[string]string{
		"Set-Cookie":                     "__cf_bm=edge-cookie; Path=/",
		"Openai-Organization":            "org-secret",
		"Openai-Project":                 "proj-secret",
		"X-Request-Id":                   "req_provider_1",
		"Cf-Ray":                         "8f1-GRU",
		"Server":                         "provider-edge",
		"Www-Authenticate":               `Bearer realm="provider"`,
		"X-Internal-Shard":               "shard-7",
		"Sec-Websocket-Extensions":       "permessage-deflate",
		"Sec-Websocket-Protocol":         "provider-protocol",
		"Strict-Transport-Security":      "max-age=1",
		"X-Ratelimit-Custom":             "1",
		"Access-Control-Allow-Origin":    "*",
		"X-Ratelimit-Remaining-Requests": "41",
	}
	var refuse atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status := int(refuse.Load()); status != 0 {
			for name, value := range private {
				w.Header().Set(name, value)
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":{"message":"refused by the provider","type":"refusal"}}`)
			return
		}
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: s3pPLMBiTxaQ9kYGzzhZRbK+xOo=\r\n")
		for name, value := range private {
			buf.WriteString(name + ": " + value + "\r\n")
		}
		buf.WriteString("\r\n")
		buf.Flush()
		_, _ = buf.ReadString('\n')
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features["realtime"] = true
	c.Models[0].Capabilities = []string{"chat", "realtime"}
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	addr := strings.TrimPrefix(gateway.URL, "http://")
	dial := func() (*http.Response, string) {
		t.Helper()
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		_, _ = conn.Write([]byte("GET /v1/realtime?model=public HTTP/1.1\r\nHost: " + addr + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Extensions: permessage-deflate\r\nAuthorization: Bearer " + testToken + "\r\n\r\n"))
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode == http.StatusSwitchingProtocols {
			return resp, ""
		}
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}
	check := func(label string, resp *http.Response, rateLimits bool) {
		t.Helper()
		h := resp.Header
		for name, value := range private {
			got := strings.Join(h.Values(name), ",")
			if name == "X-Ratelimit-Remaining-Requests" && rateLimits {
				if got != value {
					t.Errorf("%s: opted-in %s = %q", label, name, got)
				}
				continue
			}
			if strings.Contains(got, value) {
				t.Errorf("%s: provider header %s relayed: %q", label, name, got)
			}
		}
		// The gateway's own request ID, once, and its baseline headers.
		if ids := h.Values("X-Request-Id"); len(ids) != 1 || ids[0] == "" || h.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: gateway headers: %v", label, h)
		}
	}
	for _, rateLimits := range []bool{false, true} {
		c.Server.ResponseHeaders = config.ResponseHeaders{ProviderRateLimits: rateLimits}
		for _, status := range []int{429, 401, 503} {
			refuse.Store(int64(status))
			resp, body := dial()
			label := "refused " + resp.Status
			if resp.StatusCode != status || !strings.Contains(body, "refused by the provider") || resp.Header.Get("Content-Type") != "application/json" || resp.Header.Get("X-Gateway-Provider") != "a" {
				t.Fatalf("%s: %d %v %s", label, resp.StatusCode, resp.Header, body)
			}
			// The provider's back-off advice, as on the HTTP routes.
			if want := map[int]string{429: "7", 503: "7"}[status]; resp.Header.Get("Retry-After") != want {
				t.Errorf("%s: Retry-After %q, want %q", label, resp.Header.Get("Retry-After"), want)
			}
			check(label, resp, rateLimits)
		}
		refuse.Store(0)
		resp, _ := dial()
		if resp.StatusCode != http.StatusSwitchingProtocols || !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") || !strings.EqualFold(resp.Header.Get("Connection"), "Upgrade") || resp.Header.Get("Sec-Websocket-Accept") != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
			t.Fatalf("upgrade: %d %v", resp.StatusCode, resp.Header)
		}
		check("upgraded", resp, rateLimits)
	}
	rtSessionsDone(t, s)
}
