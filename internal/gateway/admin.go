package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/eehooks"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"github.com/m7gtw/gateway/web"
)

const adminCookie = eehooks.AdminCookie

type adminSessionContextKey struct{}

// adminSession is a console session. The type lives in a package of its
// own so that a module outside the gateway can be handed one.
type adminSession = consolesession.Session

func (s *Server) adminRoutes(mux *http.ServeMux) {
	for _, route := range eehooks.SSORoutes {
		mux.HandleFunc(route.Pattern, route.Handler(serverHost{s}))
	}
	s.nativeMFARoutes(mux)
	for _, route := range eehooks.CustomRolesRoutes {
		mux.HandleFunc(route.Pattern, route.Handler(serverHost{s}))
	}
	for _, route := range eehooks.PromptDelegationRoutes {
		mux.HandleFunc(route.Pattern, route.Handler(serverHost{s}))
	}
	mux.HandleFunc("GET /customer-view", s.serveCustomerView)
	mux.HandleFunc("GET /v1/customer-view", s.customerView)
	mux.HandleFunc("GET /hub", s.servePublicModelHub)
	mux.HandleFunc("GET /hub/{$}", s.servePublicModelHub)
	mux.HandleFunc("GET /registry", s.servePublicModelRegistry)
	mux.HandleFunc("GET /registry/{path...}", s.servePublicModelRegistry)
	mux.HandleFunc("GET /v1/registry/quality", s.publicRegistryQuality)
	mux.HandleFunc("GET /v1/registry/history", s.publicRegistryHistory)
	mux.HandleFunc("GET /v1/registry/history.rss", s.publicRegistryRSS)
	mux.HandleFunc("GET /v1/registry/lifecycle", s.publicRegistryLifecycle)
	mux.HandleFunc("GET /v1/registry/benchmarks", s.publicRegistryBenchmarks)
	mux.HandleFunc("POST /v1/registry/cost-comparison", s.publicRegistryWorkload)
	mux.HandleFunc("GET /v1/registry/compare", s.publicRegistryCompare)
	mux.HandleFunc("GET /v1/registry/providers", s.publicRegistryProviderList)
	mux.HandleFunc("GET /v1/registry/providers/{id}", s.publicRegistryProviderDetail)
	mux.HandleFunc("GET /v1/registry/models", s.publicRegistryList)
	mux.HandleFunc("GET /v1/registry/models/{id}", s.publicRegistryDetail)
	mux.HandleFunc("GET /api/admin/model-registry/settings", s.getModelRegistrySettings)
	mux.HandleFunc("PUT /api/admin/model-registry/settings", s.putModelRegistrySettings)
	mux.HandleFunc("DELETE /api/admin/model-registry/settings", s.revertModelRegistrySettings)
	mux.HandleFunc("GET /v1/hub/models", s.publicModelHub)
	mux.HandleFunc("GET /v1/hub/mcp-servers", s.publicHubList(config.HubKindMCPServers))
	mux.HandleFunc("GET /v1/hub/agents", s.publicHubList(config.HubKindAgents))
	mux.HandleFunc("GET /v1/hub/skills", s.publicHubList(config.HubKindSkills))
	mux.HandleFunc("GET /api/admin/security/managed-key-cache", s.getManagedKeyCachePolicy)
	mux.HandleFunc("PUT /api/admin/security/managed-key-cache", s.putManagedKeyCachePolicy)
	mux.HandleFunc("DELETE /api/admin/security/managed-key-cache", s.revertManagedKeyCachePolicy)
	mux.HandleFunc("GET /api/admin/hub/listings", s.getPublicHubListings)
	mux.HandleFunc("PUT /api/admin/hub/listings", s.putPublicHubListings)
	mux.HandleFunc("DELETE /api/admin/hub/listings", s.revertPublicHubListings)
	mux.HandleFunc("POST /api/admin/pricing/estimate", s.estimateAdvisoryCost)
	mux.HandleFunc("GET /ui", s.serveUI)
	mux.HandleFunc("GET /ui/{path...}", s.serveUI)
	mux.HandleFunc("POST /api/admin/login", s.boundedLogin)
	mux.HandleFunc("GET /api/admin/setup", s.setupState)
	mux.HandleFunc("POST /api/admin/setup", s.boundedSetup)
	mux.HandleFunc("POST /api/admin/logout", s.logout)
	mux.HandleFunc("GET /api/admin/session", s.session)
	mux.HandleFunc("GET /api/admin/model-rankings", s.getModelRankings)
	mux.HandleFunc("GET /api/admin/model-rankings/settings", s.getModelRankingsSettings)
	mux.HandleFunc("PUT /api/admin/model-rankings/settings", s.putModelRankingsSettings)
	mux.HandleFunc("DELETE /api/admin/model-rankings/settings", s.revertModelRankingsSettings)
	mux.HandleFunc("GET /api/admin/config", s.adminConfig)
	mux.HandleFunc("GET /api/admin/users", s.listConsoleUsers)
	mux.HandleFunc("GET /api/admin/users/page", s.userInventory)
	mux.HandleFunc("GET /api/admin/users/{id}/detail", s.userDetail)
	mux.HandleFunc("POST /api/admin/users", s.createConsoleUser)
	mux.HandleFunc("PUT /api/admin/users/{id}", s.updateConsoleUser)
	mux.HandleFunc("DELETE /api/admin/users/{id}", s.disableConsoleUser)
	mux.HandleFunc("PUT /api/admin/features/{id}", s.setFeature)
	mux.HandleFunc("DELETE /api/admin/features/{id}", s.revertFeature)
	mux.HandleFunc("PUT /api/admin/rate-policies/{id}", s.upsertRatePolicy)
	mux.HandleFunc("DELETE /api/admin/rate-policies/{id}", s.deleteRatePolicy)
	mux.HandleFunc("GET /api/admin/rate-policies/status", s.ratePolicyStatus)
	s.registerSkillRoutes(mux)
	s.registerQuotaRoutes(mux)
	s.registerQuotaGovernanceRoutes(mux)
	s.registerQuotaFinanceRoutes(mux)
	mux.HandleFunc("POST /api/admin/quota-finance/import-native", s.quotaFinanceImportNative)
	mux.HandleFunc("GET /api/admin/quota-finance/connectors", s.listBillingConnectors)
	mux.HandleFunc("POST /api/admin/quota-finance/connectors/{id}/sync", s.syncBillingConnector)
	mux.HandleFunc("GET /api/admin/quota-finance/reconciliation", s.financeReconciliation)
	mux.HandleFunc("GET /api/admin/external-usage", s.externalUsageReport)
	mux.HandleFunc("GET /api/admin/external-usage/connectors", s.listUsageConnectors)
	mux.HandleFunc("POST /api/admin/external-usage/connectors/{id}/sync", s.syncUsageConnector)
	mux.HandleFunc("GET /api/admin/optimization", s.optimizationReport)
	mux.HandleFunc("GET /api/admin/optimization/baselines", s.listOptimizationBaselines)
	mux.HandleFunc("POST /api/admin/optimization/baselines", s.createOptimizationBaseline)
	mux.HandleFunc("GET /api/admin/catalog/models", s.externalModelCatalog)
	mux.HandleFunc("POST /api/admin/catalog/models", s.draftProviderCatalog)
	mux.HandleFunc("GET /api/admin/pricing", s.adminPricing)
	mux.HandleFunc("GET /api/admin/price-book", s.getPriceBook)
	mux.HandleFunc("PUT /api/admin/price-book", s.replacePriceBook)
	mux.HandleFunc("DELETE /api/admin/price-book", s.revertPriceBook)
	mux.HandleFunc("GET /api/admin/price-book/history", s.priceBookHistory)
	mux.HandleFunc("GET /api/admin/price-book/history/{version}", s.priceBookRevision)
	s.catalogReviewRoutes(mux)
	s.gitopsRoutes(mux)
	s.fxRoutes(mux)
	s.trashRoutes(mux)
	mux.HandleFunc("GET /api/admin/resilience", s.adminResilience)
	mux.HandleFunc("GET /api/admin/analytics", s.analytics)
	mux.HandleFunc("GET /api/admin/analytics/query", s.analyticsQuery)
	mux.HandleFunc("GET /api/admin/valuation", s.adminUsageValuation)
	mux.HandleFunc("GET /api/admin/valuation/consistency", s.adminChargeConsistency)
	mux.HandleFunc("POST /api/admin/valuation/revalue/preview", s.adminPreviewUsageRevaluation)
	mux.HandleFunc("POST /api/admin/valuation/revalue", s.adminApplyUsageRevaluation)
	mux.HandleFunc("GET /api/admin/analytics/export", s.analyticsExport)
	s.registerAnalyticsViewRoutes(mux)
	mux.HandleFunc("GET /api/admin/logs", s.adminLogs)
	mux.HandleFunc("GET /api/admin/logs/export", s.adminLogsExport)
	for _, route := range eehooks.AuditExplorerRoutes {
		mux.HandleFunc(route.Pattern, route.Handler(serverHost{s}))
	}
	mux.HandleFunc("GET /api/admin/requests/{id}", s.adminRequest)
	mux.HandleFunc("GET /api/admin/requests/{id}/journey", s.requestJourney)
	s.spanStoreRoutes(mux)
	s.otlpIngestRoutes(mux)
	s.mcpAppsSettingsRoutes(mux)
	s.managementMCPRoutes(mux)
	s.responseHeadersRoutes(mux)
	s.traceExplorerRoutes(mux)
	s.sessionExplorerRoutes(mux)
	s.agentInsightsRoutes(mux)
	s.queryRoutes(mux)
	s.agentRunRoutes(mux)
	s.topicsRoutes(mux)
	mux.HandleFunc("POST /api/admin/client-sources/erase", s.eraseClientSources)
	mux.HandleFunc("PUT /api/admin/models/{id}", s.updateModel)
	mux.HandleFunc("GET /api/admin/models/{id}/routing-versions", s.listRoutingVersions)
	// Route experiments, wasted spend and failure insights.
	for _, route := range eehooks.RouteExperimentRoutes {
		mux.HandleFunc(route.Pattern, route.Handler(serverHost{s}))
	}
	mux.HandleFunc("GET /api/admin/insights/wasted-spend", s.wastedSpend)
	mux.HandleFunc("GET /api/admin/insights/failures", s.insightFailures)
	mux.HandleFunc("PUT /api/admin/insights/failures/{fingerprint}", s.setInsightStatus)
	mux.HandleFunc("POST /api/admin/evals/datasets/from-guardrail-cases", s.datasetFromGuardrailCases)
	mux.HandleFunc("POST /api/admin/models/{id}/routing-versions/{version}/rollback", s.rollbackRoutingVersion)
	mux.HandleFunc("DELETE /api/admin/models/{id}", s.deleteModel)
	mux.HandleFunc("POST /api/admin/models/{id}/unpublish", s.unpublishModelHub)
	mux.HandleFunc("POST /api/admin/models/{id}/test", s.testModel)
	mux.HandleFunc("POST /api/admin/ask", s.askAI)
	mux.HandleFunc("GET /api/admin/playground/catalog", s.playgroundCatalog)
	mux.HandleFunc("POST /api/admin/playground/{version}/{route...}", s.playgroundSession)
	mux.HandleFunc("GET /api/admin/playground/{version}/{route...}", s.playgroundSession)
	mux.HandleFunc("POST /api/admin/ask/proposals/{id}/confirm", s.confirmAskProposal)
	mux.HandleFunc("POST /api/admin/ask/proposals/{id}/cancel", s.cancelAskProposal)
	mux.HandleFunc("PUT /api/admin/providers/{id}", s.upsertProvider)
	mux.HandleFunc("DELETE /api/admin/providers/{id}", s.deleteProvider)
	mux.HandleFunc("PUT /api/admin/mcp/servers/{id}", s.upsertMCP)
	mux.HandleFunc("DELETE /api/admin/mcp/servers/{id}", s.deleteMCP)
	mux.HandleFunc("GET /api/admin/mcp/health", s.listMCPHealth)
	for _, route := range eehooks.MCPAuditRoutes {
		mux.HandleFunc(route.Pattern, route.Handler(serverHost{s}))
	}
	mux.HandleFunc("GET /api/admin/mcp/catalog", s.mcpCatalog)
	mux.HandleFunc("GET /api/admin/mcp/servers/{id}/credentials", s.listMCPTeamCredentials)
	mux.HandleFunc("PUT /api/admin/mcp/servers/{id}/credentials/{team}", s.putMCPTeamCredential)
	mux.HandleFunc("DELETE /api/admin/mcp/servers/{id}/credentials/{team}", s.deleteMCPTeamCredential)
	mux.HandleFunc("GET /api/admin/recycle-bin", s.listRecycleBin)
	mux.HandleFunc("GET /api/admin/analytics/rollups", s.listRollups)
	mux.HandleFunc("GET /api/admin/analytics/stages", s.stageCoverage)
	mux.HandleFunc("POST /api/admin/analytics/rollups/rebuild", s.rebuildRollups)
	mux.HandleFunc("GET /api/admin/sessions/{id}", s.sessionSummary)
	mux.HandleFunc("GET /api/admin/sessions/{id}/graph", s.agentSessionGraph)
	s.organizationRoutes(mux)
	s.mcpUserOAuthRoutes(mux)
	s.mcpUserCredentialRoutes(mux)
	s.mcpManagedRoutes(mux)
	mux.HandleFunc("GET /api/admin/guardrails", s.listGuardrails)
	mux.HandleFunc("PUT /api/admin/guardrails/{id}", s.upsertGuardrail)
	mux.HandleFunc("DELETE /api/admin/guardrails/{id}", s.deleteGuardrail)
	mux.HandleFunc("POST /api/admin/guardrails/simulate", s.simulateGuardrail)
	mux.HandleFunc("POST /api/admin/guardrails/test", s.testGuardrails)
	mux.HandleFunc("GET /api/admin/guardrails/catalog", s.guardrailCatalog)
	mux.HandleFunc("GET /api/admin/guardrails/datasets", s.guardrailDatasets)
	mux.HandleFunc("POST /api/admin/guardrails/{id}/evaluate", s.evaluateGuardrail)
	mux.HandleFunc("GET /api/admin/event-webhooks", s.listEventWebhooks)
	mux.HandleFunc("GET /api/admin/event-webhooks/{id}", s.getEventWebhook)
	mux.HandleFunc("PUT /api/admin/event-webhooks/{id}", s.mutateEventWebhook)
	mux.HandleFunc("DELETE /api/admin/event-webhooks/{id}", s.mutateEventWebhook)
	mux.HandleFunc("POST /api/admin/event-webhooks/{id}/rotate", s.mutateEventWebhook)
	mux.HandleFunc("POST /api/admin/event-webhooks/{id}/test", s.queueEventWebhookDelivery)
	mux.HandleFunc("GET /api/admin/event-webhook-deliveries", s.listEventWebhookDeliveries)
	mux.HandleFunc("POST /api/admin/event-webhooks/{id}/deliveries/{event_id}/retry", s.queueEventWebhookDelivery)
	mux.HandleFunc("GET /api/admin/alert-channels", s.listAlertChannels)
	mux.HandleFunc("PUT /api/admin/alert-channels/{id}", s.upsertAlertChannel)
	mux.HandleFunc("DELETE /api/admin/alert-channels/{id}", s.deleteAlertChannel)
	mux.HandleFunc("POST /api/admin/alert-channels/{id}/test", s.testAlertChannel)
	mux.HandleFunc("GET /api/admin/alert-deliveries", s.listAlertDeliveries)
	mux.HandleFunc("POST /api/admin/alert-deliveries/{channel}/{alert}/retry", s.retryAlertDelivery)
	mux.HandleFunc("GET /api/admin/local-inference", s.adminLocalInference)
	mux.HandleFunc("PUT /api/admin/local-inference", s.putLocalInference)
	mux.HandleFunc("DELETE /api/admin/local-inference", s.deleteLocalInference)
	mux.HandleFunc("POST /api/admin/local-inference/pools/{id}/replicas/{replica}/{action}", s.localReplicaAction)
	mux.HandleFunc("GET /api/admin/branding", s.adminBranding)
	mux.HandleFunc("GET /api/admin/branding/public", s.publicBranding)
	mux.HandleFunc("PUT /api/admin/branding", s.putBranding)
	mux.HandleFunc("DELETE /api/admin/branding", s.deleteBranding)
	mux.HandleFunc("POST /api/admin/mcp/servers/{id}/health", s.checkMCPHealth)
	mux.HandleFunc("GET /api/admin/mcp/scheduled-health", s.listMCPScheduledHealth)
	mux.HandleFunc("PUT /api/admin/mcp/servers/{id}/scheduled-health", s.putMCPScheduledHealth)
	mux.HandleFunc("GET /api/admin/teams", s.listTeams)
	mux.HandleFunc("GET /api/admin/teams/page", s.teamInventory)
	mux.HandleFunc("GET /api/admin/teams/{id}/detail", s.teamDetail)
	mux.HandleFunc("POST /api/admin/teams", s.createTeam)
	mux.HandleFunc("PUT /api/admin/teams/{id}", s.updateTeam)
	mux.HandleFunc("DELETE /api/admin/teams/{id}", s.deleteTeam)
	mux.HandleFunc("GET /api/admin/provider-presets", s.listProviderPresets)
	mux.HandleFunc("POST /api/admin/auto-routes/test", s.testAutoRoute)
	mux.HandleFunc("POST /api/admin/auto-routes/tuning/suggest", s.suggestAutoRouteTuning)
	mux.HandleFunc("POST /api/admin/auto-routes/tuning/replay", s.replayAutoRouteTuning)
	s.registerA2A(mux)
	mux.HandleFunc("GET /api/admin/panic", s.getPanic)
	mux.HandleFunc("POST /api/admin/panic", s.setPanic(true))
	mux.HandleFunc("DELETE /api/admin/panic", s.setPanic(false))
	mux.HandleFunc("PUT /api/admin/teams/{id}/policy", s.setTeamPolicy)
	mux.HandleFunc("DELETE /api/admin/teams/{id}/policy", s.revertTeamPolicy)
	mux.HandleFunc("GET /api/admin/security/key-policy", s.getKeyPolicy)
	mux.HandleFunc("PUT /api/admin/security/key-policy", s.putKeyPolicy)
	mux.HandleFunc("DELETE /api/admin/security/key-policy", s.revertKeyPolicy)
	mux.HandleFunc("GET /api/admin/keys/{id}/tags", s.getKeyTags)
	mux.HandleFunc("PUT /api/admin/keys/{id}/tags", s.putKeyTags)
	mux.HandleFunc("GET /api/admin/keys", s.listKeys)
	mux.HandleFunc("GET /api/admin/keys/{id}/source-cidrs", s.getKeySourceCIDRs)
	mux.HandleFunc("PUT /api/admin/keys/{id}/source-cidrs", s.putKeySourceCIDRs)
	mux.HandleFunc("GET /api/admin/keys/{id}/stream-settle", s.getKeyStreamSettle)
	mux.HandleFunc("PUT /api/admin/keys/{id}/stream-settle", s.putKeyStreamSettle)
	mux.HandleFunc("GET /api/admin/keys/{id}/cache-only", s.getKeyCacheOnly)
	mux.HandleFunc("PUT /api/admin/keys/{id}/cache-only", s.putKeyCacheOnly)
	mux.HandleFunc("GET /api/admin/keys/{id}/cache-group", s.getKeyCacheGroup)
	mux.HandleFunc("PUT /api/admin/keys/{id}/cache-group", s.putKeyCacheGroup)
	mux.HandleFunc("GET /api/admin/keys/page", s.keyInventory)
	mux.HandleFunc("GET /api/admin/projects", s.keyProjects)
	mux.HandleFunc("POST /api/admin/projects", s.writeProject)
	mux.HandleFunc("PUT /api/admin/projects/{team}/{id}", s.writeProject)
	mux.HandleFunc("PATCH /api/admin/keys/{id}/ownership", s.editKeyOwnership)
	mux.HandleFunc("GET /api/admin/keys/{id}/detail", s.keyDetail)
	mux.HandleFunc("GET /api/admin/keys/{id}/savings", s.keySavings)
	mux.HandleFunc("GET /api/admin/client-connect", s.clientConnect)
	mux.HandleFunc("GET /api/admin/teams/{id}/member-permissions", s.getTeamMemberPermissions)
	mux.HandleFunc("PUT /api/admin/teams/{id}/member-permissions", s.putTeamMemberPermissions)
	mux.HandleFunc("GET /api/admin/keys/{id}/auto-route-usage", s.keyAutoRouteUsage)
	mux.HandleFunc("POST /api/admin/keys", s.createKey)
	mux.HandleFunc("POST /api/admin/keys/{id}/revoke", s.revokeKey)
	mux.HandleFunc("PUT /api/admin/keys/{id}/owner", s.setKeyOwner)
	mux.HandleFunc("GET /api/admin/access-groups", s.listAccessGroups)
	mux.HandleFunc("PUT /api/admin/access-groups/{id}", s.upsertAccessGroup)
	mux.HandleFunc("DELETE /api/admin/access-groups/{id}", s.deleteAccessGroup)
	mux.HandleFunc("GET /api/admin/invitations", s.listInvitations)
	mux.HandleFunc("POST /api/admin/invitations", s.createInvitation)
	mux.HandleFunc("DELETE /api/admin/invitations/{id}", s.revokeInvitation)
	mux.HandleFunc("POST /api/admin/invitations/accept", s.boundedAcceptInvitation)
	mux.HandleFunc("POST /api/admin/users/bulk", s.bulkInviteUsers)
	mux.HandleFunc("GET /api/admin/cache-backend", s.getCacheBackend)
	mux.HandleFunc("PUT /api/admin/cache-backend", s.putCacheBackend)
	mux.HandleFunc("DELETE /api/admin/cache-backend", s.deleteCacheBackend)
	mux.HandleFunc("GET /api/admin/workloads", s.listWorkloads)
	mux.HandleFunc("POST /api/admin/workloads", s.createWorkload)
	mux.HandleFunc("GET /api/admin/workloads/{id}", s.getWorkload)
	mux.HandleFunc("PUT /api/admin/workloads/{id}", s.updateWorkload)
	mux.HandleFunc("DELETE /api/admin/workloads/{id}", s.deleteWorkload)
	mux.HandleFunc("POST /api/admin/workloads/{id}/revoke-keys", s.revokeWorkloadKeys)
	for _, route := range eehooks.KeyRotationRoutes {
		mux.HandleFunc(route.Pattern, route.Handler(serverHost{s}))
	}
	mux.HandleFunc("GET /api/admin/routing-status", s.adminRoutingStatus)
	mux.HandleFunc("GET /api/admin/image-inputs", s.adminImageInputs)
	mux.HandleFunc("GET /api/admin/file-inputs", s.adminFileInputs)
	mux.HandleFunc("GET /api/admin/attribution-groups", s.getAttributionGroups)
	mux.HandleFunc("PUT /api/admin/attribution-groups", s.putAttributionGroups)
	mux.HandleFunc("DELETE /api/admin/attribution-groups", s.revertAttributionGroups)
	mux.HandleFunc("GET /api/admin/attribution-groups/versions", s.attributionGroupVersions)
	mux.HandleFunc("GET /api/admin/attribution-groups/report", s.attributionGroupReport)
	mux.HandleFunc("GET /api/admin/customer-portal", s.getCustomerPortal)
	mux.HandleFunc("PUT /api/admin/customer-portal/trusted-keys/{key_id}", s.putCustomerTrustedKey)
	mux.HandleFunc("DELETE /api/admin/customer-portal/trusted-keys/{key_id}", s.deleteCustomerTrustedKey)
	mux.HandleFunc("GET /api/admin/customer-portal/organizations", s.listCustomerOrganizations)
	mux.HandleFunc("GET /api/admin/customer-portal/organizations/{team}/{org}", s.getCustomerOrganization)
	mux.HandleFunc("PUT /api/admin/customer-portal/organizations/{team}/{org}", s.putCustomerOrganization)
	mux.HandleFunc("DELETE /api/admin/customer-portal/organizations/{team}/{org}", s.deleteCustomerOrganization)
	mux.HandleFunc("PUT /api/admin/customer-portal/organizations/{team}/{org}/{kind}/{id}", s.putCustomerChild)
	mux.HandleFunc("DELETE /api/admin/customer-portal/organizations/{team}/{org}/{kind}/{id}", s.deleteCustomerChild)
	mux.HandleFunc("PUT /api/admin/customer-portal/organizations/{team}/{org}/members/{id}/override", s.putCustomerOverride)
	mux.HandleFunc("DELETE /api/admin/customer-portal/organizations/{team}/{org}/members/{id}/override", s.deleteCustomerOverride)
	mux.HandleFunc("GET /api/admin/customer-portal/usage", s.customerUsage)
	mux.HandleFunc("GET /api/admin/customer-portal/organizations/{team}/{org}/export", s.exportCustomerOrganization)
	mux.HandleFunc("POST /api/admin/customer-portal/organizations/{team}/import", s.importCustomerOrganization)
	mux.HandleFunc("POST /api/admin/customer-portal/organizations/{team}/{org}/view-tokens", s.mintCustomerViewToken)
	mux.HandleFunc("POST /api/admin/customer-portal/view-tokens/{team}/{id}/revoke", s.revokeCustomerViewToken)
	mux.HandleFunc("GET /api/admin/customer-portal/override-requests", s.listCustomerOverrideRequests)
	mux.HandleFunc("POST /api/admin/customer-portal/organizations/{team}/{org}/members/{id}/override-requests", s.createCustomerOverrideRequest)
	mux.HandleFunc("POST /api/admin/customer-portal/override-requests/{id}/approve", s.approveCustomerOverrideRequest)
	mux.HandleFunc("POST /api/admin/customer-portal/override-requests/{id}/deny", s.denyCustomerOverrideRequest)
	mux.HandleFunc("GET /api/admin/customer-portal/credentials", s.listCustomerCredentials)
	mux.HandleFunc("POST /api/admin/customer-portal/credentials", s.createCustomerCredential)
	mux.HandleFunc("POST /api/admin/customer-portal/credentials/{id}/revoke", s.revokeCustomerCredential)
	mux.HandleFunc("GET /api/admin/usage-tags", s.getUsageTags)
	mux.HandleFunc("PUT /api/admin/usage-tags", s.replaceUsageTags)
	mux.HandleFunc("DELETE /api/admin/usage-tags", s.revertUsageTags)
	mux.HandleFunc("GET /api/admin/prompts", s.promptsList)
	mux.HandleFunc("GET /api/admin/prompts/{id}", s.promptsDetail)
	mux.HandleFunc("GET /api/admin/prompts/{id}/versions", s.promptsVersions)
	mux.HandleFunc("GET /api/admin/prompts/{id}/versions/{revision}", s.promptsVersion)
	mux.HandleFunc("PUT /api/admin/prompts/{id}", s.promptsSave)
	mux.HandleFunc("POST /api/admin/prompts/{id}/publish", s.promptsPublish)
	mux.HandleFunc("POST /api/admin/prompts/{id}/render", s.promptsRender)
	mux.HandleFunc("DELETE /api/admin/prompts/{id}", s.promptsRevert)
	// The traffic of a prompt's revisions and
	// the effective tracking settings.
	mux.HandleFunc("GET /api/admin/prompts/{id}/metrics", s.promptMetrics)
	mux.HandleFunc("POST /api/admin/prompts/{id}/versions/{revision}/render", s.renderPromptRevision)
	mux.HandleFunc("GET /api/admin/prompts/{id}/requests/{request_id}/variables", s.requestPromptVariables)
	mux.HandleFunc("POST /api/admin/prompts/{id}/versions/{revision}/improve", s.improvePrompt)
	mux.HandleFunc("GET /api/admin/prompt-improve", s.promptImproveSettings)
	mux.HandleFunc("PUT /api/admin/prompt-improve/{team}", s.setPromptImproveModel)
	mux.HandleFunc("DELETE /api/admin/prompt-improve/{team}", s.setPromptImproveModel)
	mux.HandleFunc("GET /api/admin/prompt-tracking", s.promptTrackingSettings)
	mux.HandleFunc("GET /api/admin/retention", s.getRetention)
	mux.HandleFunc("PUT /api/admin/retention", s.putRetention)
	mux.HandleFunc("DELETE /api/admin/retention", s.revertRetention)
	mux.HandleFunc("GET /api/admin/retention/preview", s.previewRetention)
	// The Enterprise modules linked into this binary: audit
	// retention and legal holds, and the ones that follow.
	for _, route := range eehooks.AdminRoutes {
		mux.HandleFunc(route.Pattern, route.Handler(serverHost{s}))
	}
	for _, route := range eehooks.PromptRoutes {
		mux.HandleFunc(route.Pattern, route.Handler(serverHost{s}))
	}
	for _, route := range eehooks.AttributionRoutes {
		mux.HandleFunc(route.Pattern, route.Handler(serverHost{s}))
	}
	for _, route := range eehooks.GuardrailRoutes {
		mux.HandleFunc(route.Pattern, route.Handler(serverHost{s}))
	}
	for _, route := range eehooks.ArtifactAdminRoutes {
		mux.HandleFunc(route.Pattern, route.Handler(serverHost{s}))
	}
	mux.HandleFunc("GET /api/admin/end-user-deletions", s.listEndUserDeletions)
	mux.HandleFunc("POST /api/admin/end-user-deletions", s.requestEndUserDeletion)
	mux.HandleFunc("GET /api/admin/end-user-deletions/{id}", s.getEndUserDeletion)
	mux.HandleFunc("GET /api/admin/durable-usage", s.adminDurableUsage)
	mux.HandleFunc("GET /api/admin/entitlements", s.listEntitlements)
	mux.HandleFunc("PUT /api/admin/entitlements/plans", s.putEntitlementPlan)
	mux.HandleFunc("DELETE /api/admin/entitlements/plans", s.revertEntitlementPlan)
	mux.HandleFunc("PUT /api/admin/entitlements/teams", s.putTeamEntitlement)
	mux.HandleFunc("DELETE /api/admin/entitlements/teams", s.revertTeamEntitlement)
	mux.HandleFunc("GET /api/admin/boot-settings", s.getBootSettings)
	mux.HandleFunc("PUT /api/admin/boot-settings", s.putBootSettings)
	mux.HandleFunc("DELETE /api/admin/boot-settings", s.revertBootSettings)
	mux.HandleFunc("GET /api/admin/database-settings", s.getDatabaseSettings)
	mux.HandleFunc("PUT /api/admin/database-settings", s.putDatabaseSettings)
	mux.HandleFunc("DELETE /api/admin/database-settings", s.revertDatabaseSettings)
	mux.HandleFunc("GET /api/admin/log-destination-policy", s.getLogDestinationPolicy)
	mux.HandleFunc("PUT /api/admin/log-destination-policy", s.putLogDestinationPolicy)
	mux.HandleFunc("DELETE /api/admin/log-destination-policy", s.revertLogDestinationPolicy)
	mux.HandleFunc("GET /api/admin/ask/settings", s.getAskAISettings)
	mux.HandleFunc("PUT /api/admin/ask/settings", s.putAskAISettings)
	mux.HandleFunc("DELETE /api/admin/ask/settings", s.revertAskAISettings)
	mux.HandleFunc("GET /api/admin/realtime-policy", s.getRealtimePolicy)
	mux.HandleFunc("PUT /api/admin/realtime-policy", s.putRealtimePolicy)
	mux.HandleFunc("DELETE /api/admin/realtime-policy", s.revertRealtimePolicy)
	mux.HandleFunc("GET /api/admin/logging", s.getLogging)
	mux.HandleFunc("PUT /api/admin/logging", s.putLogging)
	mux.HandleFunc("DELETE /api/admin/logging", s.revertLogging)
	mux.HandleFunc("GET /api/admin/stream-timeouts", s.getStreamClocks)
	mux.HandleFunc("PUT /api/admin/stream-timeouts", s.putStreamClocks)
	mux.HandleFunc("DELETE /api/admin/stream-timeouts", s.revertStreamClocks)
	mux.HandleFunc("GET /api/admin/resiliency", s.getResiliency)
	mux.HandleFunc("GET /api/admin/license", s.getLicense)
	mux.HandleFunc("PUT /api/admin/license", s.putLicense)
	mux.HandleFunc("DELETE /api/admin/license", s.revertLicense)
	mux.HandleFunc("GET /api/admin/cost-adjustments", s.getCostAdjustments)
	mux.HandleFunc("PUT /api/admin/cost-adjustments", s.putCostAdjustments)
	mux.HandleFunc("DELETE /api/admin/cost-adjustments", s.revertCostAdjustments)
	mux.HandleFunc("PUT /api/admin/resiliency", s.putResiliency)
	mux.HandleFunc("DELETE /api/admin/resiliency", s.revertResiliency)
	mux.HandleFunc("GET /api/admin/cache", s.adminCacheStatus)
	mux.HandleFunc("POST /api/admin/cache/ping", s.pingCache)
	mux.HandleFunc("GET /api/admin/proxy-pools", s.proxyPoolsStatus)
	mux.HandleFunc("GET /api/admin/savings", s.gatewaySavings)
	mux.HandleFunc("GET /api/admin/prompt-cache", s.promptCacheView)
	mux.HandleFunc("GET /api/admin/log-destinations", s.listLogDestinations)
	mux.HandleFunc("POST /api/admin/log-destinations/{id}/test", s.testLogDestination)
	mux.HandleFunc("GET /api/admin/jwt-bindings", s.listJWTBindings)
	mux.HandleFunc("PUT /api/admin/jwt-bindings", s.putJWTBinding)
	mux.HandleFunc("DELETE /api/admin/jwt-bindings", s.revertJWTBinding)
	mux.HandleFunc("DELETE /api/admin/cache", s.purgeExactCache)
	mux.HandleFunc("GET /api/admin/semantic-cache", s.adminSemanticCache)
	mux.HandleFunc("DELETE /api/admin/semantic-cache", s.purgeSemanticCache)
	mux.HandleFunc("DELETE /api/admin/keys/{id}", s.deleteKey)
}

func (s *Server) serveUI(w http.ResponseWriter, r *http.Request) {
	if !s.current(r).Features["ui"] {
		problem(w, 404, "feature_disabled", "UI is disabled")
		return
	}
	policy, err := web.ContentSecurityPolicy()
	if err != nil {
		s.fail(w, r, 500, "ui_bundle_invalid", "Console bundle is invalid", err)
		return
	}
	w.Header().Set("Content-Security-Policy", policy)
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	c := s.current(r)
	web.HandlerFor(web.Options{Compress: c.FeatureOn("console_compression"), Revalidate: c.FeatureOn("console_revalidation")}).ServeHTTP(w, r)
}

func (s *Server) adminEnabled(w http.ResponseWriter, r *http.Request) bool {
	if !s.current(r).Features["ui"] {
		problem(w, 404, "feature_disabled", "UI is disabled")
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	return true
}

func (s *Server) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return r.Header.Get("Sec-Fetch-Site") != "cross-site"
	}
	u, err := url.Parse(origin)
	return err == nil && u.Host == r.Host && (u.Scheme == "https" || u.Scheme == "http")
}

func (s *Server) signSession(payload string, c *config.Config) string {
	return sessionMAC(c.SessionSigningKey(), payload, "")
}

func (s *Server) readSession(r *http.Request) (adminSession, bool) {
	// Reuse the identity authorized for this request. A second DB read could
	// fail/revoke between checks and turn an ignored false result into empty,
	// unscoped identity in a handler. New requests still always consult storage.
	if session, ok := r.Context().Value(adminSessionContextKey{}).(adminSession); ok {
		return session, true
	}

	cookie, err := r.Cookie(adminCookie)
	if err != nil {
		return s.bearerSession(r)
	}
	parts := strings.Split(cookie.Value, ".")
	if len(parts) != 3 && len(parts) != 4 {
		return adminSession{}, false
	}
	expiry, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || expiry < time.Now().Unix() || expiry > time.Now().Add(8*time.Hour).Unix()+60 {
		return adminSession{}, false
	}
	payload := strings.Join(parts[:len(parts)-1], ".")
	binding := ""
	if sharedRole, shared := sharedSessionRole(parts); shared {
		// Always use the current token hash, even when a previous session
		// signing key verifies: token rotation must still revoke cookies.
		binding = sharedSessionBinding(s.current(r), sharedRole)
	}
	if !validSessionMAC(s.current(r), payload, cookie.Value, binding, time.Now()) {
		return adminSession{}, false
	}
	role, csrf := "admin", parts[1]
	customRoleID := ""
	customPermissions := []string(nil)
	userID := ""
	var samlIssuedAt time.Time
	teamIDs := []string{}
	adminTeamIDs := []string{}
	organizationID := ""
	var native *nativeMarker
	nativeInner := "admin"
	if len(parts) == 4 {
		role, csrf = parts[1], parts[2]
		if strings.HasPrefix(role, nativeMarkerPrefix) {
			m, ok := parseNativeMarker(role)
			if !ok {
				return adminSession{}, false
			}
			native, role = &m, m.inner
		}
		nativeInner = role
		// A federated marker (OIDC, SAML, with or without an MFA proof)
		// resolves to its local user in ee/sso.
		var federated bool
		role, samlIssuedAt, federated = s.ssoSession(r, role)
		if !federated {
			return adminSession{}, false
		}
		if strings.HasPrefix(role, "usr_") {
			user, notBefore, err := s.consoleUserSession(r, role)
			if err != nil {
				// A database that did not answer is a 503, not a
				// signed-out session (requireSession, refuseSession).
				s.noteSessionStorage(r, err)
				return adminSession{}, false
			}
			// Every console session lasts 8h, so its issue time is the expiry
			// minus 8h. One issued before the last disable stays dead even if
			// the user is reactivated.
			issuedAt := time.Unix(expiry, 0).Add(-8 * time.Hour)
			if !samlIssuedAt.IsZero() {
				issuedAt = samlIssuedAt
			}
			if notBefore != nil && issuedAt.Before(*notBefore) {
				return adminSession{}, false
			}
			userID, role, customRoleID, customPermissions = user.UserID, user.Role, user.CustomRoleID, user.CustomPermissions
			teamIDs, adminTeamIDs, organizationID = user.TeamIDs, user.AdminTeamIDs, user.OrganizationID
		} else if role != "admin" && role != "viewer" {
			return adminSession{}, false
		}
	}
	if role == "viewer" && userID == "" && !s.current(r).Features["admin_viewer"] {
		return adminSession{}, false
	}
	// admin.token_login: false revokes every console session the
	// shared admin or viewer token opened: only named users keep a cookie.
	if userID == "" && !s.current(r).Admin.TokenLoginEnabled() {
		return adminSession{}, false
	}
	// Native MFA is checked after the first factor's own live
	// authority, for every source: token, OIDC, SAML and shared sessions.
	issuedAt := time.Unix(expiry, 0).Add(-8 * time.Hour)
	if !samlIssuedAt.IsZero() {
		issuedAt = samlIssuedAt
	}
	mfaRole := role
	if organizationID != "" {
		// The login named the stored role org_admin; both use one subject.
		mfaRole = "org_admin"
	}
	principal, subject := nativePrincipal(userID, mfaRole)
	if !s.nativeMFAAdmits(r, s.current(r), principal, subject, native, issuedAt) {
		return adminSession{}, false
	}
	session := adminSession{CustomRoleID: customRoleID, CustomPermissions: customPermissions, CSRF: csrf, Role: role, UserID: userID, TeamIDs: teamIDs, AdminTeamIDs: adminTeamIDs, OrganizationID: organizationID, NativeInner: nativeInner, SessionExpiry: expiry}
	if native != nil {
		session.MFAMethod, session.NativeEpoch = native.method, native.epoch
	}
	return session, true
}

// errConsoleUserRefused is a named console user who may not hold a session
// now: unknown or disabled, a role or custom role that is off, or a
// team-scoped role without its teams.
var errConsoleUserRefused = errors.New("console user may not hold a session")

// consoleUserSession reads a named console user's live record and returns
// the identity a session of theirs carries: role, custom role, teams and,
// for an organization admin, a team administrator over its organization.
// It is the one place that turns a user into a session, for a console
// cookie (readSession) and for a key bound to the user (the gateway's own
// MCP tools), so neither can hold more than the other. notBefore is the
// user's sessions_not_before, which only a cookie's issue time is checked
// against. An error other than errConsoleUserRefused is a storage failure.
func (s *Server) consoleUserSession(r *http.Request, userID string) (adminSession, *time.Time, error) {
	c := s.current(r)
	if !c.Features["console_users"] || s.identityRepository() == nil {
		return adminSession{}, nil, errConsoleUserRefused
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 2*time.Second)
	cancel = s.watchStep(ctx, "console_session_user", cancel)
	user, err := s.identityRepository().GetActiveConsoleUser(s.customRoleContext(ctx), userID)
	cancel()
	if err != nil {
		if store.Unavailable(err) {
			return adminSession{}, nil, err
		}
		return adminSession{}, nil, errConsoleUserRefused
	}
	if !corekit.CustomRoleUserAllowed(c, user) || !consoleRoleEnabled(c, user.Role) {
		return adminSession{}, nil, errConsoleUserRefused
	}
	session := adminSession{UserID: userID, Role: user.Role, CustomRoleID: user.CustomRoleID, CustomPermissions: append([]string{}, user.CustomPermissions...), TeamIDs: user.TeamIDs, AdminTeamIDs: user.AdminTeamIDs}
	if user.Role == "org_admin" {
		// A team administrator over its organization's teams, possibly none
		// yet; the organization is reread every request.
		if !corekit.OrganizationAdminsEnabled(c) || !c.Features["team_scoped_console"] || !c.Features["team_admin_console"] || user.OrganizationID == "" {
			return adminSession{}, nil, errConsoleUserRefused
		}
		session.Role, session.OrganizationID = "team_admin", user.OrganizationID
		session.AdminTeamIDs = append([]string{}, session.TeamIDs...)
	} else if corekit.ScopedConsoleRole(user.Role) && (!c.Features["team_scoped_console"] || len(session.TeamIDs) == 0 || (user.Role == "team_admin" && !c.Features["team_admin_console"])) {
		return adminSession{}, nil, errConsoleUserRefused
	}
	return session, user.SessionsNotBefore, nil
}

func scopedTeam(w http.ResponseWriter, session adminSession, requested string) (string, bool) {
	if !corekit.ScopedConsoleRole(session.Role) {
		return requested, true
	}
	if requested == "" && len(session.TeamIDs) != 0 {
		return session.TeamIDs[0], true
	}
	for _, id := range session.TeamIDs {
		if requested == id {
			return requested, true
		}
	}
	problem(w, 403, "team_forbidden", "This team is outside the session membership")
	return "", false
}

func (s *Server) requireSession(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.adminEnabled(w, r) {
		return false
	}
	session, ok := s.readSession(r)
	if !ok {
		if s.bearerRateLimited(w, r) {
			return false
		}
		s.refuseSession(w, r, "Admin session required")
		return false
	}
	if write && (!s.sameOrigin(r) || (!session.Bearer && !csrfValid(session, r))) {
		problem(w, 403, "forbidden", "CSRF check failed")
		return false
	}
	if !(consoleRouteAllowed(session.Role, r) || organizationAdminRouteAllowed(session, r)) || !customRouteAllowed(session, r) {
		problem(w, 403, "role_forbidden", "This session cannot access this control-plane action")
		return false
	}
	var admitted bool
	session, admitted = s.admitScopedFeaturePlan(w, r, session)
	if !admitted {
		return false
	}
	session.OrganizationReads, session.OrganizationWhole = organizationReader(s.current(r), r, session)
	if access, _ := r.Context().Value(scopedFeatureKey{}).(*scopedFeatureRights); access != nil {
		session.PlanDroppedTeams = access.dropped
	}
	if session.OrganizationReads && !session.OrganizationWhole && s.store != nil {
		// A failed read leaves them out: the lists then show the session's
		// teams alone, and a team that left is still read by its name.
		fctx, cancel := s.adminStoreContext(r.Context(), 2*time.Second)
		if former, err := s.store.FormerTeams(fctx, session.OrganizationID); err == nil {
			for _, team := range former {
				if !corekit.ContainsString(session.PlanDroppedTeams, team.ID) && !corekit.ContainsString(session.TeamIDs, team.ID) {
					session.FormerTeams = append(session.FormerTeams, team.ID)
				}
			}
		}
		cancel()
	}
	ctx := context.WithValue(s.customRoleContext(r.Context()), adminSessionContextKey{}, session)
	if session.OrganizationID != "" {
		// Every store write of an organization admin checks its targets
		// against this organization as stored.
		ctx = store.WithOrganizationScope(ctx, session.OrganizationID)
	}
	if corekit.OrganizationAdminsEnabled(s.current(r)) {
		ctx = store.WithOrganizationAdmins(ctx)
	}
	if s.current(r).Features["membership_roles"] {
		ctx = store.WithMembershipRoles(ctx)
	}
	*r = *r.WithContext(store.WithAuditActor(ctx, corekit.ConsoleActor(session)))
	if usage := usageFor(r); usage != nil {
		usage.adminAuth = "cookie"
		if session.Bearer {
			usage.adminAuth = "bearer"
		}
		if session.KeyID != "" {
			usage.adminAuth = "key"
		}
	}
	if write && !s.requireLicenseWrite(w, r) {
		return false
	}
	if write && s.refuseFileOwnedWrite(w, r) {
		return false
	}
	return true
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !s.adminEnabled(w, r) {
		return
	}
	if !s.sameOrigin(r) {
		problem(w, 403, "forbidden", "Origin check failed")
		return
	}
	// Before any comparison: during a lockout the right token is refused
	// like a wrong one.
	attempt, admitted := s.beginLogin(w, r)
	if !admitted {
		return
	}
	defer attempt.finish()
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	var input struct {
		Token string `json:"token"`
	}
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	var extra any
	if d.Decode(&input) != nil || d.Decode(&extra) != io.EOF || len(input.Token) < 16 || len(input.Token) > 512 {
		problem(w, 400, "invalid_request", "Invalid login request")
		return
	}
	actual := sha256.Sum256([]byte(input.Token))
	role := ""
	loginCustomID := ""
	loginCustomPermissions := []string(nil)
	userID := ""
	teamIDs := []string{}
	// With admin.token_login: false a shared token is not even
	// compared: it continues to the named-user lookup like any unknown
	// value, so the answer and its timing do not reveal that it was valid.
	tokenLogin := s.current(r).Admin.TokenLoginEnabled()
	if tokenLogin {
		role = sharedTokenRole(s.current(r), input.Token)
	}
	if role == "" && s.current(r).Features["console_users"] {
		if s.identityRepository() == nil {
			s.fail(w, r, 503, "storage_unavailable", "Console user storage unavailable", errNoStorage)
			return
		}
		ctx, cancel := s.adminStoreContext(r.Context(), 2*time.Second)
		user, err := s.identityRepository().LookupConsoleUserByToken(s.customRoleContext(ctx), actual[:])
		cancel()
		if err == nil && corekit.CustomRoleUserAllowed(s.current(r), user) {
			role, userID, teamIDs = user.Role, user.ID, user.TeamIDs
			loginCustomID = user.CustomRoleID
			loginCustomPermissions = append([]string{}, user.CustomPermissions...)
			if !consoleRoleEnabled(s.current(r), role) {
				problem(w, 401, "unauthorized", "Console role is disabled")
				return
			}
			if corekit.ScopedConsoleRole(role) && (!s.current(r).Features["team_scoped_console"] || len(teamIDs) == 0 || (role == "team_admin" && !s.current(r).Features["team_admin_console"])) {
				problem(w, 401, "unauthorized", "No active team membership")
				return
			}
		} else if err != nil && !errors.Is(err, store.ErrIdentityNotFound) {
			s.fail(w, r, 503, "storage_unavailable", "Console user storage unavailable", err)
			return
		}
	}
	if role == "" {
		attempt.fail(r)
		if !tokenLogin {
			problem(w, 401, "unauthorized", "Invalid console token. Shared admin and viewer tokens cannot sign in to this console; use your personal access token or single sign-on")
			return
		}
		problem(w, 401, "unauthorized", "Invalid admin token")
		return
	}
	// A failure from the same address may have started a lockout while this
	// token was being checked: no session is opened during a lockout.
	if attempt.lockedBeforeSession(w) {
		return
	}
	expiry := time.Now().Add(8 * time.Hour)
	{
		principal, subject := nativePrincipal(userID, role)
		inner := role
		if userID != "" {
			inner = userID
		}
		ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
		need, err := s.beginNativeMFA(ctx, s.current(r), nativeLoginStart{principal: principal, subject: subject, inner: inner, expiry: expiry, secure: s.cookieSecure(r, s.current(r))})
		cancel()
		if err != nil {
			nativeMFAProblem(w, r, s, err)
			return
		}
		if need != nil {
			writeNativeMFAPending(w, need)
			return
		}
	}
	csrf := corekit.RandomHex(24)
	payload := fmt.Sprintf("%d.%s", expiry.Unix(), csrf)
	if userID != "" {
		payload = fmt.Sprintf("%d.%s.%s", expiry.Unix(), userID, csrf)
	} else if role == "viewer" {
		payload = fmt.Sprintf("%d.viewer.%s", expiry.Unix(), csrf)
	}
	value := s.signSession(payload, s.current(r))
	if userID == "" {
		value = s.signSharedSession(payload, s.current(r), role)
	}
	http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: value, Path: "/", HttpOnly: true, Secure: s.cookieSecure(r, s.current(r)), SameSite: http.SameSiteStrictMode, Expires: expiry, MaxAge: 8 * 3600}) // #nosec G124 -- HttpOnly and SameSite=Strict; Secure is dropped only when the operator allows plain HTTP
	w.Header().Set("Content-Type", "application/json")
	loginView := map[string]any{"authenticated": true, "csrf_token": csrf, "role": role, "user_id": userID, "team_ids": teamIDs, "permissions": effectivePermissionNames(adminSession{Role: role, CustomRoleID: loginCustomID, CustomPermissions: loginCustomPermissions})}
	if loginCustomID != "" {
		loginView["custom_role_id"] = loginCustomID
	}
	_ = json.NewEncoder(w).Encode(loginView)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	session, _ := s.readSession(r)
	if !s.sameOrigin(r) || !csrfValid(session, r) {
		problem(w, 403, "forbidden", "CSRF check failed")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: "", Path: "/", HttpOnly: true, Secure: s.cookieSecure(r, s.current(r)), SameSite: http.SameSiteStrictMode, MaxAge: -1}) // #nosec G124 -- clears the session cookie with the same attributes
	// RP-initiated OIDC logout, then SAML Single Logout: the local
	// cookie is already cleared above.
	if target := s.ssoLogoutURL(w, r); target != "" {
		corekit.WriteJSON(w, 200, map[string]string{"end_session_url": target})
		return
	}
	w.WriteHeader(204)
}

func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	// A pending native MFA flow takes precedence over any earlier cookie, so
	// a reload resumes the new sign-in instead of showing the old identity.
	if s.current(r).Features["ui"] {
		if flow, challenge, ok := s.pendingLogin(r, false); ok {
			w.Header().Set("Cache-Control", "no-store")
			corekit.WriteJSON(w, http.StatusAccepted, s.pendingView(r, flow, challenge))
			return
		} else if _, err := r.Cookie(mfaPendingCookie); err == nil {
			clearPendingCookie(w, s.cookieSecure(r, s.current(r)))
		}
	}
	if !s.requireSession(w, r, false) {
		return
	}
	session, _ := s.readSession(r)
	w.Header().Set("Content-Type", "application/json")
	sessionView := map[string]any{"authenticated": true, "csrf_token": session.CSRF, "role": session.Role, "user_id": session.UserID, "team_ids": session.TeamIDs, "permissions": s.sessionPermissions(r.Context(), s.current(r), session)}
	if session.OrganizationID != "" {
		sessionView["organization_id"] = session.OrganizationID
	}
	if session.CustomRoleID != "" {
		sessionView["custom_role_id"] = session.CustomRoleID
	}
	if session.MFAMethod != "" {
		sessionView["mfa_method"] = session.MFAMethod
	}
	_ = json.NewEncoder(w).Encode(sessionView)
}

// parameterCatalogVersion recognizes only the negotiated safe metadata key.
// Existing unrelated query parameters remain ignored, including malformed ones.
func parameterCatalogVersion(raw string) (int, bool) {
	version, seen := 1, false
	for _, part := range strings.Split(raw, "&") {
		key, value, _ := strings.Cut(part, "=")
		decoded, err := url.QueryUnescape(key)
		if err != nil || decoded != "parameter_catalog_version" {
			continue
		}
		if seen {
			return 0, false
		}
		seen = true
		value, err = url.QueryUnescape(value)
		if err != nil {
			return 0, false
		}
		switch value {
		case "1":
			version = 1
		case "2":
			version = 2
		case "3":
			version = 3
		case "4":
			version = 4
		case "5":
			version = 5
		case "6":
			version = 6
		case "7":
			version = 7
		case "8":
			version = 8
		case "9":
			version = 9
		case "10":
			version = 10
		case "11":
			version = 11
		case "12":
			version = 12
		case "13":
			version = 13
		case "14":
			version = 14
		case "15":
			version = 15
		case "16":
			version = 16
		case "18":
			version = 18
		case "19":
			version = 19
		case "20":
			version = 20
		case "21":
			version = 21
		case "22":
			version = 22
		case "23":
			version = 23
		case "24":
			version = 24
		case "25":
			version = 25
		case "26":
			version = 26
		case "27":
			version = 27
		case "17":
			version = 17
		default:
			return 0, false
		}
	}
	return version, true
}

func (s *Server) adminConfig(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	catalogVersion, validCatalogVersion := parameterCatalogVersion(r.URL.RawQuery)
	if !validCatalogVersion {
		problem(w, 400, "invalid_request", "parameter_catalog_version must be 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26 or 27 and appear once")
		return
	}
	session, _ := s.readSession(r)
	promptAuthorTeams := []string{}
	if (session.Role == "user" || session.Role == "team_admin") && s.current(r).Features["prompt_scoped_write"] && customPermission(session, "prompts:write") {
		access, err := s.promptAccess(r.Context(), r)
		if err != nil {
			s.promptFailure(w, r, err)
			return
		}
		promptAuthorTeams = append(promptAuthorTeams, access.Teams...)
	}
	if corekit.ScopedConsoleRole(session.Role) {
		base := s.current(r)
		memberActions := s.memberKeyActions(r, session)
		features := map[string]bool{"key_policies": base.Features["key_policies"], "key_expiry_warnings": base.Features["key_expiry_warnings"], "key_metadata_tags": base.Features["key_metadata_tags"], "scheduled_key_rotation": base.Features["scheduled_key_rotation"], "source_ip_controls": base.Features["source_ip_controls"], "emergency_stop": base.FeatureOn("emergency_stop"), "model_test": base.FeatureOn("model_test"), "docs_site": base.FeatureOn("docs_site"), "provider_presets": base.FeatureOn("provider_presets"), "membership_roles": base.Features["membership_roles"], "skill_entitlements": base.Features["skill_entitlements"], "plan_entitlements": base.Features["plan_entitlements"], "organization_plan_entitlements": base.Features["organization_plan_entitlements"], "feature_plan_entitlements": base.Features["feature_plan_entitlements"], "skill_registry": base.Features["skill_registry"], "request_log_columns": base.Features["request_log_columns"], "identity_details": base.Features["identity_details"], "identity_inventory": base.Features["identity_inventory"], "playground_streaming": base.Features["playground_streaming"], "usage_tag_defaults": base.Features["usage_tag_defaults"], "prompt_entitlements": base.Features["prompt_entitlements"], "prompt_registry": base.Features["prompt_registry"], "prompt_management": base.Features["prompt_management"], "prompt_json_schema": base.Features["prompt_json_schema"], "prompt_scoped_write": base.Features["prompt_scoped_write"], "prompt_scoped_publish": base.Features["prompt_scoped_publish"], "prompt_delegation_management": false, "prompt_scoped_read": base.Features["prompt_scoped_read"], "ui": true, "usage_analytics": base.Features["usage_analytics"], "ask_ai": base.Features["ask_ai"], "ask_ai_actions": base.Features["ask_ai_actions"], "durable_usage": base.Features["durable_usage"], "metadata_retention": base.Features["metadata_retention"], "usage_tags": base.Features["usage_tags"], "request_logs": base.Features["request_logs"], "identity_management": base.Features["identity_management"], "team_management": base.Features["team_management"], "key_deletion": base.Features["key_deletion"], "key_rotation": base.Features["key_rotation"], "playground": base.Features["playground"], "playground_images": base.Features["playground_images"], "playground_media": base.Features["playground_media"], "playground_decisions": base.Features["playground_decisions"], "playground_parameters": base.Features["playground_parameters"], "playground_message_cost": base.Features["playground_message_cost"], "playground_cost_details": base.Features["playground_cost_details"], "playground_decision_media": base.Features["playground_decision_media"], "playground_realtime": base.Features["playground_realtime"], "playground_save_session": base.Features["playground_save_session"], "playground_agent_builder": base.Features["playground_agent_builder"], "playground_compare_turns": base.Features["playground_compare_turns"], "playground_request_options": base.Features["playground_request_options"], "playground_prompts": base.Features["playground_prompts"], "playground_dialects": base.Features["playground_dialects"], "playground_stream_content": base.Features["playground_stream_content"], "playground_tools": base.Features["playground_tools"], "session_tracking": base.Features["session_tracking"], "end_user_tracking": base.Features["end_user_tracking"], "attribution_requirements": base.Features["attribution_requirements"], "request_timing": base.Features["request_timing"], "request_log_live_tail": base.Features["request_log_live_tail"], "request_journey": base.Features["request_journey"], "agent_sessions": base.Features["agent_sessions"], "request_attempts": base.Features["request_attempts"], "analytics_export": base.Features["analytics_export"], "usage_valuation": base.Features["usage_valuation"], "usage_revaluation": base.Features["usage_revaluation"], "cost_optimization": base.Features["cost_optimization"], "cache_hit_savings": base.Features[cacheHitSavingsFlag], "team_policy_enforcement": base.Features["team_policy_enforcement"]}

		// Capability switches are operational metadata, not permissions. Scoped
		// key administrators need the same truth as route admission/UI presets.
		for _, flag := range config.InferenceCapabilityFlags {
			features[flag] = base.Features[flag]
		}
		// Team workspaces scope these roles in their handlers; without the
		// flag the console hid each page from the teams it is scoped for.
		permissions := effectiveConsolePermissions(session)
		// The Playground offers bearer-route features only when they
		// are on; the inference key still decides what it may use.
		if permissions["mcp_oauth:self"] {
			features["mcp_user_oauth"] = base.Features["mcp_user_oauth"]
			features["mcp_user_static_credentials"] = base.Features["mcp_user_static_credentials"]
		}
		if permissions["playground:use"] {
			for _, flag := range []string{"a2a_agents", "mcp_registry", "mcp_execution", "mcp_code_mode", "extensions", "extension_javascript", "prompt_api_render", "realtime_client_secrets", "guardrails", "request_guardrails", "vector_stores"} {
				features[flag] = base.Features[flag]
			}
		}
		for flag, area := range map[string]string{"evals": "evals", "eval_capture": "evals", "vector_stores": "vector_stores", "batches": "batches", "fine_tuning": "fine_tuning", "containers": "containers"} {
			if permissions[area+":read"] || permissions[area+":manage"] {
				features[flag] = base.Features[flag]
			}
		}
		// Traces: a team role with logs:read reads its
		// teams' spans through the trace routes, so its console is told
		// whether the span store and the trace explorer are on (and, with
		// evals:read, whether results and judge traces are): without the
		// flags the console hid Open trace and the Traces screen from the
		// very teams the routes already serve.
		// Review v2: a team role that reads evaluations is told
		// whether the review screens and the automations are on; the
		// routes check the permission of each action.
		if permissions["evals:read"] {
			for _, flag := range []string{evaltypes.ReviewMultiFlag, evaltypes.ReviewAutomationsFlag} {
				features[flag] = base.Features[flag]
			}
		}
		if permissions["logs:read"] {
			for _, flag := range []string{"span_store", traceExplorerFlag, corekit.TraceQueryFlag, agentRecognitionFlag, sessionExplorerFlag, corekit.EndUserPagesFlag, agentInsightsFlag, "session_tracking", "end_user_tracking", "request_log_export"} {
				features[flag] = base.Features[flag]
			}
			if permissions["evals:read"] {
				for _, flag := range []string{evaltypes.EvaluationResultsFlag, evaltypes.EvaluationTracingFlag} {
					features[flag] = base.Features[flag]
				}
			}
			// Replay: the action shows only to a session that
			// holds requests:replay, and only when the flag is on.
			if permissions[permRequestReplay] {
				features[requestReplayFlag] = base.Features[requestReplayFlag]
			}
		}
		// Topics: a session that reads topics is told whether
		// they are on.
		if permissions[permTopicsRead] {
			for _, flag := range []string{topicsFlag, topicsFindingsFlag, topicsCustomFacetsFlag} {
				features[flag] = base.Features[flag]
			}
		}
		// The content ladder: a session that holds
		// content_structure:read sees the captured records of its teams in
		// the request details, so it is told whether capture and its parts
		// are on. The flags say nothing of any record.
		if permissions[permContentStructure] {
			for _, flag := range []string{"content_capture", "content_capture_evaluation", "content_capture_media", "content_capture_reasoning", "stored_content_redaction", "span_structural_items"} {
				features[flag] = base.Features[flag]
			}
		}
		models := []map[string]any{}
		if session.Role == "team_admin" && eehooks.TeamAdminModels != nil {
			// The models a team administrator may give its keys
			// (team_admin_console, ee/teamconsole).
			var ok bool
			if models, ok = eehooks.TeamAdminModels(serverHost{s}, w, r, base); !ok {
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		scopedView := projectCustomRoleConfig(map[string]any{"playground_request_options": playgroundRequestOptionsView(base, session), "prompt_author_teams": promptAuthorTeams, "key_policy_view": keyApplicablePolicyView(base), "key_metadata_access": s.keyCoarseAccess(r, base, session, "key_metadata_tags"), "scheduled_rotation_access": s.keyCoarseAccess(r, base, session, "scheduled_key_rotation"), "feature_access": scopedFeatureProjection(r), "version": s.version.Load(), "inference_capability_flags": config.InferenceCapabilityFlags, "admin_role": session.Role, "permissions": s.sessionPermissions(r.Context(), s.current(r), session), "admin_user_id": session.UserID, "admin_organization_id": session.OrganizationID, "viewer_team_ids": session.TeamIDs, "admin_team_ids": corekit.KeyAdminTeams(base, session), "member_key_actions": memberActions, "can_manage": false, "can_manage_keys": len(corekit.KeyAdminTeams(base, session)) > 0 || len(memberActions) > 0, "features": features, "docs_site_url": base.DocsSite.Base(), "feature_catalog": []any{}, "providers": []any{}, "keys": []any{}, "models": models, "mcp_servers": []any{}, "rate_policies": []any{}, "price_book": []any{}, "configuration_sources": map[string]string{}}, session, catalogVersion)
		// m7 ai's default and allowed models, only among the models
		// this scoped view lists.
		visible := map[string]bool{}
		for _, m := range models {
			visible[m["id"].(string)] = true
		}
		scopedView["ask_ai"] = askAIConfigView(base, func(id string) bool { return visible[id] })
		// The teams that left an organization administrator's organization,
		// for the screens where it picks a team to read what was recorded
		// there. A failed read leaves them out: the screens work without.
		if session.OrganizationReads {
			fctx, cancel := s.adminStoreContext(r.Context(), 2*time.Second)
			if former, err := s.store.FormerTeams(fctx, session.OrganizationID); err == nil && len(former) > 0 {
				scopedView["former_teams"] = former
			}
			cancel()
		}
		_ = json.NewEncoder(w).Encode(scopedView)
		return
	}
	s.controlMu.Lock()
	c := s.config.Load()
	version := s.version.Load()
	featureOverrides := make(map[string]bool, len(s.featureOverrides))
	for id, enabled := range s.featureOverrides {
		featureOverrides[id] = enabled
	}
	s.controlMu.Unlock()
	networkWrite := (catalogVersion == 21 || catalogVersion == 22 || catalogVersion == 23 || catalogVersion == 24 || catalogVersion == 25 || catalogVersion == 26 || catalogVersion == 27) && s.providerNetworkCanWrite(r, c, session)
	providers := make([]map[string]any, 0, len(c.Providers))
	for _, p := range c.Providers {
		source := p.Source
		if source == "" {
			source = "yaml"
		}
		declared := false
		for _, base := range s.base.Providers {
			if base.ID == p.ID {
				declared = true
				break
			}
		}
		// Cloud identities and keyless runtimes have no stored secret by design.
		credentialConfigured := !p.UsesStaticSecret() || p.APIKey != "" || (p.APIKeyEnv != "" && config.Secret(p.APIKeyEnv) != "")
		view := map[string]any{"id": p.ID, "protocol": p.Protocol, "base_url": sanitizedURL(p.BaseURL), "api_version": p.APIVersion, "source": source, "declared": declared, "credential_configured": credentialConfigured, "auth_type": p.AuthType(), "model_listing": providerListsModels(&p)}
		addProviderPoolView(view, p, source)
		if p.Batch != nil {
			// Provider batch storage: bucket prefixes and the role
			// ARN, no credential.
			view["batch"] = *p.Batch
		}
		s.addProviderNetworkView(view, p, c, networkWrite)
		if len(p.Headers) > 0 {
			view["headers"] = p.Headers
		}
		if len(p.ForwardClientHeaders) > 0 {
			view["forward_client_headers"] = p.ForwardClientHeaders
		}
		// Effective protocol after auto resolution, so the console shows
		// what goes on the wire, not only what was declared.
		if p.MetricsPath != "" {
			view["metrics_path"], view["metrics_credential"] = p.MetricsPath, p.MetricsCredential
			if status := s.providerMetricsStatus(c, p.ID); status != nil {
				view["metrics_scrape"] = status
			}
		}
		// Priority PayGo and static request labels: operator
		// configuration, shown so the editor round-trips them.
		if p.PriorityPayGo != "" {
			view["priority_paygo"] = p.PriorityPayGo
		}
		if len(p.RequestLabels) > 0 {
			view["request_labels"] = p.RequestLabels
		}
		view["http_version"], view["effective_http"] = p.HTTPVersion, map[bool]string{true: "http1", false: "http2"}[p.UsesHTTP1()]
		if p.Preset != "" {
			view["preset"] = p.Preset
		}
		if p.Auth != nil {
			view["auth"] = p.Auth
		}
		// Read only: a custom Bedrock endpoint is set in the YAML,
		// and the console shows it so an operator knows where the
		// credential goes.
		if p.CustomEndpoint {
			view["custom_endpoint"], view["allow_insecure_http"] = true, p.AllowInsecureHTTP
		}
		providers = append(providers, view)
	}
	mcpServers := make([]map[string]any, 0, len(c.MCP))
	for _, m := range c.MCP {
		scopes := m.Scopes
		if scopes == nil {
			scopes = []string{}
		}
		source := m.Source
		if source == "" {
			source = "yaml"
		}
		declared := false
		for _, base := range s.base.MCP {
			if base.ID == m.ID {
				declared = true
				break
			}
		}
		mcpServers = append(mcpServers, map[string]any{"id": m.ID, "name": m.Name, "transport": m.Transport, "url": sanitizedURL(m.URL), "scopes": scopes, "disabled": m.Disabled, "source": source, "declared": declared, "execution_trusted": s.mcpHealthTrust(c, m.ID) != nil})
	}
	keys := make([]map[string]any, 0, len(c.Keys))
	if c.Features["api_access_catalog"] {
		for _, k := range c.Keys {
			key := map[string]any{"id": k.ID, "principal": k.Principal, "team": k.Team, "kind": k.Kind, "allowed_models": k.AllowedModels, "scopes": k.Scopes, "allowed_source_cidrs": append([]string{}, k.AllowedSourceCIDRs...), "source_cidr_version": int64(0), "stream_settle_on_disconnect": k.StreamSettleOnDisconnect, "cache_only": k.CacheOnly, "cache_group": k.CacheGroup}
			if k.ExpiresAt != nil {
				key["expires_at"] = k.ExpiresAt
			}
			if c.Features["identity_ownership"] && k.Owner != nil {
				key["owner"] = config.CloneKeyOwner(k.Owner)
			}
			keys = append(keys, key)
		}
	}
	features := s.featureCatalogView(r.Context(), c, featureOverrides)
	priceFeeds := s.cachedValuationFeeds(c)
	models := make([]map[string]any, 0, len(c.Models))
	for _, m := range c.Models {
		declared := false
		for _, base := range s.base.Models {
			if base.ID == m.ID {
				declared = true
				break
			}
		}
		source := m.Source
		if source == "" {
			source = "yaml"
		}
		// Every editable field is listed: the editor saves the whole model, so
		// a field missing here is erased by the next save of any other one.
		view := map[string]any{"id": m.ID, "targets": m.Targets, "capabilities": m.Capabilities, "request_timeout": m.RequestTimeout, "attempt_timeout": m.AttemptTimeout, "stream_timeouts": m.StreamTimeouts, "cache": m.Cache, "retry": m.Retry, "latency_routing": m.LatencyRouting, "adaptive_routing": m.AdaptiveRouting, "affinity": m.Affinity, "canary": m.Canary, "prompt_compression": m.PromptCompression, "disabled": m.Disabled, "source": source, "declared": declared}
		if resolved, _ := c.ResolveModel(m.ID); resolved != nil && len(resolved.Targets) > 0 && resolved.Passthrough == nil {
			capabilities := resolved.Capabilities
			if len(capabilities) == 0 {
				capabilities = []string{"chat"}
			}
			missing := []string{}
			for _, capability := range capabilities {
				if !slices.ContainsFunc(resolved.Targets, func(target config.Target) bool {
					return targetPriceable(c, m.ID, target, capability, priceFeeds)
				}) {
					missing = append(missing, capability)
				}
			}
			if len(missing) > 0 {
				view["price_required_for"] = missing
			}
		}
		if m.Passthrough != nil {
			view["passthrough"] = config.ClonePassthroughPolicy(m.Passthrough)
		}
		if m.SystemPrompt != nil {
			view["system_prompt"] = config.CloneSystemPromptPolicy(m.SystemPrompt)
		}
		if m.Hub != nil {
			view["hub"] = config.CloneModelHub(m.Hub)
		}
		if m.AliasOf != "" {
			view["alias_of"] = m.AliasOf
		}
		if m.Follows != nil {
			// The resolution is read-only: the editor saves follows only.
			view["follows"] = config.CloneModelFollows(m.Follows)
			if resolution, ok := c.FollowResolutionFor(m.ID); ok {
				view["follow_resolution"] = resolution
			}
		}
		if m.AutoRoute != nil {
			view["auto_route"] = m.AutoRoute
		}
		if len(m.InputModalities) > 0 {
			view["input_modalities"] = m.InputModalities
		}
		if m.SemanticCache != nil {
			view["semantic_cache"] = m.SemanticCache
		}
		if m.MaxRequestBodyMiB > 0 {
			view["max_request_body_mib"] = m.MaxRequestBodyMiB
		}
		if m.Codex != nil {
			view["codex"] = config.CloneCodexModel(m.Codex)
		}
		if m.Speech != nil {
			view["speech"] = config.CloneSpeechPolicy(m.Speech)
		}
		if m.FileDefaults != nil {
			view["file_defaults"] = config.CloneFileDefaults(m.FileDefaults)
		}
		for key, value := range map[string]string{"routing_strategy": m.RoutingStrategy, "context_window_fallback": m.ContextWindowFallback, "content_policy_fallback": m.ContentPolicyFallback, "unsupported_parameters": m.UnsupportedParameters, "stream_usage": m.StreamUsage, "stream_settle_on_disconnect": m.StreamSettleOnDisconnect, "batch": m.Batch} {
			if value != "" {
				view[key] = value
			}
		}
		models = append(models, view)
	}
	ratePolicies := make([]map[string]any, 0, len(c.RatePolicies))
	for _, p := range c.RatePolicies {
		declared := false
		for _, base := range s.base.RatePolicies {
			if base.ID == p.ID {
				declared = true
				break
			}
		}
		source := p.Source
		if source == "" {
			source = "yaml"
		}
		view := map[string]any{"id": p.ID, "subject": p.Subject, "subject_id": p.SubjectID, "disabled": p.Disabled, "source": source, "declared": declared}
		if p.IsModelRatePolicy() {
			view["requests_per_window"], view["window"] = p.RequestsPerWindow, p.EffectiveRateWindow()
			if p.Subject == "key_model" {
				view["model_id"] = p.ModelID
			}
		} else {
			view["rpm"], view["max_concurrent"] = p.RPM, p.MaxConcurrent
		}
		ratePolicies = append(ratePolicies, view)
	}
	prices := []config.ManualPrice{}
	if c.Features["manual_price_catalog"] {
		prices = append(prices, c.PriceBook...)
	}
	w.Header().Set("Content-Type", "application/json")
	if session.Role == "operator" {
		keys = keys[:0]
		prices = prices[:0]
	}
	infrastructure := s.infrastructureView(c)
	if _, visible := infrastructure["settings"]; visible {
		infrastructure["settings"] = c.Server.SettingsForCatalog(catalogVersion)
	}
	// admission_timeout is the twelfth database row only from V26,
	// and the database summary's admission_timeout and failover_warning too,
	// with the other step bounds and the pool shares that came after them:
	// a client built for an earlier catalog keeps its exact shape.
	if _, visible := infrastructure["database_settings"]; visible {
		infrastructure["database_settings"] = c.Storage.Database.SettingsForCatalog(catalogVersion)
	}
	if database, ok := infrastructure["database"].(map[string]any); ok && catalogVersion < config.DatabaseAdmissionCatalogVersion {
		for _, key := range []string{"admission_timeout", "failover_warning", "admin_timeout", "background_timeout", "lock_timeout", "admission_reserved_connections", "admin_max_connections", "background_max_connections"} {
			delete(database, key)
		}
	}
	if _, visible := infrastructure["parameter_catalog"]; visible && catalogVersion == 2 {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV2()
	} else if catalogVersion == 3 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV3()
	} else if catalogVersion == 4 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV4()
	} else if catalogVersion == 5 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV5()
	} else if catalogVersion == 6 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV6()
	} else if catalogVersion == 7 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV7()
	} else if catalogVersion == 8 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV8()
	} else if catalogVersion == 9 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV9()
	} else if catalogVersion == 10 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV10()
	} else if catalogVersion == 11 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV11()
	} else if catalogVersion == 12 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV12()
	} else if catalogVersion == 13 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV13()
	} else if catalogVersion == 14 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV14()
	} else if catalogVersion == 15 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV15()
	} else if catalogVersion == 16 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV16()
	} else if catalogVersion == 27 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV27()
	} else if catalogVersion == 26 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV26()
	} else if catalogVersion == 25 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV25()
	} else if catalogVersion == 24 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV24()
	} else if catalogVersion == 23 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV23()
	} else if catalogVersion == 22 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV22()
	} else if catalogVersion == 21 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV21()
	} else if catalogVersion == 20 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV20()
	} else if catalogVersion == 19 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV19()
	} else if catalogVersion == 18 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV18()
	} else if catalogVersion == 17 && infrastructure["parameter_catalog"] != nil {
		infrastructure["parameter_catalog"] = config.ParameterDefinitionsV17()
	}
	view := map[string]any{"playground_request_options": playgroundRequestOptionsView(c, session), "prompt_author_teams": promptAuthorTeams, "key_policy_view": keyApplicablePolicyView(c), "key_metadata_access": s.keyCoarseAccess(r, c, session, "key_metadata_tags"), "scheduled_rotation_access": s.keyCoarseAccess(r, c, session, "scheduled_key_rotation"), "quota_policy_access": s.quotaPolicyAccessView(r, c, session, catalogVersion), "rate_policy_access": s.ratePolicyAccessView(r, c, session), "provider_credential_access": s.providerCredentialAccessView(r, c, session), "license": c.LicenseView(time.Now()), "infrastructure": infrastructure, "access_groups": accessGroupSummary(c), "version": version, "inference_capability_flags": config.InferenceCapabilityFlags, "admin_role": session.Role, "permissions": s.sessionPermissions(r.Context(), s.current(r), session), "admin_user_id": session.UserID, "viewer_team_ids": session.TeamIDs, "can_manage": session.Role == "admin", "can_manage_keys": session.Role == "admin", "features": c.Features, "docs_site_url": c.DocsSite.Base(), "feature_catalog": features, "providers": providers, "provider_request_labels": s.providerRequestLabelsView(c), "provider_metrics": providerMetricsSettingsView(c), "local_inference": s.localInferenceSummary(c), "keys": keys, "models": models, "mcp_servers": mcpServers, "mcp_execution": s.mcpExecutionView(c), "mcp_protocol": s.mcpProtocolView(r), "rate_policies": ratePolicies, "price_book": prices, "configuration_sources": map[string]string{"base": "YAML file / Kubernetes ConfigMap", "http_input": "Startup YAML / optional environment override / infrastructure rollout", "usage_tags": "YAML base / versioned PostgreSQL override; admin API and console", "price_book": priceBookSource(c), "model_overrides": "PostgreSQL", "provider_overrides": "PostgreSQL", "mcp_overrides": "PostgreSQL", "feature_overrides": "PostgreSQL", "rate_policy_overrides": "PostgreSQL"}}
	view["durable_queues"] = s.base.DurableQueues.Effective()
	view["ask_ai"] = askAIConfigView(c, func(string) bool { return true })
	// client_source_metadata: the retention and who reads
	// stored client addresses, effective, read-only; the flag is in features.
	view["client_source_metadata"] = map[string]any{"retention_days": s.base.ClientSourceMetadata.EffectiveRetentionDays(), "read": s.base.ClientSourceMetadata.EffectiveRead()}
	// security.provider_errors: the name fragments whose string values
	// are redacted in provider error answers, effective, read-only (boot).
	providerErrorsSource := "default"
	if s.base.Security.ProviderErrors != nil && s.base.Security.ProviderErrors.CredentialFieldNames != nil {
		providerErrorsSource = "yaml"
	}
	view["provider_errors"] = map[string]any{"credential_field_names": append([]string{}, s.providerErrorFieldNames...), "source": providerErrorsSource}
	if s.base.FeatureOn("gitops_source_of_truth") {
		// Which objects the YAML owns, so the console shows them
		// read-only.
		mode := "db"
		if s.base.SourceOfTruthFile() {
			mode = "file"
		}
		view["source_of_truth"] = map[string]any{"mode": mode, "prune": mode == "file" && s.base.GitOps.Prune, "declared": s.base.DeclaredIDs()}
	}
	if catalogVersion == 19 || catalogVersion == 20 || catalogVersion == 21 || catalogVersion == 22 || catalogVersion == 23 || catalogVersion == 24 || catalogVersion == 25 || catalogVersion == 26 || catalogVersion == 27 {
		view["target_condition_access"] = s.targetConditionAccessView(r, c, session)
	}
	if catalogVersion == 20 || catalogVersion == 21 || catalogVersion == 22 || catalogVersion == 23 || catalogVersion == 24 || catalogVersion == 25 || catalogVersion == 26 || catalogVersion == 27 {
		view["system_prompt_access"] = s.systemPromptAccessView(r, c, session)
	}
	if catalogVersion == 21 || catalogVersion == 22 || catalogVersion == 23 || catalogVersion == 24 || catalogVersion == 25 || catalogVersion == 26 || catalogVersion == 27 {
		view["provider_network_access"] = s.providerNetworkAccessView(r, c, session)
	}
	if catalogVersion == 22 || catalogVersion == 23 || catalogVersion == 24 || catalogVersion == 25 || catalogVersion == 26 || catalogVersion == 27 {
		view["passthrough_access"] = s.passthroughAccessView(r, c, session)
	}
	if catalogVersion == 23 || catalogVersion == 24 || catalogVersion == 25 || catalogVersion == 26 || catalogVersion == 27 {
		view["resilience_access"] = s.resilienceAccessView(r, c, session)
		view["target_health_access"] = s.targetHealthAccessView(r, c, session)
	}
	_ = json.NewEncoder(w).Encode(projectCustomRoleConfig(view, session, catalogVersion))
}

func (s *Server) featureCatalogView(ctx context.Context, c *config.Config, overrides map[string]bool) []map[string]any {
	out := make([]map[string]any, 0, len(config.FeatureCatalog))
	ctx, cancel := s.adminStoreContext(ctx, 0)
	defer cancel()
	requirements := s.featureRequirements(ctx, c)
	for _, f := range config.FeatureCatalog {
		source := "default"
		if s.base.DeclaredFeatures != nil {
			if s.base.DeclaredFeatures[f.ID] {
				source = "yaml"
			}
		} else if _, present := s.base.Features[f.ID]; present {
			source = "yaml"
		}
		if _, overridden := overrides[f.ID]; overridden {
			source = "console"
		}
		row := map[string]any{"id": f.ID, "group": f.Group, "description": f.Description, "edition": config.FeatureEdition(f.ID), "enabled": c.FeatureOn(f.ID), "base_enabled": s.base.FeatureRequested(f.ID), "source": source, "runtime_mutable": config.RuntimeMutableFeature(f.ID)}
		row["requested"] = c.FeatureRequested(f.ID)
		if need, ok := requirements[f.ID]; ok {
			if need.Doc == "" {
				need.Doc = "reference/variables/#flag-" + f.ID
			}
			row["needs_configuration"] = need
		}
		// The flag's data-integrity class and risk, so the console
		// says what changing it does to the data next to the switch.
		if in, ok := config.FeatureIntegrityOf(f.ID); ok && in.Class != config.IntegrityFree && in.Class != config.IntegrityUntested {
			safe, hasSafe := config.IntegritySafeValue(f.ID)
			row["integrity"] = map[string]any{"class": in.Class, "risk": in.Risk, "at_risk": hasSafe && c.FeatureOn(f.ID) != safe}
		}
		out = append(out, row)
	}
	return out
}

func sanitizedURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.User = nil
	u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = "", false, "", ""
	return u.String()
}

type UsageReader interface {
	ListUsage(context.Context, store.LogFilter) (store.LogPage, error)
}

func parseAdminRange(r *http.Request) (time.Time, time.Time, error) {
	to := time.Now().UTC()
	from := to.Add(-24 * time.Hour)
	var err error
	if raw := r.URL.Query().Get("from"); raw != "" {
		from, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			return from, to, err
		}
	}
	if raw := r.URL.Query().Get("to"); raw != "" {
		to, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			return from, to, err
		}
	}
	if !from.Before(to) || to.Sub(from) > 90*24*time.Hour || to.After(time.Now().Add(time.Minute)) {
		return from, to, errors.New("range must be within 90 days")
	}
	return from, to, nil
}

func (s *Server) analytics(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	report, _, ok := s.loadAnalytics(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(report)
}

func (s *Server) loadAnalytics(w http.ResponseWriter, r *http.Request) (*store.Report, store.Filter, bool) {
	session, _ := s.readSession(r)
	team, ok := recordedScope(w, r, s.current(r), session)
	if !ok {
		return nil, store.Filter{}, false
	}
	if !s.current(r).Features["usage_analytics"] {
		problem(w, 404, "feature_disabled", "Usage analytics is disabled")
		return nil, store.Filter{}, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Analytics storage unavailable", errNoStorage)
		return nil, store.Filter{}, false
	}
	filter, ok := analyticsFilter(w, r, team)
	if !ok {
		return nil, store.Filter{}, false
	}
	if !s.applyUsageTagFilters(w, r, &filter, true) {
		return nil, store.Filter{}, false
	}
	filter.RollupReads = s.current(r).Features["analytics_rollup_reads"] && s.current(r).Features["analytics_rollups"]
	source := s.readSource(r.Context(), s.current(r), "analytics_store_usage")
	// One deadline for both stores: a fallback gets what is left. It is a
	// console step's bound (5 s, or admin_timeout when larger).
	budget, cancelBudget := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancelBudget()
	deadline, _ := budget.Deadline()
	var report store.Report
	var err error
	if source != nil && source.Source == "clickhouse" {
		// ClickHouse answers every statement of the view, p95 included;
		// rollups are not needed. Any failure answers from PostgreSQL.
		// ClickHouse gets half the budget, so a hung server still leaves
		// PostgreSQL time to answer.
		ctx, cancel := context.WithDeadline(budget, time.Now().Add(time.Until(deadline)/2))
		reader, rerr := s.clickhouseAnalytics(ctx, filter)
		if rerr == nil {
			report, err = s.analyticsFrom(ctx, r, reader, filter, false)
		}
		cancel()
		if r.Context().Err() != nil {
			// The client left: no fallback and no store failure to report.
			return nil, store.Filter{}, false
		}
		if rerr != nil {
			// The organization's teams come from PostgreSQL: not a
			// ClickHouse failure, and PostgreSQL answers below.
			source = &store.ReadSource{Source: "postgresql", FallbackReason: "unavailable", LagSeconds: source.LagSeconds}
		} else if err != nil {
			s.noteReadStoreFailure()
			s.log.WarnContext(r.Context(), "analytics_store_read_failed", "purpose", "analytics", "error_class", clickhousestore.ErrorClass(err))
			source = &store.ReadSource{Source: "postgresql", FallbackReason: "unavailable", LagSeconds: source.LagSeconds}
		}
	}
	if source == nil || source.Source != "clickhouse" {
		report, err = s.analyticsFrom(budget, r, s.store, filter, true)
		if err != nil {
			var failure analyticsFailure
			if errors.As(err, &failure) {
				s.failAs(w, r, failure.event, 503, "storage_unavailable", failure.message, failure.err)
			} else {
				s.failAs(w, r, "analytics_query_failed", 503, "storage_unavailable", "Analytics temporarily unavailable", err)
			}
			return nil, store.Filter{}, false
		}
	}
	report.ReadStore = source
	s.projectUsageTags(r, report.Recent)
	return &report, filter, true
}

// analyticsReader is what one analytics view reads; the PostgreSQL store
// and the ClickHouse copy both answer it.
type analyticsReader interface {
	Analytics(context.Context, store.Filter) (store.Report, error)
	Summary(context.Context, store.Filter) (store.Summary, error)
	AttachStatusBreakdown(context.Context, store.Filter, *store.Report) error
	AttachOriginBreakdown(context.Context, store.Filter, *store.Report) error
}

// analyticsFailure names which statement of the view failed.
type analyticsFailure struct {
	event, message string
	err            error
}

func (f analyticsFailure) Error() string { return f.err.Error() }
func (f analyticsFailure) Unwrap() error { return f.err }

// analyticsFrom runs the view, its comparison summary and its status panel
// on one store.
func (s *Server) analyticsFrom(ctx context.Context, r *http.Request, reader analyticsReader, filter store.Filter, rollups bool) (store.Report, error) {
	if !rollups {
		filter.RollupReads = false
	}
	report, err := reader.Analytics(ctx, filter)
	if err != nil {
		return report, analyticsFailure{"analytics_query_failed", "Analytics temporarily unavailable", err}
	}
	if s.current(r).Features["analytics_comparison"] && featureOutputAllowed(r, "analytics_comparison") {
		previous := filter
		previous.To = filter.From
		previous.From = filter.From.Add(-filter.To.Sub(filter.From))
		comparison, err := reader.Summary(ctx, previous)
		if err != nil {
			return report, analyticsFailure{"analytics_comparison_failed", "Analytics comparison unavailable", err}
		}
		report.PreviousSummary = &comparison
	}
	if s.current(r).Features["analytics_status_breakdown"] && featureOutputAllowed(r, "analytics_status_breakdown") {
		if err := reader.AttachStatusBreakdown(ctx, filter, &report); err != nil {
			return report, analyticsFailure{"analytics_status_breakdown_failed", "Status breakdown unavailable", err}
		}
	}
	if filter.OriginBreakdown && featureOutputAllowed(r, evaltypes.EvaluationTracingFlag) {
		if err := reader.AttachOriginBreakdown(ctx, filter, &report); err != nil {
			return report, analyticsFailure{"analytics_origin_breakdown_failed", "Origin breakdown unavailable", err}
		}
	}
	return report, nil
}

func (s *Server) adminLogs(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	session, _ := s.readSession(r)
	team, ok := recordedScope(w, r, s.current(r), session)
	if !ok {
		return
	}
	if !s.current(r).Features["request_logs"] || !s.current(r).Features["usage_analytics"] {
		problem(w, 404, "feature_disabled", "Usage analytics is disabled")
		return
	}
	if s.usageReader == nil {
		s.fail(w, r, 503, "storage_unavailable", "Log storage unavailable", errNoStorage)
		return
	}
	filter, ok := s.parseLogFilter(w, r, team)
	if !ok {
		return
	}
	q := r.URL.Query()
	var err error
	limit := 50
	if raw := q.Get("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 100 {
			problem(w, 400, "invalid_limit", "Limit must be 1–100")
			return
		}
	}
	offset := 0
	if raw := q.Get("offset"); raw != "" {
		offset, err = strconv.Atoi(raw)
		if err != nil || offset < 0 || offset > 10000 {
			problem(w, 400, "invalid_offset", "Offset must be 0–10000")
			return
		}
	}
	filter.Limit, filter.Offset = limit, offset
	page, err := s.listUsage(r, filter, 5*time.Second)
	if err != nil {
		s.logQueryFailure(w, r, err)
		return
	}
	s.projectUsageTags(r, page.Items)
	rows, err := s.requestLogRows(r, page, session)
	if err != nil {
		s.logQueryFailure(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		store.LogPage
		Items []requestLogRow `json:"items"`
	}{page, rows})
}

func (s *Server) parseLogFilter(w http.ResponseWriter, r *http.Request, team string) (store.LogFilter, bool) {
	from, to, err := parseAdminRange(r)
	if err != nil {
		problem(w, 400, "invalid_range", "Range must be valid and within 90 days")
		return store.LogFilter{}, false
	}
	q := r.URL.Query()
	status := q.Get("status")
	if status == "" {
		status = "all"
	}
	if status != "all" && status != "success" && status != "error" {
		problem(w, 400, "invalid_status", "Invalid status filter")
		return store.LogFilter{}, false
	}
	statusCode := 0
	if raw := q.Get("status_code"); raw != "" {
		if !s.current(r).Features["request_log_status_code"] {
			problem(w, 404, "feature_disabled", "Exact status filter is disabled")
			return store.LogFilter{}, false
		}
		statusCode, err = strconv.Atoi(raw)
		if err != nil || statusCode < 100 || statusCode > 599 {
			problem(w, 400, "invalid_status_code", "HTTP status must be 100–599")
			return store.LogFilter{}, false
		}
	}
	for _, name := range []string{"principal", "team", "key_id", "model", "provider", "operation", "request_id", "trace_id"} {
		if len(q.Get(name)) > 128 {
			problem(w, 400, "invalid_filter", "Filter is too long")
			return store.LogFilter{}, false
		}
	}
	if id := q.Get("request_id"); id != "" && !safeRequestID.MatchString(id) {
		problem(w, 400, "invalid_request_id", "Invalid request ID")
		return store.LogFilter{}, false
	}
	if id := q.Get("trace_id"); id != "" && !telemetry.ValidTraceID(id) {
		problem(w, 400, "invalid_trace_id", "Invalid trace ID")
		return store.LogFilter{}, false
	}
	session, _ := s.readSession(r)
	var ok bool
	if team != "" && len(q["organization"]) > 0 && !corekit.ScopedConsoleRole(session.Role) {
		// For a gateway-wide reader two selectors narrow to this team's
		// recorded rows in the named organization, including former teams.
		_, ok = organizationFilter(w, q, s.current(r), "")
		if ok && (len(q["team"]) != 1 || !corekit.SafeIdentityID.MatchString(team)) {
			problem(w, 400, "invalid_filter", "team must be one team ID")
			ok = false
		}
		if ok {
			team = store.RecordedTeamFilter(q.Get("organization"), team)
		}
	} else {
		team, ok = organizationFilter(w, q, s.current(r), team)
	}
	if !ok {
		return store.LogFilter{}, false
	}
	if values := q["project_id"]; len(values) > 0 && (len(values) != 1 || !organizationRef.MatchString(values[0])) {
		problem(w, 400, "invalid_filter", "project_id must be one project ID")
		return store.LogFilter{}, false
	}
	filter := store.LogFilter{Filter: store.Filter{From: from, To: to, Principal: q.Get("principal"), Model: q.Get("model"), Team: team, KeyID: q.Get("key_id"), Provider: q.Get("provider"), Operation: q.Get("operation")}, ProjectID: q.Get("project_id"), RequestID: q.Get("request_id"), TraceID: q.Get("trace_id"), Status: status, StatusCode: statusCode}
	if values := q["end_user"]; len(values) > 0 {
		if !s.current(r).Features["end_user_tracking"] || len(values) != 1 || !corekit.ValidEndUser(values[0]) {
			problem(w, 400, "invalid_end_user", "end_user requires end_user_tracking and one value of 1–128 printable characters")
			return store.LogFilter{}, false
		}
		filter.EndUser = values[0]
	}
	if filter.Origin, ok = originFilter(w, q, s.current(r)); !ok {
		return store.LogFilter{}, false
	}
	if filter.HelperKind, ok = helperKindFilter(w, q, filter.Origin); !ok {
		return store.LogFilter{}, false
	}
	if values := q["session_id"]; len(values) > 0 {
		if !s.current(r).Features["session_tracking"] || len(values) != 1 || !corekit.ValidEndUser(values[0]) {
			problem(w, 400, "invalid_session_id", "session_id requires session_tracking and one value of 1–128 printable characters")
			return store.LogFilter{}, false
		}
		filter.SessionID = values[0]
	}
	if values := q["client_ip"]; len(values) > 0 {
		if !s.clientSourceReadable(r, session) {
			problem(w, 404, "feature_disabled", "Client address filter is disabled or not readable by this role")
			return store.LogFilter{}, false
		}
		if _, postgres := s.usageReader.(*store.Store); !postgres {
			problem(w, 400, "invalid_client_ip", "The client address filter requires PostgreSQL usage storage")
			return store.LogFilter{}, false
		}
		prefix, ok := parseClientPrefix(values[0])
		if len(values) != 1 || !ok {
			problem(w, 400, "invalid_client_ip", "client_ip must be one address or a CIDR of at least /8 (IPv4) or /32 (IPv6)")
			return store.LogFilter{}, false
		}
		filter.ClientPrefix = prefix
	}
	if raw := q.Get("owner"); raw != "" {
		if !s.current(r).Features["identity_ownership"] {
			problem(w, 404, "feature_disabled", "Owner filter is disabled")
			return store.LogFilter{}, false
		}
		kind, id, _ := strings.Cut(raw, ":")
		if config.ValidateOwnerShape(&config.KeyOwner{Kind: kind, ID: id}) != nil {
			problem(w, 400, "invalid_owner", "Owner filter must be user:<id> or workload:<id>")
			return store.LogFilter{}, false
		}
		filter.OwnerKind, filter.OwnerID = kind, id
	}
	filter.Sort, filter.Order, err = parseLogOrdering(r, s.current(r).Features["request_log_columns"])
	if err != nil {
		problem(w, 400, "invalid_log_order", "Sorting requires request_log_columns and single sort=at|duration_ms|status and order=asc|desc values")
		return store.LogFilter{}, false
	}
	if !s.applyUsageTagFilters(w, r, &filter.Filter, false) {
		return store.LogFilter{}, false
	}
	// q: the query language beside the parameters above; both
	// narrow the same rows.
	if !s.logQuery(w, r, &filter) {
		return store.LogFilter{}, false
	}
	return filter, true
}

func (s *Server) adminRequest(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	session, _ := s.readSession(r)
	if !s.current(r).Features["usage_analytics"] {
		problem(w, 404, "feature_disabled", "Usage analytics is disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Analytics storage unavailable", errNoStorage)
		return
	}
	id := r.PathValue("id")
	if !safeRequestID.MatchString(id) {
		problem(w, 400, "invalid_request_id", "Invalid request ID")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	var event store.UsageEvent
	var err error
	if corekit.ScopedConsoleRole(session.Role) {
		// The session's teams and, for an organization administrator,
		// what was recorded in its organization.
		event, err = s.store.RequestInTeams(ctx, id, readerScope(session))
	} else {
		event, err = s.store.Request(ctx, id)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		problem(w, 404, "request_not_found", "Request not found")
		return
	}
	if err != nil {
		s.failAs(w, r, "request_lookup_failed", 503, "storage_unavailable", "Request lookup unavailable", err)
		return
	}
	if !s.current(r).Features["usage_tags"] {
		event.Tags = nil
	}
	valuation, ok := s.requestValuationView(w, r, ctx, session, id)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	_ = json.NewEncoder(w).Encode(struct {
		store.UsageEvent
		store.RequestIdentityNames
		Valuation *requestValuation `json:"valuation,omitempty"`
	}{event, s.requestIdentity(ctx, r, store.LogReference(event, 0)).RequestIdentityNames, valuation})
}

// requestValuation is the valuation member of a request lookup:
// the direct per-request lookup that replaces scanning a time window of the
// valuation listing. Rates are never included.
type requestValuation struct {
	Revaluation    *store.Revaluation `json:"revaluation,omitempty"`
	Basis          []string           `json:"basis,omitempty"`
	State          string             `json:"state"`
	RateSnapshotID *string            `json:"rate_snapshot_id,omitempty"`
	PriceRule      string             `json:"price_rule,omitempty"`
	Reason         string             `json:"reason,omitempty"`
	AmountUSD      *string            `json:"amount_usd,omitempty"`
	ChargeLines    []store.ChargeLine `json:"charge_lines,omitempty"`
}

// requestValuationView reads the valuation of the request already found in
// the session's scope, only with usage_valuation on and analytics:read, as
// the valuation listing and the request journey require. Charge lines need
// attempt_charge_lines.
func (s *Server) requestValuationView(w http.ResponseWriter, r *http.Request, ctx context.Context, session adminSession, id string) (*requestValuation, bool) {
	c := s.current(r)
	if !c.Features["usage_valuation"] || !effectiveConsolePermissions(session)["analytics:read"] {
		return nil, true
	}
	row, err := s.store.RequestValuation(ctx, id, readerScope(session))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, true
	}
	if err != nil {
		// The request record stands without its valuation: the lookup is
		// also the request-log detail, which must not fail on this part.
		s.log.Warn("request_valuation_failed", "request_id", telemetry.FromContext(r.Context()).RequestID, "error_class", "storage_unavailable")
		return &requestValuation{State: "unavailable"}, true
	}
	out := &requestValuation{State: row.State, Reason: row.Reason, AmountUSD: row.AmountUSD, Revaluation: row.Revaluation, RateSnapshotID: row.RateSnapshotID, Basis: store.LogValuationBasis(row.Basis, s.pricesReadable(session))}
	if row.Rate != nil {
		out.PriceRule = row.Rate.Confidence
	}
	if c.Features["attempt_charge_lines"] {
		for _, line := range row.Lines {
			line.Rate = nil
			out.ChargeLines = append(out.ChargeLines, line)
		}
	}
	return out, true
}

func cloneConfig(c *config.Config) (*config.Config, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	var out config.Config
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	cloneBootTrust(c, &out)
	// The moving-alias resolution is not serialized; the same
	// deterministic answer is recomputed for the copy.
	out.ResolveModelFollows()
	out.Admin.SAML = config.CloneSAML(c.Admin.SAML)
	out.Admin.FederatedMFA = config.CloneFederatedMFAPolicies(c.Admin.FederatedMFA)
	out.Admin.LocalMFA = c.Admin.LocalMFA.Clone()
	// InEffect is not serialized: the archive rows are copied whole.
	out.CatalogArchive = append([]config.CatalogApproval(nil), c.CatalogArchive...)
	// Not serialized: where the local inference pool list came from.
	out.LocalInference.Source = c.LocalInference.Source
	for i := range out.Providers {
		for _, original := range c.Providers {
			if out.Providers[i].ID == original.ID {
				out.Providers[i].APIKey = original.APIKey
				out.Providers[i].Network = config.CloneProviderNetwork(original.Network)
				out.Providers[i].Credentials = config.CloneProviderCredentials(original.Credentials)
				out.Providers[i].Source = original.Source
				break
			}
		}
	}
	for i := range out.MCP {
		for _, original := range c.MCP {
			if out.MCP[i].ID == original.ID {
				out.MCP[i].Source = original.Source
				break
			}
		}
	}
	for i := range out.Models {
		for _, original := range c.Models {
			if out.Models[i].ID == original.ID {
				out.Models[i].Source = original.Source
				break
			}
		}
	}
	for i := range out.AccessGroups {
		for _, original := range c.AccessGroups {
			if out.AccessGroups[i].ID == original.ID {
				out.AccessGroups[i].Source = original.Source
				break
			}
		}
	}
	for i := range out.RatePolicies {
		for _, original := range c.RatePolicies {
			if out.RatePolicies[i].ID == original.ID {
				out.RatePolicies[i].Source = original.Source
				break
			}
		}
	}
	return &out, nil
}

// RefreshControl publishes the persisted control snapshot, then applies the
// effective cache connection outside the control lock: connectivity checks are
// bounded network I/O and must not delay other control-plane writers.
func (s *Server) RefreshControl(ctx context.Context) error {
	err := s.finishControlRefresh(ctx, s.refreshControlSnapshot(ctx))
	// A refresh cut short by its own request's cancellation or deadline
	// says nothing about the replica's snapshot.
	if s.controlRepository() != nil && (err == nil || ctx.Err() == nil) {
		s.controlRefreshDone(err)
	}
	return err
}

// finishControlRefresh keeps controller side effects outside the snapshot lock.
func (s *Server) finishControlRefresh(ctx context.Context, err error) error {
	if s.controlRepository() != nil {
		s.applyCacheBackend(ctx, s.config.Load())
	}
	if err == nil {
		s.logs.sinksFor(s.config.Load())
	}
	return err
}

// refreshControlSnapshot reads the control state outside the control lock
// and takes the lock only to apply what it read. The read is a read-only
// snapshot that may take the refresh's whole budget against a slow or far
// database (startup_timeout on a sync tick); console writes wait on the
// lock without a deadline of their own, so holding it for the read made
// each of them wait that long. Under the lock, the application (the
// federated sign-in reconciliation and the candidate's checks) is bounded
// by admin_timeout, the bound of the console steps that wait for it, and a
// snapshot older than the one a console write applied meanwhile is not
// applied.
func (s *Server) refreshControlSnapshot(ctx context.Context) error {
	repo := s.controlRepository()
	if repo == nil {
		return nil
	}
	if head, ok := repo.(controlHeadReader); ok && controlSyncTick(ctx) {
		version, state, err := head.ControlHead(ctx)
		if err != nil {
			return err
		}
		s.controlMu.Lock()
		unchanged := s.controlUnchangedLocked(version)
		if unchanged {
			s.applyPanicAt(state, version)
			s.applyLoggingLevelLocked(s.config.Load())
		}
		s.controlMu.Unlock()
		if unchanged {
			return nil
		}
	}
	snapshot, err := repo.ControlSnapshot(ctx)
	if err != nil {
		return err
	}
	s.controlMu.Lock()
	defer s.controlMu.Unlock()
	if snapshot.Version < s.version.Load() {
		s.applyPanicAt(snapshot.Panic, snapshot.Version)
		return nil
	}
	apply, cancel := context.WithTimeout(ctx, s.adminBound())
	defer cancel()
	return s.applyControlSnapshotLocked(apply, snapshot)
}

// controlUnchangedLocked reports whether a sync tick can skip reading the
// snapshot (about fifty statements): the control version has not moved
// since the snapshot this process applies (every control write moves it,
// the emergency stop included) and the federated sign-in state was
// reconciled at that version. Every other caller (a console write, a
// sign-in that finds its authority behind) reads the snapshot in full.
// Requires controlMu.
func (s *Server) controlUnchangedLocked(version int64) bool {
	return s.nativeMFABootReady && s.samlBootReady && s.snapshotCurrentLocked(version)
}

// snapshotCurrentLocked reports whether the configuration published at
// version is still current: a key or trial that expired since the last
// publication switches the Enterprise features off without waiting for
// another change. Requires controlMu.
func (s *Server) snapshotCurrentLocked(version int64) bool {
	trialActive := s.config.Load().Features["enterprise_trial"] || s.base.Features["enterprise_trial"]
	return !trialActive && version == s.version.Load() && s.config.Load() != s.base && !config.EnterpriseSuspensionDue(s.config.Load(), time.Now())
}

// reconcileFederatedSnapshot reconciles the federated sign-in state (SAML
// baseline, MFA authority, named OIDC generations) at exactly the version of
// the snapshot read. Requires controlMu. Each reconciliation waits for the
// control row and refuses a version that moved since the read, which is what
// a write committed on another replica in between does. That refusal is not a
// refresh failure: the snapshot is only older than the committed version, as
// any unlocked snapshot read can be, and the refresh that reads the newer
// version reconciles it (sign-in authority reads are version-guarded and ask
// for that refresh). Failing here turned every concurrent write on another
// replica into a 503 for this replica's caller instead of its 409; adopting
// the newer version instead would admit a request that guessed it while
// waiting for the other writer.
func (s *Server) reconcileFederatedSnapshot(ctx context.Context, snapshot store.ControlSnapshot) error {
	// GitOps: overrides the file owns are set aside here too.
	err := s.reconcileFederatedControl(ctx, s.withoutFileOwnedOverrides(snapshot))
	if errors.Is(err, store.ErrConflict) {
		// Federated sign-in fails closed until a later refresh reconciles;
		// leave a trace so a persistent race is visible.
		s.log.DebugContext(ctx, "federated_reconcile_deferred", "version", snapshot.Version)
		return nil
	}
	return err
}

// reconcileFederatedControl requires controlMu.
func (s *Server) reconcileFederatedControl(ctx context.Context, snapshot store.ControlSnapshot) error {
	if s.store == nil {
		return nil
	}
	version := snapshot.Version
	if !s.nativeMFABootReady {
		// Record subjects the boot policy requires, once per process, so a
		// YAML tightening at restart also fences earlier unprotected cookies.
		p := s.base.Admin.LocalMFABase()
		if snapshot.LocalMFA != nil {
			p = snapshot.LocalMFA.Policy.Effective()
		}
		if err := s.store.ReconcileNativeMFARequirements(ctx, nativeRequirementSubjects(p)); err != nil {
			return err
		}
		s.nativeMFABootReady = true
	}
	if !s.samlBootReady {
		fp := samlBaselineFingerprint(s.base)
		if err := s.store.SyncSAMLBaseline(ctx, version, fp); err != nil {
			return err
		}
		s.samlBootReady = true
	}
	namedFeatures := map[string]bool{}
	for id, on := range s.base.Features {
		namedFeatures[id] = on
	}
	for id, on := range snapshot.Features {
		namedFeatures[id] = on
	}
	if err := s.store.EnsureFederatedMFABase(ctx, s.base.Admin.FederatedMFA, config.FederatedMFAProviders(s.base), version, namedFeatures["federated_mfa"]); err != nil {
		return err
	}
	return s.store.EnsureOIDCProviderBase(ctx, s.base.Admin.OIDCProviders, version, namedFeatures)
}

// refreshControlSnapshotLocked requires controlMu and preserves the existing publication path.
func (s *Server) refreshControlSnapshotLocked(ctx context.Context) error {
	snapshot, err := s.controlRepository().ControlSnapshot(ctx)
	if err != nil {
		return err
	}
	return s.applyControlSnapshotLocked(ctx, snapshot)
}

// applyControlSnapshotLocked reconciles and publishes a snapshot read.
// Requires controlMu.
func (s *Server) applyControlSnapshotLocked(ctx context.Context, snapshot store.ControlSnapshot) error {
	if err := s.reconcileFederatedSnapshot(ctx, snapshot); err != nil {
		return err
	}
	version, featureOverrides := snapshot.Version, s.withoutFileOwnedOverrides(snapshot).Features
	// Applied on every sync, before the version shortcut: another replica's
	// emergency stop must take effect here even if nothing else changed.
	s.applyPanicAt(snapshot.Panic, version)
	if s.snapshotCurrentLocked(version) {
		// An owned controller may have been changed by its trusted factory.
		// Reconcile the already accepted snapshot without publishing a new one.
		s.applyLoggingLevelLocked(s.config.Load())
		return nil
	}
	c, costIgnored, err := s.buildControlCandidate(snapshot)
	if err != nil {
		return err
	}
	if err = s.validateQuotaProviderRegistry(ctx, c, version); err != nil {
		return err
	}
	if err = s.captureTrial(ctx, c); err != nil {
		return err
	}
	if err = s.approveEntitlementBase(ctx, c, version); err != nil {
		return err
	}
	if s.costOverrideIgnored.Swap(costIgnored) != costIgnored && costIgnored != "" {
		s.log.Warn("cost_adjustments_override_ignored", "error", costIgnored)
	}
	s.applyLoggingLevelLocked(c)
	previous := s.config.Load()
	if err := s.publishProviderNetworkSnapshot(c); err != nil {
		return err
	}
	s.noteFollowResolutions(previous, c, version, !s.followsStored)
	s.followsStored = true
	s.applyManagedKeyCache(c, version)
	s.featureOverrides = featureOverrides
	s.bootSettingsDesired = config.CloneHTTPBootPolicy(snapshot.BootSettings)
	s.databaseBoundsDesired = snapshot.DatabaseStepBounds
	if snapshot.DatabaseStepBoundsIgnored && !s.databaseBoundsIgnored {
		s.log.Warn("database_settings_override_ignored", "reason", "stored value does not validate in this release", "applies", "yaml", "version", version)
	}
	s.databaseBoundsIgnored = snapshot.DatabaseStepBoundsIgnored
	s.version.Store(version)
	s.primeConfigPrint(c, version)
	return nil
}

func (s *Server) updateModel(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, true) {
		return
	}
	if !s.current(r).Features["admin_model_editor"] {
		problem(w, 404, "feature_disabled", "Model editor is disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return
	}
	input, decoded := decodeModelWriteInput(w, r)
	if !decoded {
		return
	}
	for _, m := range s.current(r).Models {
		// An alias a local inference pool generates follows the pool's
		// replicas; a stored copy would freeze today's.
		if m.ID == r.PathValue("id") && m.Source == config.LocalInferenceSource {
			problem(w, 409, "model_derived", "This alias is generated by a local inference pool; change the pool, or clear its alias and declare the model")
			return
		}
	}
	if input.Version == nil || input.Model.ID != r.PathValue("id") || input.Model.ID == "" {
		problem(w, 400, "invalid_model", "Invalid model payload")
		return
	}
	snapshot, ready := s.conditionalModelWriteContext(w, r, *input.Version)
	if !ready {
		return
	}
	defer snapshot.Cancel()
	preserveModelPassthrough(&input, snapshot.Config)
	c, err := cloneConfig(snapshot.Config)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	found := false
	for i := range c.Models {
		if c.Models[i].ID == input.Model.ID {
			c.Models[i] = input.Model
			found = true
			break
		}
	}
	if !found {
		c.Models = append(c.Models, input.Model)
	}
	if err := c.Validate(); err != nil {
		problem(w, 422, "invalid_model", err.Error())
		return
	}
	ctx := store.WithModelPolicyMutation(snapshot.Context, snapshot.Version, modelPolicyPresence(snapshot.Config, input.Model.ID), modelPolicyPresence(c, input.Model.ID))
	if snapshot.Config.Features["routing_versions"] {
		// Every save is an immutable routing version; the alias it
		// replaces becomes the baseline of its first one.
		var previous *config.Model
		for i := range snapshot.Config.Models {
			if snapshot.Config.Models[i].ID == input.Model.ID {
				copied := snapshot.Config.Models[i]
				previous = &copied
			}
		}
		ctx = store.WithRoutingVersion(ctx, routingVersionWrite(r, previous))
	}
	if gap, err := s.storedRoutingHelperGap(ctx, c); err != nil {
		s.failAs(w, r, "model_update_failed", 503, "storage_unavailable", "Team policies could not be checked", err)
		return
	} else if gap != "" {
		problem(w, 422, "invalid_model", gap)
		return
	}
	version, err := s.store.UpsertModel(ctx, input.Model, *input.Version, telemetry.FromContext(r.Context()).RequestID)
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if s.modelMutationError(w, r, err) {
		return
	}
	if err != nil {
		s.failAs(w, r, "model_update_failed", 503, "storage_unavailable", "Configuration update failed", err)
		return
	}
	if err := s.RefreshControl(ctx); err != nil {
		s.failAs(w, r, "config_refresh_failed", 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.log.InfoContext(r.Context(), "admin_model_updated", "model", input.Model.ID, "version", version, "request_id", telemetry.FromContext(r.Context()).RequestID)
	s.writeModelUpdateResult(w, r, snapshot.Config, version, input.Model)
}

func (s *Server) deleteModel(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, true) {
		return
	}
	if !s.current(r).Features["admin_model_editor"] {
		problem(w, 404, "feature_disabled", "Model editor is disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	var input struct {
		Version *int64 `json:"version"`
	}
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil || input.Version == nil {
		problem(w, 400, "invalid_version", "Version required")
		return
	}
	snapshot, ready := s.conditionalModelWriteContext(w, r, *input.Version)
	if !ready {
		return
	}
	defer snapshot.Cancel()
	id := r.PathValue("id")
	var baseModel *config.Model
	for i := range s.base.Models {
		if s.base.Models[i].ID == id {
			baseModel = &s.base.Models[i]
			break
		}
	}
	c, err := cloneConfig(snapshot.Config)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	found := false
	for i := range c.Models {
		if c.Models[i].ID == id {
			c.Models = append(c.Models[:i], c.Models[i+1:]...)
			found = true
			break
		}
	}
	if !found {
		problem(w, 404, "model_not_found", "Unknown model")
		return
	}
	if baseModel != nil {
		c.Models = append(c.Models, *baseModel)
	}
	if err := c.Validate(); err != nil {
		problem(w, 422, "model_in_use", err.Error())
		return
	}
	ctx := store.WithModelPolicyMutation(snapshot.Context, snapshot.Version, modelPolicyPresence(snapshot.Config, id), modelPolicyPresence(c, id))
	version, err := s.store.DeleteModelOverride(ctx, id, *input.Version, baseModel == nil, telemetry.FromContext(r.Context()).RequestID)
	switch {
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Configuration changed; reload before deleting")
		return
	case errors.Is(err, store.ErrModelInUse):
		problem(w, 409, "model_in_use", "Active managed keys reference this model")
		return
	case errors.Is(err, store.ErrModelNotFound):
		problem(w, 404, "model_not_found", "Model override not found")
		return
	case s.modelMutationError(w, r, err):
		return
	case err != nil:
		s.failAs(w, r, "model_delete_failed", 503, "storage_unavailable", "Configuration update failed", err)
		return
	}
	if err := s.RefreshControl(ctx); err != nil {
		s.failAs(w, r, "config_refresh_failed", 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.log.InfoContext(r.Context(), "admin_model_deleted", "model", id, "version", version, "request_id", telemetry.FromContext(r.Context()).RequestID)
	w.WriteHeader(http.StatusNoContent)
}

// accessGroupSummary lets editors offer group:<id> choices; it is empty when
// the flag is off so a disabled feature is never offered.
func accessGroupSummary(c *config.Config) []map[string]any {
	out := []map[string]any{}
	if !c.Features["access_groups"] {
		return out
	}
	for _, g := range c.AccessGroups {
		out = append(out, map[string]any{"id": g.ID, "name": g.Name, "models": g.Models, "disabled": g.Disabled})
	}
	return out
}
