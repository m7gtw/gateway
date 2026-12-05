package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Provider discounts and margins are money settings: the YAML is
// the base and a versioned, audited PostgreSQL override replaces the whole
// block, like the resilience policy. A valuation captures the adjustments
// in its rate snapshot, so a change only affects events valued afterwards.
func (s *Server) costAdjustmentsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["cost_adjustments"] {
		problem(w, 404, "feature_disabled", "Cost adjustments are disabled")
		return false
	}
	if s.store == nil && write {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

func costAdjustmentsSource(c *config.Config) string {
	if c.CostAdjustmentsSource == "console" || c.CostAdjustmentsSource == "yaml" {
		return c.CostAdjustmentsSource
	}
	if len(c.CostAdjustments.Discounts) == 0 && len(c.CostAdjustments.Margins) == 0 {
		return "default"
	}
	return "yaml"
}

func (s *Server) getCostAdjustments(w http.ResponseWriter, r *http.Request) {
	if !s.costAdjustmentsReady(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if s.store != nil {
		if err := s.RefreshControl(ctx); err != nil {
			s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
			return
		}
	}
	s.controlMu.Lock()
	c, version := s.config.Load(), s.version.Load()
	ignored, _ := s.costOverrideIgnored.Load().(string)
	s.controlMu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"version": version, "source": costAdjustmentsSource(c), "cost_adjustments": nonNilAdjustments(c.CostAdjustments), "base": nonNilAdjustments(s.base.CostAdjustments), "override_ignored": ignored, "editable": s.store != nil})
}

// nonNilAdjustments answers both maps, empty rather than absent (the
// config type omits empty ones), so a client reads "no adjustment" without
// a special case.
func nonNilAdjustments(a config.CostAdjustments) map[string]any {
	discounts, margins := a.Discounts, a.Margins
	if discounts == nil {
		discounts = map[string]float64{}
	}
	if margins == nil {
		margins = map[string]config.CostMargin{}
	}
	return map[string]any{"discounts": discounts, "margins": margins}
}

func (s *Server) putCostAdjustments(w http.ResponseWriter, r *http.Request) {
	s.writeCostAdjustments(w, r, false)
}

func (s *Server) revertCostAdjustments(w http.ResponseWriter, r *http.Request) {
	s.writeCostAdjustments(w, r, true)
}

func (s *Server) writeCostAdjustments(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.costAdjustmentsReady(w, r, true) {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 64<<10)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for key := range fields {
		if key != "version" && (revert || key != "cost_adjustments") {
			problem(w, 400, "invalid_cost_adjustments", "Use canonical version and cost_adjustments fields")
			return
		}
	}
	var input struct {
		Version *int64 `json:"version"`
	}
	if json.Unmarshal(fields["version"], &input.Version) != nil || input.Version == nil || *input.Version < 0 {
		problem(w, 400, "invalid_cost_adjustments", "Nonnegative version is required")
		return
	}
	var value *config.CostAdjustments
	if !revert {
		decoded, err := config.DecodeCostAdjustments(fields["cost_adjustments"])
		if err != nil {
			problem(w, 400, "invalid_cost_adjustments", "A canonical cost adjustments object is required")
			return
		}
		value = &decoded
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.controlMu.Lock()
	current, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	if version != *input.Version {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	candidate, err := cloneConfig(current)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	candidate.CostAdjustments = s.base.CostAdjustments
	if !revert {
		candidate.CostAdjustments = *value
	}
	if err = candidate.Validate(); err != nil {
		problem(w, 422, "invalid_cost_adjustments", err.Error())
		return
	}
	actor, _ := s.readSession(r)
	_, err = s.store.SetCostAdjustments(store.WithAuditActor(ctx, actor.UserID), value, *input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if errors.Is(err, store.ErrCostAdjustmentsNotFound) {
		problem(w, 404, "not_found", "No cost adjustments override exists")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration update unavailable", err)
		return
	}
	if err = s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_sync_pending", "Update committed; refresh configuration before retrying", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
