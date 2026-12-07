package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testwait"
)

func TestLifecycleEnvironmentBounds(t *testing.T) {
	options, err := loadLifecycleOptions(func(string) string { return "" }, config.LifecycleConfig{})
	if err != nil || options.DrainDelay != 2*time.Second || options.ShutdownTimeout != 130*time.Second {
		t.Fatalf("defaults=%+v %v", options, err)
	}
	for _, test := range []struct{ name, value string }{{"GATEWAY_DRAIN_DELAY", "-1s"}, {"GATEWAY_DRAIN_DELAY", "31s"}, {"GATEWAY_SHUTDOWN_TIMEOUT", "0s"}, {"GATEWAY_SHUTDOWN_TIMEOUT", "6m"}, {"GATEWAY_SHUTDOWN_TIMEOUT", "bad"}} {
		_, err := loadLifecycleOptions(func(name string) string {
			if name == test.name {
				return test.value
			}
			return ""
		}, config.LifecycleConfig{})
		if err == nil {
			t.Fatalf("accepted %s=%s", test.name, test.value)
		}
	}
}

func TestLifecycleWaitsForAdmittedResponseBeforeReturning(t *testing.T) {
	firstByte := make(chan struct{})
	finish := make(chan struct{})
	draining := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_, _ = io.WriteString(w, "first")
		w.(http.Flusher).Flush()
		close(firstByte)
		testwait.Hold(t, r, finish, "finish")
		_, _ = io.WriteString(w, "last")
	}))
	defer server.Close()
	response, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	<-firstByte
	done := make(chan error, 1)
	go func() {
		done <- drainHTTPServer(server.Config, func() {}, func() { close(draining) }, lifecycleOptions{ShutdownTimeout: time.Second})
	}()
	<-draining
	select {
	case err := <-done:
		t.Fatalf("shutdown returned before active response: %v", err)
	default:
	}
	close(finish)
	body, err := io.ReadAll(response.Body)
	if err != nil || string(body) != "firstlast" {
		t.Fatalf("response truncated=%q %v", body, err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown never completed")
	}
}

// On GKE a keep-alive client stayed on its connection to a draining
// replica and got 503 draining for the whole drain delay. From the start of
// the drain every response must close its connection, and an idle keep-alive
// connection must not be reused, so the client's next request reconnects.
func TestLifecycleDrainClosesKeepAliveConnections(t *testing.T) {
	t.Parallel()
	var connections atomic.Int32
	server := httptest.NewUnstartedServer(&drainCloser{next: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})})
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	server.Start()
	defer server.Close()
	client := server.Client()
	get := func() *http.Response {
		t.Helper()
		response, err := client.Get(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		return response
	}
	if response := get(); response.Close {
		t.Fatal("keep-alive was off before the drain")
	}
	if got := connections.Load(); got != 1 {
		t.Fatalf("connections before the drain=%d", got)
	}
	draining := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		// The delay only has to outlast the request below; nothing waits for it.
		done <- drainHTTPServer(server.Config, func() { close(draining) }, func() {}, lifecycleOptions{DrainDelay: 2 * time.Second, ShutdownTimeout: time.Second})
	}()
	<-draining
	// The idle connection is not closed under the client at the start
	// of the drain (that reset a request writing to it); the request on it is
	// served and its response closes it, so the next request reconnects.
	response := get()
	if !response.Close {
		t.Fatal("a response during the drain kept its connection open")
	}
	if got := connections.Load(); got != 1 {
		t.Fatalf("the idle keep-alive connection was closed at the start of the drain: connections=%d", got)
	}
	if response := get(); !response.Close {
		t.Fatal("a second response during the drain kept its connection open")
	}
	if got := connections.Load(); got != 2 {
		t.Fatalf("the request after a Connection: close response did not reconnect: connections=%d", got)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown never completed")
	}
}

// Refusing during the drain delay turned endpoint propagation lag into
// client errors. Readiness is withdrawn at once, admission stops only when the
// delay ends, and the listener closes after that.
func TestLifecycleServesUntilDrainDelayEnds(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer server.Close()
	withdrawn := make(chan time.Time, 1)
	admission := make(chan time.Time, 1)
	done := make(chan error, 1)
	start := time.Now()
	const delay = time.Second
	go func() {
		done <- drainHTTPServer(server.Config, func() { withdrawn <- time.Now() }, func() { admission <- time.Now() }, lifecycleOptions{DrainDelay: delay, ShutdownTimeout: time.Second})
	}()
	at := <-withdrawn
	if at.Sub(start) > delay/2 {
		t.Fatal("readiness was not withdrawn at once")
	}
	select {
	case <-admission:
		t.Fatal("admission stopped before the drain delay ended")
	default:
	}
	response, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal("a request during the drain delay was not served:", err)
	}
	response.Body.Close()
	if stopped := <-admission; stopped.Sub(start) < delay {
		t.Fatal("admission stopped before the drain delay ended")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLifecycleDeadlineCancelsConnection(t *testing.T) {
	canceled := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "first")
		w.(http.Flusher).Flush()
		testwait.Gone(t, r)
		close(canceled)
	}))
	defer server.Close()
	response, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	err = drainHTTPServer(server.Config, func() {}, func() {}, lifecycleOptions{ShutdownTimeout: 10 * time.Millisecond})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline=%v", err)
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("forced shutdown did not cancel handler")
	}
}
