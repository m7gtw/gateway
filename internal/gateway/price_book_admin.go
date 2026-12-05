package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

func priceBookSource(c *config.Config) string {
	if c.PriceBookSource == "console" {
		return "console"
	}
	return "yaml"
}

func (s *Server) priceBookReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["price_book_management"] {
		problem(w, 404, "feature_disabled", "Price book management is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Price book storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	return true
}

func (s *Server) getPriceBook(w http.ResponseWriter, r *http.Request) {
	if !s.priceBookReady(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.controlMu.Lock()
	c := s.config.Load()
	version := s.version.Load()
	s.controlMu.Unlock()
	prices := c.PriceBook
	if prices == nil {
		prices = []config.ManualPrice{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"version": version, "source": priceBookSource(c), "prices": prices})
}

func (s *Server) replacePriceBook(w http.ResponseWriter, r *http.Request) {
	s.writePriceBook(w, r, true)
}
func (s *Server) revertPriceBook(w http.ResponseWriter, r *http.Request) {
	s.writePriceBook(w, r, false)
}
func (s *Server) writePriceBook(w http.ResponseWriter, r *http.Request, override bool) {
	if !s.priceBookReady(w, r, true) {
		return
	}
	var input struct {
		Version *int64                `json:"version"`
		Prices  *[]config.ManualPrice `json:"prices"`
	}
	if !decodePriceBook(w, r, &input) {
		return
	}
	if input.Version == nil || *input.Version < 0 || (override && input.Prices == nil) || (!override && input.Prices != nil) {
		problem(w, 400, "invalid_price_book", "Version is required; PUT also requires prices, DELETE accepts version only")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	if *input.Version != s.version.Load() {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	c, err := cloneConfig(s.config.Load())
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	c.PriceBook = s.base.PriceBook
	if override {
		c.PriceBook = *input.Prices
	}
	if c.PriceBook == nil {
		c.PriceBook = []config.ManualPrice{}
	}
	if err = c.Validate(); err != nil {
		problem(w, 422, "invalid_price_book", err.Error())
		return
	}
	version, err := s.store.SetPriceBook(ctx, c.PriceBook, override, *input.Version, telemetry.FromContext(r.Context()).RequestID)
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Price book write failed", err)
		return
	}
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Committed change awaits configuration refresh; reload before retrying", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"version": version, "source": priceBookSource(s.config.Load()), "prices": c.PriceBook})
}

func (s *Server) priceBookHistory(w http.ResponseWriter, r *http.Request) {
	if !s.priceBookReady(w, r, false) {
		return
	}
	before := int64(0)
	limit := 20
	var err error
	if q := r.URL.Query().Get("before_version"); q != "" {
		before, err = strconv.ParseInt(q, 10, 64)
		if err != nil || before < 1 {
			problem(w, 400, "invalid_pagination", "before_version must be positive")
			return
		}
	}
	if q := r.URL.Query().Get("limit"); q != "" {
		limit, err = strconv.Atoi(q)
		if err != nil || limit < 1 || limit > 100 {
			problem(w, 400, "invalid_pagination", "limit must be 1–100")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	items, err := s.store.PriceBookHistory(ctx, before, limit+1)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Price history unavailable", err)
		return
	}
	more := len(items) > limit
	if more {
		items = items[:limit]
	}
	next := int64(0)
	if more {
		next = items[len(items)-1].Version
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "has_more": more, "next_before_version": next})
}

func (s *Server) priceBookRevision(w http.ResponseWriter, r *http.Request) {
	if !s.priceBookReady(w, r, false) {
		return
	}
	v, err := strconv.ParseInt(r.PathValue("version"), 10, 64)
	if err != nil || v < 1 {
		problem(w, 400, "invalid_version", "Positive revision required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	revision, err := s.store.PriceBookRevision(ctx, v)
	if errors.Is(err, store.ErrPriceRevisionNotFound) {
		problem(w, 404, "revision_not_found", "Price book revision not found")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Price history unavailable", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(revision)
}

func decodePriceBook(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(dst) != nil || d.Decode(new(any)) != io.EOF {
		problem(w, 400, "invalid_request", "Invalid JSON or price book exceeds 4 MiB")
		return false
	}
	return true
}
