package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

func (s *Server) featureWriteReady(w http.ResponseWriter, r *http.Request) bool {
	if !s.requireSession(w, r, true) {
		return false
	}
	if !s.current(r).Features["feature_management"] {
		problem(w, 404, "feature_disabled", "Feature management is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	if !config.RuntimeMutableFeature(r.PathValue("id")) {
		// A flag renamed before 1.0 is refused with its new id.
		if renamed, ok := config.RetiredFeatureID(r.PathValue("id")); ok {
			problem(w, 422, "immutable_feature", "Feature "+r.PathValue("id")+" was renamed to "+renamed)
			return false
		}
		problem(w, 422, "immutable_feature", "Unknown or startup-only feature")
		return false
	}
	return true
}

func decodeFeatureWrite(w http.ResponseWriter, r *http.Request, output any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(output); err != nil {
		problem(w, 400, "invalid_request", "Invalid feature payload")
		return false
	}
	if err := d.Decode(new(any)); !errors.Is(err, io.EOF) {
		problem(w, 400, "invalid_request", "Unexpected trailing JSON")
		return false
	}
	return true
}

func (s *Server) setFeature(w http.ResponseWriter, r *http.Request) {
	if !s.featureWriteReady(w, r) {
		return
	}
	var input struct {
		Version *int64 `json:"version"`
		Enabled *bool  `json:"enabled"`
	}
	if !decodeFeatureWrite(w, r, &input) {
		return
	}
	if input.Version == nil || input.Enabled == nil {
		problem(w, 400, "invalid_request", "version and enabled are required")
		return
	}
	s.writeFeature(w, r, *input.Version, input.Enabled)
}

func (s *Server) revertFeature(w http.ResponseWriter, r *http.Request) {
	if !s.featureWriteReady(w, r) {
		return
	}
	var input struct {
		Version *int64 `json:"version"`
	}
	if !decodeFeatureWrite(w, r, &input) {
		return
	}
	if input.Version == nil {
		problem(w, 400, "invalid_request", "version is required")
		return
	}
	s.writeFeature(w, r, *input.Version, nil)
}

func (s *Server) writeFeature(w http.ResponseWriter, r *http.Request, expectedVersion int64, enabled *bool) {
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.failAs(w, r, "feature_refresh_failed", 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	if expectedVersion != s.version.Load() {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	id := r.PathValue("id")
	s.controlMu.Lock()
	overrides := maps.Clone(s.featureOverrides)
	s.controlMu.Unlock()
	_, overridden := overrides[id]
	if enabled == nil && !overridden {
		problem(w, 404, "feature_override_not_found", "Feature has no console override")
		return
	}
	c, err := cloneConfig(s.config.Load())
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	c.Features = maps.Clone(s.base.Features)
	c.CloneFeatureAvailabilityFrom(s.base)
	if enabled == nil {
		delete(overrides, id)
	} else {
		if overrides == nil {
			overrides = map[string]bool{}
		}
		overrides[id] = *enabled
	}
	c.ApplyFeatureOverrides(overrides)
	if err := c.ValidateCandidate(); err != nil {
		problem(w, 422, "invalid_feature_combination", err.Error())
		return
	}
	// Turning a data-integrity flag away from its safe value is announced;
	// the change itself stays the operator's.
	if safe, ok := config.IntegritySafeValue(id); ok && c.Features[id] != safe {
		s.log.WarnContext(r.Context(), "feature_integrity_risk", "feature", id, "detail", config.IntegrityWarnings(c))
	}
	classification, e := config.CompiledEnterpriseCatalog()
	if e != nil {
		s.fail(w, r, 503, "license_unavailable", "Enterprise policy unavailable", e)
		return
	}
	if len(classification.Features) > 0 {
		current := s.config.Load()
		ctx = store.WithEntitlementGrantGuard(ctx, entitlementLicenseGuard(current, classification))
		ctx = store.WithEntitlementGrantVersion(ctx, expectedVersion, current.License.Trial.LicenseID, enterpriseRights(classification)...)
		before, after := []string{}, []string{}
		if current.Features[id] {
			before = append(before, id)
		}
		if c.FeatureRequested(id) {
			after = append(after, id)
		}
		if (id == "plan_entitlements" || id == "feature_plan_entitlements" || id == "organization_plan_entitlements") && current.Features[id] && !c.Features[id] {
			before = []string{}
			after = config.EntitlementRights()
		}
		copy := c.EntitlementPolicy()
		if !c.Features["plan_entitlements"] {
			copy = config.PlanEntitlementsConfig{}
		}
		baseline := &copy
		ctx = store.WithFeatureGrantCandidate(ctx, baseline, before, after, classifiedActiveFeatures(c, classification)...)
	}
	version, err := s.store.SetFeatureOverride(ctx, id, enabled, expectedVersion, telemetry.FromContext(r.Context()).RequestID)
	switch {
	case errors.Is(err, store.ErrEntitlementLicense):
		problem(w, 403, "license_read_only", "New enterprise activation requires a valid license")
		return
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	case errors.Is(err, store.ErrFeatureNotFound):
		problem(w, 404, "feature_override_not_found", "Feature has no console override")
		return
	case err != nil:
		s.failAs(w, r, "feature_update_failed", 503, "storage_unavailable", "Feature update failed", err, slog.String("feature", id))
		return
	}
	if err := s.RefreshControl(ctx); err != nil {
		s.failAs(w, r, "feature_refresh_failed", 503, "configuration_unavailable", "Configuration refresh failed", err, slog.String("feature", id))
		return
	}
	s.log.InfoContext(r.Context(), "admin_feature_updated", "feature", id, "enabled", c.FeatureRequested(id), "version", version, "request_id", telemetry.FromContext(r.Context()).RequestID)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"version": version, "id": id, "enabled": c.FeatureRequested(id)})
}

// FeatureRequirements reports the currently published configuration requirements.
func (s *Server) FeatureRequirements() map[string]config.FeatureRequirement {
	ctx, cancel := s.StartupStoreContext(context.Background())
	defer cancel()
	return s.featureRequirements(ctx, s.config.Load())
}

func (s *Server) featureRequirements(ctx context.Context, c *config.Config) map[string]config.FeatureRequirement {
	if s.store != nil && c.FeatureOn("plan_entitlements") {
		teamBound, organizationBound, err := s.store.PlanBindingStatus(ctx, c.EntitlementPolicy())
		if err == nil {
			return c.FeatureRequirementsWithPlanBindings(teamBound, organizationBound)
		}
		// A failed lookup cannot establish that no persisted binding exists.
		return c.FeatureRequirementsWithoutPlanBindingStatus()
	}
	return c.FeatureRequirements()
}
