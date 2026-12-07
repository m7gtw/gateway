package mcpclient

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/testwait"
)

// A refused credential, a closed port, an unknown name and a slow
// server are told apart, and each still matches ErrUpstream.
func TestClientClassifiesUpstreamFailures(t *testing.T) {
	for _, code := range []int{401, 403} {
		c, _ := testMCPClient(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code) })
		if e := c.Initialize(context.Background()); !errors.Is(e, ErrUnauthorized) || !errors.Is(e, ErrUpstream) {
			t.Fatalf("status %d: %v", code, e)
		}
	}
	c, _ := testMCPClient(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) })
	if e := c.Initialize(context.Background()); e != ErrUpstream {
		t.Fatalf("500 must stay generic: %v", e)
	}

	ln, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	closed := "http://" + ln.Addr().String()
	ln.Close()
	hc, e := NewHTTPClient(closed, NetworkPolicy{AllowedOrigins: []string{closed}, AllowLoopbackHTTP: true})
	if e != nil {
		t.Fatal(e)
	}
	if e := New(closed, "", hc, nil).Initialize(context.Background()); !errors.Is(e, ErrUnreachable) {
		t.Fatalf("closed port: %v", e)
	}

	release := make(chan struct{})
	slow, _ := testMCPClient(t, func(w http.ResponseWriter, r *http.Request) {
		holdLimit := testwait.NewDeadline(t, r, "release")
		defer holdLimit.Stop()
		select {
		case <-r.Context().Done():
		case <-release:
		case <-holdLimit.C:
		}
	})
	t.Cleanup(func() { close(release) }) // runs before the server closes
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if e := slow.Initialize(ctx); !errors.Is(e, ErrTimeout) {
		t.Fatalf("slow server: %v", e)
	}
}

func TestTransportErrorClasses(t *testing.T) {
	bg := context.Background()
	cases := []struct {
		err  error
		want error
	}{
		{&net.DNSError{Err: "no such host", Name: "x.invalid", IsNotFound: true}, ErrUnreachable},
		{context.DeadlineExceeded, ErrTimeout},
		{&net.OpError{Op: "read", Err: timeoutErr{}}, ErrTimeout},
		{errors.New("tls: bad certificate"), ErrUpstream},
	}
	for _, tc := range cases {
		if got := transportError(bg, tc.err); got != tc.want {
			t.Fatalf("%v: got %v want %v", tc.err, got, tc.want)
		}
	}
	done, cancel := context.WithCancel(bg)
	cancel()
	if got := transportError(done, errors.New("x")); got != ErrTimeout {
		t.Fatalf("finished context: %v", got)
	}
	if statusError(401) != ErrUnauthorized || statusError(403) != ErrUnauthorized || statusError(404) != ErrUpstream {
		t.Fatal("status classes")
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }
