package gateway

import (
	"context"
	"net/http"
	"sync/atomic"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
)

// Attribution requirements are an Enterprise feature: the checks and
// the require routes live in ee/attribution, linked in through
// internal/eehooks. The core keeps the ticket that marks which in-process
// request counts as a client request, and the checks' call sites in
// callerFor and batch creation. A build without the module admits every
// request.

// attributionTicketKey marks the one in-process request that is checked as
// a client request: the semantic fallback, which carries the client's
// attribution headers. Other in-process calls are the gateway's own
// work for a request that was already admitted (guardrail, cache embedding,
// routing classifier) or for which no client is present (evals, Ask AI, batch
// lines, whose batch is checked when it is created), and are not checked.
type attributionTicketKey struct{}

type attributionTicket struct{ used atomic.Bool }

func withAttributionCheck(ctx context.Context) context.Context {
	return context.WithValue(ctx, attributionTicketKey{}, &attributionTicket{})
}

// clientAttributionRequest reports whether r is checked: any network
// request, and the first in-process request admitted under a ticket. The
// ticket is spent on that first admission, so the calls the fallback itself
// makes are not checked again.
func clientAttributionRequest(r *http.Request) bool {
	if k, _ := r.Context().Value(internalCallerKey{}).(*config.Key); k == nil {
		return true
	}
	t, _ := r.Context().Value(attributionTicketKey{}).(*attributionTicket)
	return t != nil && t.used.CompareAndSwap(false, true)
}

func (s *Server) admitAttribution(w http.ResponseWriter, r *http.Request, k *config.Key) bool {
	if eehooks.AdmitAttribution == nil {
		return true
	}
	return eehooks.AdmitAttribution(serverHost{s}, w, r, k)
}

func (s *Server) admitBatchAttribution(w http.ResponseWriter, r *http.Request, k *config.Key) bool {
	if eehooks.AdmitBatchAttribution == nil {
		return true
	}
	return eehooks.AdmitBatchAttribution(serverHost{s}, w, r, k)
}
