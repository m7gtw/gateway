package gateway

import (
	"context"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

// admissionStepContext bounds one database step of a key-authenticated
// data-plane request that had a budget of its own before the provider (or
// the MCP server, the vector index, the A2A agent) is called: attribution,
// an MCP session or discovery, a vector store read or write, an A2A
// ownership check, a video job's receipt and its zero measurement. The
// bound is that budget or storage.database.admission_timeout, whichever is
// larger: an operator who raised the admission bound for a far or busy
// database raises these steps with it, and none gets less than it had. The
// step stays fail-closed: its caller refuses the request when it trips.
// Like admission itself, it may take the connections reserved for it
// (storage.database.admission_reserved_connections), so console and
// background work that fills the rest of the pool never refuses a request
// while those connections sit idle. The cancel function also reports a
// slow step (watchStep).
func (s *Server) admissionStepContext(parent context.Context, step string, own time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(parent, max(own, s.admissionBound()))
	return store.WithStepClass(ctx, store.StepAdmission), s.watchStep(ctx, step, cancel)
}

// requestStoreContext bounds one database step of a request that is
// neither an inference admission nor the console: key-authenticated span
// ingest and trace reads (/v1/traces), a customer backend's credential
// lookup, the sign-in page's provider list. The bound is the one these
// steps already had, its own budget or storage.database.admin_timeout,
// whichever is larger: only the share changes. Its connections come from
// the unreserved share with no class cap: high-volume ingest never takes
// the console's share or the admission reserve, and a step inside it (a
// content insert in an upload's transaction) reuses its slot instead of
// waiting for a second one.
func (s *Server) requestStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(parent, max(own, s.adminBound()))
	return store.WithStepClass(ctx, store.StepRequest), cancel
}

// A database step that takes more than half of its bound is reported
// before the bound trips: once per step and per slowStepInterval, so a
// database that is slow for every request writes one line a minute per
// step, with how many more slow runs it left out. The report names the
// step and the two durations, never a value the step read or wrote.
const slowStepInterval = time.Minute

// slowStepLog is the last report of each step. The steps are named by the
// code (a fixed set), so the map is bounded by the number of call sites.
type slowStepLog struct {
	mu   sync.Mutex
	seen map[string]slowStepSeen
}

type slowStepSeen struct {
	at         time.Time
	suppressed int
}

// watchStep wraps the cancel function of a bounded database step: when the
// step ends (cancel is called) after more than half of the bound it was
// given, it is reported. The bound is read from ctx's deadline, so it
// works with any of the bound helpers. Calling the result more than once is
// safe; the rate limit absorbs a repeated report. Cost on the step: two
// clock reads and one small allocation.
func (s *Server) watchStep(ctx context.Context, step string, cancel context.CancelFunc) context.CancelFunc {
	deadline, ok := ctx.Deadline()
	if !ok {
		return cancel
	}
	started := time.Now()
	bound := deadline.Sub(started)
	return func() {
		cancel()
		if took := time.Since(started); took > bound/2 {
			s.slowStep(step, took, bound, started)
		}
	}
}

// slowStep logs one slow step, at most once per step per interval.
func (s *Server) slowStep(step string, took, bound time.Duration, started time.Time) {
	now := started.Add(took)
	l := &s.slowSteps
	l.mu.Lock()
	if l.seen == nil {
		l.seen = map[string]slowStepSeen{}
	}
	last := l.seen[step]
	if !last.at.IsZero() && now.Sub(last.at) < slowStepInterval {
		last.suppressed++
		l.seen[step] = last
		l.mu.Unlock()
		return
	}
	l.seen[step] = slowStepSeen{at: now}
	l.mu.Unlock()
	if s.log == nil {
		return
	}
	s.log.Warn("database_step_slow", "step", step, "took_ms", took.Milliseconds(), "bound_ms", bound.Milliseconds(), "slow_since_last_report", last.suppressed)
}
