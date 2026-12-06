package gateway

import (
	"context"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/cachebackend"
	"github.com/m7gtw/gateway/internal/corekit"
)

// Cache health check, with a timed result
// per step: a remote backend is pinged, a one-second probe key is written,
// read back and compared, and the generation marker goes through CAS; the
// chat answer cache's PostgreSQL store is pinged when it is on. Live entries
// are never touched. Unhealthy answers 503 with the same body, so a monitor
// can watch the status code.

type cachePing struct {
	Status    string                   `json:"status"`
	Backend   string                   `json:"backend"`
	Checks    []cachebackend.ProbeStep `json:"checks"`
	CheckedAt time.Time                `json:"checked_at"`
}

func (s *Server) pingCache(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, true) {
		return
	}
	c := s.current(r)
	// timeout-policy:outbound the cache server's probe; the database ping below has its own bound
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	out := cachePing{Status: "healthy", Backend: "memory", Checks: []cachebackend.ProbeStep{}, CheckedAt: time.Now().UTC()}
	if m := s.exactCache.Load(); m != nil && m.remote != nil {
		out.Backend = m.remote.Kind()
		// The probe stops at the first failing step, reported as failed.
		out.Checks = m.remote.Probe(ctx, m.snapshotIdentity(c))
	} else {
		out.Checks = append(out.Checks, cachebackend.ProbeStep{Name: "in_process", OK: true})
	}
	if c.Features["semantic_cache"] && s.store != nil {
		start := time.Now()
		pctx, pcancel := s.adminStoreContext(r.Context(), 5*time.Second)
		err := s.store.Ping(pctx)
		pcancel()
		out.Checks = append(out.Checks, cachebackend.ProbeStep{Name: "semantic_store", OK: err == nil, LatencyMS: cachebackend.ProbeMS(time.Since(start))})
	}
	for _, step := range out.Checks {
		if !step.OK {
			out.Status = "unhealthy"
		}
	}
	status := 200
	if out.Status != "healthy" {
		status = 503
	}
	corekit.WriteJSON(w, status, out)
}
