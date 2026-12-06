package gateway

import (
	"context"
	"net/http"
	"time"
)

// Both sites are admin database steps; once rewritten, nothing else in the
// file uses context, so the rewrite drops the import.
func (s *Server) listThings(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	things, err := s.store.ListThings(ctx)
	if err != nil {
		return
	}
	_ = things
}

func (s *Server) putThing(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	_ = s.store.PutThing(ctx, r.PathValue("id"))
}
