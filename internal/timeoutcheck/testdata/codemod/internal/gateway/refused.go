package gateway

import (
	"context"
	"net/http"
	"time"
)

// Registered only on the data plane: an admission step, not an admin one.
func (s *Server) createThing(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	_ = s.store.CreateThing(ctx)
}

// Registered on the admin API and on the data plane.
func (s *Server) both(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	_ = s.store.CreateThing(ctx)
}

// The context also bounds a call to a provider.
func (s *Server) askProvider(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	_ = s.store.CreateThing(ctx)
	s.callProvider(ctx)
}

func (s *Server) callProvider(ctx context.Context) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://upstream.invalid", nil)
	_ = req
}

// The bound already comes from configuration.
func (s *Server) configured(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), s.bound)
	defer cancel()
	_ = s.store.CreateThing(ctx)
}

// RefreshControl is not a store call (it holds a lock across its work).
func (s *Server) refresh(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	_ = s.RefreshControl(ctx)
}

func (s *Server) plainAssign(w http.ResponseWriter, r *http.Request) {
	var ctx context.Context
	var cancel context.CancelFunc
	ctx, cancel = context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	_ = s.store.CreateThing(ctx)
}

func (s *Server) annotated(w http.ResponseWriter, r *http.Request) {
	// timeout-policy:fixed a reviewed latency cap kept on purpose
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	_ = s.store.CreateThing(ctx)
}

func (s *Server) noStore(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	_ = ctx.Err()
}

// Registered nowhere: called from another handler.
func (s *Server) unregistered(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	_ = s.store.CreateThing(ctx)
}

// Takes the request but is not a handler.
func (s *Server) helperTakingRequest(r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	_ = s.store.CreateThing(ctx)
}
