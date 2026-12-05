package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// unpublishModelHub is intentionally narrower than model replacement/revert.
// License expiry may not trap public metadata, but this recovery can change no
// route, target, policy, title, tag or operational flag.
func (s *Server) unpublishModelHub(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, true) {
		return
	}
	c := s.current(r)
	if !c.Features["admin_model_editor"] || !c.Features["public_model_hub"] {
		problem(w, 404, "feature_disabled", "Public model publication management is disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return
	}
	raw, ok := readAdminJSONObject(w, r, 1024)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	if len(fields) != 1 || fields["version"] == nil {
		problem(w, 400, "invalid_request", "Only the canonical version field is accepted")
		return
	}
	var input struct {
		Version *int64 `json:"version"`
	}
	if !decodeAdminJSONBytes(w, raw, &input) {
		return
	}
	if input.Version == nil || *input.Version < 0 {
		problem(w, 400, "invalid_version", "A nonnegative version is required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	// Couple the model to the exact version being authorized. A future guessed
	// version must not wait for a different writer and overwrite its targets.
	s.controlMu.Lock()
	capturedVersion := s.version.Load()
	if *input.Version != capturedVersion {
		s.controlMu.Unlock()
		problem(w, 409, "version_conflict", "Configuration changed; reload before unpublishing")
		return
	}
	candidate, err := cloneConfig(s.config.Load())
	s.controlMu.Unlock()
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	var model *config.Model
	for i := range candidate.Models {
		if candidate.Models[i].ID == r.PathValue("id") {
			model = &candidate.Models[i]
			break
		}
	}
	if model == nil || model.Hub == nil || !model.Hub.Published {
		problem(w, 404, "publication_not_found", "Active publication not found")
		return
	}
	model.Hub.Published = false
	if err = candidate.ValidateCandidate(); err != nil {
		problem(w, 422, "invalid_model", "Publication cannot be updated within the current configuration")
		return
	}
	version, err := s.store.UpsertModel(ctx, *model, capturedVersion, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before unpublishing")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Publication could not be removed", err)
		return
	}
	if err = s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.log.InfoContext(r.Context(), "admin_model_unpublished", "model", model.ID, "version", version)
	corekit.WriteManagedJSON(w, 200, map[string]any{"version": version})
}
