package gateway

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testwait"
)

func streamCopyPanic(s *Server, w http.ResponseWriter, r *http.Request, source io.Reader) (value any) {
	defer func() { value = recover() }()
	s.copyInferenceStream(w, r, source, "chat")
	return nil
}

// The observer's Status and Termination are distinct: a provider read error
// must warn, a caller cancellation must not, and an administrative cut must
// be identifiable without a synthetic provider error or invented counters.
func TestStreamFailureClassificationProviderClientAndStop(t *testing.T) {
	for _, cause := range []string{"provider", "client", "gateway"} {
		t.Run(cause, func(t *testing.T) {
			s := fixture(t)
			editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["stream_usage"] = true })
			log, logs := gatewaytest.CaptureLogger()
			s.log = log
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			if cause == "client" {
				cancel(context.Canceled)
			} else if cause == "gateway" {
				cancel(errGatewayStopped)
			}
			u := &usageState{}
			r := httptest.NewRequest("POST", "/v1/chat/completions", nil).WithContext(context.WithValue(ctx, usageContextKey{}, u))
			w := httptest.NewRecorder()
			w.WriteHeader(http.StatusOK)
			panicky := streamCopyPanic(s, w, r, &failingReader{data: []byte("data: {}\n\n"), err: io.ErrUnexpectedEOF})
			if (panicky == http.ErrAbortHandler) != (cause == "gateway") || panicky != nil && panicky != http.ErrAbortHandler {
				t.Fatalf("unexpected abort for %s: %v", cause, panicky)
			}
			got := logs.One(t, "stream_usage")
			wantLevel, wantStatus := slog.LevelInfo, "cancelled"
			if cause == "provider" {
				wantLevel, wantStatus = slog.LevelWarn, "read_error"
			}
			if got.Level != wantLevel || got.Attrs["measurement"] != wantStatus {
				t.Fatalf("stream failure classification: %+v", got)
			}
			if strings.Contains(w.Body.String(), "stream_interrupted") != (cause == "provider") {
				t.Fatalf("provider error event for %s: %q", cause, w.Body.String())
			}
			if u.inputTokens != nil || u.outputTokens != nil {
				t.Fatal("failed stream invented final usage")
			}
		})
	}
}

type stopAtEOFReader struct {
	io.Reader
	stop context.CancelCauseFunc
}

func (r stopAtEOFReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err == io.EOF {
		r.stop(errGatewayStopped)
	}
	return n, err
}

type stoppedWriteFailure struct {
	*httptest.ResponseRecorder
	stop context.CancelCauseFunc
}

func (w stoppedWriteFailure) Write([]byte) (int, error) {
	w.stop(errGatewayStopped)
	return 0, io.ErrClosedPipe
}

func TestLateStopPreservesTerminalAndDurableCompletionWithoutClaimingDelivery(t *testing.T) {
	for _, observed := range []bool{false, true} {
		for _, writeFailed := range []bool{false, true} {
			s := fixture(t)
			editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["stream_usage"] = observed })
			log, logs := gatewaytest.CaptureLogger()
			s.log = log
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			d := &durableReceipt{requestContext: ctx}
			d.attemptStarted()
			d.markEnded(true) // Existing provider proof, not a new inference.
			u := &usageState{durable: d}
			r := httptest.NewRequest("POST", "/v1/chat/completions", nil).WithContext(context.WithValue(ctx, usageContextKey{}, u))
			recorder := httptest.NewRecorder()
			var writer http.ResponseWriter = recorder
			if writeFailed {
				writer = stoppedWriteFailure{recorder, cancel}
			}
			if got := streamCopyPanic(s, writer, r, stopAtEOFReader{strings.NewReader("data: [DONE]\n\n"), cancel}); got != nil {
				t.Fatalf("late stop revoked completed provider proof: %v", got)
			}
			if !d.complete() || d.indeterminate() {
				t.Fatal("late stop revoked existing receipt proof")
			}
			if writeFailed {
				if observed {
					if got := logs.One(t, "stream_usage"); got.Attrs["measurement"] != "client_write_error" {
						t.Fatalf("failed delivery looked successful: %+v", got)
					}
				} else if got := logs.One(t, "stream_copy_failed"); got.Attrs["bytes_sent"] != "0" {
					t.Fatalf("failed delivery looked successful: %+v", got)
				}
			}
		}
	}
	// A terminal event that reached the client is enough to avoid inventing a
	// transport failure on a later stop, even without counters/a durable flag.
	s := fixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["stream_usage"] = true })
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	if got := streamCopyPanic(s, w, r, stopAtEOFReader{strings.NewReader("data: [DONE]\n\n"), cancel}); got != nil || w.Body.String() != "data: [DONE]\n\n" {
		t.Fatalf("delivered terminal was undone: %v %q", got, w.Body.String())
	}
}

// The first event is received before the stop. HTTP/1 then has to end with
// an unexpected EOF, not a clean successful chunk terminator, a forged DONE
// or an error event blaming the provider. Exercise both observation states.
func TestStoppedSSEAbortsTransportWithoutProviderBlame(t *testing.T) {
	for _, observed := range []bool{false, true} {
		t.Run(map[bool]string{false: "raw", true: "observed"}[observed], func(t *testing.T) {
			unblock := make(chan struct{})
			providerEnded := make(chan struct{})
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
				_ = http.NewResponseController(w).Flush()
				holdLimit := testwait.NewDeadline(t, r, "unblock")
				defer holdLimit.Stop()
				select {
				case <-r.Context().Done():
					close(providerEnded)
				case <-unblock:
				case <-holdLimit.C:
				}
			}))
			s := fixture(t, upstream.URL)
			editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["stream_usage"] = observed })
			log, logs := gatewaytest.CaptureLogger()
			s.log = log
			gw := httptest.NewServer(s.Handler())
			client := &http.Client{Transport: &http.Transport{}}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer func() { cancel(); close(unblock); client.CloseIdleConnections(); gw.Close(); upstream.Close() }()
			r, err := http.NewRequestWithContext(ctx, "POST", gw.URL+"/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}],"stream":true}`))
			if err != nil {
				t.Fatal(err)
			}
			r.Header.Set("Authorization", "Bearer "+testToken)
			resp, err := client.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("initial status=%d", resp.StatusCode)
			}
			body := bufio.NewReader(resp.Body)
			first, err := body.ReadString('\n')
			if err != nil || !strings.Contains(first, "partial") {
				t.Fatalf("first event=%q, %v", first, err)
			}
			if blank, err := body.ReadString('\n'); err != nil || blank != "\n" {
				t.Fatalf("first event was not complete: %q %v", blank, err)
			}
			s.applyPanic(store.PanicState{Engaged: true})
			tail, err := io.ReadAll(body)
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("stopped SSE completed cleanly or with another error: %q %v", tail, err)
			}
			if strings.Contains(string(tail), "[DONE]") || strings.Contains(string(tail), "stream_interrupted") || strings.Contains(string(tail), "provider stream") {
				t.Fatalf("stop forged a terminal/provider failure: %q", tail)
			}
			select {
			case <-providerEnded:
			case <-ctx.Done():
				t.Fatal("provider kept running after stop")
			}
			if observed {
				got := logs.One(t, "stream_usage")
				if got.Level != slog.LevelInfo || got.Attrs["measurement"] != "cancelled" || got.Attrs["termination"] != "gateway_panic" {
					t.Fatalf("stop metering was misclassified: %+v", got)
				}
			} else {
				got := logs.One(t, "stream_copy_failed")
				if got.Level != slog.LevelInfo || got.Attrs["side"] != "gateway" || got.Attrs["error"] != errGatewayStopped.Error() {
					t.Fatalf("stop blamed provider/client: %+v", got)
				}
			}
			if got := logs.Find("client_closed_request"); len(got) != 0 {
				t.Fatalf("stop blamed client: %+v", got)
			}
		})
	}
}
