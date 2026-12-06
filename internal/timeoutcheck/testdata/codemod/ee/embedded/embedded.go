package embedded

import (
	"context"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/eehooks"
)

// The module embeds its host: the store and the helper are its own methods.
type module struct{ eehooks.AdminHost }

func register(mux *http.ServeMux, m *module) {
	mux.HandleFunc("DELETE /api/admin/embedded/{id}", m.deleteThing)
}

func (m *module) deleteThing(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	_ = m.Store().DeleteThing(ctx, r.PathValue("id"))
}
