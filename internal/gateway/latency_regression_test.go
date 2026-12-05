package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	if len(s.heavyLimit) != 0 {
		t.Fatal("operation retained ingress admission after completed response")
	}
}

func TestLatencyReviewCanceledOperationsDoNotTrainOrRetainDestination(t *testing.T) {
	s, c, _ := latencyFixture(t)
	c.Models[0].Capabilities = []string{"embeddings"}
	c.Features["destination_limits"] = true
	for i := range c.Models[0].Targets {
		c.Models[0].Targets[i].Admission = &config.TargetAdmission{MaxConcurrency: 1, QueueCapacity: 0}
	}
	var sends atomic.Int32
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if sends.Add(1) == 1 {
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
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	send(ctx)
	if sends.Load() != 1 || len(s.heavyLimit) != 0 {
		t.Fatal("cancelled operation repeated send or retained admission")
	}
	for _, target := range s.latencyStatuses(c)[0].Targets {
		if target.Known || target.Samples != 0 {
			t.Fatal("cancelled actual send trained preference")
		}
	}
	if response := send(context.Background()); response.Code != 200 || sends.Load() != 2 {
		t.Fatalf("cancelled destination remained reserved: status%d sends%d", response.Code, sends.Load())
	}
}
