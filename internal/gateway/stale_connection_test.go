package gateway

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strconv"
	"testing"
)

// The provider drops a reused keep-alive connection without answering, as
// llama.cpp does after streams; the request must be replayed on a fresh
// connection instead of reaching the client as a 502.
func TestStaleKeepAliveConnectionIsReplayed(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				for served := 0; ; served++ {
					req, err := http.ReadRequest(reader)
					if err != nil {
						return
					}
					io.Copy(io.Discard, req.Body)
					if served > 0 {
						return // reused connection: closed without a response
					}
					body := `{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`
					conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body))
				}
			}(conn)
		}
	}()
	s := fixture(t, "http://"+ln.Addr().String()+"/v1")
	for i := 0; i < 10; i++ {
		if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 {
			t.Fatalf("request %d: %d %s", i, got.Code, got.Body.String())
		}
	}
}
