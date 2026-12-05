package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"net/http"
	"strconv"
	"time"
)

func (s *Server) registerQuotaGovernanceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/quota-accounts", s.quotaAccounts)
	mux.HandleFunc("POST /api/admin/quota-accounts", s.quotaAccountWrite)
	mux.HandleFunc("PUT /api/admin/quota-accounts/{id}", s.quotaAccountWrite)
	mux.HandleFunc("GET /api/admin/quota-attributions", s.quotaAttributions)
	mux.HandleFunc("PUT /api/admin/quota-attributions/{key_id}", s.quotaAttributionWrite)
	mux.HandleFunc("GET /api/admin/quota-alerts", s.quotaAlerts)
	mux.HandleFunc("POST /api/admin/quota-alerts/{id}/ack", s.quotaAlertAck)
}
func (s *Server) quotaGovernanceError(w http.ResponseWriter, r *http.Request, e error) {
	if errors.Is(e, store.ErrQuotaGovernanceInvalid) {
		problem(w, 422, "invalid_quota_governance", "Invalid financial attribution, account or membership")
		return
	}
	if errors.Is(e, store.ErrIdentityNotFound) {
		problem(w, 404, "not_found", "Quota account not found")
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
func (s *Server) quotaAccounts(w http.ResponseWriter, r *http.Request) {
	if !s.quotaReady(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, e := s.store.QuotaAccounts(ctx)
	if e != nil {
		s.quotaGovernanceError(w, r, e)
		return
	}
	adminJSONResponse(w, map[string]any{"items": v, "limit": 500})
}
func (s *Server) quotaAccountWrite(w http.ResponseWriter, r *http.Request) {
	if !s.quotaReady(w, r, true) {
		return
	}
	var input struct {
		Kind     string `json:"kind"`
		Name     string `json:"name"`
		ParentID string `json:"parent_id"`
		Version  *int64 `json:"version"`
		Disabled bool   `json:"disabled"`
	}
	if !decodeQuotaGovernanceJSON(w, r, &input, 4096) {
		return
	}
	if input.Version == nil || *input.Version < 0 || r.Method == http.MethodPut && *input.Version == 0 {
		problem(w, 400, "invalid_version", "Explicit account version required; zero only for creation")
		return
	}
	v := store.QuotaAccount{Kind: input.Kind, Name: input.Name, ParentID: input.ParentID, Version: *input.Version, Disabled: input.Disabled}
	if r.Method == http.MethodPut {
		v.ID = r.PathValue("id")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, e := s.store.WriteQuotaAccount(ctx, v, telemetry.FromContext(r.Context()).RequestID)
	if e != nil {
		s.quotaGovernanceError(w, r, e)
		return
	}
	adminJSONResponse(w, v)
}
func (s *Server) quotaAttributions(w http.ResponseWriter, r *http.Request) {
	if !s.quotaReady(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, e := s.store.QuotaAttributions(ctx)
	if e != nil {
		s.quotaGovernanceError(w, r, e)
		return
	}
	adminJSONResponse(w, map[string]any{"items": v, "limit": 500})
}
func (s *Server) quotaAttributionWrite(w http.ResponseWriter, r *http.Request) {
	if !s.quotaReady(w, r, true) {
		return
	}
	var input struct {
		KeyID          string `json:"key_id"`
		UserID         string `json:"user_id"`
		ProjectID      string `json:"project_id"`
		OrganizationID string `json:"organization_id"`
		Version        *int64 `json:"version"`
		Disabled       bool   `json:"disabled"`
	}
	if !decodeQuotaGovernanceJSON(w, r, &input, 4096) {
		return
	}
	if input.Version == nil || *input.Version < 0 {
		problem(w, 400, "invalid_version", "Explicit nonnegative binding version required")
		return
	}
	if input.KeyID != "" && input.KeyID != r.PathValue("key_id") {
		problem(w, 400, "invalid_quota_attribution", "Key ID must match path")
		return
	}
	v := store.QuotaAttribution{KeyID: r.PathValue("key_id"), UserID: input.UserID, ProjectID: input.ProjectID, OrganizationID: input.OrganizationID, Version: *input.Version, Disabled: input.Disabled}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, e := s.store.WriteQuotaAttribution(ctx, v, telemetry.FromContext(r.Context()).RequestID)
	if e != nil {
		s.quotaGovernanceError(w, r, e)
		return
	}
	adminJSONResponse(w, v)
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
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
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
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if e := s.store.AcknowledgeQuotaAlert(ctx, r.PathValue("id"), telemetry.FromContext(r.Context()).RequestID); e != nil {
		s.quotaGovernanceError(w, r, e)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
