package gateway

import (
	"context"
	"net/http"
	"sync"
	"time"
)

type Server struct {
	mu    sync.Mutex
	store *Store
	bound time.Duration
}

type Store struct{}

func (*Store) ListThings(ctx context.Context) ([]string, error)         { return nil, ctx.Err() }
func (*Store) PutThing(ctx context.Context, id string) error            { return ctx.Err() }
func (*Store) ThingName(ctx context.Context, id string) (string, error) { return id, ctx.Err() }
func (*Store) CreateThing(ctx context.Context) error                    { return ctx.Err() }

// RefreshControl is not a store call: it holds a lock across its work and
// reaches more than the store.
func (s *Server) RefreshControl(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.callProvider(ctx)
	return s.store.CreateThing(ctx)
}

func (s *Server) adminStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, max(own, s.bound))
}

func (s *Server) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/things", s.listThings)
	mux.HandleFunc("PUT /api/admin/things/{id}", s.putThing)
	mux.HandleFunc("GET /api/admin/things/{id}", s.getThing)
	mux.HandleFunc("POST /v1/things", s.createThing)
	mux.HandleFunc("GET /api/admin/both", s.both)
	mux.HandleFunc("GET /v1/both", s.both)
	mux.HandleFunc("GET /api/admin/provider", s.askProvider)
	mux.HandleFunc("GET /api/admin/configured", s.configured)
	mux.HandleFunc("GET /api/admin/refresh", s.refresh)
	mux.HandleFunc("GET /api/admin/plain", s.plainAssign)
	mux.HandleFunc("GET /api/admin/annotated", s.annotated)
	mux.HandleFunc("GET /api/admin/nostore", s.noStore)
}
