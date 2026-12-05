package gateway

import (
	"bytes"
	"context"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRetryReviewCanceledZeroBackoffNeverAdmits(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 100 {
		if waitRetry(ctx, 0) == nil {
			t.Fatal("already canceled request won the ready retry timer")
		}
	}
}

type retryReviewCloseBody struct {
	io.Reader
	done chan struct{}
	once sync.Once
}

func (b *retryReviewCloseBody) Close() error { b.once.Do(func() { close(b.done) }); return nil }
func TestRetryReviewCancellationDuringBackoffReleasesDestination(t *testing.T) {
	s, c, target, provider := admissionFixture(t, 1, 0, "100ms")
	c.Features["inference_retries"] = true
	c.Models[0].Capabilities = []string{"embeddings"}
	c.Models[0].Retry = &config.RetryPolicy{MaxAttempts: 3, InitialBackoff: "10ms", MaxBackoff: "2s"}
	closed := make(chan struct{})
	var calls atomic.Int32
	var logs bytes.Buffer
	s.log = slog.New(slog.NewJSONHandler(&logs, nil))
	s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{StatusCode: 503, Header: http.Header{"Retry-After": []string{"1"}}, Body: &retryReviewCloseBody{Reader: strings.NewReader(`{"error":"synthetic"}`), done: closed}}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"public","input":"synthetic"}`)).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { s.Handler().ServeHTTP(w, r); close(done) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("retry did not close the failed response")
	}
	deadline := time.Now().Add(time.Second)
	for {
		_, totals := s.routingDestinations()
		if totals["in_flight"] == 0 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("failed attempt held destination through backoff")
		}
		time.Sleep(time.Millisecond)
	}
	slotCtx, stop := context.WithTimeout(context.Background(), 100*time.Millisecond)
	release, err := s.acquireDestination(slotCtx, c, target, provider)
	stop()
	if err != nil {
		cancel()
		<-done
		t.Fatal("backoff prevented another destination admission", err)
	}
	release()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("canceled backoff retained request")
	}
	// The client cancelled during the backoff: 499, not a gateway timeout.
	if calls.Load() != 1 || w.Code != corekit.StatusClientClosedRequest {
		t.Fatalf("canceled retry status=%d attempts=%d", w.Code, calls.Load())
	}
	if n := strings.Count(logs.String(), `"msg":"upstream_attempt"`); n != 1 {
		t.Fatalf("attempt telemetry count=%d", n)
	}
	if len(s.heavyLimit) != 0 {
		t.Fatal("canceled retry retained ingress slot")
	}
}

func TestRetryReviewNativeStreamToolsOrStateNeverRepeat(t *testing.T) {
	for _, tc := range []struct {
		name, extra, media string
		calls              int
	}{
		{"plain JSON positive", "", "application/json", 3},
		{"stream true", `,"stream":true`, "application/json", 1},
		{"stream false", `,"stream":false`, "application/json", 1},
		{"stream null", `,"stream":null`, "application/json", 1},
		{"tools", `,"tools":[]`, "application/json", 1},
		{"tool choice", `,"tool_choice":"none"`, "application/json", 1},
		{"functions", `,"functions":[]`, "application/json", 1},
		{"function call", `,"function_call":"none"`, "application/json", 1},
		{"previous response", `,"previous_response_id":"synthetic-only"`, "application/json", 1},
		{"conversation", `,"conversation":{}`, "application/json", 1},
		{"background", `,"background":false`, "application/json", 1},
		{"upstream SSE no request stream", "", "text/event-stream; charset=utf-8", 1},
		{"upstream SSE case", "", "Text/Event-Stream", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fixture(t, "https://synthetic.example/v1")
			c := s.config.Load()
			c.Features["inference_retries"] = true
			c.Models[0].Capabilities = []string{"embeddings"}
			c.Models[0].Retry = &config.RetryPolicy{MaxAttempts: 3, InitialBackoff: "10ms", MaxBackoff: "20ms"}
			var calls atomic.Int32
			s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls.Add(1)
				return &http.Response{StatusCode: 503, Header: http.Header{"Content-Type": []string{tc.media}}, Body: io.NopCloser(strings.NewReader("synthetic response bytes"))}, nil
			})
			got := retryCall(s, "/v1/embeddings", `{"model":"public","input":"synthetic"`+tc.extra+`}`)
			if got.Code != 503 || calls.Load() != int32(tc.calls) {
				t.Fatalf("unsupported request repeated: status=%d attempts=%d want=%d", got.Code, calls.Load(), tc.calls)
			}
			if got.Body.String() != "synthetic response bytes" {
				t.Fatal("passthrough response changed")
			}
		})
	}
}
