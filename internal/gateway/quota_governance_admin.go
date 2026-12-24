package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"net/http"
	"strconv"
	"time"
)

func (s *Server) registerQuotaGovernanceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/quota-alerts", s.quotaAlerts)
	mux.HandleFunc("POST /api/admin/quota-alerts/{id}/ack", s.quotaAlertAck)
}
func (s *Server) quotaGovernanceError(w http.ResponseWriter, r *http.Request, e error) {
	if errors.Is(e, store.ErrQuotaGovernanceInvalid) {
		problem(w, 422, "invalid_quota_governance", "Invalid key project or owner membership")
		return
	}
	if errors.Is(e, store.ErrIdentityNotFound) {
		problem(w, 404, "not_found", "Budget alert not found")
		return
	}
	s.quotaError(w, r, e)
}
func decodeQuotaGovernanceJSON(w http.ResponseWriter, r *http.Request, out any, limit int64) bool {
	raw, ok := readAdminJSONObject(w, r, limit)
	if !ok {
		return false
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for _, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			problem(w, 400, "invalid_request", "Quota governance fields cannot be null")
			return false
		}
	}
	return decodeAdminJSONBytes(w, raw, out)
}
func (s *Server) quotaAlerts(w http.ResponseWriter, r *http.Request) {
	if !s.quotaReady(w, r, false) {
		return
	}
	limit, offset := 50, 0
	var e error
	if q := r.URL.Query().Get("limit"); q != "" {
		limit, e = strconv.Atoi(q)
		if e != nil {
			problem(w, 400, "invalid_page", "Invalid alert page")
			return
		}
	}
	if q := r.URL.Query().Get("offset"); q != "" {
		offset, e = strconv.Atoi(q)
		if e != nil {
			problem(w, 400, "invalid_page", "Invalid alert page")
			return
		}
	}
	if limit < 1 || limit > 100 || offset < 0 || offset > 10000 {
		problem(w, 400, "invalid_page", "Invalid alert page")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	v, e := s.store.QuotaAlerts(ctx, limit, offset)
	if e != nil {
		s.quotaGovernanceError(w, r, e)
		return
	}
	adminJSONResponse(w, map[string]any{"items": v, "limit": limit, "offset": offset})
}
func (s *Server) quotaAlertAck(w http.ResponseWriter, r *http.Request) {
	if !s.quotaReady(w, r, true) {
		return
	}
	var body struct{}
	if !decodeAdminJSON(w, r, &body, 1024) {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if e := s.store.AcknowledgeQuotaAlert(ctx, r.PathValue("id"), telemetry.FromContext(r.Context()).RequestID); e != nil {
		s.quotaGovernanceError(w, r, e)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
