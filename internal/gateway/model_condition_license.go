package gateway

import (
	"context"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"slices"
	"time"
)

func targetConditionScopedCatalog(c config.EnterpriseCatalog, pattern string) config.EnterpriseCatalog {
	if pattern != "PUT /api/admin/models/{id}" && pattern != "DELETE /api/admin/models/{id}" {
		return c
	}
	out := config.EnterpriseCatalog{Version: c.Version, Features: map[string][]string{}}
	for id, rights := range c.Features {
		if id != "conditional_routing" && id != "system_prompt" && id != "provider_passthrough" && id != "provider_passthrough_usage" && id != "active_health_checks" && id != "health_based_routing" {
			out.Features[id] = rights
		}
	}
	return out
}
func (s *Server) targetConditionAccessView(r *http.Request, c *config.Config, session adminSession) map[string]bool {
	allowed := false
	catalog, e := config.CompiledEnterpriseCatalog()
	if e == nil && validateEnterpriseCatalog(catalog) == nil {
		_, classified := catalog.Features["conditional_routing"]
		available := c.LicenseView(time.Now()).EnterpriseAvailable
		allowed = (session.Role == "admin" || session.Role == "operator") && c.Features["admin_model_editor"] && slices.Contains(s.sessionPermissions(r.Context(), c, session), "models:manage") && (available || !classified) && (available || !targetConditionScopedCatalog(catalog, "PUT /api/admin/models/{id}").Protects("models:manage"))
	}
	return map[string]bool{"write": allowed}
}

type modelWriteSnapshot struct {
	context.Context
	Config  *config.Config
	Version int64
	Cancel  context.CancelFunc
}

func (s *Server) conditionalModelWriteContext(w http.ResponseWriter, r *http.Request, expected int64) (modelWriteSnapshot, bool) {
	budget, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	bounded := r.WithContext(budget)
	if e := s.RefreshControl(budget); e != nil {
		cancel()
		s.fail(w, r, 503, "configuration_unavailable", "Model configuration refresh failed", e)
		return modelWriteSnapshot{}, false
	}
	ctx, licenseCancel, ok := s.entitlementWriteContext(w, bounded)
	if !ok {
		cancel()
		return modelWriteSnapshot{}, false
	}
	s.controlMu.Lock()
	current, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	if version != expected {
		licenseCancel()
		cancel()
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return modelWriteSnapshot{}, false
	}
	if !current.Features["admin_model_editor"] {
		licenseCancel()
		cancel()
		problem(w, 404, "feature_disabled", "Model editor is disabled")
		return modelWriteSnapshot{}, false
	}
	return modelWriteSnapshot{ctx, current, version, func() { licenseCancel(); cancel() }}, true
}
func (s *Server) modelMutationError(w http.ResponseWriter, r *http.Request, e error) bool {
	if e == store.ErrTeamForbidden {
		problem(w, 403, "forbidden", "Model manager authority changed; reload before editing")
		return true
	}
	if e == store.ErrEntitlementLicense {
		problem(w, 403, "license_read_only", "This model policy is read only; activate a valid license")
		return true
	}
	return false
}

func modelPolicyPresence(c *config.Config, id string) store.ModelPolicyPresence {
	declared, ok := c.DeclaringModelID(id)
	if !ok {
		return store.ModelPolicyPresence{}
	}
	for i := range c.Models {
		if c.Models[i].ID == declared {
			return modelPolicyFor(&c.Models[i])
		}
	}
	return store.ModelPolicyPresence{}
}

func modelPolicyFor(m *config.Model) store.ModelPolicyPresence {
	if m == nil {
		return store.ModelPolicyPresence{}
	}
	health := false
	for _, t := range m.Targets {
		health = health || t.HealthCheck != nil
	}
	return store.ModelPolicyPresence{HealthChecks: health, ConditionalRouting: config.ModelHasTargetWhen(m), SystemPrompt: config.CloneSystemPromptPolicy(m.SystemPrompt), Passthrough: config.ModelHasPassthrough(m), PassthroughUsage: m.Passthrough != nil && m.Passthrough.EffectiveUsageProfile() != "none"}
}
func (s *Server) systemPromptAccessView(r *http.Request, c *config.Config, session adminSession) map[string]bool {
	allowed := false
	catalog, e := config.CompiledEnterpriseCatalog()
	if e == nil && validateEnterpriseCatalog(catalog) == nil {
		_, classified := catalog.Features["system_prompt"]
		available := c.LicenseView(time.Now()).EnterpriseAvailable
		rights := s.sessionPermissions(r.Context(), c, session)
		allowed = session.Role == "admin" && c.Features["admin_model_editor"] && slices.Contains(rights, "models:manage") && slices.Contains(rights, "prompts:read") && (available || !classified) && (available || !targetConditionScopedCatalog(catalog, "PUT /api/admin/models/{id}").Protects("models:manage"))
	}
	return map[string]bool{"write": allowed}
}
