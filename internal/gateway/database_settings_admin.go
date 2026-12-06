package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The database settings: the three step bounds (admission_timeout,
// admin_timeout, background_timeout), editable from the API and the console
// with boot_settings_management, saved in the database now and adopted by
// each replica at its next restart; and the pool's lock_timeout and
// connection shares, read-only (they shape the pool when it opens, before
// any stored value can be read). Every row says reload_to_apply: true.

// databaseSettingsStep is the own bound of this API's database steps.
const databaseSettingsStep = 5 * time.Second

func (s *Server) databaseSettingsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	c := s.current(r)
	if !c.Features["boot_settings_management"] && (write || !c.Features["boot_settings_view"]) {
		problem(w, 404, "feature_disabled", "Database settings management is disabled")
		return false
	}
	if write && s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

func (s *Server) getDatabaseSettings(w http.ResponseWriter, r *http.Request) {
	if !s.databaseSettingsReady(w, r, false) {
		return
	}
	if s.store != nil {
		ctx, cancel := s.adminStoreContext(r.Context(), databaseSettingsStep)
		defer cancel()
		if err := s.RefreshControl(ctx); err != nil {
			s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
			return
		}
	}
	s.writeDatabaseSettings(w)
}

// writeDatabaseSettings answers the view of this process: what it applies,
// what its next restart applies and the cross-checks of both.
func (s *Server) writeDatabaseSettings(w http.ResponseWriter) {
	s.controlMu.Lock()
	c := s.config.Load()
	manage := c.Features["boot_settings_management"]
	var override *config.DatabaseStepBounds
	if s.databaseBoundsDesired != nil {
		v := *s.databaseBoundsDesired
		override = &v
	}
	version := s.version.Load()
	ignored := s.databaseBoundsIgnored
	s.controlMu.Unlock()
	view := c.Storage.Database.SettingsView(override, manage)
	if ignored {
		// A stored override this release refuses is left out: the next
		// restart applies the YAML. Saving a valid value (or DELETE)
		// replaces it.
		view.DesiredWarnings = append(view.DesiredWarnings, config.DatabaseBoundWarning{Check: "stored_override_invalid", Setting: "storage.database.admission_timeout, admin_timeout, background_timeout", Value: "saved", Bound: "this release's range", BoundValue: "250ms-30s"})
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"version": version, "process_instance_id": s.breakers.instanceID, "manageable": manage, "override": override, "settings": view.Settings, "warnings": view.Warnings, "desired_warnings": view.DesiredWarnings, "pending_restart": view.PendingRestart, "restart_required": true})
}

func (s *Server) putDatabaseSettings(w http.ResponseWriter, r *http.Request) {
	s.saveDatabaseSettings(w, r, false)
}

func (s *Server) revertDatabaseSettings(w http.ResponseWriter, r *http.Request) {
	s.saveDatabaseSettings(w, r, true)
}

// saveDatabaseSettings stores (PUT, the three bounds together) or removes
// (DELETE) the override under the configuration version the caller read.
// Nothing changes in a running process: the response's rows show the value
// applied now and the desired one, with pending_restart.
func (s *Server) saveDatabaseSettings(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.databaseSettingsReady(w, r, true) {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 4096)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for key := range fields {
		if key != "version" && (revert || key != "database") {
			problem(w, 400, "invalid_database_settings", "Only version and database fields are accepted; DELETE takes only version")
			return
		}
	}
	var input struct {
		Version  *int64                     `json:"version"`
		Database *config.DatabaseStepBounds `json:"database"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil {
		problem(w, 400, "invalid_database_settings", "Unknown or malformed field; database takes admission_timeout, admin_timeout and background_timeout")
		return
	}
	if input.Version == nil || *input.Version < 0 || (!revert && input.Database == nil) {
		problem(w, 400, "invalid_database_settings", "Version required; PUT requires admission_timeout, admin_timeout and background_timeout")
		return
	}
	if input.Database != nil {
		if err := input.Database.Validate(); err != nil {
			problem(w, 400, "invalid_database_settings", err.Error())
			return
		}
	}
	ctx, cancel := s.adminStoreContext(r.Context(), databaseSettingsStep)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.controlMu.Lock()
	manage, version := s.config.Load().Features["boot_settings_management"], s.version.Load()
	s.controlMu.Unlock()
	if !manage {
		problem(w, 404, "feature_disabled", "Database settings management is disabled")
		return
	}
	if version != *input.Version {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	actor, _ := s.readSession(r)
	_, err := s.store.SetDatabaseSettings(store.WithAuditActor(ctx, actor.UserID), input.Database, *input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if errors.Is(err, store.ErrDatabaseSettingsNotFound) {
		problem(w, 404, "not_found", "No database settings override exists")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration update unavailable", err)
		return
	}
	if err = s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_sync_pending", "Update committed; reload before retrying", err)
		return
	}
	s.writeDatabaseSettings(w)
}
