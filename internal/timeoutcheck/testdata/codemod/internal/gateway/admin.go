package gateway

import (
	"context"
	"net/http"
	"time"
)

// getThing reaches the store through methods whose own context reaches only
// the store, and checks ctx.Err(): still one admin database step.
func (s *Server) getThing(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(withActor(r.Context(), "admin"), 3*time.Second)
	defer cancel()
	if _, err := s.loadThing(ctx, r.PathValue("id")); err != nil || ctx.Err() != nil {
		return
	}
}

func (s *Server) loadThing(ctx context.Context, id string) (string, error) {
	return s.thingName(ctx, id)
}

func (s *Server) thingName(ctx context.Context, id string) (string, error) {
	return s.store.ThingName(ctx, id)
}

func withActor(ctx context.Context, actor string) context.Context { return ctx }
