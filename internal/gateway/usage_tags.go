package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"net/http"
	"strings"
	"time"
)

// Called once after identity/model/team/RPM admission and before durable receipt,
// cache lookup or upstream. The immutable request snapshot owns this taxonomy.
func (s *Server) captureUsageTags(w http.ResponseWriter, r *http.Request) bool {
	u := usageFor(r)
	if u != nil && u.tagsCaptured {
		return true
	}
	var values []string
	for name, headers := range r.Header {
		if strings.EqualFold(name, "X-Gateway-Tags") {
			values = append(values, headers...)
		}
	}
	c := s.current(r)
	if !c.Features["usage_tags"] {
		if len(values) > 0 {
			problem(w, 404, "feature_disabled", "Usage tag capture is disabled")
			return false
		}
		if u != nil {
			markShadowUsage(r, u, c)
			u.tagsCaptured = true
		}
		return true
	}
	if len(values) > 1 {
		problem(w, 400, "invalid_usage_tags", "Usage tags require one header containing a bounded JSON object")
		return false
	}
	var client map[string]string
	if len(values) == 1 {
		var err error
		client, err = config.ParseUsageTags([]byte(values[0]), config.MaxUsageTagPairs)
		if err != nil {
			problem(w, 400, "invalid_usage_tags", "Usage tags must use permitted names and values within the configured bounds")
			return false
		}
	}
	if u == nil {
		s.fail(w, r, 503, "usage_tags_unavailable", "Usage context is unavailable", errNoUsageContext)
		return false
	}
	scopeModel := u.model
	if scopeModel == "" {
		scopeModel = u.tagScopeModel
	}
	tags, sources, err := c.UsageTags.ResolveWithSources(usageTagScopeOf(c, u.team, u.keyID, scopeModel), client, c.Features["usage_tag_defaults"])
	if err != nil {
		problem(w, 400, "invalid_usage_tags", "Merged usage tags must use permitted names and values within the configured bounds")
		return false
	}
	u.tags = tags
	if c.Features["usage_tag_provenance"] {
		u.tagSources = sources
	}
	markShadowUsage(r, u, c)
	u.tagsCaptured = true
	return true
}

// markShadowUsage tags a shadow copy's usage: shadow=true, set by the
// gateway over any client value, so the copy is charged to the caller and
// told apart in the ledger and the request log.
func markShadowUsage(r *http.Request, u *usageState, c *config.Config) {
	if u == nil || !shadowCall(r) {
		return
	}
	tags := make(map[string]string, len(u.tags)+1)
	for k, v := range u.tags {
		tags[k] = v
	}
	tags["shadow"] = "true"
	u.tags = tags
	if c.Features["usage_tag_provenance"] {
		sources := make(map[string]string, len(u.tagSources)+1)
		for k, v := range u.tagSources {
			sources[k] = v
		}
		sources["shadow"] = "gateway"
		u.tagSources = sources
	}
}

// usageTagScopeOf is the server-owned identity whose usage tag defaults apply
// to a request: never a client header.
func usageTagScopeOf(c *config.Config, team, key, model string) config.UsageTagScope {
	return config.UsageTagScope{Team: team, Key: key, Model: model, Scoped: c.Features["usage_tag_scoped_defaults"]}
}

func (s *Server) usageTagPolicyReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	session, _ := s.readSession(r)
	if session.Role != "admin" {
		problem(w, 403, "role_forbidden", "Usage tag taxonomy requires a global administrator")
		return false
	}
	c := s.current(r)
	if !c.Features["usage_tags"] || write && !c.Features["usage_tag_management"] {
		problem(w, 404, "feature_disabled", "Usage tag policy operation is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Usage tag policy requires PostgreSQL", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}
func usageTagPolicySource(c *config.Config) string {
	if c.UsageTagsSource == "console" {
		return "console"
	}
	return "yaml"
}
func (s *Server) usageTagPolicyResponse(w http.ResponseWriter, r *http.Request) {
	base, err := config.UsageTagPolicyFingerprint(s.base.UsageTags)
	if err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Usage tag policy unavailable", err)
		return
	}
	s.controlMu.Lock()
	c := s.config.Load()
	version := s.version.Load()
	policy := config.CloneUsageTagPolicy(c.UsageTags)
	source := usageTagPolicySource(c)
	s.controlMu.Unlock()
	adminJSONResponse(w, map[string]any{"version": version, "source": source, "effective": policy, "base_fingerprint": base})
}
func (s *Server) getUsageTags(w http.ResponseWriter, r *http.Request) {
	if !s.usageTagPolicyReady(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Usage tag policy refresh failed", err)
		return
	}
	s.usageTagPolicyResponse(w, r)
}
func (s *Server) replaceUsageTags(w http.ResponseWriter, r *http.Request) {
	s.writeUsageTags(w, r, true)
}
func (s *Server) revertUsageTags(w http.ResponseWriter, r *http.Request) {
	s.writeUsageTags(w, r, false)
}
func (s *Server) writeUsageTags(w http.ResponseWriter, r *http.Request, override bool) {
	if !s.usageTagPolicyReady(w, r, true) {
		return
	}
	var input struct {
		Version                 *int64           `json:"version"`
		ExpectedBaseFingerprint *string          `json:"expected_base_fingerprint"`
		Policy                  *json.RawMessage `json:"policy"`
	}
	if !decodeAdminJSON(w, r, &input, 32<<10) {
		return
	}
	if input.Version == nil || *input.Version < 0 || input.ExpectedBaseFingerprint == nil || override && input.Policy == nil || !override && input.Policy != nil {
		problem(w, 400, "invalid_policy", "Version and expected_base_fingerprint are required; only PUT accepts a policy")
		return
	}
	base, err := config.UsageTagPolicyFingerprint(s.base.UsageTags)
	if err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Usage tag policy unavailable", err)
		return
	}
	if *input.ExpectedBaseFingerprint != base {
		problem(w, 409, "base_changed", "YAML tag policy changed; review before saving")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err = s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	if *input.Version != s.version.Load() {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	c, err := cloneConfig(s.config.Load())
	if err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration copy failed", err)
		return
	}
	c.UsageTags = config.CloneUsageTagPolicy(s.base.UsageTags)
	if override {
		var policyInput struct {
			AllowedValues   *map[string][]string `json:"allowed_values"`
			DefaultsByTeam  json.RawMessage      `json:"defaults_by_team"`
			DefaultsByModel json.RawMessage      `json:"defaults_by_model"`
			DefaultsByKey   json.RawMessage      `json:"defaults_by_key"`
		}
		decoder := json.NewDecoder(bytes.NewReader(*input.Policy))
		decoder.DisallowUnknownFields()
		if err = decoder.Decode(&policyInput); err != nil || policyInput.AllowedValues == nil {
			problem(w, 400, "invalid_policy", "Policy requires an allowed_values object and no unknown fields")
			return
		}
		policy := config.UsageTagPolicy{AllowedValues: *policyInput.AllowedValues}
		if policyInput.DefaultsByTeam != nil {
			if bytes.Equal(bytes.TrimSpace(policyInput.DefaultsByTeam), []byte("null")) || json.Unmarshal(policyInput.DefaultsByTeam, &policy.DefaultsByTeam) != nil {
				problem(w, 400, "invalid_policy", "defaults_by_team requires an object of tag maps")
				return
			}
		}
		for _, scoped := range []struct {
			name string
			raw  json.RawMessage
			into *map[string]map[string]string
		}{{"defaults_by_model", policyInput.DefaultsByModel, &policy.DefaultsByModel}, {"defaults_by_key", policyInput.DefaultsByKey, &policy.DefaultsByKey}} {
			if scoped.raw == nil {
				continue
			}
			if bytes.Equal(bytes.TrimSpace(scoped.raw), []byte("null")) || json.Unmarshal(scoped.raw, scoped.into) != nil {
				problem(w, 400, "invalid_policy", scoped.name+" requires an object of tag maps")
				return
			}
		}
		if (len(policy.DefaultsByModel) > 0 || len(policy.DefaultsByKey) > 0) && !c.Features["usage_tag_scoped_defaults"] {
			problem(w, 403, "feature_disabled", "Model and key defaults require the usage_tag_scoped_defaults feature")
			return
		}
		c.UsageTags = config.CloneUsageTagPolicy(policy)
	}
	if err = c.Validate(); err != nil {
		problem(w, 422, "invalid_policy", "Usage tag policy violates configured bounds or dependencies")
		return
	}
	_, err = s.store.SetUsageTagPolicy(ctx, c.UsageTags, override, *input.Version, telemetry.FromContext(r.Context()).RequestID)
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if errors.Is(err, store.ErrTeamForbidden) {
		problem(w, 403, "role_forbidden", "Global administrator role required")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Usage tag policy write failed", err)
		return
	}
	if err = s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Committed policy awaits refresh; reload before retrying", err)
		return
	}
	s.usageTagPolicyResponse(w, r)
}
