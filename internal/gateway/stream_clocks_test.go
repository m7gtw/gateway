package gateway

import (
	"context"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/telemetry"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

type clockReadCloser struct{ read func([]byte) (int, error) }

func (b clockReadCloser) Read(p []byte) (int, error) { return b.read(p) }
func (clockReadCloser) Close() error                 { return nil }

func TestStreamFirstByteClockOwnsExpiryAndCancellationOrder(t *testing.T) {
	for _, cause := range []error{nil, errGatewayStopped, context.Canceled} {
		synctest.Test(t, func(t *testing.T) {
			parent, stop := context.WithCancelCause(context.Background())
			defer stop(context.Canceled)
			ctx, cancel := context.WithCancelCause(parent)
			defer cancel(context.Canceled)
			if cause != nil {
				time.AfterFunc(50*time.Millisecond, func() { stop(cause) })
			}
			resp := &http.Response{Body: clockReadCloser{func(p []byte) (int, error) { <-ctx.Done(); copy(p, "late"); return 4, nil }}}
			err := watchStreamBody(ctx, resp, config.StreamClocks{FirstByte: 100 * time.Millisecond}, cancel)
			if err == nil {
				t.Fatal("expired first byte accepted as success")
			}
			if cause == nil {
				// A later unrelated parent stop must not relabel the winning clock.
				stop(errGatewayStopped)
				if timeoutKindOf(parent, err) != "first_byte" || upstreamErrorStatus(parent, err) != 504 {
					t.Fatal("clock winner overwritten")
				}
			} else {
				want := 499
				if cause == errGatewayStopped {
					want = 503
				}
				if timeoutKindOf(ctx, err) != "" || upstreamErrorStatus(ctx, err) != want {
					t.Fatalf("parent cancellation relabeled: %v", err)
				}
			}
		})
	}
}

func TestStreamReadClockDisarmAndIdlePause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(context.Canceled)
		var clock readClock
		clock.start(time.Second, "first_byte", cancel)
		clock.finish()
		time.Sleep(2 * time.Second)
		if ctx.Err() != nil {
			t.Fatal("disarmed callback cancelled a later operation")
		}
		count := 0
		body := &clockedBody{ctx: ctx, cancel: cancel, idle: 100 * time.Millisecond, body: clockReadCloser{func(p []byte) (int, error) {
			count++
			if count == 1 {
				copy(p, "x")
				return 1, nil
			}
			<-ctx.Done()
			return 0, ctx.Err()
		}}}
		if _, err := body.Read(make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second) // time between reads is client backpressure, not idle
		if ctx.Err() != nil {
			t.Fatal("idle counted client write time")
		}
		if _, err := body.Read(make([]byte, 1)); timeoutKindOf(ctx, err) != "idle" {
			t.Fatalf("idle cause=%v", err)
		}
		body.Close()
	})
}

func TestStreamOwnMaxVersusInheritedRequestDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := fixture(t)
		s.base.Features["stream_timeouts"] = true
		s.base.Network.StreamMaxDuration = "1s"
		for _, inherit := range []bool{false, true} {
			parent := context.Background()
			cancelParent := func() {}
			if inherit {
				parent, cancelParent = context.WithTimeout(parent, 100*time.Millisecond)
			}
			r := httptest.NewRequest("POST", "/", nil).WithContext(parent)
			_, ctx, cancel, ok := s.attemptContext(httptest.NewRecorder(), r, nil, true)
			if !ok {
				t.Fatal("invalid clocks")
			}
			<-ctx.Done()
			want := "max_duration"
			if inherit {
				want = "request"
			}
			if timeoutKindOf(ctx, context.Cause(ctx)) != want {
				t.Fatalf("inherited=%v cause=%v", inherit, context.Cause(ctx))
			}
			cancel()
			cancelParent()
		}
	})
}

func TestStreamTimeoutHeaderFlagsAndLowerOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := fixture(t)
		s.base.Network.RequestTimeout = "1s"
		for _, raw := range []string{"", "0", "-1", "+1", " 1", "1.5", "1,2", "86400001", "999999999999999999999"} {
			r := httptest.NewRequest("POST", "/", nil)
			r.Header[timeoutHeader] = []string{raw}
			if _, ok := s.clientTimeout(r); !ok {
				t.Fatal("disabled header was parsed")
			}
			s.base.Features["request_timeout_header"] = true
			if _, ok := s.clientTimeout(r); ok {
				t.Fatalf("invalid header %q accepted", raw)
			}
			s.base.Features["request_timeout_header"] = false
		}
		s.base.Features["request_timeout_header"] = true
		r := httptest.NewRequest("POST", "/", nil)
		r.Header[timeoutHeader] = []string{"1", "2"}
		if _, ok := s.clientTimeout(r); ok {
			t.Fatal("multiple timeout values accepted")
		}
		r.Header[timeoutHeader] = []string{"2000"}
		_, ctx, cancel, ok := s.attemptContext(httptest.NewRecorder(), r, nil, true)
		if !ok {
			t.Fatal("valid header")
		}
		deadline, _ := ctx.Deadline()
		if deadline.Sub(time.Now()) != time.Second {
			t.Fatal("header raised legacy total")
		}
		if _, ok := streamClocksFrom(ctx); ok {
			t.Fatal("off enabled stream clocks")
		}
		cancel()
		s.base.Features["stream_timeouts"] = true
		s.base.Network.StreamIdleTimeout = "0s"
		_, ctx, cancel, ok = s.attemptContext(httptest.NewRecorder(), r, nil, true)
		if !ok {
			t.Fatal("valid stream header")
		}
		defer cancel()
		clocks, _ := streamClocksFrom(ctx)
		if clocks.FirstByte != 2*time.Second || clocks.Idle != 2*time.Second || clocks.MaxDuration != 2*time.Second || clocks.WriteStall != 2*time.Second {
			t.Fatalf("header did not cap clocks %+v", clocks)
		}
		_, child, finish, ok := s.attemptContext(httptest.NewRecorder(), r.WithContext(ctx), nil, false)
		if !ok {
			t.Fatal("child rejected")
		}
		defer finish()
		if _, inherited := streamClocksFrom(child); inherited {
			t.Fatal("buffered child inherited stream clocks")
		}
		childDeadline, _ := child.Deadline()
		if childDeadline.After(deadline.Add(time.Second)) {
			t.Fatal("child extended parent deadline")
		}
	})
}

type deadlineTestWriter struct {
	*httptest.ResponseRecorder
	writeErr, flushErr, armErr, clearErr error
	arms, clears                         int
	deadline                             time.Time
}

func (w *deadlineTestWriter) SetWriteDeadline(d time.Time) error {
	w.deadline = d
	if d.IsZero() {
		w.clears++
		return w.clearErr
	}
	w.arms++
	return w.armErr
}
func (w *deadlineTestWriter) expire(err error) {
	if errors.Is(err, os.ErrDeadlineExceeded) && w.deadline.After(time.Now()) {
		time.Sleep(time.Until(w.deadline))
	}
}
func (w *deadlineTestWriter) Write(p []byte) (int, error) {
	if w.writeErr != nil {
		w.expire(w.writeErr)
		return 0, w.writeErr
	}
	return w.ResponseRecorder.Write(p)
}
func (w *deadlineTestWriter) FlushError() error { w.expire(w.flushErr); return w.flushErr }

func TestStreamWriteAndFlushDeadlineCleanup(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		write, flush, arm, clear error
		kind                     string
		arms, clears             int
	}{
		{"ok", nil, nil, nil, nil, "", 1, 1},
		{"write", os.ErrDeadlineExceeded, nil, nil, nil, "client_stall", 1, 1},
		{"flush", nil, os.ErrDeadlineExceeded, nil, nil, "client_stall", 1, 1},
		{"arm", nil, nil, errors.New("synthetic arm failure"), nil, "", 1, 0},
		{"clear", nil, nil, nil, errors.New("synthetic clear failure"), "", 1, 1},
		{"unsupported", nil, nil, http.ErrNotSupported, nil, "", 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := &deadlineTestWriter{ResponseRecorder: httptest.NewRecorder(), writeErr: tc.write, flushErr: tc.flush, armErr: tc.arm, clearErr: tc.clear}
				ctx := context.WithValue(context.Background(), streamClocksKey{}, config.StreamClocks{WriteStall: time.Second})
				_, err := newWriteStall(w, ctx).write(w, []byte("x"))
				if timeoutKindOf(ctx, err) != tc.kind || w.arms != tc.arms || w.clears != tc.clears {
					t.Fatalf("kind=%s arms=%d clears=%d err=%v", timeoutKindOf(ctx, err), w.arms, w.clears, err)
				}
				if tc.name == "arm" && w.Body.Len() != 0 {
					t.Fatal("wrote with failed deadline setup")
				}
				if tc.name == "clear" && err == nil {
					t.Fatal("deadline cleanup failure swallowed")
				}
			})
		})
	}
	if timeoutKindOf(context.Background(), os.ErrDeadlineExceeded) != "" {
		t.Fatal("upstream OS timeout mislabeled as client stall")
	}
	synctest.Test(t, func(t *testing.T) {
		w := &deadlineTestWriter{ResponseRecorder: httptest.NewRecorder(), flushErr: os.ErrDeadlineExceeded}
		got := copyStreamClocked(w, strings.NewReader("x"), context.WithValue(context.Background(), streamClocksKey{}, config.StreamClocks{WriteStall: time.Second}))
		if timeoutKindOf(context.Background(), got.writeErr) != "client_stall" {
			t.Fatal("no-observer relay swallowed flush failure")
		}
	})
}

type cancellationDeadlineWriter struct {
	*httptest.ResponseRecorder
	mu           sync.Mutex
	deadline     time.Time
	arms, clears int
	started      chan struct{}
	release      chan struct{}
	once         sync.Once
}

func (w *cancellationDeadlineWriter) SetWriteDeadline(d time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.deadline = d
	if d.IsZero() {
		w.clears++
	} else {
		w.arms++
		if !d.After(time.Now()) {
			w.once.Do(func() { close(w.release) })
		}
	}
	return nil
}
func (w *cancellationDeadlineWriter) Write([]byte) (int, error) {
	w.mu.Lock()
	deadline := w.deadline
	w.mu.Unlock()
	timer := time.AfterFunc(time.Until(deadline), func() { w.once.Do(func() { close(w.release) }) })
	defer timer.Stop()
	close(w.started)
	<-w.release
	return 0, os.ErrDeadlineExceeded
}
func (w *cancellationDeadlineWriter) FlushError() error { return nil }

func TestStreamBlockedWriteUsesEarliestDeadlineAndCancellation(t *testing.T) {
	for _, kind := range []string{"client_stall", "max_duration", "request", "client", "stop"} {
		synctest.Test(t, func(t *testing.T) {
			parent, cancelParent := context.WithCancelCause(context.Background())
			defer cancelParent(context.Canceled)
			ctx := parent
			finish := func() {}
			if kind == "max_duration" {
				ctx, finish = operationTimeout(ctx, time.Second, "max_duration")
			} else if kind == "request" {
				ctx, finish = context.WithTimeout(ctx, time.Second)
			}
			defer finish()
			ctx = context.WithValue(ctx, streamClocksKey{}, config.StreamClocks{WriteStall: 10 * time.Second})
			w := &cancellationDeadlineWriter{ResponseRecorder: httptest.NewRecorder(), started: make(chan struct{}), release: make(chan struct{})}
			result := make(chan error, 1)
			go func() { _, err := newWriteStall(w, ctx).write(w, []byte("x")); result <- err }()
			<-w.started
			w.mu.Lock()
			deadline := w.deadline
			w.mu.Unlock()
			if kind == "max_duration" || kind == "request" {
				if deadline.Sub(time.Now()) != time.Second {
					t.Fatal("operation deadline did not cap client write")
				}
			}
			if kind == "client" {
				cancelParent(context.Canceled)
			} else if kind == "stop" {
				cancelParent(errGatewayStopped)
			}
			err := <-result
			want := kind
			if kind == "client" || kind == "stop" {
				want = ""
			}
			if timeoutKindOf(ctx, err) != want {
				t.Fatalf("%s classified %q (%v)", kind, timeoutKindOf(ctx, err), err)
			}
			w.mu.Lock()
			before := w.arms
			clears := w.clears
			zero := w.deadline.IsZero()
			w.mu.Unlock()
			if clears != 1 || !zero {
				t.Fatalf("%s left a deadline armed", kind)
			}
			cancelParent(errGatewayStopped)
			synctest.Wait()
			w.mu.Lock()
			defer w.mu.Unlock()
			if w.arms != before || !w.deadline.IsZero() {
				t.Fatal("stale cancellation changed the deadline after cleanup")
			}
		})
	}
}

func TestWriteDeadlineOutcomePreservesSocketFailureBeforeConnectionCancel(t *testing.T) {
	selected := &streamTimeout{kind: "client_stall", after: time.Second}
	for _, tc := range []struct {
		name              string
		raw, cause        error
		fired             *streamTimeout
		expired, advanced bool
		want              string
		wantCause         error
	}{
		{"own socket deadline then connection cancellation then late timer", os.ErrDeadlineExceeded, context.Canceled, nil, true, false, "client_stall", nil},
		{"flush deadline then connection cancellation", fmt.Errorf("flush: %w", os.ErrDeadlineExceeded), context.Canceled, nil, true, false, "client_stall", nil},
		{"client cancellation advanced deadline first", os.ErrDeadlineExceeded, context.Canceled, nil, true, true, "", context.Canceled},
		{"stop advanced deadline first", os.ErrDeadlineExceeded, errGatewayStopped, nil, true, true, "", errGatewayStopped},
		{"stop cause before delayed context callback", os.ErrDeadlineExceeded, errGatewayStopped, nil, true, false, "", errGatewayStopped},
		{"stop cause before delayed own timer", os.ErrDeadlineExceeded, errGatewayStopped, selected, true, false, "", errGatewayStopped},
		{"client cancellation before original expiry", os.ErrDeadlineExceeded, context.Canceled, nil, false, false, "", context.Canceled},
		{"inherited request deadline first", os.ErrDeadlineExceeded, &streamTimeout{kind: "request", after: time.Millisecond}, nil, true, false, "request", nil},
		{"own callback first", os.ErrDeadlineExceeded, selected, selected, true, false, "client_stall", nil},
		{"unconfirmed early socket error", os.ErrDeadlineExceeded, nil, nil, false, false, "", os.ErrDeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := writeDeadlineOutcome(tc.raw, tc.cause, tc.fired, selected, tc.expired, tc.advanced)
			if tc.wantCause != nil {
				if !errors.Is(got, tc.wantCause) {
					t.Fatalf("cause=%v", got)
				}
			} else if clock := winningClock(got); clock == nil || clock.kind != tc.want {
				t.Fatalf("kind=%v want=%s", got, tc.want)
			}
		})
	}
}

func TestStreamWriteTimeoutSharedUsageAndStructuredLog(t *testing.T) {
	for _, failure := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			s := fixture(t)
			s.base.Features["stream_usage"] = true
			var logs lockedBuffer
			s.log = telemetry.WithContextLogger(slog.New(slog.NewJSONHandler(&logs, nil)))
			usage := &usageState{}
			ctx := context.WithValue(context.Background(), usageContextKey{}, usage)
			ctx = context.WithValue(ctx, streamClocksKey{}, config.StreamClocks{WriteStall: time.Second})
			r := httptest.NewRequest("POST", "/v1/chat/completions", nil).WithContext(ctx)
			w := &deadlineTestWriter{ResponseRecorder: httptest.NewRecorder()}
			if failure {
				w.writeErr = os.ErrDeadlineExceeded
			}
			s.copyInferenceStream(w, r, strings.NewReader("data: [DONE]\n\n"), "chat")
			if failure {
				if usage.timeoutKind != "client_stall" || !strings.Contains(logs.text(), `"timeout_kind":"client_stall"`) {
					t.Fatal("usage and structured stream log disagree on write deadline")
				}
			} else if usage.timeoutKind != "" || strings.Contains(logs.text(), `"timeout_kind"`) {
				t.Fatal("normal stream log acquired an empty timeout field")
			}
		})
	}
}
