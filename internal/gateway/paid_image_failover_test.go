package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// paidImageFixture is an alias with two targets of one image protocol; the
// first answers with first, the second counts what it receives.
func paidImageFixture(t *testing.T, protocol, model string, first http.HandlerFunc) (*Server, *atomic.Int32) {
	t.Helper()
	var second atomic.Int32
	one := httptest.NewServer(first)
	t.Cleanup(one.Close)
	two := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		second.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(201)
		_, _ = io.WriteString(w, `{"id":"task-2","status":"succeeded","output":["https://replicate.delivery/b.png"]}`)
	}))
	t.Cleanup(two.Close)
	t.Setenv("TEST_IMAGE_KEY", "image-secret")
	s := fixture(t, one.URL+"/v1", two.URL+"/v1")
	c := s.config.Load()
	for i := range c.Providers {
		c.Providers[i].Protocol, c.Providers[i].APIKeyEnv, c.Providers[i].Auth = protocol, "TEST_IMAGE_KEY", nil
		c.Models[0].Targets[i].Model = model
		addTestMediaPrices(c, c.Providers[i].ID, "per_image", model)
	}
	c.Models[0].Capabilities = []string{"images"}
	return s, &second
}

func fastBFLPolling(t *testing.T) {
	t.Helper()
	old, oldFor := bflPollEvery, bflPollFor
	bflPollEvery, bflPollFor = time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { bflPollEvery, bflPollFor = old, oldFor })
}

// Once BFL accepted the task it is billed. A poll that fails afterwards
// used to fail over and submit the same paid image to the next target.
func TestBFLAcceptedTaskIsNeverResubmittedOnPollFailure(t *testing.T) {
	fastBFLPolling(t)
	for name, poll := range map[string]func(http.ResponseWriter){
		"poll status": func(w http.ResponseWriter) { w.WriteHeader(500) },
		"task error":  func(w http.ResponseWriter) { _, _ = io.WriteString(w, `{"status":"Error"}`) },
		"not json":    func(w http.ResponseWriter) { _, _ = io.WriteString(w, `<html>`) },
		"not ready":   func(w http.ResponseWriter) { _, _ = io.WriteString(w, `{"status":"Pending"}`) },
	} {
		t.Run(name, func(t *testing.T) {
			var submits atomic.Int32
			s, second := paidImageFixture(t, "bfl", "flux-pro-1.1", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodPost {
					submits.Add(1)
					_, _ = io.WriteString(w, `{"id":"task-1"}`)
					return
				}
				poll(w)
			})
			got := jsonCall(s, "/v1/images/generations", `{"model":"public","prompt":"a lighthouse"}`)
			if got.Code < 500 || submits.Load() != 1 || second.Load() != 0 {
				t.Fatalf("%d submits=%d second=%d %s", got.Code, submits.Load(), second.Load(), got.Body.String())
			}
		})
	}
}

// A Replicate prediction still running after the wait was accepted (and is
// billed); it is reported, not sent again to the next target.
func TestReplicateAcceptedPredictionIsNeverResubmitted(t *testing.T) {
	var submits atomic.Int32
	s, second := paidImageFixture(t, "replicate", "owner/model", func(w http.ResponseWriter, _ *http.Request) {
		submits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(201)
		_, _ = io.WriteString(w, `{"id":"p1","status":"processing","output":null}`)
	})
	got := jsonCall(s, "/v1/images/generations", `{"model":"public","prompt":"x"}`)
	if got.Code != 502 || submits.Load() != 1 || second.Load() != 0 {
		t.Fatalf("%d submits=%d second=%d %s", got.Code, submits.Load(), second.Load(), got.Body.String())
	}
}

// Inverse: a provider that refused the job before accepting it (429/5xx,
// no task) still fails over; nothing was bought.
func TestPaidImageRefusedBeforeAcceptanceStillFailsOver(t *testing.T) {
	s, second := paidImageFixture(t, "replicate", "owner/model", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(503)
	})
	got := jsonCall(s, "/v1/images/generations", `{"model":"public","prompt":"x"}`)
	if got.Code != 200 || second.Load() != 1 || !strings.Contains(got.Body.String(), "b.png") {
		t.Fatalf("%d second=%d %s", got.Code, second.Load(), got.Body.String())
	}
}

// The BFL poll keeps working against the provider after the submit answer
// is closed; it must do so inside the destination slot. Closing the submit
// body used to release the slot, so the poll ran unbounded by the limit.
func TestBFLPollRunsInsideTheDestinationSlot(t *testing.T) {
	old, oldFor := bflPollEvery, bflPollFor
	bflPollEvery, bflPollFor = time.Millisecond, 5*time.Second
	t.Cleanup(func() { bflPollEvery, bflPollFor = old, oldFor })
	polling := make(chan struct{}, 1)
	ready := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			_, _ = io.WriteString(w, `{"id":"task-1"}`)
			return
		}
		select {
		case polling <- struct{}{}:
		default:
		}
		select {
		case <-ready:
			_, _ = io.WriteString(w, `{"status":"Ready","result":{"sample":"https://delivery-eu1.bfl.ai/a.png"}}`)
		default:
			_, _ = io.WriteString(w, `{"status":"Pending"}`)
		}
	}))
	defer upstream.Close()
	t.Setenv("TEST_BFL_KEY", "bfl-secret")
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Providers[0].Protocol, c.Providers[0].APIKeyEnv, c.Providers[0].Auth = "bfl", "TEST_BFL_KEY", nil
	c.Models[0].Capabilities = []string{"images"}
	c.Models[0].Targets[0].Model = "flux-pro-1.1"
	addTestMediaPrices(c, "a", "per_image", "flux-pro-1.1")
	c.Features["destination_limits"] = true
	c.Models[0].Targets[0].Admission = &config.TargetAdmission{MaxConcurrency: 1, QueueCapacity: 1, QueueTimeout: "5s"}
	done := make(chan int, 1)
	go func() { done <- jsonCall(s, "/v1/images/generations", `{"model":"public","prompt":"x"}`).Code }()
	<-polling
	inflight := func() int {
		s.admission.mu.Lock()
		defer s.admission.mu.Unlock()
		n := 0
		for _, entry := range s.admission.entries {
			n += entry.inflight
		}
		return n
	}
	if got := inflight(); got != 1 {
		t.Fatalf("destination slots held while polling: %d", got)
	}
	close(ready)
	if code := <-done; code != 200 {
		t.Fatalf("image %d", code)
	}
	if got := inflight(); got != 0 {
		t.Fatalf("slot not released after the answer: %d", got)
	}
}

// Prefer: wait must fit inside the response header timeout: 60s against
// the 30s default turned every slow prediction into a transport error after
// Replicate had accepted it, and the error failed over.
func TestReplicateWaitFitsTheHeaderTimeout(t *testing.T) {
	for timeout, want := range map[string]int{"": 25, "30s": 25, "5m": 60, "65s": 60, "10s": 7, "2s": 1, "1s": 0, "10ms": 0} {
		s := fixture(t, "https://api.replicate.com")
		s.base.Network.ResponseHeaderTimeout = timeout
		got := s.replicateWait()
		if got != want {
			t.Errorf("header timeout %q: wait=%d, want %d", timeout, got, want)
		}
		if limit := s.base.Network.HeaderTimeout(); time.Duration(got)*time.Second >= limit {
			t.Errorf("header timeout %q: wait %ds does not fit", timeout, got)
		}
	}
	if (&Server{}).replicateWait() != 25 {
		t.Error("a server without a base config must use the transport default")
	}
	// Without room for any wait, no Prefer header is sent.
	var prefer atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prefer.Store(r.Header.Get("Prefer"))
		w.WriteHeader(201)
		_, _ = io.WriteString(w, `{"status":"succeeded","output":"https://replicate.delivery/a.png"}`)
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	s.base.Network.ResponseHeaderTimeout = "1s"
	c := s.config.Load()
	c.Providers[0].Protocol, c.Providers[0].Auth = "replicate", nil
	c.Models[0].Capabilities = []string{"images"}
	c.Models[0].Targets[0].Model = "owner/model"
	addTestMediaPrices(c, "a", "per_image", "owner/model")
	if got := jsonCall(s, "/v1/images/generations", `{"model":"public","prompt":"x"}`); got.Code != 200 || prefer.Load() != "" {
		t.Fatalf("%d prefer=%q", got.Code, prefer.Load())
	}
}
