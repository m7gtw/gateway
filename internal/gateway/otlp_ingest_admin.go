package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The OTLP ingest settings: the effective policy with the source
// of each value, the YAML base, the runtime override, and the issue codes
// the ingest records. PUT replaces the policy as a whole at the
// configuration version the editor read; DELETE returns to the YAML.

func (s *Server) otlpIngestRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/otlp-ingest/settings", s.getOTLPIngestSettings)
	mux.HandleFunc("PUT /api/admin/otlp-ingest/settings", s.putOTLPIngestSettings)
	mux.HandleFunc("DELETE /api/admin/otlp-ingest/settings", s.revertOTLPIngestSettings)
	mux.HandleFunc("GET /api/admin/evaluations/retention", s.resultRetentionStatus)
}

func (s *Server) otlpSettingsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features[otlpIngestFlag] {
		problem(w, 404, "feature_disabled", "OTLP ingest is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

func (s *Server) getOTLPIngestSettings(w http.ResponseWriter, r *http.Request) {
	if !s.otlpSettingsReady(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.controlMu.Lock()
	c, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	adminJSONResponse(w, map[string]any{"version": version, "otlp_ingest": c.OTLPIngest.Effective(), "override": c.OTLPIngest.Override(), "yaml": s.base.OTLPIngest.Base(), "sources": c.OTLPIngest.Sources(),
		"endpoint": "/v1/traces", "encodings": []string{"application/x-protobuf", "application/json"}, "subkinds": otlpAppSubkinds, "issue_codes": otlpIssueCatalog,
		"transcript_ingest": c.Features[agentTranscriptIngestFlag], "restart_required": false, "applies_to": "next_request"})
}

func (s *Server) putOTLPIngestSettings(w http.ResponseWriter, r *http.Request) {
	s.writeOTLPIngestSettings(w, r, false)
}

func (s *Server) revertOTLPIngestSettings(w http.ResponseWriter, r *http.Request) {
	s.writeOTLPIngestSettings(w, r, true)
}

func (s *Server) writeOTLPIngestSettings(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.otlpSettingsReady(w, r, true) {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 8<<10)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for name := range fields {
		if name != "version" && (revert || name != "otlp_ingest") {
			problem(w, 400, "invalid_otlp_ingest_settings", "OTLP ingest settings take version and, for PUT, the whole otlp_ingest policy")
			return
		}
	}
	var input struct {
		Version    *int64                   `json:"version"`
		OTLPIngest *config.OTLPIngestPolicy `json:"otlp_ingest"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		problem(w, 400, "invalid_otlp_ingest_settings", "Invalid OTLP ingest settings: "+otlpSettingsError(err))
		return
	}
	if input.Version == nil || *input.Version < 0 || !revert && input.OTLPIngest == nil {
		problem(w, 400, "invalid_otlp_ingest_settings", "Version required; PUT requires the whole otlp_ingest policy; DELETE accepts version only")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.controlMu.Lock()
	base, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	if version != *input.Version {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	candidate, err := cloneConfig(base)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	if candidate.OTLPIngest, err = s.base.OTLPIngest.WithPolicy(input.OTLPIngest); err != nil {
		problem(w, 400, "invalid_otlp_ingest_settings", "Invalid OTLP ingest settings: "+err.Error())
		return
	}
	if err = candidate.ValidateCandidate(); err != nil {
		problem(w, 400, "invalid_otlp_ingest_settings", "OTLP ingest settings are not valid within the configuration")
		return
	}
	actor, _ := s.readSession(r)
	_, err = s.store.SetOTLPIngestPolicy(store.WithAuditActor(ctx, actor.UserID), input.OTLPIngest, *input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if errors.Is(err, store.ErrOTLPIngestPolicyNotFound) {
		problem(w, 404, "not_found", "No OTLP ingest settings override exists")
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

// otlpSettingsError keeps a validation message, which names only settings
// and bounds, and hides decoder internals.
func otlpSettingsError(err error) string {
	msg := err.Error()
	if strings.HasPrefix(msg, "otlp_ingest.") || strings.HasPrefix(msg, "otlp ingest") || strings.HasPrefix(msg, "unknown otlp ingest") {
		return msg
	}
	return "otlp_ingest must be one object with every setting"
}

// resultRetentionStatus answers GET /evaluations/retention: whether the
// evaluation result retention runs, its window and its last pass.
func (s *Server) resultRetentionStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	c := s.current(r)
	if !c.Features[resultRetentionFlag] {
		problem(w, 404, "feature_disabled", "Evaluation result retention is disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Evaluation storage unavailable", errNoStorage)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	st, err := s.store.ResultRetentionStatus(ctx)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Evaluation result retention unavailable", err)
		return
	}
	days, source := s.resultRetentionDays(ctx, c)
	adminJSONResponse(w, map[string]any{"enabled": c.Features["metadata_retention"] && days > 0, "retain_days": days, "retain_days_source": source, "state": st,
		"kept": []string{"human annotations", "results of traces with an annotation, a review queue item or a dataset item", "datasets and their items", "runs still running"}})
}
