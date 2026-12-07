package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Panic is the emergency stop. Engaged, it refuses every data
// plane request (inference, agents, realtime, MCP, files, vector stores),
// cancels the ones in flight, and pauses every background worker. The
// console, the admin API, health and metrics keep working so the switch
// can be released. Replicas apply it on their next control sync.

type panicSwitch struct {
	mu     sync.Mutex
	state  store.PanicState
	ctx    context.Context
	cancel context.CancelFunc
	// version is the control version the state was read at. The sync
	// reads the stop on its own (control_sync.go) and in the snapshot, which
	// may be older: a state read at an older version never replaces it.
	version int64
}

func (p *panicSwitch) init() {
	p.ctx, p.cancel = context.WithCancel(context.Background())
}

// errGatewayStopped is the cause of a request context the emergency stop
// cut, so the answer says the gateway stopped it (503 gateway_panic) and
// not that the client left.
var errGatewayStopped = errors.New("the gateway is stopped by an administrator")

// stoppedByPanic reports whether the emergency stop cut ctx.
func stoppedByPanic(ctx context.Context) bool {
	return ctx != nil && errors.Is(context.Cause(ctx), errGatewayStopped)
}

// Panicked reports whether the emergency stop is engaged.
func (s *Server) Panicked() bool {
	s.panic.mu.Lock()
	defer s.panic.mu.Unlock()
	return s.panic.state.Engaged
}

func (s *Server) panicContext() context.Context {
	s.panic.mu.Lock()
	defer s.panic.mu.Unlock()
	return s.panic.ctx
}

// applyPanic switches this process. Engaging cancels every request in
// flight at once; releasing arms a fresh context for new requests.
// A switch made here, before the database records it, is newer than any
// version this process has read: a state read at one of those versions (a
// sync that read it just before the write committed, or the next tick's
// head read at the version the last one saw) does not undo it. The stop's
// version follows the newest version read, the snapshot's (s.version) or
// the head's (panic.version), which runs ahead of the snapshot while a
// full refresh is late.
func (s *Server) applyPanic(state store.PanicState) {
	s.panic.mu.Lock()
	defer s.panic.mu.Unlock()
	s.panic.version = max(s.panic.version, s.version.Load()) + 1
	s.switchPanicLocked(state)
}

// applyPanicAt applies a state read at control version version, unless
// this process already applied one read at a newer version.
func (s *Server) applyPanicAt(state store.PanicState, version int64) {
	s.panic.mu.Lock()
	defer s.panic.mu.Unlock()
	if version < s.panic.version {
		return
	}
	s.panic.version = version
	s.switchPanicLocked(state)
}

// switchPanicLocked requires panic.mu.
func (s *Server) switchPanicLocked(state store.PanicState) {
	was := s.panic.state.Engaged
	s.panic.state = state
	switch {
	case state.Engaged && !was:
		s.panic.cancel()
		// propagation_ms: from the moment the stop was recorded to the
		// moment this replica applied it; about zero on the replica that
		// engaged it, the sync delay on the others.
		delay := s.emergencyStopReached(state.At)
		s.log.Error("gateway_panic_engaged", "actor", state.Actor, "reason", state.Reason, "propagation_ms", delay.Milliseconds())
	case !state.Engaged && was:
		s.panic.ctx, s.panic.cancel = context.WithCancel(context.Background())
		s.log.Warn("gateway_panic_released", "actor", state.Actor)
	}
}

// waitWhilePanicked pauses a worker until release; false means stop.
func (s *Server) waitWhilePanicked(ctx context.Context) bool {
	for s.Panicked() {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(time.Second):
		}
	}
	return ctx.Err() == nil
}

func dataPlane(path string) bool {
	return strings.HasPrefix(path, "/v1/") || strings.HasPrefix(path, "/v1beta/") || strings.HasPrefix(path, "/a2a/") || strings.HasPrefix(path, "/ag-ui/")
}

// guardPanic refuses data plane requests while engaged, or while this
// replica's configuration is stale (refuseStaleDataPlane), and ties the
// others to the switch, so engaging cuts them. It returns the request to serve and
// a cleanup, or false when it already answered.
func (s *Server) guardPanic(w http.ResponseWriter, r *http.Request) (*http.Request, func(), bool) {
	if !dataPlane(r.URL.Path) {
		return r, func() {}, true
	}
	if s.Panicked() {
		// gateway:problem-policy operator emergency stop intentionally refuses new work
		problem(w, 503, "gateway_panic", "The gateway is stopped by an administrator")
		return r, func() {}, false
	}
	if s.refuseStaleDataPlane(w) {
		return r, func() {}, false
	}
	ctx, cancel := context.WithCancelCause(r.Context())
	stop := context.AfterFunc(s.panicContext(), func() { cancel(errGatewayStopped) })
	// A finished request is detached from the switch but not cancelled:
	// work after the handler (durable receipts, usage) reads this context
	// and must not take a normal end for an interruption. The context ends
	// with the original request, its parent; a second callback on the
	// parent to cancel it again only cost a goroutine per request.
	return r.WithContext(ctx), func() { stop() }, true
}

func (s *Server) getPanic(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	s.panic.mu.Lock()
	state := s.panic.state
	s.panic.mu.Unlock()
	corekit.WriteJSON(w, 200, state)
}

// setPanic engages or releases (permission features:manage). The
// local process switches first, so this replica stops even if the database
// cannot record it; the answer says whether other replicas were told.
func (s *Server) setPanic(engage bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Every database step of this request (a named user's session
		// lookup included) runs in the admission class, outside the
		// console's share of the pool.
		r = r.WithContext(store.WithStepClass(r.Context(), store.StepAdmission))
		if !s.requireSession(w, r, true) || engage && !s.featureRoute(w, r, "emergency_stop", "Emergency stop") {
			return
		}
		// Route permission features:manage, held only by global admins,
		// already decided who may get here.
		session, _ := s.readSession(r)
		var input struct {
			Reason string `json:"reason"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&input)
		input.Reason = strings.TrimSpace(input.Reason)
		if engage && (input.Reason == "" || utf8.RuneCountInString(input.Reason) > 500) {
			problem(w, 400, "invalid_request", "A reason of 1-500 characters is required to engage")
			return
		}
		actor := "admin"
		if session.UserID != "" {
			actor = "user:" + session.UserID
		}
		state := store.PanicState{Engaged: engage, Reason: input.Reason, Actor: actor, At: time.Now().UTC()}
		s.applyPanic(state)
		propagated := false
		if s.store != nil {
			// The write and the refresh after it take the connections
			// reserved for admission: a console share full of exports or
			// dashboards must never keep the stop from reaching the
			// other replicas.
			ctx, cancel := s.adminStoreContext(context.Background(), 5*time.Second)
			defer cancel()
			ctx = store.WithStepClass(ctx, store.StepAdmission)
			if version, saved, err := s.store.SetPanic(ctx, engage, input.Reason, actor, requestIDOf(r)); err == nil {
				state, propagated = saved, true
				s.applyPanicAt(saved, version)
				_ = s.RefreshControl(ctx)
			} else {
				s.log.ErrorContext(r.Context(), "gateway_panic_not_propagated", "error", err)
			}
		}
		corekit.WriteJSON(w, 200, map[string]any{"engaged": state.Engaged, "reason": state.Reason, "actor": state.Actor, "at": state.At, "propagated": propagated})
	}
}
