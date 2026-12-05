package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Routing versions (routing_versions). Each model save through the
// console or API records the saved alias as an immutable version. A
// rollback restores one version as a new save: it is replayed through the
// ordinary PUT /api/admin/models/{id} handler with the same session, so the
// permission, license, GitOps ownership, validation, CAS and audit checks
// of a save all apply, and the audit row says model.rollback.

type routingRollbackKey struct{}

// routingVersionWrite is the marker a model save passes to the store: a
// rollback replayed by rollbackRoutingVersion, or an ordinary save.
func routingVersionWrite(r *http.Request, previous *config.Model) store.RoutingVersionWrite {
	if from, ok := r.Context().Value(routingRollbackKey{}).(int64); ok {
		return store.RoutingVersionWrite{Source: store.RoutingVersionRollback, RolledBackFrom: from, Previous: previous}
	}
	return store.RoutingVersionWrite{Source: store.RoutingVersionSave, Previous: previous}
}

func (s *Server) routingVersionsEnabled(w http.ResponseWriter, r *http.Request) bool {
	c := s.current(r)
	if !c.Features["routing_versions"] || !c.Features["admin_model_editor"] {
		problem(w, 404, "feature_disabled", "Routing versions are disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Routing versions need PostgreSQL", errNoStorage)
		return false
	}
	return true
}

// listRoutingVersions answers the newest versions of one alias first.
func (s *Server) listRoutingVersions(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) || !s.routingVersionsEnabled(w, r) {
		return
	}
	id := r.PathValue("id")
	if id == "" || len(id) > 256 {
		problem(w, 400, "invalid_model", "Invalid model ID")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	items, err := s.store.ListRoutingVersions(ctx, id)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Routing versions could not be read", err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, 200, map[string]any{"items": items, "retained": store.MaxRoutingVersions})
}

// rollbackRoutingVersion saves version {version} of the alias again.
func (s *Server) rollbackRoutingVersion(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, true) || !s.routingVersionsEnabled(w, r) {
		return
	}
	id := r.PathValue("id")
	version, err := strconv.ParseInt(r.PathValue("version"), 10, 64)
	if id == "" || len(id) > 256 || err != nil || version < 1 {
		problem(w, 400, "invalid_routing_version", "Invalid model ID or routing version")
		return
	}
	var input struct {
		Version *int64 `json:"version"`
	}
	if !decodeAdminJSON(w, r, &input, 4<<10) {
		return
	}
	if input.Version == nil {
		problem(w, 400, "invalid_request", "version (the configuration version you saw) is required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	model, err := s.store.RoutingVersionBody(ctx, id, version)
	cancel()
	if errors.Is(err, store.ErrRoutingVersionNotFound) {
		problem(w, 404, "routing_version_not_found", "No such routing version for this model")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Routing version could not be read", err)
		return
	}
	if model.ID != id {
		problem(w, 409, "routing_version_mismatch", "The stored version names another model")
		return
	}
	handler, _ := s.self.Load().(http.Handler)
	if handler == nil {
		s.fail(w, r, 503, "internal_handler_unavailable", "Rollback is unavailable", errors.New("internal gateway handler is not installed"))
		return
	}
	body, err := json.Marshal(map[string]any{"version": *input.Version, "model": model})
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Rollback body could not be built", err)
		return
	}
	// The same session, cookies and CSRF header; only the rollback
	// marker, which no client can set, is added.
	replay := r.Clone(context.WithValue(r.Context(), routingRollbackKey{}, version))
	replay.Method = http.MethodPut
	replay.URL = &url.URL{Path: "/api/admin/models/" + id, RawPath: "/api/admin/models/" + url.PathEscape(id)}
	replay.RequestURI = ""
	replay.Body = readCloser{bytes.NewReader(body)}
	replay.ContentLength = int64(len(body))
	replay.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(w, replay)
}

type readCloser struct{ *bytes.Reader }

func (readCloser) Close() error { return nil }
