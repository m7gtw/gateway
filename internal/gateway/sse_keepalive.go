package gateway

import (
	"context"
	"mime"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// keepaliveComment is the SSE comment sent while a stream is silent.
// A line starting with a colon is ignored by every SSE parser; the blank line
// after it ends the block without dispatching an event, so a client sees no
// event at all.
var keepaliveComment = []byte(": keepalive\n\n")

// keepaliveStopGrace bounds how long the end of a request waits for a
// keepalive write that a client which stopped reading has blocked; then the
// write is aborted with a past write deadline.
const keepaliveStopGrace = time.Second

// sseKeepalive sits directly on the client's connection, under every
// gateway writer: the answer cache, usage observers, the usage filter,
// translators, the request log, time to first byte and content capture all
// see the stream before it, so a comment is never measured, cached, captured
// or translated. It acts only on a 200 text/event-stream response, and writes
// a comment only at an event boundary (before the first byte, or after a
// blank line), so it never splits a line or ends an event early.
type sseKeepalive struct {
	http.ResponseWriter
	interval time.Duration
	ctx      context.Context
	// after and now are the clock; tests replace them.
	after func(time.Duration) <-chan time.Time
	now   func() time.Time
	// ticked, when set, receives the number of comments written after each
	// clock tick is handled (tests only).
	ticked chan int

	// started is set and read only by the handler's goroutine.
	started  bool
	stopped  atomic.Bool
	stopOnce sync.Once
	done     chan struct{}
	finished chan struct{}

	mu      sync.Mutex
	header  bool
	failed  bool
	last    time.Time
	tail    [4]byte
	tailLen int
	sent    int
}

func newSSEKeepalive(w http.ResponseWriter, ctx context.Context, interval time.Duration) *sseKeepalive {
	return &sseKeepalive{ResponseWriter: w, ctx: ctx, interval: interval, after: time.After, now: time.Now, done: make(chan struct{}), finished: make(chan struct{})}
}

// inferencePath reports whether path is on the inference API (/v1 and the
// native Gemini /v1beta), never the console or the admin API.
func inferencePath(path string) bool {
	return strings.HasPrefix(path, "/v1/") || strings.HasPrefix(path, "/v1beta/")
}

// keepalivePath reports whether an SSE answer on path gets keepalive
// comments: the inference API and the agent routes (/a2a/, /ag-ui/), whose
// streams wait on a remote agent as an inference stream waits on a provider.
// A comment line is legal in both agent protocols, which are plain SSE.
// Passthrough is left out: it promises the provider's bytes unchanged
// (keepaliveFor admits the aliases that opted in).
func keepalivePath(path string) bool {
	if strings.HasPrefix(path, "/v1/passthrough/") {
		return false
	}
	return inferencePath(path) || strings.HasPrefix(path, "/a2a/") || strings.HasPrefix(path, "/ag-ui/")
}

// keepaliveFor reports whether an SSE answer on path gets keepalive
// comments: keepalivePath, and a passthrough alias that declares
// client_keepalive. The alias's byte promise is its own, so the opt-in is
// the alias's too; the interval stays network.client_keepalive_interval.
// The comment only ever follows an event boundary of a 200 SSE answer
// (sseKeepalive), so any other passthrough body is never touched.
func keepaliveFor(c *config.Config, path string) bool {
	if alias, ok := strings.CutPrefix(path, "/v1/passthrough/"); ok {
		alias, _, _ = strings.Cut(alias, "/")
		m, _ := c.ResolveModel(alias)
		return m != nil && m.Passthrough != nil && m.Passthrough.ClientKeepalive
	}
	return keepalivePath(path)
}

// eventStream reports whether the response is SSE.
func eventStream(h http.Header) bool {
	media, _, err := mime.ParseMediaType(h.Get("Content-Type"))
	return err == nil && strings.EqualFold(media, "text/event-stream")
}

func (k *sseKeepalive) WriteHeader(status int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.writeHeaderLocked(status)
}

func (k *sseKeepalive) writeHeaderLocked(status int) {
	first := !k.header
	k.header = true
	// gateway:problem-logged the inner gateway failure boundary owns this transparently relayed status
	k.ResponseWriter.WriteHeader(status)
	if first && status == http.StatusOK && !k.stopped.Load() && eventStream(k.Header()) {
		k.started, k.last = true, k.now()
		go k.loop()
	}
}

func (k *sseKeepalive) Write(p []byte) (int, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.header {
		k.writeHeaderLocked(http.StatusOK)
	}
	n, err := k.ResponseWriter.Write(p)
	k.noteLocked(p[:n])
	return n, err
}

// noteLocked records what reached the client: the time, for the silence,
// and the last bytes, for the event boundary.
func (k *sseKeepalive) noteLocked(p []byte) {
	if len(p) == 0 {
		return
	}
	k.last = k.now()
	if len(p) >= len(k.tail) {
		copy(k.tail[:], p[len(p)-len(k.tail):])
		k.tailLen = len(k.tail)
		return
	}
	keep := min(k.tailLen, len(k.tail)-len(p))
	copy(k.tail[:keep], k.tail[k.tailLen-keep:k.tailLen])
	copy(k.tail[keep:], p)
	k.tailLen = keep + len(p)
}

// atBoundaryLocked: nothing written yet, or the last event ended.
func (k *sseKeepalive) atBoundaryLocked() bool {
	tail := string(k.tail[:k.tailLen])
	return k.tailLen == 0 || strings.HasSuffix(tail, "\n\n") || strings.HasSuffix(tail, "\r\r") || strings.HasSuffix(tail, "\r\n\r\n")
}

// FlushError is what http.ResponseController calls.
func (k *sseKeepalive) FlushError() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.header {
		k.writeHeaderLocked(http.StatusOK)
	}
	return http.NewResponseController(k.ResponseWriter).Flush()
}

func (k *sseKeepalive) Unwrap() http.ResponseWriter { return k.ResponseWriter }

func (k *sseKeepalive) loop() {
	defer close(k.finished)
	wait := k.interval
	for {
		select {
		case <-k.done:
			return
		case <-k.ctx.Done():
			return
		case <-k.after(wait):
		}
		k.mu.Lock()
		if k.stopped.Load() || k.failed {
			k.mu.Unlock()
			return
		}
		idle := k.now().Sub(k.last)
		wait = k.interval
		switch {
		case idle < k.interval:
			wait = k.interval - idle
		case k.atBoundaryLocked():
			n, err := k.ResponseWriter.Write(keepaliveComment)
			if err == nil {
				err = http.NewResponseController(k.ResponseWriter).Flush()
			}
			k.noteLocked(keepaliveComment[:n])
			if err != nil {
				// The client is gone or not reading; the stream's own
				// next write reports it.
				k.failed = true
			} else {
				k.sent++
			}
		}
		// Not at a boundary: the provider sent part of an event and went
		// silent. A comment there would split it; check again later.
		sent, failed := k.sent, k.failed
		k.mu.Unlock()
		if k.ticked != nil {
			k.ticked <- sent
		}
		if failed {
			return
		}
	}
}

// stop ends the keepalive, from the handler's goroutine, before anything
// else finishes the response: nothing writes a comment afterwards. It waits
// for a comment being written; one blocked by a client that stopped reading
// is aborted after keepaliveStopGrace. Calling it again does nothing.
func (k *sseKeepalive) stop() {
	k.stopOnce.Do(func() {
		k.stopped.Store(true)
		if !k.started {
			return
		}
		close(k.done)
		select {
		case <-k.finished:
			return
		// timeout-policy:local waits for the keepalive goroutine; a write it is blocked on is then aborted with a past deadline
		case <-time.After(keepaliveStopGrace):
		}
		rc := http.NewResponseController(k.ResponseWriter)
		_ = rc.SetWriteDeadline(time.Now())
		<-k.finished
		_ = rc.SetWriteDeadline(time.Time{})
	})
}
