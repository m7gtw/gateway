package gateway

import (
	"context"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

type requestLogRow struct {
	store.UsageEvent
	store.RequestLogDetails
	ClientIP string `json:"client_ip,omitempty"`
}

func (s *Server) logValuationReadable(r *http.Request, session adminSession) bool {
	return s.current(r).Features["usage_valuation"] && effectiveConsolePermissions(session)["analytics:read"]
}

func (s *Server) requestLogRows(r *http.Request, page store.LogPage, session adminSession) ([]requestLogRow, error) {
	rows := make([]requestLogRow, len(page.Items))
	refs := make([]store.RequestLogReference, len(page.Items))
	for i, event := range page.Items {
		rows[i].UsageEvent = event
		var id int64
		if i < len(page.RowIDs) {
			id = page.RowIDs[i]
		}
		refs[i] = store.LogReference(event, id)
	}
	if s.store == nil {
		return rows, nil
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	facts, err := s.store.RequestLogFacts(ctx, refs, s.logValuationReadable(r, session), s.pricesReadable(session))
	if err != nil {
		return nil, err
	}
	for i, f := range facts {
		rows[i].RequestLogDetails = store.RequestLogDetails{RequestIdentityNames: f.Identity.RequestIdentityNames, Valuation: f.Valuation}
	}
	return rows, nil
}

func (s *Server) requestIdentity(ctx context.Context, r *http.Request, ref store.RequestLogReference) store.RequestIdentity {
	facts, err := s.store.RequestLogFacts(ctx, []store.RequestLogReference{ref}, false, false)
	if err != nil {
		s.log.WarnContext(r.Context(), "request_log_details_unavailable", "request_id", requestIDOf(r), "error_class", "storage_unavailable")
		return ref.RequestIdentity
	}
	return facts[0].Identity
}
