package netlisten

import (
	"io"
	"net"
	"net/http"
	"testing"
)

// The listener serves HTTP on loopback with any backlog, IPv4 and the
// wildcard; on Windows this exercises the hand-made socket.
func TestListenServesWithAnyBacklog(t *testing.T) {
	for _, tc := range []struct {
		address string
		backlog int
	}{{"127.0.0.1:0", 0}, {"127.0.0.1:0", 1}, {"127.0.0.1:0", 1 << 20}, {":0", DefaultBacklog}} {
		ln, err := Listen(tc.address, tc.backlog)
		if err != nil {
			t.Fatal(tc, err)
		}
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })}
		go server.Serve(ln)
		_, port, _ := net.SplitHostPort(ln.Addr().String())
		response, err := http.Get("http://127.0.0.1:" + port)
		if err != nil {
			t.Fatal(tc, err)
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if string(body) != "ok" {
			t.Fatal(tc, string(body))
		}
		server.Close()
	}
}

func TestListenRefusesAnAddressInUse(t *testing.T) {
	first, err := Listen("127.0.0.1:0", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if second, err := Listen(first.Addr().String(), 0); err == nil {
		second.Close()
		t.Fatal("a second listener took the port")
	}
}
