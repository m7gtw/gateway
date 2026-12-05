package gateway

import (
	"net/http"
	"testing"
	"time"
)

func TestWithdrawReadinessKeepsServing(t *testing.T) {
	s := fixture(t, "https://one.example/v1")
	if s.stopping() {
		t.Fatal("stopping before SIGTERM")
	}
	s.WithdrawReadiness()
	// Background work stops claiming at once; requests keep being served.
	if !s.stopping() {
		t.Fatal("background work would keep claiming through the drain delay")
	}
	if got := call(s, "GET", "/health/ready", "", ""); got.Code != 503 {
		t.Fatalf("readiness=%d", got.Code)
	}
	if got := call(s, "GET", "/v1/models", testToken, ""); got.Code != 200 {
		t.Fatalf("operation during the drain delay=%d", got.Code)
	}
	s.BeginDrain()
	if got := call(s, "GET", "/v1/models", testToken, ""); got.Code != 503 {
		t.Fatalf("operation after the drain delay=%d", got.Code)
	}
	s.CloseIdleConnections()
}

func TestBeginDrainRejectsNewOperationsAndPreservesAdmittedStream(t *testing.T) {
	s := fixture(t, "https://one.example/v1")
	body := &heldDestinationBody{started: make(chan struct{}), finish: make(chan struct{})}
	defer close(body.finish)
	s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: body}, nil
	})
	completed := make(chan int, 1)
	go func() {
		result := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","stream":true,"messages":[{"role":"user","content":"test"}]}`)
		completed <- result.Code
	}()
	select {
	case <-body.started:
	case <-time.After(time.Second):
		t.Fatal("admitted stream did not start")
	}
	s.BeginDrain()
	s.BeginDrain()
	if got := call(s, "GET", "/health/ready", "", ""); got.Code != 503 {
		t.Fatalf("readiness=%d", got.Code)
	}
	if got := call(s, "GET", "/health/live", "", ""); got.Code != 200 {
		t.Fatalf("liveness=%d", got.Code)
	}
	if got := call(s, "GET", "/v1/models", testToken, ""); got.Code != 503 {
		t.Fatalf("new operation=%d", got.Code)
	}
	body.finish <- struct{}{}
	select {
	case status := <-completed:
		if status != 200 {
			t.Fatalf("admitted stream=%d", status)
		}
	case <-time.After(time.Second):
		t.Fatal("existing stream was truncated or stranded")
	}
	s.CloseIdleConnections()
}
