package plain

import (
	"context"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/eehooks"
)

// The base host has no admin helper yet: the site is refused, not broken.
type module struct{ h eehooks.Host }

func register(mux *http.ServeMux, m *module) {
	mux.HandleFunc("GET /api/admin/plain-things", m.listThings)
}

func (m *module) listThings(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	_ = m.h.Store().ListThings(ctx)
}
