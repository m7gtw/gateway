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

// m7 ai's model settings: ask_ai.model, the default, and
// ask_ai.models, the allowed aliases. YAML is the base; the console and this
// API replace the block whole with a versioned, audited override that every
// replica picks up on its next control refresh. Gateway-wide by decision:
// models are shared infrastructure, so is the choice of which ones m7 ai uses.

func (s *Server) askAISettingsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["ask_ai"] {
		problem(w, 404, "feature_disabled", "m7 ai is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

// askAISettingsView is the GET answer: what is set, where it came from, what
// it resolves to and which models could be chosen.
func (s *Server) askAISettingsView(c *config.Config, version int64) map[string]any {
	source := c.AskAISource
	if source == "" {
		source = "default"
		if !s.base.AskAI.Zero() {
			source = "yaml"
		}
	}
	var override any
	if source == "console" {
		override = askAISettingsJSON(c.AskAI)
	}
	eligible := []string{}
	for i := range c.Models {
		if id := c.Models[i].ID; c.AskAIIneligible(id) == "" {
			eligible = append(eligible, id)
		}
	}
	return map[string]any{
		"version":          version,
		"settings":         askAISettingsJSON(c.AskAI),
		"yaml":             askAISettingsJSON(s.base.AskAI),
		"override":         override,
		"source":           source,
		"default_model":    c.AskAIDefaultModel(),
		"allowed_models":   c.AskAIModels(),
		"eligible_models":  eligible,
		"restart_required": false,
	}
}

func askAISettingsJSON(a config.AskAISettings) map[string]any {
	models := a.Models
	if models == nil {
		models = []string{}
	}
	return map[string]any{"model": a.Model, "models": models}
}

func (s *Server) getAskAISettings(w http.ResponseWriter, r *http.Request) {
	if !s.askAISettingsReady(w, r, false) {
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
	adminJSONResponse(w, s.askAISettingsView(c, version))
}

func (s *Server) putAskAISettings(w http.ResponseWriter, r *http.Request) {
	s.writeAskAISettings(w, r, false)
}

func (s *Server) revertAskAISettings(w http.ResponseWriter, r *http.Request) {
	s.writeAskAISettings(w, r, true)
}

func (s *Server) writeAskAISettings(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.askAISettingsReady(w, r, true) {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 64<<10)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for name := range fields {
		if name != "version" && (revert || name != "ask_ai") {
			problem(w, 400, "invalid_ask_ai_settings", "PUT takes version and ask_ai; DELETE takes version only")
			return
		}
	}
	var input struct {
		Version *int64                `json:"version"`
		AskAI   *config.AskAISettings `json:"ask_ai"`
	}
	if !decodeAdminJSONBytes(w, raw, &input) {
		return
	}
	if input.Version == nil || *input.Version < 0 || !revert && input.AskAI == nil {
		problem(w, 400, "invalid_ask_ai_settings", "Version required; PUT requires the complete ask_ai block (model and models)")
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
	if revert {
		candidate.AskAI = s.base.AskAI.Clone()
	} else {
		candidate.AskAI = input.AskAI.Clone()
	}
	// The ask_ai message names the model and why; it carries no secret.
	if err = candidate.ValidateAskAI(); err != nil {
		problem(w, 400, "invalid_ask_ai_settings", err.Error())
		return
	}
	if err = candidate.ValidateCandidate(); err != nil {
		problem(w, 400, "invalid_ask_ai_settings", "ask_ai is not valid within configuration")
		return
	}
	var value *config.AskAISettings
	if !revert {
		value = &candidate.AskAI
	}
	actor, _ := s.readSession(r)
	_, err = s.store.SetAskAISettings(store.WithAuditActor(ctx, actor.UserID), value, *input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if errors.Is(err, store.ErrAskAISettingsNotFound) {
		problem(w, 404, "not_found", "No ask_ai override exists")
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

// askAIConfigView is the ask_ai block of GET /config: the effective default
// and allowed models, limited to the models this view lists, so a scoped
// session learns no alias it cannot already see.
func askAIConfigView(c *config.Config, visible func(string) bool) map[string]any {
	models := []string{}
	for _, id := range c.AskAIModels() {
		if visible(id) {
			models = append(models, id)
		}
	}
	model := c.AskAIDefaultModel()
	if model == "" || !visible(model) {
		model = ""
		if len(models) > 0 {
			model = models[0]
		}
	}
	return map[string]any{"model": model, "models": models}
}
