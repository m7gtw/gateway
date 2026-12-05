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
func (s *Server) applyPanic(state store.PanicState) {
	s.panic.mu.Lock()
	defer s.panic.mu.Unlock()
	was := s.panic.state.Engaged
	s.panic.state = state
	switch {
	case state.Engaged && !was:
		s.panic.cancel()
		s.log.Error("gateway_panic_engaged", "actor", state.Actor, "reason", state.Reason)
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
	return strings.HasPrefix(path, "/v1/") || strings.HasPrefix(path, "/v1beta/") || strings.HasPrefix(path, "/a2a/")
}

// guardPanic refuses data plane requests while engaged and ties the others
// to the switch, so engaging cuts them. It returns the request to serve and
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
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, saved, err := s.store.SetPanic(ctx, engage, input.Reason, actor, requestIDOf(r)); err == nil {
				state, propagated = saved, true
				_ = s.RefreshControl(ctx)
			} else {
				s.log.ErrorContext(r.Context(), "gateway_panic_not_propagated", "error", err)
			}
		}
		corekit.WriteJSON(w, 200, map[string]any{"engaged": state.Engaged, "reason": state.Reason, "actor": state.Actor, "at": state.At, "propagated": propagated})
	}
}
