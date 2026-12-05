package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"net/http"
	"strconv"
	"time"
)

func (s *Server) registerQuotaFinanceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/quota-finance/report", s.quotaFinanceReport)
	mux.HandleFunc("GET /api/admin/quota-finance/evidence", s.quotaFinanceEvidence)
	mux.HandleFunc("POST /api/admin/quota-finance/imports", s.quotaFinanceImport)
	mux.HandleFunc("POST /api/admin/quota-finance/reconcile", s.quotaFinanceReconcile)
	mux.HandleFunc("POST /api/admin/quota-finance/reconcile-charge", s.quotaFinanceReconcileCharge)
	mux.HandleFunc("GET /api/admin/quota-finance/retention", s.quotaFinanceRetentionPreview)
	mux.HandleFunc("POST /api/admin/quota-finance/retention", s.quotaFinanceRetentionApply)
	mux.HandleFunc("GET /api/admin/quota-finance/archive", s.quotaFinanceArchive)
	s.registerQuotaManualReleaseRoutes(mux)
}
func (s *Server) quotaFinanceReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.quotaReady(w, r, write) {
		return false
	}
	if !s.current(r).Features["quota_finance"] {
		problem(w, 404, "feature_disabled", "Quota finance is disabled")
		return false
	}
	return true
}
func (s *Server) quotaFinanceError(w http.ResponseWriter, r *http.Request, e error) {
	switch {
	case errors.Is(e, store.ErrQuotaFinanceInvalid):
		problem(w, 422, "invalid_quota_finance", "Finance input is invalid or outside the bounded profile")
	case errors.Is(e, store.ErrQuotaFinanceProof):
		problem(w, 422, "unproven_quota_reservation", "A matching validated server quota measurement is required; billing cost alone cannot release quota")
	default:
		s.quotaError(w, r, e)
	}
}
func financePage(w http.ResponseWriter, r *http.Request) (int, int, bool) {
	limit, offset := 50, 0
	var e error
	if v := r.URL.Query().Get("limit"); v != "" {
		limit, e = strconv.Atoi(v)
		if e != nil {
			problem(w, 400, "invalid_page", "Invalid finance page")
			return 0, 0, false
		}
	}
	if v := r.URL.Query().Get("offset"); v != "" {
		offset, e = strconv.Atoi(v)
		if e != nil {
			problem(w, 400, "invalid_page", "Invalid finance page")
			return 0, 0, false
		}
	}
	if limit < 1 || limit > 100 || offset < 0 || offset > 1000000 {
		problem(w, 400, "invalid_page", "Finance limit must be 1–100 and offset 0–1000000")
		return 0, 0, false
	}
	return limit, offset, true
}
func (s *Server) quotaFinanceReport(w http.ResponseWriter, r *http.Request) {
	if !s.quotaFinanceReady(w, r, false) {
		return
	}
	limit, offset, ok := financePage(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	v, e := s.store.QuotaFinanceReport(ctx, r.URL.Query().Get("import_id"), limit, offset)
	if e != nil {
		s.quotaFinanceError(w, r, e)
		return
	}
	adminJSONResponse(w, v)
}
func (s *Server) quotaFinanceImport(w http.ResponseWriter, r *http.Request) {
	if !s.quotaFinanceReady(w, r, true) {
		return
	}
	var in struct {
		Version   *int64                    `json:"version"`
		Statement config.QuotaBillingImport `json:"statement"`
	}
	if !decodeAdminJSON(w, r, &in, 520<<10) {
		return
	}
	if in.Version == nil || *in.Version < 0 {
		problem(w, 400, "invalid_version", "A nonnegative finance version is required")
		return
	}
	if e := config.ValidateBillingImport(in.Statement); e != nil {
		problem(w, 422, "invalid_billing_import", e.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	v, e := s.store.ImportQuotaBilling(ctx, in.Statement, *in.Version, telemetry.FromContext(r.Context()).RequestID)
	if e != nil {
		s.quotaFinanceError(w, r, e)
		return
	}
	adminJSONResponse(w, v)
}
func (s *Server) quotaFinanceReconcile(w http.ResponseWriter, r *http.Request) {
	if !s.quotaFinanceReady(w, r, true) {
		return
	}
	var in store.QuotaReconcileInput
	if !decodeFinanceVersioned(w, r, &in, 4096) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	v, e := s.store.ReconcileQuotaReservation(ctx, in, telemetry.FromContext(r.Context()).RequestID)
	if e != nil {
		s.quotaFinanceError(w, r, e)
		return
	}
	adminJSONResponse(w, v)
}
func (s *Server) quotaFinanceRetentionPreview(w http.ResponseWriter, r *http.Request) {
	if !s.quotaFinanceReady(w, r, false) {
		return
	}
	days, limit := 90, 500
	var e error
	if raw := r.URL.Query().Get("retain_days"); raw != "" {
		days, e = strconv.Atoi(raw)
		if e != nil {
			problem(w, 400, "invalid_retention", "Invalid retention days")
			return
		}
	}
	if raw := r.URL.Query().Get("limit"); raw != "" {
		limit, e = strconv.Atoi(raw)
		if e != nil {
			problem(w, 400, "invalid_retention", "Invalid retention batch")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	v, e := s.store.QuotaLedgerRetention(ctx, days, limit)
	if e != nil {
		s.quotaFinanceError(w, r, e)
		return
	}
	adminJSONResponse(w, v)
}
func (s *Server) quotaFinanceRetentionApply(w http.ResponseWriter, r *http.Request) {
	if !s.quotaFinanceReady(w, r, true) {
		return
	}
	var in struct {
		Preview      store.QuotaLedgerRetention `json:"preview"`
		Confirmation string                     `json:"confirmation"`
	}
	raw, ok := readAdminJSONObject(w, r, 8192)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	var preview map[string]json.RawMessage
	_ = json.Unmarshal(fields["preview"], &preview)
	if !financeVersionPresent(preview["version"]) {
		problem(w, 400, "invalid_version", "Explicit nonnegative preview version is required")
		return
	}
	if !decodeAdminJSONBytes(w, raw, &in) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	v, e := s.store.ArchiveQuotaLedger(ctx, in.Preview, in.Confirmation, telemetry.FromContext(r.Context()).RequestID)
	if e != nil {
		s.quotaFinanceError(w, r, e)
		return
	}
	adminJSONResponse(w, v)
}
func (s *Server) quotaFinanceArchive(w http.ResponseWriter, r *http.Request) {
	if !s.quotaFinanceReady(w, r, false) {
		return
	}
	limit, offset, ok := financePage(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	items, e := s.store.QuotaLedgerArchive(ctx, limit, offset)
	if e != nil {
		s.quotaFinanceError(w, r, e)
		return
	}
	adminJSONResponse(w, map[string]any{"items": items, "limit": limit, "offset": offset})
}

func (s *Server) quotaFinanceReconcileCharge(w http.ResponseWriter, r *http.Request) {
	if !s.quotaFinanceReady(w, r, true) {
		return
	}
	var in store.QuotaChargeReconcileInput
	if !decodeFinanceVersioned(w, r, &in, 4096) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	v, e := s.store.ReconcileQuotaCharge(ctx, in, telemetry.FromContext(r.Context()).RequestID)
	if e != nil {
		s.quotaFinanceError(w, r, e)
		return
	}
	adminJSONResponse(w, v)
}

func (s *Server) quotaFinanceEvidence(w http.ResponseWriter, r *http.Request) {
	if !s.quotaFinanceReady(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, e := s.store.QuotaFinanceEvidence(ctx, r.URL.Query().Get("reservation_id"))
	if e != nil {
		s.quotaFinanceError(w, r, e)
		return
	}
	adminJSONResponse(w, v)
}

func financeVersionPresent(raw json.RawMessage) bool {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return false
	}
	var v int64
	return json.Unmarshal(raw, &v) == nil && v >= 0
}
func decodeFinanceVersioned(w http.ResponseWriter, r *http.Request, target any, max int64) bool {
	raw, ok := readAdminJSONObject(w, r, max)
	if !ok {
		return false
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	if !financeVersionPresent(fields["version"]) {
		problem(w, 400, "invalid_version", "Explicit nonnegative finance version is required")
		return false
	}
	return decodeAdminJSONBytes(w, raw, target)
}
