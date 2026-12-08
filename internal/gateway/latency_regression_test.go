package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestLatencyReviewInvalidStatusCannotCreateObservation(t *testing.T) {
	for _, code := range []int{-1, 0, 99, 600, 700, 1000} {
		s, c, body := latencyFixture(t)
		finish := s.startLatencyAttempt(context.Background(), c, &c.Models[0], "chat", body, 0)
		finish(&http.Response{StatusCode: code}, nil)
		target := s.latencyStatuses(c)[0].Targets[0]
		if target.Known || target.Samples != 0 || target.HeaderLatencyMS != nil {
			t.Fatalf("malformed HTTP status %d trained score: %+v", code, target)
		}
	}
}

func TestLatencyReviewOperationsAdmissionRefusalCannotPenalizeProvider(t *testing.T) {
	s, c, _ := latencyFixture(t)
	c.Models[0].Capabilities = []string{"embeddings"}
	c.Features["destination_limits"] = true
	c.Models[0].Targets[0].Admission = &config.TargetAdmission{MaxConcurrency: 1, QueueCapacity: 0}
	release, err := s.acquireDestination(context.Background(), c, c.Models[0].Targets[0], &c.Providers[0])
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	sends := []string{}
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		sends = append(sends, r.URL.Host)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[]}`))}, nil
	})
	request := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"public","input":"synthetic"}`))
	request.Header.Set("Authorization", "Bearer "+testToken)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	s.Handler().ServeHTTP(response, request)
	if response.Code != 200 || len(sends) != 1 || sends[0] != "two.example" {
		t.Fatalf("admission fallback sent unexpected attempts: %v status%d", sends, response.Code)
	}
	targets := s.latencyStatuses(c)[0].Targets
	if targets[0].Known || targets[0].Samples != 0 || targets[1].Samples != 1 || !targets[1].Known {
		t.Fatalf("local refusal contaminated provider observations: %+v", targets)
	}
	if slots, bytes := ingressHeld(s); slots != 0 || bytes != 0 {
		t.Fatalf("operation retained ingress admission after completed response: %d slots, %d bytes", slots, bytes)
	}
}

// ingressHeld is what the inference ingress gate (admitInference) still
// reserves. The operations routes are admitted there, not by heavyLimit.
func ingressHeld(s *Server) (int, int64) {
	s.inference.mu.Lock()
	defer s.inference.mu.Unlock()
	return s.inference.used, s.inference.usedB
}

func TestLatencyReviewCanceledOperationsDoNotTrainOrRetainDestination(t *testing.T) {
	s, c, _ := latencyFixture(t)
	c.Models[0].Capabilities = []string{"embeddings"}
	c.Features["destination_limits"] = true
	for i := range c.Models[0].Targets {
		c.Models[0].Targets[i].Admission = &config.TargetAdmission{MaxConcurrency: 1, QueueCapacity: 0}
	}
	// The client gives up while the provider holds the first send: the
	// transport cancels the caller's context itself, so the cancellation
	// always lands after the send began. A wall-clock deadline could expire
	// before the send on a loaded race runner, where the gateway rightly
	// sends nothing and the test failed for no product reason.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var sends atomic.Int32
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if sends.Add(1) == 1 {
			cancel()
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[]}`))}, nil
	})
	send := func(ctx context.Context) *httptest.ResponseRecorder {
		request := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"public","input":"synthetic"}`)).WithContext(ctx)
		request.Header.Set("Authorization", "Bearer "+testToken)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		s.Handler().ServeHTTP(response, request)
		return response
	}
	send(ctx)
	if got := sends.Load(); got != 1 {
		t.Fatalf("cancelled operation sent %d times, want 1", got)
	}
	if slots, bytes := ingressHeld(s); slots != 0 || bytes != 0 {
		t.Fatalf("cancelled operation retained ingress admission: %d slots, %d bytes", slots, bytes)
	}
	for _, target := range s.latencyStatuses(c)[0].Targets {
		if target.Known || target.Samples != 0 {
			t.Fatal("cancelled actual send trained preference")
		}
	}
	// Every destination has one slot and no queue, so each admits again at
	// once only if the cancelled send gave its slot back. The next request
	// alone would not show it: latency routing probes the other target next.
	for _, target := range c.Models[0].Targets {
		var provider *config.Provider
		for i := range c.Providers {
			if c.Providers[i].ID == target.Provider {
				provider = &c.Providers[i]
			}
		}
		release, err := s.acquireDestination(context.Background(), c, target, provider)
		if err != nil {
			t.Fatalf("cancelled destination %s remained reserved: %v", target.Provider, err)
		}
		release()
	}
	if response := send(context.Background()); response.Code != 200 || sends.Load() != 2 {
		t.Fatalf("operation after the cancelled one: status%d sends%d", response.Code, sends.Load())
	}
}
