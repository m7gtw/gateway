package main

import (
	"bufio"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHTTPReadTimeoutEnvironmentBounds(t *testing.T) {
	options, err := loadHTTPOptions(func(string) string { return "" }, config.ServerConfig{})
	if err != nil || options.ReadTimeout != 30*time.Second {
		t.Fatalf("defaults=%+v %v", options, err)
	}
	for _, value := range []string{"0s", "-1s", "4s", "6m", "bad"} {
		if _, err := loadHTTPOptions(func(string) string { return value }, config.ServerConfig{}); err == nil {
			t.Fatalf("accepted timeout %s", value)
		}
	}
	for _, value := range []string{"5s", "5m"} {
		if _, err := loadHTTPOptions(func(string) string { return value }, config.ServerConfig{}); err != nil {
			t.Fatal(err)
		}
	}
}
func serveHTTPReadFixture(t *testing.T, h http.Handler, timeout time.Duration) (string, *http.Server) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := newHTTPServer(listener.Addr().String(), h, httpOptions{ReadTimeout: timeout}, nil)
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close(); <-done })
	return listener.Addr().String(), server
}
func TestHTTPBodyDeadlineReleasesAdmissionAndPreservesValidIngress(t *testing.T) {
	slot := make(chan struct{}, 1)
	var complete atomic.Int32
	addr, _ := serveHTTPReadFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case slot <- struct{}{}:
			defer func() { <-slot }()
		default:
			http.Error(w, "busy", 503)
			return
		}
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, "body timed out", 408)
			return
		}
		complete.Add(1)
		_, _ = io.WriteString(w, "ok")
	}), 40*time.Millisecond)
	connection, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = fmt.Fprintf(connection, "POST / HTTP/1.1\r\nHost: test\r\nContent-Length: 50\r\n\r\n{")
	response, err := http.ReadResponse(bufio.NewReader(connection), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode != 408 || complete.Load() != 0 || len(slot) != 0 {
		t.Fatalf("slow body status=%d complete=%d slots=%d", response.StatusCode, complete.Load(), len(slot))
	}
	client := &http.Client{Timeout: time.Second}
	defer client.CloseIdleConnections()
	response, err = client.Post("http://"+addr, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 || complete.Load() != 1 {
		t.Fatalf("valid inverse=%d", response.StatusCode)
	}
}
func TestHTTPReadBudgetDoesNotTruncateResponseStreamOrKeepalive(t *testing.T) {
	const budget = 30 * time.Millisecond
	addr, _ := serveHTTPReadFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			http.Error(w, "bad body", 400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		if r.URL.Path == "/slow" {
			timer := time.NewTimer(3 * budget)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-r.Context().Done():
				return
			}
		}
		_, _ = io.WriteString(w, "data: last\n\n")
	}), budget)
	connection, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(2 * time.Second))
	reader := bufio.NewReader(connection)
	for _, path := range []string{"/slow", "/next"} {
		_, _ = fmt.Fprintf(connection, "POST %s HTTP/1.1\r\nHost: test\r\nContent-Length: 2\r\n\r\n{}", path)
		response, err := http.ReadResponse(reader, nil)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != 200 || string(body) != "data: first\n\ndata: last\n\n" {
			t.Fatalf("%s response truncated: %q %v status%d", path, body, err, response.StatusCode)
		}
	}
}
