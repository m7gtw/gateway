package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"time"
)

func (s *Server) entitlementsEnabled(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	session, ok := s.readSession(r)
	if !ok || session.Role != "admin" {
		problem(w, 403, "role_forbidden", "Global administrator required")
		return false
	}
	if !s.current(r).Features["entitlement_management"] || !s.current(r).Features["plan_entitlements"] {
		problem(w, 404, "feature_disabled", "Plan entitlement management is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Entitlement storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}
func (s *Server) listEntitlements(w http.ResponseWriter, r *http.Request) {
	if !s.entitlementsEnabled(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	catalog, err := s.store.Entitlements(ctx, s.current(r).EntitlementPolicy())
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Entitlement catalog unavailable", err)
		return
	}
	classification, e := config.CompiledEnterpriseCatalog()
	if e != nil {
		s.fail(w, r, 503, "license_unavailable", "Feature classification unavailable", e)
		return
	}
	available := s.current(r).LicenseView(time.Now()).EnterpriseAvailable
	for i := range catalog.FeatureCatalog {
		_, catalog.FeatureCatalog[i].Enterprise = classification.Features[catalog.FeatureCatalog[i].ID]
		catalog.FeatureCatalog[i].LicenseAvailable = !catalog.FeatureCatalog[i].Enterprise || available
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(catalog)
}

type entitlementMutation struct {
	BaseFingerprint string                  `json:"base_fingerprint"`
	Version         *int64                  `json:"version"`
	Plan            *config.EntitlementPlan `json:"plan,omitempty"`
	Binding         *config.TeamPlanBinding `json:"binding,omitempty"`
	ID              string                  `json:"id,omitempty"`
	TeamID          string                  `json:"team_id,omitempty"`
}

func (s *Server) putEntitlementPlan(w http.ResponseWriter, r *http.Request) {
	s.changeEntitlement(w, r, true, false)
}
func (s *Server) revertEntitlementPlan(w http.ResponseWriter, r *http.Request) {
	s.changeEntitlement(w, r, true, true)
}
func (s *Server) putTeamEntitlement(w http.ResponseWriter, r *http.Request) {
	s.changeEntitlement(w, r, false, false)
}
func (s *Server) revertTeamEntitlement(w http.ResponseWriter, r *http.Request) {
	s.changeEntitlement(w, r, false, true)
}
func (s *Server) changeEntitlement(w http.ResponseWriter, r *http.Request, plan, revert bool) {
	if !s.entitlementsEnabled(w, r, true) {
		return
	}
	var input entitlementMutation
	if !decodeEntitlementMutation(w, r, &input, plan, revert) {
		return
	}
	if input.Version == nil || *input.Version < 0 {
		problem(w, 400, "invalid_entitlement", "A nonnegative entity version is required")
		return
	}
	base := s.current(r).EntitlementPolicy()
	if input.BaseFingerprint != base.Fingerprint() {
		problem(w, 409, "base_changed", "YAML entitlement base changed; reload and review")
		return
	}
	var p config.EntitlementPlan
	var b config.TeamPlanBinding
	if plan {
		if input.Binding != nil || input.TeamID != "" || revert && input.Plan != nil || !revert && input.ID != "" {
			problem(w, 400, "invalid_entitlement", "Unexpected fields for plan mutation")
			return
		}
		if revert {
			p.ID = input.ID
		} else if input.Plan != nil {
			p = *input.Plan
			p.Rights = append([]string{}, p.Rights...)
		} else {
			problem(w, 400, "invalid_entitlement", "Plan is required")
			return
		}
		if !config.ValidEntitlementID(p.ID) || !revert && p.Validate() != nil {
			problem(w, 400, "invalid_entitlement", "Invalid plan ID, name or explicit rights")
			return
		}
	} else {
		if input.Plan != nil || input.ID != "" || revert && input.Binding != nil || !revert && input.TeamID != "" {
			problem(w, 400, "invalid_entitlement", "Unexpected fields for team mutation")
			return
		}
		if revert {
			b.TeamID = input.TeamID
		} else if input.Binding != nil {
			b = *input.Binding
		} else {
			problem(w, 400, "invalid_entitlement", "Team binding is required")
			return
		}
		if !config.ValidEntitlementTeamID(b.TeamID) || !revert && b.Validate() != nil {
			problem(w, 400, "invalid_entitlement", "Invalid team or plan ID")
			return
		}
	}
	session, _ := s.readSession(r)
	ctx, cancel, ready := s.entitlementWriteContext(w, r)
	if !ready {
		return
	}
	defer cancel()
	var err error
	if plan {
		_, err = s.store.SetEntitlementPlan(ctx, base, p, *input.Version, revert, session.UserID, requestIDOf(r))
	} else {
		_, err = s.store.SetTeamEntitlement(ctx, base, b, *input.Version, revert, session.UserID, requestIDOf(r))
	}
	switch {
	case errors.Is(err, store.ErrEntitlementLicense):
		problem(w, 403, "license_read_only", "New enterprise plan grants require a valid license")
	case errors.Is(err, store.ErrConflict), errors.Is(err, store.ErrEntitlementReferenced), errors.Is(err, store.ErrEntitlementLimit), errors.Is(err, store.ErrEntitlementUnavailable):
		problem(w, 409, "entitlement_conflict", "Version, reference or capacity conflict; reload and review")
	case errors.Is(err, store.ErrTeamForbidden):
		problem(w, 403, "role_forbidden", "Global administrator required")
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "not_found", "Active team or entitlement override unavailable")
	case err != nil:
		s.fail(w, r, 503, "storage_unavailable", "Entitlement could not be saved", err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
