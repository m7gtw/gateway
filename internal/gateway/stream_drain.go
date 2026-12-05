package gateway

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Settling a stream whose client disconnected
// (features.stream_settle_on_disconnect).
//
// A client that leaves in the middle of a stream used to end the provider
// call with it: the request context is the client's, so its cancellation
// closed the provider connection before the usage arrived, and the
// reservation stayed unknown. With the flag on, a measured stream is read to
// its end after the client has gone: nothing more is written to the client,
// the observer still reads every provider byte, and the reservation settles
// at the measured amount. The provider generates and bills the whole answer
// either way it is asked to; what changes is that the gateway now knows the
// amount.
//
// The read after the disconnect is bounded three ways: the stream's own
// clocks keep running (idle and max duration, or the request timeout
// without stream_timeouts), the bytes read are capped from the size of the
// reservation, and the emergency stop still ends it at once.

const streamSettleOnDisconnectFlag = "stream_settle_on_disconnect"

// streamSettleDecision resolves the setting that applies to this stream:
// the key's own override, then the alias's, then the global flag
// (config.ResolveStreamSettle). The first decision of a request is kept:
// a fallback that re-enters the pipeline with another alias keeps the
// context, and so the setting, its first attempt chose. It is recorded on
// the request for the request log and the stream_usage log line.
func (s *Server) streamSettleDecision(r *http.Request, c *config.Config, m *config.Model) bool {
	if m != nil && m.Supports("passthrough") {
		// A passthrough stream is never measured (its optional usage never
		// proves a charge): there is nothing to settle and nothing to record.
		return false
	}
	u := usageFor(r)
	if u != nil && u.streamSettle != nil {
		return u.streamSettle.On
	}
	var key *config.Key
	if u != nil {
		key = u.caller
	}
	d := c.ResolveStreamSettle(key, m)
	if u != nil {
		u.streamSettle = &d
	}
	return d.On
}

// streamSettleAttr is the stream_usage log line's record of the setting
// that applied, absent when no decision was made.
func streamSettleAttr(r *http.Request) slog.Attr {
	u := usageFor(r)
	if u == nil || u.streamSettle == nil {
		return slog.Attr{}
	}
	return slog.Group("settle_on_disconnect", slog.String("value", u.streamSettle.Value()), slog.String("source", u.streamSettle.Source))
}

// streamSettleRecord is the request log's value: on:key, off:global...
func (u *usageState) streamSettleRecord() string {
	if u == nil || u.streamSettle == nil {
		return ""
	}
	return u.streamSettle.Value() + ":" + u.streamSettle.Source
}

// streamDrainMinBytes and streamDrainBytesPerToken bound the bytes read
// after the client left: a floor for the final events, plus a generous
// allowance per reserved token (a streamed token costs a few hundred bytes of
// SSE framing, and a Responses stream repeats the answer in its terminal
// event). streamUsageMaxObservedBytes caps it whatever the reservation.
const (
	streamDrainMinBytes      = 256 << 10
	streamDrainBytesPerToken = 1024
)

type clientLingerKey struct{}

// clientLinger is the context of a stream attempt that may outlive its
// client. It carries the request's values and deadline. Until a stream copy
// arms it, it is cancelled exactly as the request context is, with the same
// cause. While armed, the client's own disconnect is recorded instead of
// propagated; every other cancellation (a clock, the emergency stop) still
// propagates at once.
type clientLinger struct {
	context.Context
	parent context.Context
	cancel context.CancelCauseFunc
	stops  []func() bool

	mu    sync.Mutex
	armed bool
	left  bool
}

// newClientLinger derives the lingering context of one stream operation.
// stopped is the emergency-stop context: the request context cannot report a
// stop that arrives after the client already cancelled it.
func newClientLinger(parent, stopped context.Context) *clientLinger {
	inner, cancel := context.WithCancelCause(context.WithoutCancel(parent))
	l := &clientLinger{Context: inner, parent: parent, cancel: cancel}
	l.stops = append(l.stops, context.AfterFunc(parent, l.parentDone))
	if stopped != nil {
		l.stops = append(l.stops, context.AfterFunc(stopped, func() { cancel(errGatewayStopped) }))
	}
	return l
}

func (l *clientLinger) parentDone() {
	cause := context.Cause(l.parent)
	l.mu.Lock()
	if l.armed && errors.Is(l.parent.Err(), context.Canceled) && !errors.Is(cause, errGatewayStopped) && clockCause(l.parent) == nil {
		l.left = true
		l.mu.Unlock()
		return
	}
	l.mu.Unlock()
	l.cancel(cause)
}

func (l *clientLinger) Deadline() (time.Time, bool) { return l.parent.Deadline() }

func (l *clientLinger) Value(key any) any {
	if _, ok := key.(clientLingerKey); ok {
		return l
	}
	return l.Context.Value(key)
}

// arm lets the stream outlive its client. It reports false when the request
// is already over.
func (l *clientLinger) arm() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.armed {
		// Armed since the provider call went out; the client may have left
		// meanwhile, which is what the stream copy then reads past.
		return l.Context.Err() == nil
	}
	if l.Context.Err() != nil || l.parent.Err() != nil {
		return false
	}
	l.armed = true
	return true
}

// streamMeasured reports whether the request's stream is measured for a
// reservation or a valuation: only then is reading it past its client worth
// the provider's bill.
func streamMeasured(ctx context.Context) bool {
	u, _ := ctx.Value(usageContextKey{}).(*usageState)
	return u != nil && (u.quota != nil || u.valuation != nil)
}

// armStreamAttempt arms the context as a provider call of a measured stream
// goes out: from that moment the provider may bill, so a client that leaves
// while the gateway still waits for the provider's first byte no longer
// cancels the call. It returns the context when this call armed it, for the
// caller to disarm when the attempt does not end in a stream to read.
//
// A client that already left ends the operation here instead: an earlier
// answer may have been dropped (a retry, a fallback) while the context was
// armed, and no new provider call is made for a client that is gone.
func armStreamAttempt(ctx context.Context) *clientLinger {
	l := clientLingerFrom(ctx)
	if l == nil {
		return nil
	}
	if l.clientLeft() {
		l.disarm()
		return nil
	}
	if !streamMeasured(ctx) {
		return nil
	}
	l.mu.Lock()
	already := l.armed
	l.mu.Unlock()
	if already || !l.arm() {
		return nil
	}
	return l
}

// clientLeft reports a client disconnect recorded while armed.
func (l *clientLinger) clientLeft() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.left
}

// disarm ends the stream copy. A disconnect recorded meanwhile is now
// propagated, so everything after the copy sees a request its client
// cancelled, as it would have without the flag.
func (l *clientLinger) disarm() {
	if l == nil {
		return
	}
	l.mu.Lock()
	left := l.left
	l.armed = false
	l.mu.Unlock()
	if left {
		l.cancel(context.Canceled)
	}
}

// release ends the operation: the watchers stop and the context is done.
func (l *clientLinger) release() {
	for _, stop := range l.stops {
		stop()
	}
	l.cancel(context.Canceled)
}

func clientLingerFrom(ctx context.Context) *clientLinger {
	l, _ := ctx.Value(clientLingerKey{}).(*clientLinger)
	return l
}

// streamDrainLimit is how many provider bytes may be read after the client
// left, from the reservation's size.
func streamDrainLimit(quota *quotaRequest) int64 {
	limit := int64(streamUsageMaxObservedBytes)
	if quota != nil && quota.reservation != nil && quota.reservation.ReservedTokens > 0 {
		if bound := streamDrainMinBytes + quota.reservation.ReservedTokens*streamDrainBytesPerToken; bound > 0 && bound < limit {
			limit = bound
		}
	}
	return limit
}
