package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"net/http"
	"slices"
	"time"
)

type passthroughAccess struct {
	Write      bool `json:"write"`
	UsageWrite bool `json:"usage_write"`
}

func passthroughAccessFor(c *config.Config, catalog config.EnterpriseCatalog, manage bool) passthroughAccess {
	available := c.LicenseView(time.Now()).EnterpriseAvailable
	_, parent := catalog.Features["provider_passthrough"]
	_, usage := catalog.Features["provider_passthrough_usage"]
	broad := available || !targetConditionScopedCatalog(catalog, "PUT /api/admin/models/{id}").Protects("models:manage")
	write := manage && c.Features["admin_model_editor"] && broad && (!parent || available)
	return passthroughAccess{write, write && (!usage || available)}
}
func (s *Server) passthroughAccessView(r *http.Request, c *config.Config, session adminSession) passthroughAccess {
	catalog, e := config.CompiledEnterpriseCatalog()
	if e != nil || validateEnterpriseCatalog(catalog) != nil {
		return passthroughAccess{}
	}
	return passthroughAccessFor(c, catalog, (session.Role == "admin" || session.Role == "operator") && slices.Contains(s.sessionPermissions(r.Context(), c, session), "models:manage"))
}

// Omission preserves the declared authoritative snapshot, not an inherited
// binding, after refresh and before whole-candidate validation/control CAS.
func preserveModelPassthrough(input *modelWriteInput, current *config.Config) {
	if input.PassthroughProvided {
		return
	}
	for _, m := range current.Models {
		if m.ID == input.Model.ID {
			input.Model.Passthrough = config.ClonePassthroughPolicy(m.Passthrough)
			return
		}
	}
}
