package gateway

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// callerForInference keeps empty-catalog refusals inside ordinary key admission
// and request recording. Catalog reads and stored resources use their own admission.
func (s *Server) callerForInference(w http.ResponseWriter, r *http.Request, scope string) *config.Key {
	k := s.callerFor(w, r, scope)
	if k == nil || !s.requireConfiguredModels(w, r) {
		return nil
	}
	return k
}

func (s *Server) requireConfiguredModels(w http.ResponseWriter, r *http.Request) bool {
	if len(s.current(r).Models) != 0 {
		return true
	}
	problem(w, http.StatusNotFound, "no_models_configured", "No models are configured. Add a provider and a model alias in the console or admin API.")
	return false
}

// inferenceGate admits inference requests. It bounds two things
// at once: concurrent requests, so one instance cannot be driven past what
// it was sized for, and request bytes buffered in memory, because the
// handlers read the whole body before routing. A request that does not fit
// waits up to the configured time instead of failing at once: a burst one
// request above the limit should queue for milliseconds, not see a 503.
//
// It replaces fixed channels of 32 (chat) and 4 (every other operation,
// shared with admin work), which a benchmark at 128 concurrent requests
// showed rejecting 47% of traffic while upstream and CPU were idle.
//
// Waiters queue in arrival order and a release hands the freed room to the
// head of the queue directly. Broadcasting every release to every waiter
// woke the whole queue to fight over one slot (a thundering herd), and the
// winner was whoever the scheduler ran first, so an early request could
// lose to later ones until its wait expired.
type inferenceGate struct {
	mu       sync.Mutex
	slots    int
	bytes    int64
	used     int
	usedB    int64
	wait     time.Duration
	queue    []*inferenceWaiter
	rejected map[string]uint64
}

// inferenceWaiter is one queued acquire. The gate grants it under its lock:
// granted is set, the reservation is already counted, and ready is closed.
type inferenceWaiter struct {
	size    int64
	ready   chan struct{}
	granted bool
}

func newInferenceGate(slots int, bytes int64, wait time.Duration) *inferenceGate {
	return &inferenceGate{slots: slots, bytes: bytes, wait: wait, rejected: map[string]uint64{}}
}

func (g *inferenceGate) fitsLocked(size int64) bool {
	return g.used < g.slots && g.usedB+size <= g.bytes
}

func (g *inferenceGate) reasonLocked() string {
	if g.used < g.slots {
		return "memory"
	}
	return "slots"
}

// admit reserves one slot and size bytes. It returns the reservation, whose
// slot a stream can give back while its body bytes stay reserved, or the
// reason it gave up: "slots", "memory" or "canceled".
func (g *inferenceGate) admit(ctx context.Context, size int64) (*inferenceTicket, string) {
	size = min(max(size, 0), g.bytes)
	g.mu.Lock()
	if ctx.Err() != nil {
		g.mu.Unlock()
		return nil, "canceled"
	}
	// A newcomer never overtakes a queued request, even when it would fit:
	// a large body at the head would otherwise wait forever behind a stream
	// of small ones.
	if len(g.queue) == 0 && g.fitsLocked(size) {
		g.used++
		g.usedB += size
		g.mu.Unlock()
		return g.ticket(size), ""
	}
	if g.wait == 0 {
		reason := g.reasonLocked()
		g.rejected[reason]++
		g.mu.Unlock()
		return nil, reason
	}
	waiter := &inferenceWaiter{size: size, ready: make(chan struct{})}
	g.queue = append(g.queue, waiter)
	g.mu.Unlock()
	timer := time.NewTimer(g.wait)
	defer timer.Stop()
	select {
	case <-waiter.ready:
	case <-timer.C:
	case <-ctx.Done():
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	canceled := ctx.Err() != nil
	if waiter.granted {
		// The grant raced the deadline or the cancellation. A timed-out
		// waiter keeps what it was given; a canceled one hands the room to
		// the next waiter instead of losing it.
		if !canceled {
			return g.ticket(size), ""
		}
		g.releaseLocked(size)
		return nil, "canceled"
	}
	if i := slices.Index(g.queue, waiter); i >= 0 {
		g.queue = slices.Delete(g.queue, i, i+1)
	}
	// The waiter that left may have been the head holding back smaller
	// requests behind it.
	g.grantLocked()
	if canceled {
		return nil, "canceled"
	}
	reason := g.reasonLocked()
	g.rejected[reason]++
	return nil, reason
}

// inferenceTicket is one admitted request's reservation: a slot and its
// body bytes, freed separately. Its state is guarded by the gate's lock.
type inferenceTicket struct {
	g          *inferenceGate
	size       int64
	slot, body bool
}

func (g *inferenceGate) ticket(size int64) *inferenceTicket {
	return &inferenceTicket{g: g, size: size, slot: true, body: true}
}

// giveSlot frees the slot and keeps the body bytes: the body of a request
// whose answer streams stays in memory until the handler returns, so it
// stays counted against the request buffer.
func (t *inferenceTicket) giveSlot() {
	t.g.mu.Lock()
	defer t.g.mu.Unlock()
	if t.slot {
		t.slot = false
		t.g.used--
		t.g.grantLocked()
	}
}

// release frees whatever the ticket still holds; calling it again is a
// no-op.
func (t *inferenceTicket) release() {
	t.g.mu.Lock()
	defer t.g.mu.Unlock()
	if t.slot {
		t.g.used--
	}
	if t.body {
		t.g.usedB -= t.size
	}
	t.slot, t.body = false, false
	t.g.grantLocked()
}

func (g *inferenceGate) releaseLocked(size int64) {
	g.used--
	g.usedB -= size
	g.grantLocked()
}

// grantLocked admits queued waiters in order while the head fits. One freed
// slot admits exactly one waiter; freed bytes may admit several when slots
// are free.
func (g *inferenceGate) grantLocked() {
	for len(g.queue) > 0 && g.fitsLocked(g.queue[0].size) {
		waiter := g.queue[0]
		g.queue[0] = nil
		g.queue = g.queue[1:]
		g.used++
		g.usedB += waiter.size
		waiter.granted = true
		close(waiter.ready)
	}
}

// snapshot feeds /metrics: in use now and rejections by reason.
func (g *inferenceGate) snapshot() (used int, usedBytes int64, rejected map[string]uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make(map[string]uint64, len(g.rejected))
	for k, v := range g.rejected {
		out[k] = v
	}
	return g.used, g.usedB, out
}

// inferenceHoldKey carries, in the context of an admitted request, what it
// holds. Internal calls run through the gateway's own handler with a context
// derived from the caller's, so they inherit it; a client cannot set a
// context value.
type inferenceHoldKey struct{}

// inferenceHold is what one admitted request holds: its inference slot
// while it is read, routed and sent, and room in the stream gate once its
// answer is relaying as a stream. An internal call made under a holding
// parent gets a hold of its own with no room (parent set): it neither
// converts nor releases the parent's.
type inferenceHold struct {
	parent *inferenceHold
	ticket *inferenceTicket

	mu       sync.Mutex
	release  func()
	held     bool // an inference slot, which internal calls run under
	streamed bool
	// buffers is what the answer's translators and observers may hold
	// beyond the relay buffer (each one's own bound), reserved with the
	// stream when it moves to stream room.
	buffers int64
}

// holding reports whether the request, or the one it was made for, holds an
// inference slot right now.
func (h *inferenceHold) holding() bool {
	for ; h != nil; h = h.parent {
		h.mu.Lock()
		held := h.held
		h.mu.Unlock()
		if held {
			return true
		}
	}
	return false
}

func (h *inferenceHold) done() {
	h.mu.Lock()
	release := h.release
	h.release, h.held = nil, false
	h.mu.Unlock()
	if release != nil {
		release()
	}
}

// admitInference reserves room for a request whose body may be up to
// maxBody. A declared Content-Length reserves only what will be read; a
// chunked body reserves the maximum. On failure it has already answered
// 503 with Retry-After. The returned function frees whatever the request
// holds by then, its inference slot or its stream room.
//
// An internal call (moderation guardrail, auto-route embedding, semantic
// fallback) made on behalf of a request that still holds a slot runs under
// that slot. Taking a second one deadlocked near saturation: every holder
// waited for a slot only holders could free, until the wait expired and
// the guardrail or fallback failed. Internal calls without a holding parent
// (batches, evals, the console, or a request whose stream already gave its
// slot back) are admitted as usual.
func (s *Server) admitInference(w http.ResponseWriter, r *http.Request, maxBody int64) (func(), bool) {
	if err := r.Context().Err(); err != nil {
		s.upstreamFailed(w, r, r.Context(), "", err)
		return nil, false
	}
	if parent, _ := r.Context().Value(inferenceHoldKey{}).(*inferenceHold); parent.holding() {
		*r = *r.WithContext(context.WithValue(r.Context(), inferenceHoldKey{}, &inferenceHold{parent: parent}))
		return func() {}, true
	}
	size := maxBody
	if r.ContentLength >= 0 && r.ContentLength < maxBody {
		size = r.ContentLength
	}
	ticket, reason := s.inference.admit(r.Context(), size)
	if ticket != nil {
		hold := &inferenceHold{ticket: ticket, release: ticket.release, held: true}
		// The handlers derive every later context, internal calls included,
		// from r after admission; updating r in place marks them all without
		// changing each handler's signature.
		*r = *r.WithContext(context.WithValue(r.Context(), inferenceHoldKey{}, hold))
		return hold.done, true
	}
	if reason == "canceled" {
		s.upstreamFailed(w, r, r.Context(), "", r.Context().Err())
		return nil, false
	}
	if u := usageFor(r); u != nil {
		u.shed = true
	}
	w.Header().Set("Retry-After", "1")
	// gateway:problem-policy bounded local operation admission intentionally refuses work
	problem(w, 503, "overloaded", "Too many concurrent requests; retry later")
	return nil, false
}

// reserveStreamBuffer records that the answer of the request behind ctx
// will hold up to n bytes in a translator or observer for as long as it
// streams, so a move to stream room reserves them. It must run before the
// answer starts relaying; every buffer it covers is bounded by n.
func reserveStreamBuffer(ctx context.Context, n int64) {
	if hold, _ := ctx.Value(inferenceHoldKey{}).(*inferenceHold); hold != nil {
		hold.mu.Lock()
		hold.buffers += n
		hold.mu.Unlock()
	}
}

// relayingStream moves a request whose answer starts streaming from its
// inference slot to the stream gate, the way the slot is meant to bound
// work in progress, not connections left open. The slot then
// admits the next request. The request body stays reserved in the request
// buffer, because the handler keeps it until it returns; stream room
// covers what the stream adds: its relay buffer and connection
// (the configured nominal reservation) and its translators' and observers'
// bounded buffers. Without stream room the stream keeps its slot, as
// before, so no admitted request fails here.
func (s *Server) relayingStream(r *http.Request) {
	if !s.limits.Enabled {
		return
	}
	hold, _ := r.Context().Value(inferenceHoldKey{}).(*inferenceHold)
	if hold == nil || hold.parent != nil {
		return
	}
	hold.mu.Lock()
	defer hold.mu.Unlock()
	if hold.streamed || !hold.held {
		return
	}
	hold.streamed = true
	room, ok := s.streams.acquire(s.limits.StreamReservationBytes + hold.buffers)
	if !ok {
		return
	}
	ticket := hold.ticket
	ticket.giveSlot()
	hold.release, hold.held = func() { room(); ticket.release() }, false
}

// streamGate bounds the streams that gave their inference slot back: how
// many are open at once and the bytes they keep. It never queues: a stream
// that does not fit stays on its inference slot.
type streamGate struct {
	mu    sync.Mutex
	slots int
	bytes int64
	used  int
	usedB int64
	kept  uint64
}

func newStreamGate(slots int, bytes int64) *streamGate {
	return &streamGate{slots: slots, bytes: bytes}
}

func (g *streamGate) acquire(size int64) (func(), bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.used >= g.slots || g.usedB+size > g.bytes {
		g.kept++
		return nil, false
	}
	g.used++
	g.usedB += size
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			g.used--
			g.usedB -= size
			g.mu.Unlock()
		})
	}, true
}

// snapshot feeds /metrics: open streams, their bytes, and streams that kept
// their inference slot because the gate was full.
func (g *streamGate) snapshot() (open int, bytes int64, kept uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.used, g.usedB, g.kept
}
