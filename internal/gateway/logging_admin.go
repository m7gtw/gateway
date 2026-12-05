package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// SetLoggingLevelController attaches only an owned handler's LevelVar. The
// gateway never changes process-global slog or guesses a custom logger's level.
func (s *Server) SetLoggingLevelController(controller *slog.LevelVar) {
	s.controlMu.Lock()
	defer s.controlMu.Unlock()
	s.loggingLevel = controller
	s.applyLoggingLevelLocked(s.config.Load())
}
func logMinimum(level string) slog.Level {
	switch level {
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
func (s *Server) applyLoggingLevelLocked(c *config.Config) {
	if s.loggingLevel != nil {
		s.loggingLevel.Set(logMinimum(c.Logging.EffectiveLevel()))
	}
}
func (s *Server) loggingReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["logging_management"] {
		problem(w, 404, "feature_disabled", "Logging management is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}
func (s *Server) getLogging(w http.ResponseWriter, r *http.Request) {
	if !s.loggingReady(w, r, false) {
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
	if !c.Features["logging_management"] {
		s.controlMu.Unlock()
		problem(w, 404, "feature_disabled", "Logging management is disabled")
		return
	}
	source := c.Logging.EffectiveSource()
	var applied, appliedSource *string
	if s.loggingLevel != nil && source != nil {
		level := strings.ToLower(s.loggingLevel.Level().String())
		// A retained custom controller can be changed by its trusted owner.
		// Never assign configuration provenance to a contradictory threshold.
		if config.ValidateLoggingLevel(level) == nil && level == c.Logging.EffectiveLevel() {
			applied = &level
			appliedSource = source
		}
	}
	view := map[string]any{"version": s.version.Load(), "override": c.Logging.RuntimeOverride(), "effective": map[string]any{"level": c.Logging.EffectiveLevel(), "source": source}, "applied": map[string]any{"level": applied, "source": appliedSource}, "restart_required": false}
	s.controlMu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(view)
}
func (s *Server) putLogging(w http.ResponseWriter, r *http.Request)    { s.writeLogging(w, r, false) }
func (s *Server) revertLogging(w http.ResponseWriter, r *http.Request) { s.writeLogging(w, r, true) }
func (s *Server) writeLogging(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.loggingReady(w, r, true) {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 4096)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for key := range fields {
		if key != "version" && (revert || key != "level") {
			problem(w, 400, "invalid_logging", "Logging fields must use exact canonical names for this mutation")
			return
		}
	}
	var input struct {
		Version *int64  `json:"version"`
		Level   *string `json:"level"`
	}
	if !decodeAdminJSONBytes(w, raw, &input) {
		return
	}
	if input.Version == nil || *input.Version < 0 || !revert && (input.Level == nil || config.ValidateLoggingLevel(*input.Level) != nil) {
		problem(w, 400, "invalid_logging", "Version required; PUT requires info, warn or error; DELETE accepts version only")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.controlMu.Lock()
	base, version, available := s.config.Load(), s.version.Load(), s.loggingLevel != nil
	s.controlMu.Unlock()
	if !base.Features["logging_management"] {
		problem(w, 404, "feature_disabled", "Logging management is disabled")
		return
	}
	if !available {
		s.fail(w, r, 503, "logging_controller_unavailable", "The logger has no owned runtime controller", errors.New("owned runtime logging controller unavailable"))
		return
	}
	if version != *input.Version {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	candidate, err := cloneConfig(base)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	candidate.Logging = s.base.Logging
	if !revert {
		candidate.Logging, err = candidate.Logging.WithRuntimeLevel(*input.Level)
		if err != nil {
			problem(w, 400, "invalid_logging", "Invalid logging minimum")
			return
		}
	}
	if err = candidate.Validate(); err != nil {
		problem(w, 400, "invalid_logging", "The logging policy is not valid within the configuration")
		return
	}
	actor, _ := s.readSession(r)
	_, err = s.store.SetLogging(store.WithAuditActor(ctx, actor.UserID), input.Level, *input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if errors.Is(err, store.ErrLoggingNotFound) {
		problem(w, 404, "not_found", "No logging override exists")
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
