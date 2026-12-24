package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"maps"
	"slices"
)

// Internal trust is intentionally excluded from JSON responses. A control-plane
// clone still needs its own immutable copy for whole-snapshot validation.
func cloneBootTrust(source, destination *config.Config) {
	destination.PromptDelegations = source.PromptDelegations.Clone()
	destination.CustomRoles = config.CloneCustomRoles(source.CustomRoles)
	config.CloneProviderNetworkTrust(source, destination)
	destination.ProviderKeyring = source.ProviderKeyring
	destination.Admin.SessionPreviousKeyEnv = source.Admin.SessionPreviousKeyEnv
	destination.Admin.SessionPreviousKeyValidUntil = source.Admin.SessionPreviousKeyValidUntil
	destination.Admin.CloneSessionKeyringFrom(source.Admin)
	destination.Security = source.Security.Clone()
	if source.KeySecurityBase != nil {
		p := source.KeySecurityBase.Normalized()
		destination.KeySecurityBase = &p
	}
	destination.KeySecurityBaseFingerprint = source.KeySecurityBaseFingerprint
	destination.KeySecurityStoredBase = source.KeySecurityStoredBase
	destination.KeySecuritySource = source.KeySecuritySource
	if source.KeySecurityOverride != nil {
		p := source.KeySecurityOverride.Normalized()
		destination.KeySecurityOverride = &p
	}
	destination.ManagedKeyCacheSource = source.ManagedKeyCacheSource
	destination.LocalMFASource = source.LocalMFASource
	destination.LocalMFAStoredBase = source.LocalMFAStoredBase
	if source.LocalMFAOverride != nil {
		p := source.LocalMFAOverride.Clone()
		destination.LocalMFAOverride = &p
	}
	destination.Admin.LocalMFA = source.Admin.LocalMFA.Clone()
	destination.ManagedKeyCacheStoredBase = source.ManagedKeyCacheStoredBase
	if source.ManagedKeyCacheOverride != nil {
		p := *source.ManagedKeyCacheOverride
		destination.ManagedKeyCacheOverride = &p
	}
	destination.ModelRegistry = source.ModelRegistry.Clone()
	destination.ModelRankings = source.ModelRankings.Clone()
	destination.Spans = source.Spans.Clone()
	// The OTLP ingest override is not serialized either.
	destination.OTLPIngest, _ = source.OTLPIngest.WithPolicy(source.OTLPIngest.Override())
	destination.ManagementMCP, _ = source.ManagementMCP.WithPolicy(source.ManagementMCP.Override())
	destination.Artifacts, _ = source.Artifacts.WithPolicy(source.Artifacts.Override())
	destination.Server.ResponseHeaders = source.Server.ResponseHeaders.Clone()
	// The trace_query bounds are read at start and are not part of a
	// revision: without this a configuration applied from the console would
	// put the defaults back.
	destination.TraceQuery = source.TraceQuery
	if source.TraceQuery.TextSearchMaxRecords != nil {
		n := *source.TraceQuery.TextSearchMaxRecords
		destination.TraceQuery.TextSearchMaxRecords = &n
	}
	// The dashboards bounds likewise.
	destination.Dashboards = source.Dashboards
	// The review block likewise.
	destination.Review = source.Review
	if source.Review.Automations.DailyCap != nil {
		n := *source.Review.Automations.DailyCap
		destination.Review.Automations.DailyCap = &n
	}
	// The evaluation block (the evaluator runtime, the label
	// bounds, the monitor scheduler and the YAML monitors) is
	// read at start too: a configuration applied from the console must not
	// drop the declared monitors or change the idle windows.
	destination.Evaluation = source.Evaluation.Clone()
	// The prompt tracking block is read at start as well.
	destination.PromptTracking = source.PromptTracking
	if source.PromptTracking.DeclaredHeaders != nil {
		v := *source.PromptTracking.DeclaredHeaders
		destination.PromptTracking.DeclaredHeaders = &v
	}
	// The topics block is read at startup (the settings API replaces it at
	// run time in the database), so a configuration applied from the
	// console keeps the file's.
	destination.Topics = source.Topics.Clone()
	destination.License = source.License
	destination.CacheBackend = source.CacheBackend.Clone()
	destination.Network = source.Network
	destination.DeclaredFeatures = maps.Clone(source.DeclaredFeatures)
	destination.CloneFeatureAvailabilityFrom(source)
	destination.CostAdjustmentsSource = source.CostAdjustmentsSource
	if source.StreamClocksOverride != nil {
		value := *source.StreamClocksOverride
		destination.StreamClocksOverride = &value
	}
	destination.Logging = source.Logging
	destination.Telemetry = source.Telemetry
	destination.Server = source.Server
	destination.Server.TrustedProxies = slices.Clone(source.Server.TrustedProxies)
	destination.Admin.AllowedSourceCIDRs = slices.Clone(source.Admin.AllowedSourceCIDRs)
	destination.Server.CORS = source.Server.CORS.Clone()
	destination.Lifecycle = source.Lifecycle
	destination.Runtime = source.Runtime.Clone()
	destination.DocsSite = source.DocsSite
	destination.Storage = source.Storage
	destination.ContentCapture = source.ContentCapture.Clone()
	if source.Storage.Database.MinConns != nil {
		n := *source.Storage.Database.MinConns
		destination.Storage.Database.MinConns = &n
	}
	if source.Storage.Database.AutoMigrate != nil {
		enabled := *source.Storage.Database.AutoMigrate
		destination.Storage.Database.AutoMigrate = &enabled
	}
	destination.Quotas = config.CloneQuotaConfig(source.Quotas)
	destination.UsageTags = config.CloneUsageTagPolicy(source.UsageTags)
	destination.AttributionGroups = config.NormalizeAttributionGroupPolicy(source.AttributionGroups)
	destination.CustomerPortal = config.CloneCustomerPortal(source.CustomerPortal)
	destination.BillingConnectors = append([]config.BillingConnector(nil), source.BillingConnectors...)
	destination.UsageConnectors = append([]config.UsageConnector(nil), source.UsageConnectors...)
	destination.UsageTagsSource = source.UsageTagsSource
	destination.PublicHub = source.PublicHub.Clone()
	destination.PublicHubSource = source.PublicHubSource
	destination.Prompts = config.ClonePrompts(source.Prompts)
	destination.Skills = config.CloneSkills(source.Skills)
	destination.SkillSigning = source.SkillSigning.Clone()
	destination.SkillMarketplace = source.SkillMarketplace
	destination.MetadataRetention = source.MetadataRetention
	destination.AuditRetention = source.AuditRetention
	// The secret manager block is boot-only (json:"-"); without it every
	// console override failed validation once the flag was on.
	destination.SecretManager = source.SecretManager
	destination.SecretManager.Names = slices.Clone(source.SecretManager.Names)
	config.CloneLogDestinationState(source, destination)
	destination.EventWebhooks = source.EventWebhooks.Clone()
	destination.CostAdjustments = config.CostAdjustments{Discounts: maps.Clone(source.CostAdjustments.Discounts), Margins: maps.Clone(source.CostAdjustments.Margins)}
	e := source.PlanEntitlements
	e.Plans = slices.Clone(e.Plans)
	for i := range e.Plans {
		e.Plans[i].Rights = slices.Clone(e.Plans[i].Rights)
	}
	e.TeamBindings = slices.Clone(e.TeamBindings)
	e.OrganizationBindings = slices.Clone(e.OrganizationBindings)
	destination.PlanEntitlements = e
	destination.PriceBookSource = source.PriceBookSource
	destination.ResiliencySource = source.ResiliencySource
	destination.AskAI = source.AskAI.Clone()
	destination.AskAISource = source.AskAISource
	destination.Resiliency = destination.Resiliency.WithOriginsFrom(source.Resiliency)
	destination.Admin.OIDCProviders = config.CloneNamedOIDCProviders(source.Admin.OIDCProviders)
	destination.Admin.FederatedMFA = config.CloneFederatedMFAPolicies(source.Admin.FederatedMFA)
	destination.Admin.JIT = config.CloneJIT(source.Admin.JIT)
	destination.Admin.SAMLServiceProvider = config.CloneSAMLServiceProvider(source.Admin.SAMLServiceProvider)
	destination.Admin.InvitationEmail = config.CloneInvitationEmail(source.Admin.InvitationEmail)
	destination.Admin.IdPTeamSync = config.CloneIdPTeamSync(source.Admin.IdPTeamSync)
	if source.Admin.OIDC != nil {
		o := *source.Admin.OIDC
		o.GroupPolicy = config.CloneOIDCGroupPolicy(source.Admin.OIDC.GroupPolicy)
		o.AllowedEndpointOrigins = slices.Clone(o.AllowedEndpointOrigins)
		o.SubjectUsers = maps.Clone(o.SubjectUsers)
		o.Scopes = slices.Clone(o.Scopes)
		destination.Admin.OIDC = &o
	}
	m := source.MCPExecution
	m.AllowedOrigins = slices.Clone(m.AllowedOrigins)
	m.AllowedPrivateCIDRs = slices.Clone(m.AllowedPrivateCIDRs)
	m.Servers = slices.Clone(m.Servers)
	for i := range m.Servers {
		m.Servers[i].ApprovedSchemas = maps.Clone(m.Servers[i].ApprovedSchemas)
		if m.Servers[i].OAuth != nil {
			oauth := *m.Servers[i].OAuth
			oauth.Scopes = slices.Clone(oauth.Scopes)
			m.Servers[i].OAuth = &oauth
		}
		m.Servers[i].Tools = slices.Clone(m.Servers[i].Tools)
		for j := range m.Servers[i].Tools {
			m.Servers[i].Tools[j].AllowedTeamIDs = slices.Clone(m.Servers[i].Tools[j].AllowedTeamIDs)
			m.Servers[i].Tools[j].AllowedKeyIDs = slices.Clone(m.Servers[i].Tools[j].AllowedKeyIDs)
			m.Servers[i].Tools[j].Arguments = config.CloneMCPArgumentConditions(m.Servers[i].Tools[j].Arguments)
		}
	}
	// The MCP Apps policy keeps its run-time override, in a copy of its own.
	m.Apps.AllowedDomains = slices.Clone(m.Apps.AllowedDomains)
	m.Apps, _ = m.Apps.WithPolicy(m.Apps.Override())
	destination.MCPExecution = m
	// The external authorization service is boot trust (json:"-"): without
	// this a configuration applied from the console would lose the endpoint
	// while the flag stays on, and every request would be refused.
	destination.ExternalAuthorization = source.ExternalAuthorization
	// vector_stores and the agents' secret references are YAML-only
	// (json:"-"); a JSON clone would otherwise drop the limits, the OCR
	// model and every agent credential.
	v := source.VectorStores
	v.Stores = slices.Clone(v.Stores)
	for i := range v.Stores {
		v.Stores[i].SharedWith = slices.Clone(v.Stores[i].SharedWith)
	}
	destination.VectorStores = v
	// Realtime sessions capture these boot limits from the live snapshot.
	// Control refresh must retain both values and independent map ownership.
	destination.Realtime = config.CloneRealtimeConfig(source.Realtime)
	// DurableQueuesConfig is boot-only and holds only scalar values, so a
	// value copy is a deep copy.
	destination.DurableQueues = source.DurableQueues
	// ChargeAccountingConfig is boot-only scalars: a
	// value copy is a deep copy, and a control refresh keeps the
	// operator's recovery bounds and tolerance.
	destination.ChargeAccounting = source.ChargeAccounting
	// ProviderBatchesConfig is boot-only scalars.
	destination.ProviderBatches = source.ProviderBatches
	// Extension trusted keys are boot trust; Clone copies the slices.
	destination.Extensions = source.Extensions.Clone()
	// The ClickHouse endpoint and credential references are boot
	// configuration; Clone copies the address list.
	destination.AnalyticsStore = source.AnalyticsStore.Clone()
	destination.Agents = slices.Clone(source.Agents)
	for i := range destination.Agents {
		destination.Agents[i].Teams = slices.Clone(destination.Agents[i].Teams)
	}
	if source.JWTAuth != nil {
		j := *source.JWTAuth
		j.Algorithms = slices.Clone(j.Algorithms)
		j.AllowedOrigins = slices.Clone(j.AllowedOrigins)
		j.AllowedPrivateCIDRs = slices.Clone(j.AllowedPrivateCIDRs)
		j.Bindings = slices.Clone(j.Bindings)
		destination.JWTAuth = &j
	}
}
