package gateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

const timeoutHeader = "X-Gateway-Timeout-Ms"

type streamClocksKey struct{}

func streamClocksFrom(ctx context.Context) (config.StreamClocks, bool) {
	c, ok := ctx.Value(streamClocksKey{}).(config.StreamClocks)
	return c, ok
}

// A typed cause belongs to the clock that actually won cancellation. It is
// never mistaken for a client disconnect or inferred from a transport error.
type streamTimeout struct {
	kind  string
	after time.Duration
}

func (e *streamTimeout) Error() string {
	return "gateway " + e.kind + " timeout after " + e.after.String()
}
func (e *streamTimeout) Timeout() bool   { return true }
func (e *streamTimeout) Temporary() bool { return false }
func clockCause(ctx context.Context) *streamTimeout {
	var e *streamTimeout
	if ctx != nil && errors.As(context.Cause(ctx), &e) {
		return e
	}
	return nil
}

func (s *Server) clientTimeout(r *http.Request) (time.Duration, bool) {
	if !s.current(r).Features["request_timeout_header"] {
		return 0, true
	}
	values := r.Header.Values(timeoutHeader)
	if len(values) == 0 {
		return 0, true
	}
	if len(values) != 1 || values[0] == "" || len(values[0]) > 8 {
		return 0, false
	}
	raw := values[0]
	for _, b := range []byte(raw) {
		if b < '0' || b > '9' {
			return 0, false
		}
	}
	ms, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || ms < 1 || ms > 86400000 {
		return 0, false
	}
	return time.Duration(ms) * time.Millisecond, true
}

type operationClockKey struct{}

// attemptTimeoutKey carries models[].attempt_timeout to the provider
// call. It names the alias's own providers, so a helper call made for the
// same request (a guardrail judge, a cache embedding) keeps its own bounds.
type attemptTimeoutKey struct{}

type attemptTimeout struct {
	after     time.Duration
	providers map[string]bool
}

func withAttemptTimeout(ctx context.Context, c *config.Config, m *config.Model) context.Context {
	d := c.AttemptTimeout(m)
	if d <= 0 {
		// Always written: a call made inside another alias's request (a
		// semantic fallback, a judge) must not inherit that alias's bound.
		if _, inherited := ctx.Value(attemptTimeoutKey{}).(attemptTimeout); !inherited {
			return ctx
		}
		return context.WithValue(ctx, attemptTimeoutKey{}, attemptTimeout{})
	}
	providers := make(map[string]bool, len(m.Targets))
	for _, t := range m.Targets {
		providers[t.Provider] = true
	}
	return context.WithValue(ctx, attemptTimeoutKey{}, attemptTimeout{after: d, providers: providers})
}

// startAttemptClock arms the attempt timeout for one provider call and
// returns what stops it. The clock covers the wait for the provider's
// response headers: a buffered answer is produced before them, and a
// stream that has started is never cut by this clock (the stream clocks own
// it from there). When it fires the attempt ends with a typed cause, which
// is not retried on the same target and lets the next target run.
func startAttemptClock(ctx context.Context, providerID string, cancel context.CancelCauseFunc) func() *streamTimeout {
	limit, ok := ctx.Value(attemptTimeoutKey{}).(attemptTimeout)
	if !ok || !limit.providers[providerID] {
		return func() *streamTimeout { return nil }
	}
	clock := &readClock{}
	clock.start(limit.after, "attempt", cancel)
	return clock.finish
}

func operationTimeout(parent context.Context, d time.Duration, kind string) (context.Context, context.CancelFunc) {
	cause := &streamTimeout{kind: kind, after: d}
	effective := cause
	if deadline, ok := parent.Deadline(); ok && !deadline.After(time.Now().Add(d)) {
		if inherited, ok := parent.Value(operationClockKey{}).(*streamTimeout); ok {
			effective = inherited
		} else {
			effective = &streamTimeout{kind: "request", after: max(time.Until(deadline), 0)}
		}
	}
	return context.WithTimeoutCause(context.WithValue(parent, operationClockKey{}, effective), d, cause)
}

// One operation owns its total/max clock across destination queues and all
// permitted attempts. Each provider attempt owns its first-byte/idle clock.
func (s *Server) attemptContext(w http.ResponseWriter, r *http.Request, m *config.Model, stream bool) (*http.Request, context.Context, context.CancelFunc, bool) {
	limit, ok := s.clientTimeout(r)
	if !ok {
		problem(w, 400, "invalid_request", timeoutHeader+" must be a whole number of milliseconds from 1 to 86400000")
		return r, nil, nil, false
	}
	c := s.current(r)
	base := r.Context()
	release := func() {}
	if stream && c.Features["stream_usage"] && clientLingerFrom(base) == nil && !isInternalCall(r) && s.streamSettleDecision(r, c, m) {
		// A measured stream may be read to its end after its client left:
		// its operation hangs off a context the client's own
		// disconnect does not cancel while the stream is being copied. The
		// clocks below still bound it. A fallback that re-enters with the
		// same request keeps the context it already has; the gateway's own
		// nested calls never see it (internalCall).
		linger := newClientLinger(base, s.panicContext())
		base, release = linger, linger.release
	}
	ctx := withAttemptTimeout(base, c, m)
	if !stream || !c.Features["stream_timeouts"] {
		ctx = context.WithValue(ctx, streamClocksKey{}, nil)
		total := c.RequestTimeout(m)
		if limit > 0 {
			total = min(total, limit)
		}
		ctx, cancel := operationTimeout(ctx, total, "request")
		return r.WithContext(ctx), ctx, func() { cancel(); release() }, true
	}
	clocks := c.StreamClocks(m)
	if limit > 0 {
		clocks.FirstByte = min(clocks.FirstByte, limit)
		clocks.MaxDuration = min(clocks.MaxDuration, limit)
		clocks.WriteStall = min(clocks.WriteStall, limit)
		if clocks.Idle == 0 || clocks.Idle > limit {
			clocks.Idle = limit
		}
	}
	ctx = context.WithValue(ctx, streamClocksKey{}, clocks)
	ctx, cancel := operationTimeout(ctx, clocks.MaxDuration, "max_duration")
	return r.WithContext(ctx), ctx, func() { cancel(); release() }, true
}

// readClock serializes completion against its callback. A stopped callback
// cannot cancel a later read; no timer is reset while an old callback runs.
type readClock struct {
	mu     sync.Mutex
	active bool
	timer  *time.Timer
	fired  *streamTimeout
}

func (c *readClock) start(d time.Duration, kind string, cancel context.CancelCauseFunc) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.active = true
	if d > 0 {
		c.timer = time.AfterFunc(d, func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.active {
				c.active = false
				c.fired = &streamTimeout{kind: kind, after: d}
				cancel(c.fired)
			}
		})
	}
}
func (c *readClock) finish() *streamTimeout {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.active = false
	if c.timer != nil {
		c.timer.Stop()
	}
	return c.fired
}

type clockedBody struct {
	ctx       context.Context
	body      io.ReadCloser
	cancel    context.CancelCauseFunc
	idle      time.Duration
	closeOnce sync.Once
	closeErr  error
}

func (b *clockedBody) read(p []byte, d time.Duration, kind string) (int, error) {
	var clock readClock
	clock.start(d, kind, b.cancel)
	n, err := b.body.Read(p)
	fired := clock.finish()
	// If expiry won, bytes returned concurrently are not proof of success.
	if fired != nil || err != nil {
		if cause := context.Cause(b.ctx); cause != nil {
			return n, cause
		}
		if fired != nil {
			return n, fired
		}
	}

	return n, err
}
func (b *clockedBody) Read(p []byte) (int, error) { return b.read(p, b.idle, "idle") }
func (b *clockedBody) Close() error {
	b.closeOnce.Do(func() { b.cancel(context.Canceled); b.closeErr = b.body.Close() })
	return b.closeErr
}

func watchStreamBody(ctx context.Context, resp *http.Response, clocks config.StreamClocks, cancel context.CancelCauseFunc) error {
	b := &clockedBody{ctx: ctx, body: resp.Body, cancel: cancel, idle: clocks.Idle}
	prefix := make([]byte, 4<<10)
	var first readClock
	first.start(clocks.FirstByte, "first_byte", cancel)
	n, err := 0, error(nil)
	for n == 0 && err == nil {
		n, err = resp.Body.Read(prefix)
	}
	if fired := first.finish(); fired != nil {
		err = fired
	}
	if ctx.Err() != nil {
		err = context.Cause(ctx)
	}

	var timeout *streamTimeout
	if errors.As(err, &timeout) || ctx.Err() != nil {
		b.Close()
		if timeout != nil {
			return timeout
		}
		return context.Cause(ctx)
	}
	var rest io.Reader = b
	if err == io.EOF {
		rest = bytes.NewReader(nil)
	} else if err != nil {
		rest = errorReader{err}
	}
	resp.Body = &prefixedBody{Reader: io.MultiReader(bytes.NewReader(prefix[:n]), rest), closer: b}
	return nil
}

type prefixedBody struct {
	io.Reader
	closer io.Closer
}

func (p *prefixedBody) Close() error { return p.closer.Close() }

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelCauseFunc
}

func (c cancelOnClose) Close() error { c.cancel(context.Canceled); return c.ReadCloser.Close() }

// A deadline covers Write and Flush together and is cleared on every exit.
// Unsupported controllers remain usable for in-process response writers.
type writeStall struct {
	rc  *http.ResponseController
	d   time.Duration
	ctx context.Context
}

func newWriteStall(w http.ResponseWriter, ctx context.Context) writeStall {
	clocks, _ := streamClocksFrom(ctx)
	return writeStall{rc: http.NewResponseController(w), d: clocks.WriteStall, ctx: ctx}
}
func (s writeStall) write(w http.ResponseWriter, p []byte) (n int, err error) {
	if s.ctx == nil {
		s.ctx = context.Background()
	}
	if s.ctx.Err() != nil {
		return 0, context.Cause(s.ctx)
	}
	armed := false
	var timer readClock
	var writeCtx context.Context
	var cancel context.CancelCauseFunc
	var cancelMu sync.Mutex
	cancelActive := false
	var cancelDeadlineErr error
	var stopWriteCancel func() bool
	var armedDeadline time.Time
	var armedClock *streamTimeout
	cancellationAdvancedDeadline := false
	if s.d > 0 {
		deadline := time.Now().Add(s.d)
		selected := &streamTimeout{kind: "client_stall", after: s.d}
		if operationEnd, ok := s.ctx.Deadline(); ok && !operationEnd.After(deadline) {
			deadline = operationEnd
			if operation, ok := s.ctx.Value(operationClockKey{}).(*streamTimeout); ok {
				selected = operation
			} else {
				selected = &streamTimeout{kind: "request", after: max(time.Until(deadline), 0)}
			}
		}
		if !deadline.After(time.Now()) {
			if cause := context.Cause(s.ctx); cause != nil {
				return 0, cause
			}
			return 0, selected
		}
		e := s.rc.SetWriteDeadline(deadline)
		if e == nil {
			armed = true
			armedDeadline, armedClock = deadline, selected
			writeCtx, cancel = context.WithCancelCause(s.ctx)
			timer.start(time.Until(deadline), selected.kind, cancel)
			cancelActive = true
			stopWriteCancel = context.AfterFunc(s.ctx, func() {
				cancelMu.Lock()
				defer cancelMu.Unlock()
				if cancelActive {
					now := time.Now()
					cancelDeadlineErr = s.rc.SetWriteDeadline(now)
					cancellationAdvancedDeadline = cancelDeadlineErr == nil && now.Before(deadline)
				}
			})
		} else if !errors.Is(e, http.ErrNotSupported) {
			return 0, fmt.Errorf("arm client write deadline: %w", e)
		}
	}
	defer func() {
		if armed {
			cancelMu.Lock()
			cancelActive = false
			stopWriteCancel()
			cancelMu.Unlock()
			fired := timer.finish()
			err = writeDeadlineOutcome(err, context.Cause(writeCtx), fired, armedClock, !time.Now().Before(armedDeadline), cancellationAdvancedDeadline)

			cancel(context.Canceled)
			if cancelDeadlineErr != nil && !errors.Is(cancelDeadlineErr, http.ErrNotSupported) && err == nil {
				err = fmt.Errorf("cancel client write deadline: %w", cancelDeadlineErr)
			}
			if e := s.rc.SetWriteDeadline(time.Time{}); e != nil && !errors.Is(e, http.ErrNotSupported) && err == nil {
				err = fmt.Errorf("clear client write deadline: %w", e)
			}
		}
	}()
	n, err = w.Write(p) // #nosec G705 -- a byte relay of a provider or stored response; the caller sets or forwards its Content-Type and the gateway renders none of it
	if err != nil {
		return n, err
	}
	if n != len(p) {
		return n, io.ErrShortWrite
	}
	if e := s.rc.Flush(); e != nil && !errors.Is(e, http.ErrNotSupported) {
		return n, e
	}
	return n, nil
}

// net/http cancels its connection context synchronously when a socket write
// fails, before returning the original error. That resulting cancellation is
// not evidence of a client leaving before our own socket deadline. An earlier
// cancellation that actually advanced this write's deadline remains decisive.
func writeDeadlineOutcome(raw, cause error, fired, selected *streamTimeout, expired, cancellationAdvanced bool) error {
	if errors.Is(cause, errGatewayStopped) || errors.Is(cause, context.DeadlineExceeded) {
		return cause
	}
	if cancellationAdvanced && cause != nil {
		return cause
	}
	if winningClock(cause) != nil {
		return cause
	}
	var timeout net.Error
	if selected != nil && expired && errors.As(raw, &timeout) && timeout.Timeout() {
		return selected
	}
	if cause != nil {
		return cause
	}
	if fired != nil {
		return fired
	}
	return raw
}

func winningClock(err error) *streamTimeout {
	var clock *streamTimeout
	if errors.As(err, &clock) {
		return clock
	}
	return nil
}
func timeoutKindOf(ctx context.Context, err error) string {
	if err == nil {
		return ""
	}
	if clock := winningClock(err); clock != nil {
		return clock.kind
	}
	if stoppedByPanic(ctx) || clientCanceled(ctx) {
		return ""
	}
	if clock := clockCause(ctx); clock != nil {
		return clock.kind
	}
	if errors.Is(err, context.DeadlineExceeded) || ctx != nil && (errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(context.Cause(ctx), context.DeadlineExceeded)) {
		return "request"
	}
	return ""
}

func noteTimeout(ctx context.Context, err error) {
	// Called only for the failure the client is answered with, so an
	// attempt timeout is recorded on the request when it was the
	// last word, and never when a later target answered (migration 315).
	if kind := timeoutKindOf(ctx, err); kind != "" {
		if u, _ := ctx.Value(usageContextKey{}).(*usageState); u != nil {
			u.timeoutKind = kind
		}
	}
}
