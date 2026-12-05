package gateway

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// dialBrowser opens a WebSocket upgrade the way a browser does: no
// Authorization header, the token in Sec-WebSocket-Protocol.
func dialBrowser(t *testing.T, addr, path, protocols string) (status string, headers http.Header) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	conn.Write([]byte("GET " + path + " HTTP/1.1\r\nHost: " + addr + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Protocol: " + protocols + "\r\n\r\n"))
	r := bufio.NewReader(conn)
	status, _ = r.ReadString('\n')
	headers = http.Header{}
	for {
		line, err := r.ReadString('\n')
		if err != nil || line == "\r\n" {
			break
		}
		if k, v, ok := strings.Cut(strings.TrimRight(line, "\r\n"), ":"); ok {
			headers.Add(strings.TrimSpace(k), strings.TrimSpace(v))
		}
	}
	return status, headers
}

func TestRealtimeEphemeralTokens(t *testing.T) {
	got := make(chan *http.Request, 8)
	upstream := wsUpstream(t, got)
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features["realtime"], c.Features["realtime_client_secrets"] = true, true
	c.Models[0].Capabilities = []string{"chat", "realtime"}
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	addr := strings.TrimPrefix(gateway.URL, "http://")
	mint := callAs(s, testToken, "POST", "/v1/realtime/client_secrets", `{"expires_after":{"anchor":"created_at","seconds":60},"session":{"type":"realtime","model":"public"}}`)
	var secret struct {
		Value     string `json:"value"`
		ExpiresAt int64  `json:"expires_at"`
	}
	json.Unmarshal(mint.Body.Bytes(), &secret)
	if mint.Code != 200 || !strings.HasPrefix(secret.Value, ephemeralPrefix) || secret.ExpiresAt <= time.Now().Unix() || strings.Contains(mint.Body.String(), testToken) {
		t.Fatalf("mint: %d %s", mint.Code, mint.Body.String())
	}
	// A browser connects with the token in the subprotocol and gets
	// "realtime" selected; the provider sees neither the token nor the
	// client's protocol list, only the gateway's credential.
	status, headers := dialBrowser(t, addr, "/v1/realtime?model=public", "realtime, openai-insecure-api-key."+secret.Value)
	if !strings.Contains(status, "101") || headers.Get("Sec-Websocket-Protocol") != "realtime" {
		t.Fatalf("browser upgrade: %s %v", status, headers)
	}
	in := <-got
	if in.Header.Get("Sec-Websocket-Protocol") != "" || in.Header.Get("Authorization") != "Bearer upstream-secret" {
		t.Fatalf("upstream saw %v", in.Header)
	}
	// The token is for realtime and its model only.
	if got := callAs(s, secret.Value, "POST", "/v1/chat/completions", `{"model":"public","messages":[]}`); got.Code != 403 {
		t.Fatalf("token on chat: %d", got.Code)
	}
	if got := callAs(s, secret.Value, "POST", "/v1/realtime/client_secrets", `{"session":{"model":"public"}}`); got.Code != 403 {
		t.Fatalf("token minting another: %d", got.Code)
	}
	if st, _ := dialBrowser(t, addr, "/v1/realtime?model=other", "realtime, openai-insecure-api-key."+secret.Value); !strings.Contains(st, "403") {
		t.Fatalf("other model: %s", st)
	}
	// A long-lived key is never accepted in the subprotocol, and forged or
	// expired tokens are unknown credentials.
	expired := s.mintEphemeral(ephemeralClaims{Digest: strings.Repeat("0", 64), Model: "public", Exp: time.Now().Add(-time.Second).Unix()})
	for name, proto := range map[string]string{
		"long-lived key": "realtime, openai-insecure-api-key." + testToken,
		"tampered":       "realtime, openai-insecure-api-key." + secret.Value[:len(secret.Value)-3] + "abc",
		"expired":        "realtime, openai-insecure-api-key." + expired,
	} {
		if st, _ := dialBrowser(t, addr, "/v1/realtime?model=public", proto); !strings.Contains(st, "401") {
			t.Fatalf("%s: %s", name, st)
		}
	}
	// Revoking the issuing key revokes every token it issued.
	sha := c.Keys[0].SHA256
	c.Keys[0].SHA256 = strings.Repeat("ab", 32)
	if st, _ := dialBrowser(t, addr, "/v1/realtime?model=public", "realtime, openai-insecure-api-key."+secret.Value); !strings.Contains(st, "401") {
		t.Fatalf("token survived key revocation: %s", st)
	}
	c.Keys[0].SHA256 = sha
	c.Features["realtime_client_secrets"] = false
	if st, _ := dialBrowser(t, addr, "/v1/realtime?model=public", "realtime, openai-insecure-api-key."+secret.Value); !strings.Contains(st, "401") {
		t.Fatalf("token accepted with the flag off: %s", st)
	}
	if got := callAs(s, testToken, "POST", "/v1/realtime/client_secrets", `{"session":{"model":"public"}}`); got.Code != 404 {
		t.Fatalf("mint with flag off: %d", got.Code)
	}
}
