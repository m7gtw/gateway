package gateway

import (
	"net/http"
	"sort"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
)

// Each route is registered explicitly. Unknown routes and unknown roles are denied,
// including for administrators, until their trust boundary has been reviewed.
var controlRoutePermissions = map[string]string{
	"GET /api/admin/security/federated-mfa": "federated_mfa:manage",
	"GET /api/admin/security/local-mfa":     "native_mfa:manage",
	"PUT /api/admin/security/local-mfa":     "native_mfa:manage",
	"DELETE /api/admin/security/local-mfa":  "native_mfa:manage",
	"GET /api/admin/users/{id}/mfa":         "native_mfa:manage",
	"POST /api/admin/users/{id}/mfa/reset":  "native_mfa:manage",
	// Own-factor routes: every console role manages its own identity; the
	// handler binds each action to the session principal only.
	"GET /api/admin/mfa":                                  "session:read",
	"POST /api/admin/mfa/challenge":                       "session:read",
	"POST /api/admin/mfa/cancel":                          "session:read",
	"POST /api/admin/mfa/verify":                          "session:read",
	"POST /api/admin/mfa/enrollment-ticket":               "session:read",
	"POST /api/admin/mfa/totp/begin":                      "session:read",
	"POST /api/admin/mfa/totp/confirm":                    "session:read",
	"DELETE /api/admin/mfa/totp":                          "session:read",
	"POST /api/admin/mfa/webauthn/register/options":       "session:read",
	"POST /api/admin/mfa/webauthn/register/finish":        "session:read",
	"POST /api/admin/mfa/webauthn/authenticate/options":   "session:read",
	"POST /api/admin/mfa/webauthn/authenticate/finish":    "session:read",
	"DELETE /api/admin/mfa/passkeys/{id}":                 "session:read",
	"POST /api/admin/mfa/recovery-codes":                  "session:read",
	"PUT /api/admin/security/federated-mfa":               "federated_mfa:manage",
	"DELETE /api/admin/security/federated-mfa":            "federated_mfa:manage",
	"POST /api/admin/security/federated-mfa/adopt-base":   "federated_mfa:manage",
	"GET /api/admin/oidc-providers":                       "oidc_providers:manage",
	"GET /api/admin/oidc-providers/{id}":                  "oidc_providers:manage",
	"PUT /api/admin/oidc-providers/{id}":                  "oidc_providers:manage",
	"DELETE /api/admin/oidc-providers/{id}":               "oidc_providers:manage",
	"POST /api/admin/oidc-providers/adopt-base":           "oidc_providers:manage",
	"GET /api/admin/prompt-delegations":                   "prompts:manage",
	"PUT /api/admin/prompt-delegations":                   "prompts:manage",
	"DELETE /api/admin/prompt-delegations":                "prompts:manage",
	"POST /api/admin/prompt-delegations/adopt-base":       "prompts:manage",
	"GET /api/admin/custom-roles":                         "roles:manage",
	"PUT /api/admin/custom-roles/{id}":                    "roles:manage",
	"DELETE /api/admin/custom-roles/{id}":                 "roles:manage",
	"PUT /api/admin/users/{id}/custom-role":               "roles:manage",
	"DELETE /api/admin/users/{id}/custom-role":            "roles:manage",
	"POST /api/admin/custom-roles/adopt-base":             "roles:manage",
	"GET /api/admin/security/key-policy":                  "config:read",
	"PUT /api/admin/security/key-policy":                  "features:manage",
	"DELETE /api/admin/security/key-policy":               "features:manage",
	"GET /api/admin/keys/{id}/tags":                       "keys:read",
	"PUT /api/admin/keys/{id}/tags":                       "keys:manage",
	"GET /api/admin/keys/{id}/rotation-schedule":          "keys:read",
	"POST /api/admin/keys/{id}/rotation-schedule":         "keys:manage",
	"POST /api/admin/keys/{id}/rotation-schedule/confirm": "keys:manage",
	"DELETE /api/admin/keys/{id}/rotation-schedule":       "keys:manage",

	"GET /api/admin/keys/{id}/source-cidrs":          "keys:read",
	"PUT /api/admin/keys/{id}/source-cidrs":          "keys:manage",
	"GET /api/admin/keys/{id}/stream-settle":         "keys:read",
	"PUT /api/admin/keys/{id}/stream-settle":         "keys:manage",
	"GET /api/admin/keys/{id}/cache-only":            "keys:read",
	"PUT /api/admin/keys/{id}/cache-only":            "keys:manage",
	"GET /api/admin/keys/{id}/cache-group":           "keys:read",
	"PUT /api/admin/keys/{id}/cache-group":           "keys:manage",
	"GET /api/admin/saml/settings":                   "users:manage",
	"PUT /api/admin/saml/settings":                   "users:manage",
	"DELETE /api/admin/saml/settings":                "users:manage",
	"GET /api/admin/boot-settings":                   "boot_settings:read",
	"PUT /api/admin/boot-settings":                   "boot_settings:manage",
	"DELETE /api/admin/boot-settings":                "boot_settings:manage",
	"GET /api/admin/database-settings":               "boot_settings:read",
	"PUT /api/admin/database-settings":               "boot_settings:manage",
	"DELETE /api/admin/database-settings":            "boot_settings:manage",
	"GET /api/admin/log-destination-policy":          "destinations:read",
	"PUT /api/admin/log-destination-policy":          "destinations:manage",
	"DELETE /api/admin/log-destination-policy":       "destinations:manage",
	"GET /api/admin/ask/settings":                    "models:read",
	"PUT /api/admin/ask/settings":                    "models:manage",
	"DELETE /api/admin/ask/settings":                 "models:manage",
	"GET /api/admin/realtime-policy":                 "realtime:read",
	"PUT /api/admin/realtime-policy":                 "realtime:manage",
	"DELETE /api/admin/realtime-policy":              "realtime:manage",
	"GET /api/admin/logging":                         "logging:read",
	"PUT /api/admin/logging":                         "logging:manage",
	"DELETE /api/admin/logging":                      "logging:manage",
	"GET /api/admin/license":                         "entitlements:manage",
	"PUT /api/admin/license":                         "entitlements:manage",
	"DELETE /api/admin/license":                      "entitlements:manage",
	"GET /api/admin/stream-timeouts":                 "resilience:read",
	"PUT /api/admin/stream-timeouts":                 "resilience:manage",
	"DELETE /api/admin/stream-timeouts":              "resilience:manage",
	"GET /api/admin/skills":                          "skills:read",
	"GET /api/admin/skills/{id}":                     "skills:read",
	"GET /api/admin/skills/{id}/versions":            "skills:read",
	"GET /api/admin/skills/{id}/versions/{revision}": "skills:read",
	"GET /api/admin/skills/{id}/bundle":              "skills:read",
	"PUT /api/admin/skills/{id}":                     "skills:manage",
	"POST /api/admin/skills/{id}/publish":            "skills:manage",
	"DELETE /api/admin/skills/{id}":                  "skills:manage",
	"GET /api/admin/skill-marketplace":               "skills:read",
	"GET /api/admin/skill-submissions":               "skills:read",
	"GET /api/admin/skill-submissions/{id}":          "skills:read",
	"POST /api/admin/skill-submissions":              "skills:submit",
	"POST /api/admin/skill-submissions/{id}/approve": "skills:review",
	"POST /api/admin/skill-submissions/{id}/reject":  "skills:review",

	"GET /api/admin/quota-alerts":                                  "quotas:read",
	"POST /api/admin/quota-alerts/{id}/ack":                        "quotas:manage",
	"GET /api/admin/quota-finance/evidence":                        "quotas:read",
	"POST /api/admin/quota-finance/import-native":                  "quotas:manage",
	"GET /api/admin/quota-finance/connectors":                      "quotas:read",
	"POST /api/admin/quota-finance/connectors/{id}/sync":           "quotas:manage",
	"GET /api/admin/quota-finance/reconciliation":                  "quotas:read",
	"GET /api/admin/optimization":                                  "quotas:read",
	"GET /api/admin/external-usage":                                "quotas:read",
	"GET /api/admin/external-usage/connectors":                     "quotas:read",
	"POST /api/admin/external-usage/connectors/{id}/sync":          "quotas:manage",
	"GET /api/admin/optimization/baselines":                        "quotas:read",
	"POST /api/admin/optimization/baselines":                       "quotas:manage",
	"GET /api/admin/quota-finance/report":                          "quotas:read",
	"POST /api/admin/quota-finance/imports":                        "quotas:manage",
	"POST /api/admin/quota-finance/reconcile":                      "quotas:manage",
	"POST /api/admin/quota-finance/reconcile-charge":               "quotas:manage",
	"GET /api/admin/quota-finance/retention":                       "quotas:read",
	"POST /api/admin/quota-finance/retention":                      "quotas:manage",
	"GET /api/admin/quota-finance/archive":                         "quotas:read",
	"GET /api/admin/quota-policies/temporary-increases/history":    "quotas:read",
	"GET /api/admin/quota-policies":                                "quotas:read",
	"GET /api/admin/quota-policies/status":                         "quotas:read",
	"GET /api/admin/quota-policies/ledger":                         "quotas:read",
	"GET /api/admin/quota-policies/{id}/children":                  "quotas:read",
	"PUT /api/admin/quota-policies/{id}":                           "quotas:manage",
	"DELETE /api/admin/quota-policies/{id}":                        "quotas:manage",
	"POST /api/admin/quota-policies/adopt-base":                    "quotas:manage",
	"PUT /api/admin/quota-rates":                                   "quotas:manage",
	"DELETE /api/admin/quota-rates":                                "quotas:manage",
	"PUT /api/admin/quota-settings":                                "quotas:manage",
	"DELETE /api/admin/quota-settings":                             "quotas:manage",
	"GET /api/admin/attribution-groups":                            "quotas:read",
	"PUT /api/admin/attribution-groups":                            "quotas:manage",
	"DELETE /api/admin/attribution-groups":                         "quotas:manage",
	"GET /api/admin/attribution-groups/versions":                   "quotas:read",
	"GET /api/admin/attribution-groups/report":                     "quotas:read",
	"GET /api/admin/usage-tags":                                    "usage_tags:manage",
	"PUT /api/admin/usage-tags":                                    "usage_tags:manage",
	"DELETE /api/admin/usage-tags":                                 "usage_tags:manage",
	"GET /api/admin/prompts":                                       "prompts:read",
	"GET /api/admin/prompts/{id}":                                  "prompts:read",
	"GET /api/admin/prompts/{id}/versions":                         "prompts:read",
	"GET /api/admin/prompts/{id}/versions/{revision}":              "prompts:read",
	"GET /api/admin/prompts/{id}/metrics":                          "analytics:read",
	"POST /api/admin/prompts/{id}/versions/{revision}/render":      "prompts:read",
	"GET /api/admin/prompts/{id}/requests/{request_id}/variables":  permContentStructure,
	"POST /api/admin/prompts/{id}/versions/{revision}/improve":     "prompts:manage",
	"GET /api/admin/prompt-improve":                                "prompts:read",
	"GET /api/admin/prompts/{id}/labels":                           "prompts:read",
	"PUT /api/admin/prompts/{id}/labels/{label}":                   "prompts:manage",
	"DELETE /api/admin/prompts/{id}/labels/{label}":                "prompts:manage",
	"PUT /api/admin/prompt-improve/{team}":                         "prompts:manage",
	"DELETE /api/admin/prompt-improve/{team}":                      "prompts:manage",
	"GET /api/admin/prompt-tracking":                               "config:read",
	"PUT /api/admin/prompts/{id}":                                  "prompts:manage",
	"POST /api/admin/prompts/{id}/publish":                         "prompts:manage",
	"POST /api/admin/prompts/{id}/render":                          "prompts:render",
	"DELETE /api/admin/prompts/{id}":                               "prompts:manage",
	"GET /api/admin/retention":                                     "retention:manage",
	"PUT /api/admin/retention":                                     "retention:manage",
	"DELETE /api/admin/retention":                                  "retention:manage",
	"GET /api/admin/retention/preview":                             "retention:manage",
	"GET /api/admin/audit-retention":                               "retention:manage",
	"PUT /api/admin/audit-retention":                               "retention:manage",
	"DELETE /api/admin/audit-retention":                            "retention:manage",
	"GET /api/admin/audit-retention/preview":                       "retention:manage",
	"GET /api/admin/audit-chain":                                   "audit:read",
	"POST /api/admin/audit-chain/verify":                           "audit:read",
	"GET /api/admin/legal-holds":                                   "retention:manage",
	"POST /api/admin/legal-holds":                                  "retention:manage",
	"POST /api/admin/legal-holds/{id}/release":                     "retention:manage",
	"GET /api/admin/end-user-deletions":                            "retention:manage",
	"POST /api/admin/end-user-deletions":                           "retention:manage",
	"GET /api/admin/end-user-deletions/{id}":                       "retention:manage",
	"GET /api/admin/durable-usage":                                 "analytics:read",
	"PUT /api/admin/entitlements/organizations":                    "entitlements:manage",
	"DELETE /api/admin/entitlements/organizations":                 "entitlements:manage",
	"GET /api/admin/entitlements":                                  "entitlements:manage",
	"PUT /api/admin/entitlements/plans":                            "entitlements:manage",
	"DELETE /api/admin/entitlements/plans":                         "entitlements:manage",
	"PUT /api/admin/entitlements/teams":                            "entitlements:manage",
	"DELETE /api/admin/entitlements/teams":                         "entitlements:manage",
	"GET /api/admin/cost-adjustments":                              "prices:read",
	"PUT /api/admin/cost-adjustments":                              "prices:manage",
	"DELETE /api/admin/cost-adjustments":                           "prices:manage",
	"GET /api/admin/resiliency":                                    "resilience:read",
	"PUT /api/admin/resiliency":                                    "resilience:manage",
	"DELETE /api/admin/resiliency":                                 "resilience:manage",
	"GET /api/admin/jwt-bindings":                                  "jwt:manage",
	"PUT /api/admin/jwt-bindings":                                  "jwt:manage",
	"DELETE /api/admin/jwt-bindings":                               "jwt:manage",
	"GET /api/admin/cache":                                         "providers:read",
	"POST /api/admin/cache/ping":                                   "providers:read",
	"GET /api/admin/secret-manager":                                "providers:read",
	"GET /api/admin/proxy-pools":                                   "providers:read",
	"GET /api/admin/savings":                                       "analytics:read",
	"GET /api/admin/prompt-cache":                                  "analytics:read",
	"GET /api/admin/log-destinations":                              "logs:read",
	"POST /api/admin/log-destinations/{id}/test":                   "alerts:manage",
	"POST /api/admin/secret-manager/refresh":                       "providers:manage",
	"GET /api/admin/mcp/catalog":                                   "mcp:read",
	"DELETE /api/admin/cache":                                      "providers:manage",
	"GET /api/admin/semantic-cache":                                "providers:read",
	"DELETE /api/admin/semantic-cache":                             "providers:manage",
	"GET /api/admin/valuation":                                     "analytics:read",
	"POST /api/admin/valuation/revalue/preview":                    "valuation:revalue",
	"POST /api/admin/valuation/revalue":                            "valuation:revalue",
	"GET /api/admin/valuation/consistency":                         "analytics:read",
	"GET /api/admin/analytics/export":                              "analytics:read",
	"GET /api/admin/analytics/query":                               "analytics:read",
	"GET /api/admin/analytics/views":                               "analytics:read",
	"GET /api/admin/analytics/views/{id}":                          "analytics:read",
	"POST /api/admin/analytics/views":                              "analytics_views:save",
	"PUT /api/admin/analytics/views/{id}":                          "analytics_views:save",
	"DELETE /api/admin/analytics/views/{id}":                       "analytics_views:save",
	"POST /api/admin/keys/{id}/rotate":                             "keys:manage",
	"GET /api/admin/keys/{id}/credentials":                         "keys:read",
	"POST /api/admin/keys/{id}/credentials/{credential_id}/retire": "keys:manage",
	"GET /api/admin/routing-status":                                "providers:read",
	"GET /api/admin/image-inputs":                                  "providers:read",
	"GET /api/admin/file-inputs":                                   "providers:read",
	"GET /api/admin/price-book":                                    "prices:read",
	"GET /api/admin/price-book/history":                            "prices:read",
	"GET /api/admin/price-book/history/{version}":                  "prices:read",
	"PUT /api/admin/price-book":                                    "prices:manage",
	"DELETE /api/admin/price-book":                                 "prices:manage",
	"GET /api/admin/catalog/drafts":                                "prices:read",
	"POST /api/admin/catalog/drafts":                               "prices:manage",
	"GET /api/admin/catalog/drafts/{id}":                           "prices:read",
	"POST /api/admin/catalog/drafts/{id}/decisions":                "prices:manage",
	"GET /api/admin/catalog/archive":                               "prices:read",
	"GET /api/admin/source-of-truth":                               "config:read",
	"POST /api/admin/source-of-truth/apply":                        "features:manage",
	"GET /api/admin/fx":                                            "session:read",
	"PUT /api/admin/fx/preference":                                 "session:read",
	"GET /api/admin/fx/budget-conversions":                         "quotas:manage",
	"GET /api/admin/session":                                       "session:read",
	"GET /api/admin/model-registry/settings":                       "config:read",
	"PUT /api/admin/model-registry/settings":                       "models:manage",
	"DELETE /api/admin/model-registry/settings":                    "models:manage",
	"GET /api/admin/model-rankings":                                "catalog:read",
	"GET /api/admin/model-rankings/settings":                       "config:read",
	"PUT /api/admin/model-rankings/settings":                       "models:manage",
	"DELETE /api/admin/model-rankings/settings":                    "models:manage",
	"GET /api/admin/config":                                        "config:read",
	"POST /api/admin/logout":                                       "session:read",
	"GET /api/admin/users":                                         "users:manage",
	"GET /api/admin/scim-groups":                                   "users:manage",
	"PUT /api/admin/scim-groups/{id}/team":                         "users:manage",
	"GET /api/admin/users/page":                                    "users:manage",
	"GET /api/admin/users/{id}/detail":                             "users:manage",
	"POST /api/admin/users":                                        "users:manage",
	"PUT /api/admin/users/{id}":                                    "users:manage",
	"DELETE /api/admin/users/{id}":                                 "users:manage",
	"POST /api/admin/users/{id}/approve":                           "users:manage",
	"POST /api/admin/users/{id}/reject":                            "users:manage",
	"PUT /api/admin/features/{id}":                                 "features:manage",
	"DELETE /api/admin/features/{id}":                              "features:manage",
	"PUT /api/admin/rate-policies/{id}":                            "rates:manage",
	"DELETE /api/admin/rate-policies/{id}":                         "rates:manage",
	"GET /api/admin/rate-policies/status":                          "rates:read",
	"GET /api/admin/pricing":                                       "catalog:read",
	"GET /api/admin/resilience":                                    "providers:read",
	"POST /api/admin/pricing/estimate":                             "catalog:read",
	"GET /api/admin/catalog/models":                                "catalog:read",
	"POST /api/admin/catalog/models":                               "providers:manage",
	"GET /api/admin/analytics":                                     "analytics:read",
	"GET /api/admin/analytics-store":                               "analytics:read",
	"GET /api/admin/logs":                                          "logs:read",
	"GET /api/admin/logs/export":                                   "logs:read",
	"GET /api/admin/requests/{id}":                                 "logs:read",
	"GET /api/admin/requests/{id}/journey":                         "logs:read",
	"GET /api/admin/requests/{id}/trace":                           "logs:read",
	"GET /api/admin/traces/{trace_id}":                             "logs:read",
	"GET /api/admin/traces":                                        "logs:read",
	"GET /api/admin/traces/facets":                                 "logs:read",
	"GET /api/admin/traces/fields":                                 "logs:read",
	// The query language's catalogue, validation
	// and request log facets read what the request log reads; saved views
	// have their own three permissions (sharing is checked in the handler
	// against the team or organization).
	"GET /api/admin/query/fields":    "logs:read",
	"GET /api/admin/query/settings":  "logs:read",
	"POST /api/admin/query/validate": "logs:read",
	"GET /api/admin/logs/facets":     "logs:read",
	"GET /api/admin/views":           "saved_views:read",
	"GET /api/admin/views/{id}":      "saved_views:read",
	"POST /api/admin/views":          "saved_views:save",
	"PUT /api/admin/views/default":   "saved_views:save",
	"PUT /api/admin/views/{id}":      "saved_views:save",
	"DELETE /api/admin/views/{id}":   "saved_views:save",
	// Custom dashboards. Reading a dashboard, its versions and its
	// widgets' data is dashboards:read; keeping one, and the builder's
	// preview, dashboards:save. Sharing with a team or an organization is
	// dashboards:share, checked in the store against the target. A
	// widget's data is read through the route of its source, so that
	// route's own permission applies as well.
	"GET /api/admin/dashboards":                                  "dashboards:read",
	"GET /api/admin/dashboards/settings":                         "dashboards:read",
	"GET /api/admin/dashboards/{id}":                             "dashboards:read",
	"GET /api/admin/dashboards/{id}/versions":                    "dashboards:read",
	"GET /api/admin/dashboards/{id}/versions/{version}":          "dashboards:read",
	"GET /api/admin/dashboards/{id}/widgets/{widget}/data":       "dashboards:read",
	"POST /api/admin/dashboards":                                 "dashboards:save",
	"POST /api/admin/dashboards/preview":                         "dashboards:save",
	"PUT /api/admin/dashboards/{id}":                             "dashboards:save",
	"DELETE /api/admin/dashboards/{id}":                          "dashboards:save",
	"POST /api/admin/dashboards/{id}/versions/{version}/restore": "dashboards:save",
	// The widget library and the copy of a dashboard.
	"GET /api/admin/dashboard-widgets":                 "dashboards:read",
	"GET /api/admin/dashboard-widgets/{widget}":        "dashboards:read",
	"POST /api/admin/dashboard-widgets":                "dashboards:save",
	"PUT /api/admin/dashboard-widgets/{widget}":        "dashboards:save",
	"DELETE /api/admin/dashboard-widgets/{widget}":     "dashboards:save",
	"POST /api/admin/dashboards/{id}/copy":             "dashboards:save",
	"GET /api/admin/traces/chart":                      "logs:read",
	"GET /api/admin/traces/tools":                      "logs:read",
	"GET /api/admin/traces/{trace_id}/configuration":   "logs:read",
	"POST /api/admin/requests/{id}/replay":             permRequestReplay,
	"GET /api/admin/traces/{trace_id}/records":         "logs:read",
	"GET /api/admin/traces/{trace_id}/spans/{span_id}": "logs:read",
	"GET /api/admin/span-store":                        "config:read",
	"GET /api/admin/span-store/settings":               "config:read",
	"PUT /api/admin/span-store/settings":               "features:manage",
	"DELETE /api/admin/span-store/settings":            "features:manage",
	"GET /api/admin/otlp-ingest/settings":              "config:read",
	"PUT /api/admin/otlp-ingest/settings":              "features:manage",
	"GET /api/admin/mcp/apps/settings":                 "config:read",
	"PUT /api/admin/mcp/apps/settings":                 "features:manage",
	"DELETE /api/admin/mcp/apps/settings":              "features:manage",
	"GET /api/admin/response-headers/settings":         "config:read",
	"PUT /api/admin/response-headers/settings":         "features:manage",
	"DELETE /api/admin/response-headers/settings":      "features:manage",
	"GET /api/admin/management-mcp/settings":           "config:read",
	"PUT /api/admin/management-mcp/settings":           "features:manage",
	"DELETE /api/admin/management-mcp/settings":        "features:manage",
	// The signed-in user's own pending management proposals; deciding one
	// runs its admin route, which checks the route's own permission.
	"GET /api/admin/management-mcp/proposals":                          "session:read",
	"POST /api/admin/management-mcp/proposals/{id}/confirm":            "session:read",
	"POST /api/admin/management-mcp/proposals/{id}/cancel":             "session:read",
	"DELETE /api/admin/otlp-ingest/settings":                           "features:manage",
	"GET /api/admin/evaluations/retention":                             "config:read",
	"POST /api/admin/traces/summaries/rebuild":                         "analytics:rebuild",
	"POST /api/admin/client-sources/erase":                             "retention:manage",
	"GET /api/admin/audit":                                             "audit:read",
	"GET /api/admin/audit/export":                                      "audit:read",
	"POST /api/admin/models/{id}/unpublish":                            "models:manage",
	"GET /api/admin/security/managed-key-cache":                        "config:read",
	"PUT /api/admin/security/managed-key-cache":                        "features:manage",
	"DELETE /api/admin/security/managed-key-cache":                     "features:manage",
	"GET /api/admin/hub/listings":                                      "config:read",
	"PUT /api/admin/hub/listings":                                      "models:manage",
	"DELETE /api/admin/hub/listings":                                   "models:manage",
	"PUT /api/admin/models/{id}":                                       "models:manage",
	"GET /api/admin/models/{id}/routing-versions":                      "models:read",
	"GET /api/admin/models/{id}/evaluators":                            "evals:read",
	"GET /api/admin/route-experiments":                                 permRouteExperimentsRead,
	"POST /api/admin/route-experiments":                                permRouteExperimentsManage,
	"GET /api/admin/route-experiments/{id}":                            permRouteExperimentsRead,
	"PUT /api/admin/route-experiments/{id}":                            permRouteExperimentsManage,
	"POST /api/admin/route-experiments/{id}/stop":                      permRouteExperimentsManage,
	"DELETE /api/admin/route-experiments/{id}":                         permRouteExperimentsManage,
	"GET /api/admin/insights/wasted-spend":                             "analytics:read",
	"GET /api/admin/insights/failures":                                 "logs:read",
	"PUT /api/admin/insights/failures/{fingerprint}":                   permInsightsManage,
	"POST /api/admin/evals/datasets/from-guardrail-cases":              "evals:manage",
	"POST /api/admin/models/{id}/routing-versions/{version}/rollback":  "models:manage",
	"DELETE /api/admin/models/{id}":                                    "models:manage",
	"PUT /api/admin/providers/{id}":                                    "providers:manage",
	"DELETE /api/admin/providers/{id}":                                 "providers:manage",
	"PUT /api/admin/mcp/servers/{id}":                                  "mcp:manage",
	"DELETE /api/admin/mcp/servers/{id}":                               "mcp:manage",
	"GET /api/admin/mcp/health":                                        "mcp:read",
	"GET /api/admin/mcp/scheduled-health":                              "mcp:read",
	"GET /api/admin/mcp/boot-servers/{id}/snapshots":                   "mcp:read",
	"GET /api/admin/mcp/boot-servers/{id}/snapshots/diff":              "mcp:read",
	"GET /api/admin/mcp/executions":                                    "mcp_audit:read",
	"GET /api/admin/queues":                                            "queues:read",
	"GET /api/admin/extensions":                                        "extensions:read",
	"GET /api/admin/extensions/executions":                             "extensions:read",
	"POST /api/admin/extensions":                                       "extensions:manage",
	"POST /api/admin/extensions/{id}/versions/{version}/approve":       "extensions:manage",
	"POST /api/admin/extensions/{id}/versions/{version}/reject":        "extensions:manage",
	"POST /api/admin/extensions/{id}/activate":                         "extensions:manage",
	"POST /api/admin/extensions/{id}/rollback":                         "extensions:manage",
	"POST /api/admin/extensions/submissions":                           "extensions:submit",
	"PUT /api/admin/extensions/{id}/bindings/{team}":                   "extensions:bind",
	"DELETE /api/admin/extensions/{id}/bindings/{team}":                "extensions:bind",
	"PUT /api/admin/extensions/{id}/bindings/{team}/secrets/{name}":    "extensions:bind",
	"DELETE /api/admin/extensions/{id}/bindings/{team}/secrets/{name}": "extensions:bind",
	"GET /api/admin/queues/{queue}/dead-letters":                       "queues:read",
	"GET /api/admin/queues/{queue}/dead-letters/{id}":                  "queues:manage",
	"POST /api/admin/queues/{queue}/dead-letters/{id}/reprocess":       "queues:manage",
	"DELETE /api/admin/queues/{queue}/dead-letters/{id}":               "queues:manage",
	"POST /api/admin/queues/{queue}/dead-letters/reprocess":            "queues:manage",
	"POST /api/admin/queues/{queue}/dead-letters/purge":                "queues:manage",
	"GET /api/admin/mcp/servers/{id}/credentials":                      "mcp_credentials:manage",
	"PUT /api/admin/mcp/servers/{id}/credentials/{team}":               "mcp_credentials:manage",
	"DELETE /api/admin/mcp/servers/{id}/credentials/{team}":            "mcp_credentials:manage",
	"GET /api/admin/branding":                                          "branding:manage",
	"GET /api/admin/event-webhooks":                                    eventWebhookManagePermission,
	"GET /api/admin/event-webhooks/{id}":                               eventWebhookManagePermission,
	"PUT /api/admin/event-webhooks/{id}":                               eventWebhookManagePermission,
	"DELETE /api/admin/event-webhooks/{id}":                            eventWebhookManagePermission,
	"POST /api/admin/event-webhooks/{id}/rotate":                       eventWebhookManagePermission,
	"POST /api/admin/event-webhooks/{id}/test":                         eventWebhookManagePermission,
	"GET /api/admin/event-webhook-deliveries":                          eventWebhookManagePermission,
	"POST /api/admin/event-webhooks/{id}/deliveries/{event_id}/retry":  eventWebhookManagePermission,
	"GET /api/admin/alert-channels":                                    "alerts:read",
	"GET /api/admin/guardrails":                                        "guardrails:read",
	"GET /api/admin/recycle-bin":                                       "recycle_bin:read",
	"POST /api/admin/recycle-bin/{kind}/{id}/restore":                  "recycle_bin:restore",
	"POST /api/admin/keys/{id}/disable":                                "keys:manage",
	"POST /api/admin/keys/{id}/enable":                                 "keys:manage",
	"POST /api/admin/teams/{id}/disable":                               "teams:manage",
	"POST /api/admin/teams/{id}/enable":                                "teams:manage",
	"POST /api/admin/users/{id}/enable":                                "users:manage",
	"GET /api/admin/analytics/rollups":                                 "analytics:read",
	"GET /api/admin/analytics/stages":                                  "analytics:read",
	"POST /api/admin/analytics/rollups/rebuild":                        "analytics:rebuild",
	"GET /api/admin/sessions/{id}":                                     "logs:read",
	"GET /api/admin/sessions/{id}/graph":                               "logs:read",
	"GET /api/admin/sessions":                                          "logs:read",
	"GET /api/admin/sessions/{id}/overview":                            "logs:read",
	"GET /api/admin/sessions/{id}/transcript":                          "logs:read",
	"GET /api/admin/end-users":                                         "logs:read",
	"GET /api/admin/end-users/{end_user}":                              "logs:read",
	"GET /api/admin/agent-usage":                                       "logs:read",
	"GET /api/admin/agent-usage/{agent}":                               "logs:read",
	"GET /api/admin/agent-usage/{agent}/compare":                       "logs:read",
	"GET /api/admin/agent-runs":                                        "logs:read",
	"GET /api/admin/topics/settings":                                   "topics:read",
	"PUT /api/admin/topics/settings":                                   "topics:configure",
	"DELETE /api/admin/topics/settings":                                "topics:configure",
	"POST /api/admin/topics/reset":                                     "topics:configure",
	"POST /api/admin/topics/run":                                       "topics:configure",
	"POST /api/admin/topics/findings/run":                              "topics:configure",
	"GET /api/admin/topics/facets":                                     "topics:read",
	"PUT /api/admin/topics/facets/{key}":                               "topics:manage",
	"DELETE /api/admin/topics/facets/{key}":                            "topics:manage",
	"GET /api/admin/topics/maps":                                       "topics:read",
	"POST /api/admin/topics/maps":                                      "topics:manage",
	"POST /api/admin/topics/maps/estimate":                             "topics:manage",
	"GET /api/admin/topics/maps/{id}":                                  "topics:read",
	"PATCH /api/admin/topics/maps/{id}":                                "topics:manage",
	"DELETE /api/admin/topics/maps/{id}":                               "topics:manage",
	"POST /api/admin/topics/maps/{id}/refresh":                         "topics:manage",
	"GET /api/admin/topics/maps/{id}/runs":                             "topics:read",
	"GET /api/admin/topics/maps/{id}/topics":                           "topics:read",
	"GET /api/admin/topics/maps/{id}/points":                           "topics:read",
	"GET /api/admin/topics/summaries":                                  "topics:read",
	"GET /api/admin/topics/assignments":                                "topics:read",
	"GET /api/admin/topics/units":                                      "topics:read",
	"GET /api/admin/topics/findings":                                   "topics:read",
	"GET /api/admin/topics/{id}":                                       "topics:read",
	"PATCH /api/admin/topics/{id}":                                     "topics:manage",
	"POST /api/admin/topics/{id}/merge":                                "topics:manage",
	"POST /api/admin/topics/{id}/dataset":                              "evals:manage",
	"POST /api/admin/topics/{id}/evaluator":                            "evals:manage",
	"POST /api/admin/topics/mcp":                                       "topics:read",
	"GET /api/admin/agent-runs/settings":                               "config:read",
	"GET /api/admin/agent-runs/{id}":                                   "logs:read",
	"PUT /api/admin/guardrails/{id}":                                   "guardrails:manage",
	"DELETE /api/admin/guardrails/{id}":                                "guardrails:manage",
	"POST /api/admin/guardrails/simulate":                              "guardrails:manage",
	"POST /api/admin/guardrails/test":                                  "guardrails:manage",
	"GET /api/admin/guardrails/catalog":                                "guardrails:read",
	"GET /api/admin/guardrail-policies":                                "guardrails:read",
	"PUT /api/admin/guardrail-policies/{id}":                           "guardrails:manage",
	"DELETE /api/admin/guardrail-policies/{id}":                        "guardrails:manage",
	"POST /api/admin/guardrail-policies/simulate":                      "guardrails:manage",
	"POST /api/admin/guardrail-policies/templates/{id}/apply":          "guardrails:manage",
	"GET /api/admin/guardrails/datasets":                               "guardrails:read",
	"POST /api/admin/guardrails/{id}/evaluate":                         "guardrails:manage",
	"GET /api/admin/alert-deliveries":                                  "alerts:read",
	// Alert rules and the Alerts screen. The route gate admits the
	// permission; each handler then scopes the session to its teams and
	// organization, and to everything only with alert_rules:global.
	"GET /api/admin/alerts":                 "alert_rules:read",
	"GET /api/admin/alerts/{id}":            "alert_rules:read",
	"POST /api/admin/alerts/{id}/{action}":  "alert_rules:manage",
	"GET /api/admin/alert-rules":            "alert_rules:read",
	"POST /api/admin/alert-rules":           "alert_rules:manage",
	"POST /api/admin/alert-rules/preview":   "alert_rules:manage",
	"PUT /api/admin/alert-rules/{id}":       "alert_rules:manage",
	"DELETE /api/admin/alert-rules/{id}":    "alert_rules:manage",
	"POST /api/admin/alert-rules/{id}/mute": "alert_rules:manage",
	// Evaluation monitors. The route gate admits the
	// permission; each handler then scopes the session to its teams, and
	// to every team only with monitors:global. The evaluation block's
	// settings (evaluators, metrics and monitors) are configuration.
	"GET /api/admin/evaluation/settings":                       "config:read",
	"GET /api/admin/monitors":                                  "monitors:read",
	"GET /api/admin/monitors/channels":                         "monitors:read",
	"GET /api/admin/monitors/{id}":                             "monitors:read",
	"POST /api/admin/monitors":                                 "monitors:manage",
	"POST /api/admin/monitors/backtest":                        "monitors:manage",
	"PUT /api/admin/monitors/{id}":                             "monitors:manage",
	"DELETE /api/admin/monitors/{id}":                          "monitors:manage",
	"POST /api/admin/monitors/{id}/mute":                       "monitors:manage",
	"POST /api/admin/monitors/{id}/test":                       "monitors:manage",
	"PUT /api/admin/alert-channels/{id}":                       "alerts:manage",
	"DELETE /api/admin/alert-channels/{id}":                    "alerts:manage",
	"POST /api/admin/alert-channels/{id}/test":                 "alerts:manage",
	"POST /api/admin/alert-deliveries/{channel}/{alert}/retry": "alerts:manage",
	"PUT /api/admin/branding":                                  "branding:manage",
	"DELETE /api/admin/branding":                               "branding:manage",
	"POST /api/admin/mcp/servers/{id}/health":                  "mcp:manage",
	"PUT /api/admin/mcp/servers/{id}/scheduled-health":         "mcp:manage",
	"GET /api/admin/teams":                                     "teams:read",
	"GET /api/admin/teams/page":                                "teams:read",
	"GET /api/admin/teams/{id}/detail":                         "teams:read",
	"POST /api/admin/teams":                                    "teams:manage",
	"GET /api/admin/organizations":                             "organizations:read",
	"GET /api/admin/organizations/{id}/model-aliases":          "organizations:read",
	"GET /api/admin/organization":                              "teams:read",
	"GET /api/admin/mcp/oauth/connections":                     "mcp_oauth:self",
	"GET /api/admin/mcp/user-credentials":                      "mcp_oauth:self",
	"PUT /api/admin/mcp/servers/{id}/user-credential":          "mcp_oauth:self",
	"DELETE /api/admin/mcp/servers/{id}/user-credential":       "mcp_oauth:self",
	"GET /api/admin/batches":                                   "batches:read",
	"POST /api/admin/batches/{id}/cancel":                      "batches:manage",
	"GET /api/admin/fine-tuning/jobs":                          "fine_tuning:read",
	"POST /api/admin/fine-tuning/jobs/{id}/cancel":             "fine_tuning:manage",
	"GET /api/admin/containers":                                "containers:read",
	"DELETE /api/admin/containers/{id}":                        "containers:manage",
	"GET /api/admin/content-capture":                           contentManagePermission,
	"PUT /api/admin/content-capture/policies/{team}":           contentManagePermission,
	"DELETE /api/admin/content-capture/policies/{team}":        contentManagePermission,
	"PUT /api/admin/content-capture/readers/{user}":            contentManagePermission,
	"DELETE /api/admin/content-capture/readers/{user}":         contentManagePermission,
	"DELETE /api/admin/content-captures/{id}":                  contentManagePermission,
	"POST /api/admin/content-captures/delete":                  contentManagePermission,
	// Content reads: the route asks for the lowest rung of the
	// ladder; the handler then shows what contentAccessFor allows of the
	// record's team, and nothing to a session with structure alone.
	"GET /api/admin/content-captures":                     permContentStructure,
	"GET /api/admin/content-access":                       "session:read",
	"POST /api/admin/content-captures/{id}/reveal":        permContentStructure,
	"POST /api/admin/content-captures/{id}/media/{media}": permContentStructure,
	"GET /api/admin/evals/capture-policies":               "evals:read",
	"PUT /api/admin/evals/capture-policies/{team}":        "evals:manage",
	"GET /api/admin/evals/captures":                       "evals:read",
	"GET /api/admin/evals/captures/{request}":             "evals:manage",
	"GET /api/admin/evals/queues":                         "evals:read",
	"POST /api/admin/evals/queues":                        "review_queues:manage",
	"PUT /api/admin/evals/queues/{id}":                    "review_queues:manage",
	"DELETE /api/admin/evals/queues/{id}":                 "review_queues:manage",
	"GET /api/admin/evals/queues/{id}/items":              "evals:read",
	"POST /api/admin/evals/queues/{id}/items":             "review_queues:manage",
	"DELETE /api/admin/evals/queues/{id}/items":           "review_queues:manage",
	"POST /api/admin/evals/queues/{id}/next":              "reviews:annotate",
	"POST /api/admin/evals/queues/{id}/complete":          "reviews:annotate",
	// Review is
	// four permissions of its own; queue writes and item review left
	// evals:manage for them.
	"POST /api/admin/evals/queues/{id}/open":                  "reviews:annotate",
	"POST /api/admin/evals/queues/{id}/skip":                  "reviews:annotate",
	"POST /api/admin/evals/queues/{id}/draft":                 "reviews:annotate",
	"POST /api/admin/evals/queues/{id}/assign":                "reviews:assign",
	"POST /api/admin/evals/queues/{id}/final":                 "reviews:calibrate",
	"GET /api/admin/evals/queues/{id}/export":                 "reviews:calibrate",
	"GET /api/admin/evals/review/my-items":                    "evals:read",
	"GET /api/admin/evals/review/settings":                    "evals:read",
	"GET /api/admin/evals/calibration":                        "reviews:calibrate",
	"GET /api/admin/automations":                              "evals:read",
	"GET /api/admin/automations/{id}":                         "evals:read",
	"POST /api/admin/automations":                             "review_queues:manage",
	"PUT /api/admin/automations/{id}":                         "review_queues:manage",
	"DELETE /api/admin/automations/{id}":                      "review_queues:manage",
	"POST /api/admin/automations/{id}/pause":                  "review_queues:manage",
	"POST /api/admin/automations/{id}/resume":                 "review_queues:manage",
	"POST /api/admin/automations/{id}/run":                    "review_queues:manage",
	"GET /api/admin/evals/agreement":                          "evals:read",
	"GET /api/admin/evals/compare":                            "evals:read",
	"GET /api/admin/evals/score-analytics":                    "evals:read",
	"GET /api/admin/evals/evaluator-templates":                "evals:read",
	"GET /api/admin/evals/score-configs":                      "evals:read",
	"POST /api/admin/evals/score-configs":                     "evals:manage",
	"DELETE /api/admin/evals/score-configs/{id}":              "evals:manage",
	"PATCH /api/admin/evals/score-configs/{id}":               "evals:manage",
	"GET /api/admin/evals/scores":                             "evals:read",
	"GET /api/admin/evaluations":                              "evals:read",
	"POST /api/admin/evaluations":                             "evals:manage",
	"GET /api/admin/evaluations/backfill":                     "evals:read",
	"POST /api/admin/evaluations/backfill":                    "evals:manage",
	"GET /api/admin/usage/origin-backfill":                    "evals:read",
	"GET /api/admin/evaluations/{id}":                         "evals:read",
	"PATCH /api/admin/evaluations/{id}":                       "evals:manage",
	"GET /api/admin/evaluations/{id}/revisions":               "evals:read",
	"POST /api/admin/evals/scores":                            "evals:manage",
	"DELETE /api/admin/evals/scores/{id}":                     "evals:manage",
	"GET /api/admin/evals/comments":                           "evals:read",
	"POST /api/admin/evals/comments":                          "evals:manage",
	"DELETE /api/admin/evals/comments/{id}":                   "evals:manage",
	"GET /api/admin/evals/mentionable":                        "evals:read",
	"GET /api/admin/evals/mentions":                           "evals:read",
	"POST /api/admin/evals/mentions/read":                     "evals:read",
	"GET /api/admin/evals/datasets":                           "evals:read",
	"POST /api/admin/evals/datasets":                          "evals:manage",
	"GET /api/admin/evals/datasets/{id}":                      "evals:read",
	"PUT /api/admin/evals/datasets/{id}/items/{item}":         "evals:manage",
	"DELETE /api/admin/evals/datasets/{id}/items/{item}":      "evals:manage",
	"POST /api/admin/evals/datasets/{id}/items/import":        "evals:manage",
	"POST /api/admin/evals/datasets/{id}/items/from-captures": "evals:manage",
	"GET /api/admin/evals/evaluators":                         "evals:read",
	"POST /api/admin/evals/evaluators":                        "evals:manage",
	"PUT /api/admin/evals/evaluators/{id}":                    "evals:manage",
	"DELETE /api/admin/evals/evaluators/{id}":                 "evals:manage",
	"POST /api/admin/evals/evaluators/test":                   "evals:manage",
	// Reading an evaluator, its versions, figures
	// and jobs is evals:read; saving a draft or restoring a version is
	// evals:manage; what reaches live traffic or spends on real traffic
	// has its own permission.
	"POST /api/admin/evals/evaluators/preview":                "evals:read",
	"POST /api/admin/evals/evaluators/fold-rules":             "evaluators:publish",
	"GET /api/admin/evals/evaluators/{id}":                    "evals:read",
	"GET /api/admin/evals/evaluators/{id}/versions":           "evals:read",
	"GET /api/admin/evals/evaluators/{id}/versions/{version}": "evals:read",
	"GET /api/admin/evals/evaluators/{id}/compare":            "evals:read",
	"GET /api/admin/evals/evaluators/{id}/preview":            "evals:read",
	"GET /api/admin/evals/evaluators/{id}/results":            "evals:read",
	"GET /api/admin/evals/evaluators/{id}/health":             "evals:read",
	"GET /api/admin/evals/evaluators/{id}/jobs":               "evals:read",
	"POST /api/admin/evals/evaluators/{id}/restore/{version}": "evals:manage",
	"POST /api/admin/evals/evaluators/{id}/publish":           "evaluators:publish",
	"POST /api/admin/evals/evaluators/{id}/status":            "evaluators:publish",
	"POST /api/admin/evals/evaluators/{id}/backfill":          "evaluators:publish",
	"POST /api/admin/evals/evaluators/{id}/test":              "evaluators:test",
	// Running an evaluator on chosen traffic
	// writes results and spends like a backfill, so it is
	// evaluators:publish; reading runs and the code runtime is evals:read.
	"POST /api/admin/evals/evaluators/{id}/run":               "evaluators:publish",
	"GET /api/admin/evals/evaluators/{id}/runs":               "evals:read",
	"GET /api/admin/evals/evaluators/{id}/runs/{run}":         "evals:read",
	"POST /api/admin/evals/evaluators/{id}/runs/{run}/cancel": "evaluators:publish",
	"GET /api/admin/evals/code-builtins":                      "evals:read",
	"GET /api/admin/evals/runs":                               "evals:read",
	"POST /api/admin/evals/runs":                              "evals:manage",
	"GET /api/admin/evals/runs/{id}":                          "evals:read",
	"POST /api/admin/evals/runs/{id}/cancel":                  "evals:manage",
	"GET /api/admin/evals/runs/{id}/compare/{base}":           "evals:read",
	// Reading versions,
	// diffs, item history, a run's traces, its evaluations and suites is
	// evals:read; writing a dataset, judging a past run again (it spends
	// as a run does) and managing or running a suite is evals:manage.
	"GET /api/admin/evals/datasets/{id}/versions":                     "evals:read",
	"POST /api/admin/evals/datasets/{id}/version-notes":               "evals:manage",
	"GET /api/admin/evals/datasets/{id}/diff":                         "evals:read",
	"GET /api/admin/evals/datasets/{id}/items/{item}/history":         "evals:read",
	"POST /api/admin/evals/datasets/{id}/items/{item}/restore":        "evals:manage",
	"POST /api/admin/evals/datasets/{id}/items/from-spans":            "evals:manage",
	"GET /api/admin/evals/runs/{id}/traces":                           "evals:read",
	"GET /api/admin/evals/runs/{id}/evaluations":                      "evals:read",
	"POST /api/admin/evals/runs/{id}/evaluations":                     "evals:manage",
	"POST /api/admin/evals/runs/{id}/evaluations/{evaluation}/cancel": "evals:manage",
	"GET /api/admin/models/{id}/experiments":                          "evals:read",
	"GET /api/admin/evals/suites":                                     "evals:read",
	"POST /api/admin/evals/suites":                                    "evals:manage",
	"GET /api/admin/evals/suites/{id}":                                "evals:read",
	"PUT /api/admin/evals/suites/{id}":                                "evals:manage",
	"DELETE /api/admin/evals/suites/{id}":                             "evals:manage",
	"POST /api/admin/evals/suites/{id}/runs":                          "evals:manage",
	"GET /api/admin/evals/suite-runs/{run}":                           "evals:read",
	// Remote endpoints, trials, sessions and summaries; a
	// summary spends (a helper call), as a run does: evals:manage.
	"GET /api/admin/evals/remote-endpoints":                        "evals:read",
	"POST /api/admin/evals/remote-endpoints":                       "evals:manage",
	"PUT /api/admin/evals/remote-endpoints/{id}":                   "evals:manage",
	"DELETE /api/admin/evals/remote-endpoints/{id}":                "evals:manage",
	"POST /api/admin/evals/remote-endpoints/{id}/rotate-secret":    "evals:manage",
	"GET /api/admin/evals/runs/{id}/trials":                        "evals:read",
	"GET /api/admin/evals/agent-evals/{id}":                        "evals:read",
	"GET /api/admin/evals/runs/{id}/sessions":                      "evals:read",
	"GET /api/admin/evals/summary-settings":                        "evals:read",
	"PUT /api/admin/evals/summary-settings/{team}":                 "evals:manage",
	"DELETE /api/admin/evals/summary-settings/{team}":              "evals:manage",
	"POST /api/admin/evals/compare-summary":                        "evals:manage",
	"GET /api/admin/provider-presets":                              "providers:read",
	"POST /api/admin/auto-routes/test":                             "models:manage",
	"POST /api/admin/auto-routes/tuning/suggest":                   "models:manage",
	"POST /api/admin/auto-routes/tuning/replay":                    "models:manage",
	"GET /api/admin/agents":                                        "providers:read",
	"GET /api/admin/panic":                                         "config:read",
	"POST /api/admin/panic":                                        "features:manage",
	"DELETE /api/admin/panic":                                      "features:manage",
	"POST /api/admin/agents/{agent_id}/test":                       "providers:manage",
	"PUT /api/admin/agents/{agent_id}":                             "providers:manage",
	"DELETE /api/admin/agents/{agent_id}":                          "providers:manage",
	"POST /api/admin/agents/{agent_id}/kill_switch":                "providers:manage",
	"GET /api/admin/vector-stores":                                 "vector_stores:read",
	"POST /api/admin/vector-stores":                                "vector_stores:manage",
	"PUT /api/admin/vector-stores/{id}/sharing":                    "vector_stores:manage",
	"DELETE /api/admin/vector-stores/{id}":                         "vector_stores:manage",
	"GET /api/admin/vector-stores/{id}/documents":                  "vector_stores:read",
	"DELETE /api/admin/vector-stores/{id}/documents/{doc_id}":      "vector_stores:manage",
	"GET /api/admin/mcp/managed-servers":                           "mcp_connect:read",
	"POST /api/admin/mcp/managed-servers":                          "mcp_connect:manage",
	"POST /api/admin/mcp/managed-servers/import":                   "mcp_connect:manage",
	"PUT /api/admin/mcp/managed-servers/{id}":                      "mcp_connect:manage",
	"DELETE /api/admin/mcp/managed-servers/{id}":                   "mcp_connect:manage",
	"POST /api/admin/mcp/managed-servers/{id}/test":                "mcp_connect:manage",
	"POST /api/admin/mcp/managed-servers/{id}/approve":             "mcp_connect:manage",
	"POST /api/admin/mcp/managed-servers/{id}/reject":              "mcp_connect:manage",
	"POST /api/admin/mcp/managed-servers/{id}/disable":             "mcp_connect:manage",
	"GET /api/admin/mcp/managed-servers/{id}/snapshots":            "mcp_connect:read",
	"GET /api/admin/mcp/managed-servers/{id}/snapshots/diff":       "mcp_connect:read",
	"GET /api/admin/mcp/managed-servers/{id}/grant-revisions":      "mcp_connect:read",
	"GET /api/admin/mcp/submissions":                               "mcp_submissions:submit",
	"POST /api/admin/mcp/submissions":                              "mcp_submissions:submit",
	"DELETE /api/admin/mcp/submissions/{id}":                       "mcp_submissions:submit",
	"GET /api/admin/mcp/sessions":                                  "mcp_sessions:read",
	"POST /api/admin/mcp/sessions/{id}/terminate":                  "mcp_sessions:manage",
	"POST /api/admin/mcp/openapi-sources":                          "mcp_connect:manage",
	"PUT /api/admin/mcp/openapi-sources/{id}":                      "mcp_connect:manage",
	"GET /api/admin/mcp/openapi-sources/{id}/snapshots/{snapshot}": "mcp_connect:read",
	"POST /api/admin/mcp/servers/{id}/oauth/connect":               "mcp_oauth:self",
	"DELETE /api/admin/mcp/servers/{id}/oauth":                     "mcp_oauth:self",
	"GET /api/admin/mcp/oauth/reuse":                               "mcp_oauth:self",
	"POST /api/admin/mcp/servers/{id}/oauth/reuse":                 "mcp_oauth:self",
	"DELETE /api/admin/mcp/servers/{id}/oauth/reuse":               "mcp_oauth:self",
	"POST /api/admin/organizations":                                "organizations:manage",
	"PUT /api/admin/organizations/{id}":                            "organizations:manage",
	"DELETE /api/admin/organizations/{id}":                         "organizations:manage",
	"PUT /api/admin/organizations/{id}/model-aliases/{alias}":      "organizations:manage",
	"DELETE /api/admin/organizations/{id}/model-aliases/{alias}":   "organizations:manage",
	"PUT /api/admin/teams/{id}/organization":                       "organizations:manage",
	"PUT /api/admin/teams/{id}":                                    "teams:manage",
	"DELETE /api/admin/teams/{id}":                                 "teams:manage",
	"PUT /api/admin/teams/{id}/policy":                             "teams:manage",
	"DELETE /api/admin/teams/{id}/policy":                          "teams:manage",
	"GET /api/admin/keys":                                          "keys:read",
	"GET /api/admin/keys/page":                                     "keys:read",
	"GET /api/admin/projects":                                      "keys:read",
	"POST /api/admin/projects":                                     "teams:manage",
	"PUT /api/admin/projects/{team}/{id}":                          "teams:manage",
	"PATCH /api/admin/keys/{id}/ownership":                         "keys:manage",
	"GET /api/admin/keys/{id}/detail":                              "keys:read",
	"GET /api/admin/keys/{id}/savings":                             "keys:read",
	"GET /api/admin/client-connect":                                "keys:read",
	"GET /api/admin/teams/{id}/member-permissions":                 "teams:read",
	"POST /api/admin/models/{id}/test":                             "models:manage",
	"POST /api/admin/ask":                                          "analytics:read",
	// The session Playground: the mux pattern, and the
	// documented path whose last parameter spans several segments.
	"GET /api/admin/playground/catalog":               "playground:use",
	"GET /api/admin/playground/{version}/{route...}":  "playground:use",
	"GET /api/admin/playground/{version}/{route}":     "playground:use",
	"POST /api/admin/playground/{version}/{route...}": "playground:use",
	"POST /api/admin/playground/{version}/{route}":    "playground:use",
	"POST /api/admin/ask/proposals/{id}/confirm":      "analytics:read",
	"POST /api/admin/ask/proposals/{id}/cancel":       "analytics:read",
	"PUT /api/admin/teams/{id}/member-permissions":    "keys:manage",
	"GET /api/admin/keys/{id}/auto-route-usage":       "keys:read",
	"POST /api/admin/keys":                            "keys:manage",
	"POST /api/admin/keys/{id}/revoke":                "keys:manage",
	"DELETE /api/admin/keys/{id}":                     "keys:manage",
	"PUT /api/admin/keys/{id}/owner":                  "ownership:manage",
	"PUT /api/admin/keys/{id}/require":                "keys:manage",
	"PUT /api/admin/teams/{id}/require":               "teams:manage",
	"GET /api/admin/cache-backend":                    "infrastructure:manage",
	// Local inference: reading the pools and their replicas,
	// starting and stopping a replica, and changing the pools are three
	// permissions; only a global admin holds the last.
	"GET /api/admin/local-inference":                                         "local_inference:read",
	"PUT /api/admin/local-inference":                                         "local_inference:manage",
	"DELETE /api/admin/local-inference":                                      "local_inference:manage",
	"POST /api/admin/local-inference/pools/{id}/replicas/{replica}/{action}": "local_inference:operate",
	"GET /api/admin/invitations":                                             "users:manage",
	"GET /api/admin/access-groups":                                           "access_groups:read",
	"PUT /api/admin/access-groups/{id}":                                      "access_groups:manage",
	"DELETE /api/admin/access-groups/{id}":                                   "access_groups:manage",
	"POST /api/admin/invitations":                                            "users:manage",
	"GET /api/admin/invitation-email":                                        "users:manage",
	"GET /api/admin/idp-team-sync":                                           "users:manage",
	"PUT /api/admin/idp-team-sync":                                           "users:manage",
	"DELETE /api/admin/idp-team-sync":                                        "users:manage",
	"PUT /api/admin/invitation-email":                                        "users:manage",
	"DELETE /api/admin/invitation-email":                                     "users:manage",
	"POST /api/admin/invitation-email/test":                                  "users:manage",
	"DELETE /api/admin/invitations/{id}":                                     "users:manage",
	"POST /api/admin/users/bulk":                                             "users:manage",
	"PUT /api/admin/cache-backend":                                           "infrastructure:manage",
	"DELETE /api/admin/cache-backend":                                        "infrastructure:manage",
	"GET /api/admin/workloads":                                               "workloads:read",
	"GET /api/admin/workloads/{id}":                                          "workloads:read",
	"POST /api/admin/workloads":                                              "ownership:manage",
	"PUT /api/admin/workloads/{id}":                                          "ownership:manage",
	"DELETE /api/admin/workloads/{id}":                                       "ownership:manage",
	"POST /api/admin/workloads/{id}/revoke-keys":                             "ownership:manage",

	// The manual release of an unknown reservation, its review list
	// and its finance trail are one permission, held by the global
	// administrator and, for its own organization, the organization admin.
	// Artifacts (artifacts): the library reads only the pages the session
	// may open, so every console role reaches it; sharing and deleting
	// check the page's owner or manager in the handler.
	"GET /api/admin/artifacts":              "session:read",
	"GET /api/admin/artifacts/{id}":         "session:read",
	"PUT /api/admin/artifacts/{id}/sharing": permArtifactsShare,
	"DELETE /api/admin/artifacts/{id}":      permArtifactsPublish,
	"GET /api/admin/artifacts/settings":     "config:read",
	"PUT /api/admin/artifacts/settings":     "features:manage",
	"DELETE /api/admin/artifacts/settings":  "features:manage",
	// The object store's pending objects name pages and stores of every
	// organization: listed, deleted and adopted by the global operator who
	// edits the settings, never by a session scoped to a team or an
	// organization.
	"GET /api/admin/artifacts/objects":                  "features:manage",
	"DELETE /api/admin/artifacts/objects":               "features:manage",
	"POST /api/admin/artifacts/objects/adopt":           "features:manage",
	"GET /api/admin/quota-finance/unknown-reservations": permQuotaReservationsRelease,
	"GET /api/admin/quota-finance/manual-releases":      permQuotaReservationsRelease,
	"POST /api/admin/quota-finance/release-unknown":     permQuotaReservationsRelease,
}

func consolePermissions(role string) map[string]bool {
	p := map[string]bool{}
	add := func(values ...string) {
		for _, v := range values {
			p[v] = true
		}
	}
	switch role {
	case "admin":
		add("jwt:manage")
		for _, permission := range controlRoutePermissions {
			p[permission] = true
		}
		// The top of the content ladder: every content
		// permission, the received view included.
		add(contentPermissions...)
		add("playground:use", "models:read", "providers:read", "mcp:read", "features:read", "rates:read", "endpoints:read")
		// Sharing a saved view with any team or organization. No
		// route names this permission either.
		add("saved_views:share")
		// Sharing a dashboard with any team or organization. No
		// route names this permission either.
		add("dashboards:share")
		// Every team's and organization's alerts and rules, and the
		// global rules. No route names this permission, so the loop above
		// does not grant it.
		add("alert_rules:global")
		// The monitors of every team. No route names this
		// permission either.
		add("monitors:global")
		// Every page of every organization: list, restrict, delete.
		// No route names this permission either.
		add(permArtifactsManage)
	case "viewer":
		// The read-only role reads how the judges agree with
		// the reviewers; it writes nothing.
		add(evaltypes.PermReviewCalibrate)
		// Read every alert and rule, global ones included.
		add("alert_rules:read", "alert_rules:global")
		// Read every team's monitors.
		add("monitors:read", "monitors:global")
		// Saving one's own analytics views is not a configuration
		// write; the store binds every view to the session identity.
		add("analytics_views:save")
		// Read shared views and keep one's own; sharing stays
		// with administrators.
		add("saved_views:read", "saved_views:save")
		// Read shared dashboards and keep one's own; sharing stays
		// with administrators.
		add("dashboards:read", "dashboards:save")
		add("boot_settings:read")
		add("destinations:read")
		add("realtime:read")
		add("logging:read")
		add("alerts:read")
		add("guardrails:read")
		add("recycle_bin:read")
		add("access_groups:read")
		add("workloads:read")
		add("skills:read")
		add("quotas:read")
		add("customers:read")
		add("resilience:read")
		add("local_inference:read")
		add("organizations:read")
		add("mcp_connect:read")
		// The execution trail holds metadata only.
		add("mcp_audit:read")
		// MCP ingress sessions of every team, read only.
		add("mcp_sessions:read")
		// Queue counts and dead-letter metadata; payloads need manage.
		add("queues:read")
		// The extension inventory and execution audit never execute code.
		add("extensions:read")
		add("vector_stores:read")
		add("evals:read")
		// Topics of every team, read only; summary text still
		// follows the content ladder.
		add(permTopicsRead)
		// Route experiments of every team, read only.
		add(permRouteExperimentsRead)
		add("batches:read")
		add("batches:read")
		add("fine_tuning:read")
		add("containers:read")
		// Connecting one's own MCP account is self-service for every named
		// role; the handler binds it to the session user only.
		add("mcp_oauth:self")
		add("playground:use", "prices:read", "session:read", "config:read", "analytics:read", "logs:read", "audit:read", "teams:read", "keys:read", "catalog:read", "models:read", "providers:read", "mcp:read", "features:read", "rates:read", "endpoints:read")
		// The lowest rung of the content ladder: metadata and
		// structural items, never content.
		add(permContentStructure)
	case "operator":
		// Least privilege. The operator
		// changes routing and reads no request data, so of captured content
		// it holds the lowest rung alone: metadata and structural items.
		add(permContentStructure)
		// Operational (global) alerts are the operator's to read.
		add("alert_rules:read", "alert_rules:global")
		add("quotas:read", "features:read")
		add("resilience:read", "resilience:manage")
		// An operator sees the replicas and starts and stops them;
		// changing the pools stays with the global admin.
		add("local_inference:read", "local_inference:operate")
		add("mcp_credentials:manage")
		add("mcp_oauth:self")
		add("mcp_audit:read")
		add("mcp_sessions:read", "mcp_sessions:manage")
		add("queues:read", "queues:manage")
		add("extensions:read")
		add("playground:use", "session:read", "config:read", "catalog:read", "models:read", "models:manage", "providers:read", "providers:manage", "mcp:read", "mcp:manage", "rates:read", "rates:manage", "endpoints:read")
	case "user", "team_viewer", "team_admin":
		add("skills:read")
		// Members propose skills for review; the handler binds the
		// submission to the session's live memberships.
		if role != "team_viewer" {
			add("skills:submit")
		}
		add("prompts:read")
		add("mcp_oauth:self")
		// Publishing and sharing one's own pages (artifacts); a team
		// viewer reads what is shared with it and publishes nothing.
		if role != "team_viewer" {
			add(permArtifactsPublish, permArtifactsShare)
		}
		// Alerts and rules of the session's teams, scoped in the
		// handlers and again in each store statement.
		add("alert_rules:read")
		// The monitors of the session's teams, scoped in the
		// handlers and again in each store statement.
		add("monitors:read")
		add("playground:use", "session:read", "config:read", "analytics:read", "logs:read", "teams:read", "keys:read")
		// Own saved views; shares are limited to live memberships.
		add("analytics_views:save")
		// Every member reads the views of its teams and keeps
		// its own; the team administrator shares.
		add("saved_views:read", "saved_views:save")
		// Every member reads the dashboards of its teams and keeps
		// its own; the team administrator shares.
		add("dashboards:read", "dashboards:save")
		// MCP ingress sessions of the session's teams; terminating needs
		// team administration of the owning team.
		add("mcp_sessions:read")
		// Scoped in the handler to the session teams (writes: administered teams).
		add("vector_stores:read")
		add("evals:read")
		// Topics of the session's teams (names, counts, figures);
		// the team administrator creates and changes maps.
		add(permTopicsRead)
		// Route experiments of the session's teams; the team
		// administrator creates, changes and stops them, and triages the
		// failure insights.
		add(permRouteExperimentsRead)
		add("fine_tuning:read")
		add("containers:read")
		// Every member reads structure; content starts at the
		// team administrator.
		add(permContentStructure)
		// A member reviews the items of the queues they are
		// named on; what they read of the content is the ladder's.
		if role != "team_viewer" {
			add(evaltypes.PermReviewAnnotate)
		}
		if role == "team_admin" {
			add(permContentSent, permContentReasoning, permContentMedia)
			// Replay a captured request of an administered team
			// as oneself (request_replay).
			add(permRequestReplay)
			// Share a saved view with an administered team (an
			// organization admin, with its organization) and manage those.
			add("saved_views:share")
			// Share a dashboard with an administered team (an
			// organization admin, with its organization) and manage those.
			add("dashboards:share")
			// Publish, pause and backfill an evaluator of an
			// administered team, and test one on real traffic.
			add("evaluators:publish", "evaluators:test")
			// Customers of administered teams, scoped in the
			// handlers and again in each store transaction.
			add("customers:read", "customers:manage", "customer_credentials:manage", "customer_overrides:approve")
			// Rules and alert actions of administered teams (and,
			// for an organization admin, of its organization).
			add("alert_rules:manage")
			// Queues, assignment and calibration of the
			// administered teams.
			add(evaltypes.PermReviewAssign, evaltypes.PermReviewQueuesManage, evaltypes.PermReviewCalibrate)
			// Monitors of administered teams.
			add("monitors:manage")
			add("keys:manage")
			add("vector_stores:manage")
			add("evals:manage")
			add(permTopicsManage)
			add(permRouteExperimentsManage, permInsightsManage, "valuation:revalue")
			add("batches:manage")
			add("fine_tuning:manage")
			add("containers:manage")
			// Scoped in the handler to teams the session administers.
			add("mcp_credentials:manage")
			// Propose MCP servers and end sessions of administered teams.
			add("mcp_submissions:submit", "mcp_sessions:manage")
			// The team's extension view, submissions and bindings,
			// scoped in the handlers to administered teams.
			add("extensions:read", "extensions:submit", "extensions:bind")
		}
	}
	return p
}

func consoleRouteAllowed(role string, r *http.Request) bool {
	if role == customerCredentialRole {
		return customerCredentialRoute(r.Pattern)
	}
	if (r.Pattern == "GET /api/admin/model-rankings/settings" || r.Pattern == "GET /api/admin/model-registry/settings" || r.Pattern == "GET /api/admin/hub/listings") && role != "admin" && role != "viewer" && role != "operator" {
		return false
	}
	permission, exists := controlRoutePermissions[r.Pattern]
	return exists && (consolePermissions(role)[permission] || memberKeyRoute(role, r) || memberPromptRoute(role, r))
}

func consoleRoleEnabled(c *config.Config, role string) bool {
	if role == "org_admin" {
		return corekit.OrganizationAdminsEnabled(c) && c.Features["granular_rbac"]
	}
	if len(consolePermissions(role)) == 0 {
		return false
	}
	if (role == "operator" || role == "user") && !c.Features["granular_rbac"] {
		return false
	}
	return true
}

// Sorted identifiers make session/config responses stable and easy to inspect.
func permissionNames(role string) []string {
	names := []string{}
	for name := range consolePermissions(role) {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
