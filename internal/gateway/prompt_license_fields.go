package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"strings"
)

func promptFieldScopedRoute(pattern string) bool {
	// The mux supplies the legacy pattern after canonical-v1 rewriting; accepting
	// the documented alias here also keeps direct contract callers equivalent.
	pattern = strings.Replace(pattern, " /api/v1/admin/", " /api/admin/", 1)
	switch pattern {
	case "PUT /api/admin/prompts/{id}", "POST /api/admin/prompts/{id}/publish", "DELETE /api/admin/prompts/{id}", "PUT /api/admin/prompt-delegations", "DELETE /api/admin/prompt-delegations", "POST /api/admin/prompt-delegations/adopt-base":
		return true
	}
	return false
}

// Only the coarse pre-body gate defers these new classifications. The full
// catalog remains installed in entitlementWriteContext for transactional checks.
func promptFieldScopedCatalog(c config.EnterpriseCatalog, pattern string) config.EnterpriseCatalog {
	if !promptFieldScopedRoute(pattern) {
		return c
	}
	out := config.EnterpriseCatalog{Version: c.Version, Features: map[string][]string{}}
	for id, rights := range c.Features {
		if id != "prompt_scoped_write" && id != "prompt_scoped_publish" && id != "prompt_delegation_management" {
			out.Features[id] = append([]string{}, rights...)
		}
	}
	return out
}
