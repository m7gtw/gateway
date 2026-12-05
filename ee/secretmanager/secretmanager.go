// Package secretmanager is the Enterprise console side of the secret
// manager (secret_manager), under the m7gtw Enterprise License:
// which credential names the gateway asked its secret manager for,
// whether each resolved and when. Values never leave the process; refresh
// refetches every known name now, for an operator who just rotated a
// secret. The store clients are in sources.go and sources_cloud.go; the
// manager that caches what they read stays in internal/config.
package secretmanager

import (
	"net/http"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
)

type module struct{ h eehooks.Host }

func init() {
	route := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.AdminRoute {
		return eehooks.AdminRoute{Pattern: pattern, Handler: func(h eehooks.Host) http.HandlerFunc { return handler(&module{h: h}) }}
	}
	eehooks.AdminRoutes = append(eehooks.AdminRoutes,
		route("GET /api/admin/secret-manager", func(m *module) http.HandlerFunc { return m.status }),
		route("POST /api/admin/secret-manager/refresh", func(m *module) http.HandlerFunc { return m.refresh }),
	)
}

func (m *module) status(w http.ResponseWriter, r *http.Request) {
	if !m.h.RequireSession(w, r, false) {
		return
	}
	if !m.h.Config(r).Features["secret_manager"] {
		m.h.Problem(w, 404, "feature_disabled", "Secret manager is disabled")
		return
	}
	m.h.JSON(w, 200, config.SecretManagerState())
}

func (m *module) refresh(w http.ResponseWriter, r *http.Request) {
	if !m.h.RequireSession(w, r, true) {
		return
	}
	if !m.h.Config(r).Features["secret_manager"] {
		m.h.Problem(w, 404, "feature_disabled", "Secret manager is disabled")
		return
	}
	st := config.RefreshSecretManager()
	m.h.Log().InfoContext(r.Context(), "secret_manager_refreshed", "request_id", m.h.RequestID(r), "names", len(st.Entries))
	m.h.JSON(w, 200, st)
}
