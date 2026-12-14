package gateway

import (
	"net/http"
)

// Organization administrators (organization_admins). A console user
// with the org_admin role administers exactly one organization. Its
// session is a team administrator over every active team of that
// organization, so each team-scoped route (keys, logs, analytics, customers,
// vector stores...) already confines it there. On top of that it may use
// only the routes below; each handler and each store transaction check the
// organization of the target as stored. Organization creation, ceilings,
// gateway-wide settings and shared provider credentials stay with the
// global administrator, and no route lets an organization admin grant
// org_admin or a global role, or change its own role.
var organizationAdminRoutes = map[string]string{
	"POST /api/admin/teams":        "teams:manage",
	"PUT /api/admin/teams/{id}":    "teams:manage",
	"DELETE /api/admin/teams/{id}": "teams:manage",
	"GET /api/admin/users":         "users:manage",
	"POST /api/admin/users":        "users:manage",
	"PUT /api/admin/users/{id}":    "users:manage",
	"DELETE /api/admin/users/{id}": "users:manage",
	"GET /api/admin/audit":         "audit:read",
	// Every page of the organization (artifacts): list, restrict and
	// delete; the store confines it to pages the organization owns.
	"PUT /api/admin/artifacts/{id}/sharing": permArtifactsManage,
	// People operations inside the organization: invitations (by e-mail
	// with invitation_email), bulk import, JIT decisions on users routed to
	// it, and the paginated inventory and detail of its users.
	"GET /api/admin/invitations":         "users:manage",
	"POST /api/admin/invitations":        "users:manage",
	"DELETE /api/admin/invitations/{id}": "users:manage",
	"POST /api/admin/users/bulk":         "users:manage",
	"POST /api/admin/users/{id}/approve": "users:manage",
	"POST /api/admin/users/{id}/reject":  "users:manage",
	"GET /api/admin/users/page":          "users:manage",
	"GET /api/admin/users/{id}/detail":   "users:manage",
	// Budgets inside the organization: quota policies (budget, TPM, TPD)
	// and rate policies on its teams, managed keys and team-scoped users,
	// within its tenant ceilings; the store checks each subject as stored.
	"GET /api/admin/quota-policies":         "quotas:manage",
	"PUT /api/admin/quota-policies/{id}":    "quotas:manage",
	"DELETE /api/admin/quota-policies/{id}": "quotas:manage",
	"PUT /api/admin/rate-policies/{id}":     "rates:manage",
	"DELETE /api/admin/rate-policies/{id}":  "rates:manage",
	// Manual release of an unknown reservation (quota_manual_release):
	// the store confines it to reservations of the organization's teams
	// that hold no ceiling set from above.
	"GET /api/admin/quota-finance/unknown-reservations": permQuotaReservationsRelease,
	"GET /api/admin/quota-finance/manual-releases":      permQuotaReservationsRelease,
	"POST /api/admin/quota-finance/release-unknown":     permQuotaReservationsRelease,
	// The organization's own model aliases (organization_model_aliases).
	"GET /api/admin/organizations/{id}/model-aliases":            "organization_aliases:manage",
	"PUT /api/admin/organizations/{id}/model-aliases/{alias}":    "organization_aliases:manage",
	"DELETE /api/admin/organizations/{id}/model-aliases/{alias}": "organization_aliases:manage",
	// Disable, enable and the recycle bin of its organization; every
	// store transaction checks the target's stored organization.
	"POST /api/admin/teams/{id}/disable":              "teams:manage",
	"POST /api/admin/teams/{id}/enable":               "teams:manage",
	"POST /api/admin/users/{id}/enable":               "users:manage",
	"GET /api/admin/recycle-bin":                      "recycle_bin:read",
	"POST /api/admin/recycle-bin/{kind}/{id}/restore": "recycle_bin:restore",
	// Its organization's display currency (fx_display); the handler pins
	// the organization to the session's.
	"PUT /api/admin/fx/preference": "session:read",
}

// organizationAdminRouteAllowed admits an organization admin's session to
// one of its extra routes.
func organizationAdminRouteAllowed(session adminSession, r *http.Request) bool {
	_, ok := organizationAdminRoutes[r.Pattern]
	return ok && session.OrganizationID != "" && session.CustomRoleID == ""
}

// sessionMFARole is the native MFA requirement subject of a session: an
// organization admin is its own subject (org_admin), as at login, although
// handlers see it as a team administrator.
func sessionMFARole(session adminSession) string {
	if session.OrganizationID != "" {
		return "org_admin"
	}
	return session.Role
}

func organizationAdminPermissions() []string {
	// The organization admin is the top of the content ladder
	// inside its organization, so it also reads the received view of its
	// teams. contentAccessFor keeps it to those teams.
	out := []string{permContentReceived}
	seen := map[string]bool{permContentReceived: true}
	for _, p := range organizationAdminRoutes {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}
