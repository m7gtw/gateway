package gateway

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestClonePostgresPrivateSettings(t *testing.T) {
	c := poolLoadedFixture(t, 512)
	var err error
	c.Storage.Database, err = c.Storage.Database.CaptureSettings(config.PostgresApplied{MaxConnectionLifetime: 30 * time.Minute, MaxConnectionIdleTime: 5 * time.Minute, HealthCheckPeriod: time.Minute, ConnectTimeout: 5 * time.Second, AcquireTimeout: 2 * time.Second, StartupTimeout: 10 * time.Second, MigrationTimeout: time.Minute, StatementTimeout: time.Minute, IdleInTransactionTimeout: time.Minute, AdmissionTimeout: 2 * time.Second, LockTimeout: time.Minute, TLSMode: "dsn", AutoMigrate: true, SessionDefaults: [2]config.PostgresSessionSelection{{Value: 0, Source: "connection"}, {Value: time.Minute, Source: "policy"}}})
	if err != nil {
		t.Fatal(err)
	}
	before := c.Storage.Database.Settings()
	clone, err := cloneConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, clone.Storage.Database.Settings()) {
		t.Fatal("PostgreSQL value-only boot capture lost in clone")
	}
	clone.Storage.Database.StatementTimeout = "0s"
	*clone.Storage.Database.MinConns = 0
	if c.Storage.Database.StatementTimeout == "0s" || *c.Storage.Database.MinConns != 1 || !reflect.DeepEqual(before, clone.Storage.Database.Settings()) {
		t.Fatal("raw scalar/pointer mutation changed private boot capture or source")
	}
}

func capturedRuntimeSentinel(t *testing.T) config.RuntimeConfig {
	t.Helper()
	gc, share, mib := 0, 0.75, int64(0)
	r, err := (config.RuntimeConfig{GCPercent: &gc, MemoryLimitShare: &share, MemoryLimitMiB: &mib}).WithApplied(0, 123456789, "yaml", "derived")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func capturedLoggingSentinel(t *testing.T) config.Logging {
	t.Helper()
	l, err := poolLoadedFixture(t, 512).Logging.CaptureLevel("info")
	if err != nil {
		t.Fatal(err)
	}
	l.Level = "debug" // distinct raw/private sentinels; no semantic startup here
	return l
}

func capturedNetworkPoolSentinel(t *testing.T) config.Network {
	t.Helper()
	c := poolLoadedFixture(t, 512)
	s := New(c, nil)
	actual, known := s.TransportConnectionCeiling()
	facts, settingsKnown := s.NetworkSettingsObservation()
	s.CloseIdleConnections()
	if !known {
		t.Fatal("transport unavailable")
	}
	if !settingsKnown {
		t.Fatal("network startup settings unavailable")
	}
	n, err := c.Network.CapturePoolCeiling(actual)
	if err != nil {
		t.Fatal(err)
	}
	n, err = n.CaptureSettings(facts)
	if err != nil {
		t.Fatal(err)
	}
	n.RequestTimeout = "11s"
	n.ClientKeyFileEnv = "CLONE_PRIVATE_CLIENT_KEY"
	n.MaxRelayStreams = 13
	return n
}

func TestCloneRuntimePrivatePointerOwnership(t *testing.T) {
	for _, populated := range []bool{false, true} {
		source := config.Config{}
		if populated {
			source.Runtime = capturedRuntimeSentinel(t)
		}
		clone, err := cloneConfig(&source)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(source.Runtime, clone.Runtime) {
			t.Fatal("runtime value/shape changed")
		}
		if !populated {
			continue
		}
		before := source.Runtime.Summary()
		*clone.Runtime.GCPercent = 500
		*clone.Runtime.MemoryLimitShare = 0.5
		*clone.Runtime.MemoryLimitMiB = 99
		if *source.Runtime.GCPercent != 0 || *source.Runtime.MemoryLimitShare != 0.75 || *source.Runtime.MemoryLimitMiB != 0 {
			t.Fatal("clone raw pointer changed source")
		}
		*source.Runtime.GCPercent = 600
		*source.Runtime.MemoryLimitShare = 1
		*source.Runtime.MemoryLimitMiB = 100
		if *clone.Runtime.GCPercent != 500 || *clone.Runtime.MemoryLimitShare != 0.5 || *clone.Runtime.MemoryLimitMiB != 99 {
			t.Fatal("source raw pointer changed clone")
		}
		if !reflect.DeepEqual(before, source.Runtime.Summary()) || !reflect.DeepEqual(before, clone.Runtime.Summary()) {
			t.Fatal("raw edit changed captured runtime")
		}
	}
}

// Each private top-level field has a deliberate, nonzero sentinel. A new
// json:"-" field requires a conscious test fixture instead of random values or
// a reflection-based production clone. DeepEqual also sees captured OTLP state.
var contentSentinelRate = 0.25

var traceQuerySentinelRecords = 77
var reviewSentinelDailyCap = 9

var topicsSentinelBudget = 2.5

func TestCloneBootTrustPrivateFieldInventory(t *testing.T) {
	telemetry := config.Telemetry{OTLP: config.OTLPEndpoints{LogsEndpoint: "http://127.0.0.1:4318/v1/logs", TracesEndpoint: "http://127.0.0.1:4318/v1/traces"}}.Capture(true, true, func(string) string { return "http://127.0.0.1:54321/private-signal" })
	serverBoot, err := (config.ServerConfig{ReadTimeout: "45s", ReadHeaderTimeout: "7s", IdleTimeout: "2m"}).Capture(func(k string) string {
		if k == "GATEWAY_HTTP_READ_TIMEOUT" {
			return "50s"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	serverBoot, err = serverBoot.CaptureHealthcheck(":8181", func(string) string { return "http://private-probe:8181/private-readiness" })
	if err != nil {
		t.Fatal(err)
	}
	lifecycle, err := (config.LifecycleConfig{DrainDelay: "0s", ShutdownTimeout: "17s"}).Capture(func(name string) string {
		if name == "GATEWAY_SHUTDOWN_TIMEOUT" {
			return "19s"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	// The MCP Apps policy's run-time override is not serialized either.
	apps, err := config.MCPAppsConfig{MaxResourceBytes: 4096}.WithPolicy(&config.MCPAppsPolicy{MaxResourceBytes: 2048, AllowedDomains: []string{"https://private.example"}, Permissions: "pass", ComposedAppOnlyTools: "allow"})
	if err != nil {
		t.Fatal(err)
	}
	webhookEnabled := false
	sentinels := map[string]any{
		"License":          config.LicenseConfig{Key: "synthetic-private-token", Source: "console"},
		"DeclaredFeatures": map[string]bool{"ui": true}, "CostAdjustmentsSource": "console",
		"Server":               serverBoot,
		"Lifecycle":            lifecycle,
		"Runtime":              capturedRuntimeSentinel(t),
		"StreamClocksOverride": &config.StreamTimeouts{FirstByte: "7s", Idle: "0s", MaxDuration: "17m", WriteStall: "9s"},
		"Network":              capturedNetworkPoolSentinel(t),
		"Logging":              capturedLoggingSentinel(t), "Telemetry": telemetry,
		"CacheBackend":      config.CacheBackendConfig{Backend: "redis", Addresses: []string{"127.0.0.1:1"}, TLS: config.CacheTLSConfig{CAPEM: []byte("sentinel-ca")}, Managed: &config.ManagedCacheSecrets{RedisURL: "redis://127.0.0.1:1", ContentKey: []byte("sentinel-cache-key")}},
		"Quotas":            config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "private-budget", AlertThresholds: []int{75}}}, Rates: []config.QuotaRate{{Model: "private-rate", ResponseModels: []string{"private-revision"}}}, Settings: &config.QuotaSettings{MaxInputTokens: 77}},
		"UsageTags":         config.UsageTagPolicy{AllowedValues: map[string][]string{"work": {"private"}}, DefaultsByTeam: map[string]map[string]string{"team": {"work": "private"}}},
		"PublicHub":         config.PublicHubListings{MCPServers: []config.HubListing{{ID: "private-mcp", Published: true, Tags: []string{"t"}}}, Agents: []config.HubListing{}, Skills: []config.HubListing{{ID: "s"}}},
		"PublicHubSource":   "console",
		"UsageConnectors":   []config.UsageConnector{{ID: "private-usage", Source: config.UsageSourceClaudeCode, AdminKeyEnv: "PRIVATE_USAGE_ENV", AccountID: "private-account", ProviderID: "private-provider", FinalizationHours: 5}},
		"BillingConnectors": []config.BillingConnector{{ID: "private-connector", Source: config.BillingSourceOpenAICosts, AdminKeyEnv: "PRIVATE_ENV", ProviderID: "private-provider", AccountID: "private-account", FinalizationHours: 7, MaxDays: 9}},
		"AttributionGroups": config.AttributionGroupPolicy{Groups: []config.AttributionGroup{{ID: "private-group", Kind: "application", TeamID: "team"}}, Rules: []config.AttributionRule{{ID: "private-rule", Group: "private-group", Precedence: 1, KeyIDs: []string{"private-key"}}}, Teams: []config.AttributionTeam{{TeamID: "team", Unmatched: "deny"}}},
		"CustomerPortal":    config.CustomerPortalConfig{TrustedKeys: []config.CustomerTrustedKey{{KeyID: "private-trusted-key", RequireIdentity: true}}, RequireOverrideApproval: true, OverrideRequestTTLHours: 77, AutoRegisterMembers: true, ViewTokenMaxMinutes: 33},
		"UsageTagsSource":   "console", "MetadataRetention": config.MetadataRetentionConfig{Revision: 3, RetainDays: 17, BatchSize: 29, Interval: "7m"}, "AuditRetention": config.AuditRetentionConfig{Revision: 4, RetainDays: 400, MinimumDays: 366, MaximumDays: 900, BatchSize: 31, Interval: "9m"},
		"ContentCapture":   config.ContentCaptureConfig{Policies: []config.ContentCapturePolicy{{Team: "private-team", Capture: "request", SampleRate: &contentSentinelRate, RetentionDays: 9, MaxBytes: 2048, Keys: []string{"private-key"}, Models: []string{"private-model"}}}},
		"Skills":           []config.SkillDefinition{{ID: "private-skill", AllowedTeams: []string{"team"}, Files: []config.SkillFile{{Path: "SKILL.md", Content: "sentinel"}}}},
		"SkillSigning":     config.SkillSigningConfig{TrustedKeys: []config.SkillTrustedKey{{ID: "private-signer", PublicKey: "sentinel"}}},
		"SkillMarketplace": config.SkillMarketplaceConfig{PublicBaseURL: "https://private-marketplace.example"},
		"Prompts":          []config.PromptDefinition{{ID: "private-prompt", Messages: []config.PromptMessage{{Role: "user", Content: "sentinel"}}}},
		"PlanEntitlements": config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "private-plan", Rights: []string{"exact_cache"}}}, TeamBindings: []config.TeamPlanBinding{{TeamID: "team", PlanID: "private-plan"}}},
		"DocsSite":         config.DocsSite{Dir: "private-docs-dir"}, "JWTAuth": &config.JWTAuthConfig{IssuerURL: "https://private.example", Algorithms: []string{"RS256"}, Bindings: []config.JWTSubjectBinding{{Subject: "private", KeyID: "key"}}},
		"MCPExecution":          config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", Apps: apps, Servers: []config.MCPExecutionServer{{ID: "private-mcp", ApprovedSchemas: map[string]string{"tool": "private-hash"}, OAuth: &config.MCPOAuthClient{ClientID: "private-client", Scopes: []string{"tool:read"}}}}},
		"ExternalAuthorization": config.ExternalAuthorization{Endpoint: "https://private-decisions.example/v1/data/authz/allow", Timeout: "70ms", BearerTokenEnv: "CLONE_PRIVATE_DECISION_TOKEN"},
		"VectorStores":          config.VectorStoresConfig{MaxDocuments: 13, Stores: []config.DeclaredVectorStore{{ID: "private-store", SharedWith: []string{"team"}}}},
		"PriceBookSource":       "console", "ResiliencySource": "yaml", "SecretManager": config.SecretManagerConfig{Kind: "vault", Names: []string{"CLONE_PRIVATE_NAME"}},
		"LogDestinations":            []config.LogDestination{{ID: "private-log", Type: "http", AuthHeaderEnv: "CLONE_PRIVATE_LOG_AUTH"}},
		"EventWebhooks":              config.EventWebhookSettings{Endpoints: []config.EventWebhookDeclaration{{ID: "private-hook", Version: 3, URL: "https://example.com/webhook", Events: []string{"key.expired"}, Enabled: &webhookEnabled, SigningSecretEnv: "CLONE_PRIVATE_WEBHOOK_SECRET"}}},
		"CostAdjustments":            config.CostAdjustments{Discounts: map[string]float64{"global": 0.1}, Margins: map[string]config.CostMargin{"global": {Percent: 0.2}}},
		"ModelRegistry":              config.ModelRegistryConfig{FetchTimeout: "40s", CacheTTL: "20m"},
		"ModelRankings":              config.ModelRankingsConfig{FetchTimeout: "40s", CacheTTL: "20m"},
		"Spans":                      spanSentinel(),
		"TraceQuery":                 config.TraceQueryConfig{TextSearchMaxRecords: &traceQuerySentinelRecords, TextSearchMaxRecordBytes: 2048, SavedViewsPerOwner: 7, SavedViewsTotal: 70},
		"Dashboards":                 config.DashboardsConfig{PerOwner: 7, Total: 70, WidgetsPerDashboard: 9, VersionsKept: 11, LibraryPerOwner: 5, LibraryTotal: 50},
		"Review":                     config.ReviewConfig{AnnotatorsPerItem: 3, LockTimeoutSeconds: 120, Automations: config.ReviewAutomationsConfig{IntervalSeconds: 9, DailyCap: &reviewSentinelDailyCap, PerTeam: 4}},
		"Topics":                     config.TopicsConfig{SummaryModel: "private-summary", BudgetUSDPerDay: &topicsSentinelBudget, Findings: config.TopicsFindings{Channels: []string{"private-channel"}}},
		"Evaluation":                 config.EvaluationConfig{TraceIdle: "45s", SessionIdle: "7m", WorkerConcurrency: 3, Metrics: config.EvaluationMetricsConfig{MaxEvaluations: 7, TeamLabel: true}, Monitors: config.EvaluationMonitorsConfig{Tick: "41s", Items: []config.Monitor{{ID: "private-monitor", Name: "private", TeamID: "private-team", Type: config.MonitorCount, Evaluation: "private", Threshold: 3, Channels: []string{"private-channel"}}}}},
		"PromptTracking":             config.PromptTrackingConfig{RenderTokenTTL: "45m"},
		"ProxyPools":                 []config.ProxyPool{{ID: "private-pool", Strategy: "round_robin", Members: []config.ProxyPoolMember{{ID: "private-member", ProxyURLEnv: "CLONE_PRIVATE_PROXY"}}}},
		"PromptDelegations":          config.PromptDelegations{{Team: "private-team", Actions: []string{"prompts:write"}}},
		"CustomRoles":                config.CustomRolesConfig{Roles: []config.CustomRole{{ID: "private-role", BaseRole: "user", Permissions: []string{"prompts:write"}}}, Bindings: []config.CustomRoleBinding{{UserID: "private-user"}}},
		"KeySecurityBase":            normalizedKeySecurity(config.KeySecurityPolicy{KeyPolicy: config.KeyPolicy{MaxExpiringLifetime: "48h", RequiredTags: []string{"private-tag"}}}),
		"KeySecurityOverride":        normalizedKeySecurity(config.KeySecurityPolicy{KeyPolicy: config.KeyPolicy{RequireOwner: true, RequiredTags: []string{"private-override"}}}),
		"KeySecuritySource":          "console",
		"Security":                   config.SecurityConfig{KeyPolicy: normalizedKeyPolicy(config.KeyPolicy{RequiredTags: []string{"private-security-tag"}}), ManagedKeyCache: &config.ManagedKeyCachePolicy{TTL: "41s", MaxEntries: 17}},
		"ManagedKeyCacheSource":      "console",
		"ManagedKeyCacheStoredBase":  "private-cache-stored",
		"ManagedKeyCacheOverride":    &config.ManagedKeyCachePolicy{TTL: "43s", MaxBytesMiB: 19},
		"LocalMFASource":             "console",
		"LocalMFAStoredBase":         "private-local-mfa-stored",
		"LocalMFAOverride":           &config.LocalMFAPolicy{RequiredRoles: []string{"admin"}, ProtectBootstrap: true, ChallengeTTL: "4m"},
		"ProviderKeyring":            &config.ProviderKeyring{},
		"KeySecurityBaseFingerprint": "private-key-security-fingerprint",
		"KeySecurityStoredBase":      "private-key-security-stored",
		"Extensions":                 config.ExtensionsConfig{TrustedKeys: []config.SkillTrustedKey{{ID: "private-ext-signer", PublicKey: "sentinel"}}, MaxTimeoutMS: 77, HTTP: config.ExtensionHTTPConfig{AllowedPrivate: []string{"10.9.0.0/16"}}, CodeMode: config.CodeModeConfig{MaxSteps: 7}},
		"AnalyticsStore":             config.AnalyticsStoreConfig{Engine: config.AnalyticsStoreEngineClickHouse, Addresses: []string{"private-ch:9440"}, Database: "private_db", UsernameEnv: "PRIVATE_CH_USER", PasswordEnv: "PRIVATE_CH_PASSWORD", TLS: config.AnalyticsStoreTLS{Mode: "verify_full", RootCertFileEnv: "PRIVATE_CH_CA", ServerName: "ch.private"}, DialTimeout: "3s", QueryTimeout: "9s", MaxOpenConnections: 3, Copy: config.AnalyticsStoreCopy{BatchSize: 777, Interval: "3s", GapGrace: "7m", MaxLag: "9m"}},
		"DurableQueues":              config.DurableQueuesConfig{PollIntervalMS: 1234, LogDelivery: config.QueueProfile{MaxDepth: 77, MaxAttempts: 5, MaxPayloadBytes: 4096, VisibilityTimeoutSeconds: 61}},
		"ChargeAccounting":           config.ChargeAccountingConfig{RecoveryBatch: 77, RecoveryGraceSeconds: 777, ConsistencyToleranceUSD: "0.00007"},
		"ProviderBatches":            config.ProviderBatchesConfig{PollSeconds: 77, MaxWaitHours: 77, OnFailure: "gateway"},
		"Realtime":                   config.RealtimeConfig{MaxSession: "7m", MaxSessionsPerKey: 3, KeySessionLimits: map[string]int{"private-key": 1}, DefaultMaxOutputTokens: 7777},
		"AskAI":                      config.AskAISettings{Model: "private-default", Models: []string{"private-default", "private-other"}},
		"AskAISource":                "console",
	}
	typ := reflect.TypeOf(config.Config{})
	checked := 0
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if field.Tag.Get("json") != "-" {
			continue
		}
		checked++
		value, ok := sentinels[field.Name]
		if !ok {
			t.Errorf("private field %s needs an explicit sentinel", field.Name)
			continue
		}
		t.Run(field.Name, func(t *testing.T) {
			var source, destination config.Config
			reflect.ValueOf(&source).Elem().FieldByName(field.Name).Set(reflect.ValueOf(value))
			cloneBootTrust(&source, &destination)
			if !reflect.DeepEqual(reflect.ValueOf(source).FieldByName(field.Name).Interface(), reflect.ValueOf(destination).FieldByName(field.Name).Interface()) {
				t.Errorf("private field %s lost during clone", field.Name)
			}
		})
	}
	if checked != len(sentinels) {
		t.Fatalf("private field inventory: fields=%d sentinels=%d", checked, len(sentinels))
	}
}

func TestCloneMCPPrivateMutableOwnership(t *testing.T) {
	for _, shape := range []string{"populated", "nil", "empty"} {
		t.Run(shape, func(t *testing.T) {
			source := config.Config{MCPExecution: config.MCPExecutionConfig{Servers: []config.MCPExecutionServer{{ID: "mcp", ApprovedSchemas: map[string]string{"tool": "initial"}, OAuth: &config.MCPOAuthClient{ClientID: "initial", ClientSecretEnv: "PRIVATE_MCP_ENV", Scopes: []string{"initial"}}}}}}
			entry := &source.MCPExecution.Servers[0]
			if shape == "nil" {
				entry.ApprovedSchemas = nil
				entry.OAuth = nil
			}
			if shape == "empty" {
				entry.ApprovedSchemas = map[string]string{}
				entry.OAuth = &config.MCPOAuthClient{Scopes: []string{}}
			}
			clone, err := cloneConfig(&source)
			if err != nil {
				t.Fatal(err)
			}
			copied := &clone.MCPExecution.Servers[0]
			if !reflect.DeepEqual(*entry, *copied) {
				t.Fatal("MCP shape/value changed")
			}
			if shape == "nil" {
				return
			}
			copied.ApprovedSchemas["clone-only"] = "clone"
			if _, ok := entry.ApprovedSchemas["clone-only"]; ok {
				t.Error("clone map mutates source")
			}
			entry.ApprovedSchemas["source-only"] = "source"
			if _, ok := copied.ApprovedSchemas["source-only"]; ok {
				t.Error("source map mutates clone")
			}
			copied.OAuth.ClientID = "clone"
			if entry.OAuth.ClientID == "clone" {
				t.Error("clone OAuth pointer mutates source")
			}
			entry.OAuth.ClientSecretEnv = "SOURCE_ONLY_ENV"
			if copied.OAuth.ClientSecretEnv == "SOURCE_ONLY_ENV" {
				t.Error("source OAuth pointer mutates clone")
			}
			if shape == "populated" {
				copied.OAuth.Scopes[0] = "clone"
				if entry.OAuth.Scopes[0] == "clone" {
					t.Error("clone OAuth scopes mutate source")
				}
				entry.OAuth.Scopes[0] = "source"
				if copied.OAuth.Scopes[0] == "source" {
					t.Error("source OAuth scopes mutate clone")
				}
			}
			raw, err := json.Marshal(clone)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "PRIVATE_MCP_ENV") || strings.Contains(string(raw), "SOURCE_ONLY_ENV") {
				t.Fatal("private MCP material escaped config JSON")
			}
		})
	}
}

// A grant's argument conditions survive a configuration clone, so a
// configuration applied from the console never drops one, and the clone
// shares none of them with its source.
func TestCloneMCPArgumentConditions(t *testing.T) {
	ceiling := 100.0
	source := config.Config{MCPExecution: config.MCPExecutionConfig{Servers: []config.MCPExecutionServer{{ID: "mcp", Tools: []config.MCPToolGrant{{Name: "create_issue", AllowedTeamIDs: []string{"team"}, Arguments: []config.MCPArgumentCondition{{Name: "repo", AllowedValues: []string{"acme/web"}}, {Name: "limit", Max: &ceiling}}}}}}}}
	clone, err := cloneConfig(&source)
	if err != nil {
		t.Fatal(err)
	}
	got := clone.MCPExecution.Servers[0].Tools[0].Arguments
	if !reflect.DeepEqual(got, source.MCPExecution.Servers[0].Tools[0].Arguments) {
		t.Fatalf("the clone lost the conditions: %+v", got)
	}
	got[0].AllowedValues[0], *got[1].Max = "acme/billing", 1e9
	if kept := source.MCPExecution.Servers[0].Tools[0].Arguments; kept[0].AllowedValues[0] != "acme/web" || *kept[1].Max != 100 {
		t.Fatalf("a change to the clone widened the source's conditions: %+v", kept)
	}
}

func TestDeclaredFeatureOriginCloneOwnership(t *testing.T) {
	source := config.Config{DeclaredFeatures: map[string]bool{"docs_site": true}, CostAdjustmentsSource: "yaml"}
	clone, err := cloneConfig(&source)
	if err != nil {
		t.Fatal(err)
	}
	clone.DeclaredFeatures["model_test"] = true
	source.DeclaredFeatures["emergency_stop"] = true
	if source.DeclaredFeatures["model_test"] || clone.DeclaredFeatures["emergency_stop"] || clone.CostAdjustmentsSource != "yaml" {
		t.Fatal("private declared origins alias or disappear")
	}
}

// normalizedKeySecurity is the form cloneBootTrust keeps: it normalizes the
// policy on purpose, so the sentinel starts normalized.
func normalizedKeySecurity(p config.KeySecurityPolicy) *config.KeySecurityPolicy {
	n := p.Normalized()
	return &n
}

func normalizedKeyPolicy(p config.KeyPolicy) *config.KeyPolicy {
	n := p.Normalized()
	return &n
}

// spanSentinel is a span store block with every pointer and the override set.
func spanSentinel() config.SpansConfig {
	rate, retained, keep := 0.3, 7, []string{config.SpanKeepError}
	c := config.SpansConfig{SampleRate: &rate, KeepAlways: &keep, RetentionDays: 9, CallerTrace: config.SpanCallerTraceLink, RetainedMaxTraces: &retained, QueueSize: 777, FlushInterval: "3s"}
	p := c.Base()
	c, _ = c.WithPolicy(&p)
	return c
}
