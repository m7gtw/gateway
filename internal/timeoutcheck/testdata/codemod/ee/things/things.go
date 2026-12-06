package things

import (
	"context"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/eehooks"
)

type module struct{ h eehooks.AdminHost }

type route struct {
	Pattern string
	Handler func(*module) http.HandlerFunc
}

var routes = []route{
	{Pattern: "GET /api/admin/ee-things", Handler: func(m *module) http.HandlerFunc { return m.listThings }},
}

func (m *module) listThings(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	_ = m.h.Store().ListThings(ctx)
}

func (m *module) count(ctx context.Context) int { return 0 }
