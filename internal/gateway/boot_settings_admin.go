package gateway

import (
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"reflect"
	"time"
)

// AdoptBootSettings is a trusted startup-only boundary, before listeners and
// control synchronization start. It clones both snapshots, consumes one
// validated desired/feature snapshot, and never re-reads environment values.
// Besides the HTTP settings it adopts the stored database step bounds
// (adoptDatabaseStepBounds).
func (s *Server) AdoptBootSettings() (config.ServerConfig, error) {
	s.controlMu.Lock()
	defer s.controlMu.Unlock()
	if s.bootSettingsOwned {
		return config.ServerConfig{}, errors.New("HTTP boot settings already adopted")
	}
	current := s.config.Load()
	var policy *config.HTTPBootPolicy
	if current.Features["boot_settings_management"] {
		policy = s.bootSettingsDesired
	}
	selected, err := s.base.Server.SelectHTTPBootPolicy(policy)
	if err != nil {
		return config.ServerConfig{}, err
	}
	base, err := cloneConfig(s.base)
	if err != nil {
		return config.ServerConfig{}, err
	}
	next, err := cloneConfig(current)
	if err != nil {
		return config.ServerConfig{}, err
	}
	base.Server, next.Server = selected, selected
	if err := s.adoptDatabaseStepBounds(current.Features["boot_settings_management"], base, next); err != nil {
		return config.ServerConfig{}, err
	}
	if err := s.publishProviderNetworkSnapshot(next); err != nil {
		return config.ServerConfig{}, err
	}
	s.setBase(base)
	s.bootSettingsOwned = true
	return selected, nil
}
func validateBootSettingsCandidate(base *config.Config, p *config.HTTPBootPolicy) error {
	if p == nil {
		return nil
	}
	candidate, err := cloneConfig(base)
	if err != nil {
		return err
	}
	candidate.Server = p.ProspectiveServer(candidate.Server)
	return candidate.ValidateCandidate()
}
func (s *Server) bootSettingsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["boot_settings_management"] {
		problem(w, 404, "feature_disabled", "Restart settings management is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

// legacyBootPolicy is a restart DTO policy or sources member before metadata
// V25: exactly the three durations, in their original order.
type legacyBootPolicy struct {
	ReadTimeout       string `json:"read_timeout"`
	ReadHeaderTimeout string `json:"read_header_timeout"`
	IdleTimeout       string `json:"idle_timeout"`
}

func bootStateForCatalog(version int, policy *config.HTTPBootPolicy, sources *config.HTTPBootSources) (any, any) {
	if policy == nil || sources == nil {
		return nil, nil
	}
	if version >= config.ListenBacklogCatalogVersion {
		return policy, sources
	}
	return legacyBootPolicy{policy.ReadTimeout, policy.ReadHeaderTimeout, policy.IdleTimeout}, legacyBootPolicy{sources.ReadTimeout, sources.ReadHeaderTimeout, sources.IdleTimeout}
}

// legacyPending compares the projected (three-member) views a console built
// before the backlog sees.
func legacyPending(desired, desiredSources, applied, appliedSources any) bool {
	return !reflect.DeepEqual(desired, applied) || !reflect.DeepEqual(desiredSources, appliedSources)
}

func (s *Server) getBootSettings(w http.ResponseWriter, r *http.Request) {
	// The backlog members are opt-in with parameter_catalog_version>=25, the
	// version that defines them; a console built before them keeps its shape.
	if !s.bootSettingsReady(w, r, false) {
		return
	}
	catalogVersion, validCatalogVersion := parameterCatalogVersion(r.URL.RawQuery)
	if !validCatalogVersion {
		problem(w, 400, "invalid_request", "parameter_catalog_version must be a supported version and appear once")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.controlMu.Lock()
	c := s.config.Load()
	if !c.Features["boot_settings_management"] {
		s.controlMu.Unlock()
		problem(w, 404, "feature_disabled", "Restart settings management is disabled")
		return
	}
	var desired, applied *config.HTTPBootPolicy
	var desiredSources, appliedSources *config.HTTPBootSources
	var pending *bool
	if s.bootSettingsOwned {
		selected, err := s.base.Server.SelectHTTPBootPolicy(s.bootSettingsDesired)
		if err == nil {
			desired, desiredSources = selected.HTTPBootState()
			applied, appliedSources = c.Server.HTTPBootState()
			if desired != nil && applied != nil {
				value := *desired != *applied || *desiredSources != *appliedSources
				pending = &value
			}
		}
	}
	desiredView, desiredSourcesView := bootStateForCatalog(catalogVersion, desired, desiredSources)
	appliedView, appliedSourcesView := bootStateForCatalog(catalogVersion, applied, appliedSources)
	// Below the backlog's catalog version, pending covers only the members
	// the view shows: a console built before them recomputes pending from
	// what it sees and refuses a response whose flag it cannot explain
	// (a restart pending for the backlog alone). The new view compares all.
	if pending != nil && catalogVersion < config.ListenBacklogCatalogVersion {
		value := legacyPending(desiredView, desiredSourcesView, appliedView, appliedSourcesView)
		pending = &value
	}
	// The stored override is returned as stored: it names the backlog only
	// when one other than the default was saved, which older consoles must
	// not silently drop on their next save.
	view := map[string]any{"version": s.version.Load(), "process_instance_id": s.breakers.instanceID, "override": config.CloneHTTPBootPolicy(s.bootSettingsDesired), "desired": desiredView, "desired_sources": desiredSourcesView, "applied": appliedView, "applied_sources": appliedSourcesView, "pending_restart": pending, "restart_required": true}
	s.controlMu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(view)
}
func (s *Server) putBootSettings(w http.ResponseWriter, r *http.Request) {
	s.writeBootSettings(w, r, false)
}
func (s *Server) revertBootSettings(w http.ResponseWriter, r *http.Request) {
	s.writeBootSettings(w, r, true)
}
func (s *Server) writeBootSettings(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.bootSettingsReady(w, r, true) {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 4096)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for key := range fields {
		if key != "version" && (revert || key != "server") {
			problem(w, 400, "invalid_boot_settings", "Only canonical version and server fields are accepted")
			return
		}
	}
	var input struct {
		Version *int64                 `json:"version"`
		Server  *config.HTTPBootPolicy `json:"server"`
	}
	if !decodeAdminJSONBytes(w, raw, &input) {
		return
	}
	if input.Version == nil || *input.Version < 0 || (!revert && input.Server == nil) {
		problem(w, 400, "invalid_boot_settings", "Version required; PUT requires complete server policy, DELETE only version")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.controlMu.Lock()
	base, version, owned := s.config.Load(), s.version.Load(), s.bootSettingsOwned
	s.controlMu.Unlock()
	if !base.Features["boot_settings_management"] {
		problem(w, 404, "feature_disabled", "Restart settings management is disabled")
		return
	}
	if !owned {
		s.fail(w, r, 503, "boot_settings_unavailable", "No owned HTTP boot capture is available", errors.New("owned HTTP boot capture unavailable"))
		return
	}
	if version != *input.Version {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if input.Server != nil {
		stored := input.Server.Stored()
		input.Server = &stored
	}
	if err := validateBootSettingsCandidate(base, input.Server); err != nil {
		problem(w, 400, "invalid_boot_settings", "Restart policy is not valid within the configuration")
		return
	}
	actor, _ := s.readSession(r)
	_, err := s.store.SetBootSettings(store.WithAuditActor(ctx, actor.UserID), input.Server, *input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if errors.Is(err, store.ErrBootSettingsNotFound) {
		problem(w, 404, "not_found", "No restart policy override exists")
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
	w.WriteHeader(http.StatusNoContent)
}
