package gateway

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/store"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDurableReviewGeminiUnspecifiedDoesNotProveTerminal(t *testing.T) {
	for _, body := range []string{
		`{"candidates":[{"index":0,"finishReason":"FINISH_REASON_UNSPECIFIED"}]}`,
		`{"promptFeedback":{"blockReason":"BLOCK_REASON_UNSPECIFIED"}}`,
	} {
		d := &durableStreamTerminal{profile: "generate_content"}
		d.write([]byte("data: " + body + "\n\n"))
		if d.complete() {
			t.Fatalf("unspecified Gemini reason was treated as terminal: %s", body)
		}
	}
}

type durableReviewFailureWriter struct{ *httptest.ResponseRecorder }

func (w durableReviewFailureWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

type durableReviewCanceledBody struct {
	io.Reader
	cancel context.CancelFunc
}

// Read cancels the request and fails the way a real transport does once its
// request is cancelled: the provider's answer never reaches its end. (A body
// already read to its end stays complete after a cancellation.)
func (b *durableReviewCanceledBody) Read(p []byte) (int, error) {
	b.cancel()
	return 0, context.Canceled
}
func (*durableReviewCanceledBody) Close() error { return nil }
func TestDurableReviewDeliveryFailureAndCancellationStayIndeterminatePostgres(t *testing.T) {
	for _, mode := range []string{"write_failure", "cancel_during_copy"} {
		t.Run(mode, func(t *testing.T) {
			db, _ := isolatedPostgresStore(t)
			s := fixture(t, "https://synthetic.example/v1")
			s.SetStore(db, 0)
			c := s.config.Load()
			c.Features["usage_analytics"] = true
			c.Features["durable_usage"] = true
			c.Features["usage_valuation"] = true
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				var body io.ReadCloser = io.NopCloser(strings.NewReader(`{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}`))
				if mode == "write_failure" {
					// The client write must fail before the provider's answer
					// ends: a body larger than the held response limit is
					// written while it is still being read. (A failure after the
					// end leaves the receipt complete.)
					body = io.NopCloser(strings.NewReader(`{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}` + strings.Repeat(" ", 4*heldBodyLimit)))
				}
				if mode == "cancel_during_copy" {
					body = &durableReviewCanceledBody{Reader: body, cancel: cancel}
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: body, ContentLength: -1}, nil
			})
			r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"synthetic-only"}]}`)).WithContext(ctx)
			r.Header.Set("Authorization", "Bearer "+testToken)
			rec := httptest.NewRecorder()
			var w http.ResponseWriter = rec
			if mode == "write_failure" {
				w = durableReviewFailureWriter{rec}
			}
			s.Handler().ServeHTTP(w, r)
			report, err := db.DurableUsage(context.Background(), store.DurableUsageFilter{Filter: store.Filter{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}, Limit: 50})
			if err != nil || report.Coverage.Indeterminate != 1 || report.Coverage.Completed != 0 || len(report.Items) != 1 || report.Items[0].FinalizedAt == nil {
				t.Fatalf("delivery uncertainty lost: %+v %v", report, err)
			}
			values, err := db.UsageValuations(context.Background(), store.Filter{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}, 0, 50)
			if err != nil || values.Coverage.Unknown != 1 || values.KnownAmountUSD != nil || len(values.Items) != 1 || values.Items[0].Reason != "durable_outcome_indeterminate" {
				t.Fatalf("uncertain delivery received a financial estimate: %+v %v", values, err)
			}
			if mode == "cancel_during_copy" && !errors.Is(ctx.Err(), context.Canceled) {
				t.Fatal("cancellation inverse control did not run")
			}
		})
	}
}
