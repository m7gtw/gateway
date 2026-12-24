package config

import (
	"maps"
	"slices"
	"strings"
)

type FeatureRequirement struct {
	Detail string `json:"detail"`
	Doc    string `json:"doc"`
}

// FeatureRequested reports the operator's selection even when a prerequisite
// keeps the feature unavailable in this snapshot.
func (c *Config) FeatureRequested(id string) bool {
	_, waiting := c.inactiveFeatures[id]
	return waiting || c.FeatureOn(id)
}

func (c *Config) FeatureRequirements() map[string]FeatureRequirement {
	return c.FeatureRequirementsWithPlanBindings(len(c.PlanEntitlements.TeamBindings) != 0, len(c.PlanEntitlements.OrganizationBindings) != 0)
}

// FeatureRequirementsWithPlanBindings includes effective YAML and persisted
// assignments. Keep the switches enabled so administrators can add the first
// binding without a restart or a feature toggle.
func (c *Config) FeatureRequirementsWithPlanBindings(teamBound, organizationBound bool) map[string]FeatureRequirement {
	return c.featureRequirements(teamBound, organizationBound, true)
}

// FeatureRequirementsWithoutPlanBindingStatus omits binding warnings while
// persisted assignments are unavailable.
func (c *Config) FeatureRequirementsWithoutPlanBindingStatus() map[string]FeatureRequirement {
	return c.featureRequirements(false, false, false)
}

func (c *Config) featureRequirements(teamBound, organizationBound, bindingsKnown bool) map[string]FeatureRequirement {
	out := maps.Clone(c.inactiveFeatures)
	if out == nil {
		out = map[string]FeatureRequirement{}
	}
	// These entry points also host configuration. Their workers have no
	// destinations or records until the operator adds one.
	for _, feature := range []struct {
		id, detail, doc string
		empty           bool
	}{
		{"local_inference", "Add a local inference pool", "features/local-inference/", len(c.LocalInference.Pools) == 0},
		{"billing_connectors", "Add a billing connector", "features/billing-connectors/", len(c.BillingConnectors) == 0},
		{"external_usage_connectors", "Add an external usage connector", "features/external-usage/", len(c.UsageConnectors) == 0},
		{"log_destinations", "Add a log destination", "features/observability/#log-destinations", len(c.LogDestinations) == 0},
		{"extensions", "Configure extensions.trusted_keys for signed modules", "features/extensions/", len(c.Extensions.TrustedKeys) == 0},
	} {
		if feature.empty && c.Features[feature.id] {
			out[feature.id] = FeatureRequirement{Detail: feature.detail, Doc: feature.doc}
		}
	}
	if !bindingsKnown {
		delete(out, "plan_entitlements")
		delete(out, "feature_plan_entitlements")
		delete(out, OrganizationPlanEntitlementsFlag)
		return out
	}
	if !teamBound && !(c.Features[OrganizationPlanEntitlementsFlag] && organizationBound) {
		for _, id := range []string{"plan_entitlements", "feature_plan_entitlements"} {
			if c.Features[id] {
				out[id] = FeatureRequirement{Detail: "Bind a plan to a team in Plans & entitlements", Doc: "features/entitlements/#" + id + "-flag"}
			}
		}
	}
	if !organizationBound && c.Features[OrganizationPlanEntitlementsFlag] {
		out[OrganizationPlanEntitlementsFlag] = FeatureRequirement{Detail: "Bind a plan to an organization in Plans & entitlements", Doc: "features/entitlements/#optional-organization-ceiling"}
	}
	return out
}

func (c *Config) CloneFeatureAvailabilityFrom(source *Config) {
	c.inactiveFeatures = maps.Clone(source.inactiveFeatures)
}

func (c *Config) restoreRequestedFeatures() {
	for id := range c.inactiveFeatures {
		c.Features[id] = true
	}
	c.inactiveFeatures = nil
}

func (c *Config) deferFeatures(missing bool, detail, doc string, ids ...string) {
	if !missing {
		return
	}
	for _, id := range ids {
		if c.Features[id] {
			if c.inactiveFeatures == nil {
				c.inactiveFeatures = make(map[string]FeatureRequirement)
			}
			c.inactiveFeatures[id] = FeatureRequirement{Detail: detail, Doc: doc}
			c.Features[id] = false
		}
	}
}

func missingFlagDependency(flags map[string]bool, id string) string {
	for _, parent := range editionDependencies[id] {
		if !flags[parent] {
			return parent
		}
	}
	for _, group := range editionAnyDependencies[id] {
		if !slices.ContainsFunc(group, func(parent string) bool { return flags[parent] }) {
			return strings.Join(group, " or ")
		}
	}
	return ""
}

func (c *Config) deferUnavailableDependencies() {
	// Iterate to a fixed point so the reason follows the same prerequisite
	// graph regardless of map iteration order.
	for previous := -1; previous != len(c.inactiveFeatures); {
		previous = len(c.inactiveFeatures)
		for _, f := range FeatureCatalog {
			if c.Features[f.ID] {
				for _, parent := range editionDependencies[f.ID] {
					if requirement, waiting := c.inactiveFeatures[parent]; waiting {
						c.deferFeatures(true, requirement.Detail, requirement.Doc, f.ID)
						break
					}
				}
				for _, group := range editionAnyDependencies[f.ID] {
					if slices.ContainsFunc(group, func(id string) bool { return c.Features[id] }) {
						continue
					}
					for _, parent := range group {
						if requirement, waiting := c.inactiveFeatures[parent]; waiting {
							c.deferFeatures(true, requirement.Detail, requirement.Doc, f.ID)
							break
						}
					}
				}
			}
		}
	}
}

func (c *Config) deferMissingConfiguration() {
	sessionKeyMissing := false
	if keys := c.Admin.sessionKeys; keys != nil {
		sessionKeyMissing = len(keys.current) == 0
	} else {
		sessionKeyMissing = Secret(c.Admin.SessionKeyEnv) == ""
	}
	c.deferFeatures(sessionKeyMissing && c.Admin.SessionPreviousKeyEnv == "" && c.Admin.SessionPreviousKeyValidUntil == "",
		"Set admin.session_key_env and its session secret", "features/console/", "ui", "session_key_rotation")
	c.deferFeatures(Secret(c.Admin.SetupTokenEnv) == "", "Set the one-time secret named by admin.setup_token_env", "features/setup-token/", "setup_token")
	c.deferFeatures(Secret(c.Admin.ViewerSHA256Env) == "", "Set the viewer token digest named by admin.viewer_token_sha256_env", "features/console/", "admin_viewer")
	c.deferFeatures(Secret(c.Admin.SCIMSHA256Env) == "", "Set the provisioning token digest named by admin.scim_token_sha256_env", "features/scim/", "scim")
	legacy := c.Admin.OIDC
	named := c.Admin.OIDCProviders
	c.deferFeatures(legacy == nil && len(named) == 0,
		"Configure admin.oidc or admin.oidc_providers", "features/oidc-providers/", "oidc_login", "google_oidc_login", "microsoft_oidc_login")
	legacyReady := legacy != nil && Secret(legacy.ClientSecretEnv) != ""
	namedReady := slices.ContainsFunc(named, func(p NamedOIDCProvider) bool {
		return !p.Disabled && Secret(p.OIDC.ClientSecretEnv) != ""
	})
	c.deferFeatures(len(named) > 0 && !namedReady,
		"Enable a named OIDC provider and configure its client secret", "features/oidc-providers/", "oidc_providers")
	c.deferFeatures(!legacyReady && !(namedReady && c.Features["oidc_providers"]),
		"Configure an OIDC provider and its client secret", "features/oidc-providers/", "oidc_login")
	c.deferFeatures(legacy != nil && len(named) == 0 && legacy.SessionEpoch == "",
		"Set admin.oidc.session_epoch", "features/oidc-logout/", "oidc_backchannel_logout", "oidc_epoch_guard")
	hasGroups := legacy != nil && legacy.GroupPolicy != nil || slices.ContainsFunc(named, func(p NamedOIDCProvider) bool {
		return !p.Disabled && p.OIDC.GroupPolicy != nil
	})
	c.deferFeatures(!hasGroups, "Configure an OIDC group policy", "features/oidc-groups/", "oidc_group_policy")
	saml := c.Admin.SAML
	c.deferFeatures(saml == nil, "Configure an identity provider under admin.saml", "features/saml/", "saml_login")
	sp := c.Admin.SAMLServiceProvider
	spKeyMissing := sp == nil || sp.validNames() && (Secret(sp.KeyEnv) == "" || Secret(sp.CertificateEnv) == "")
	requiresEncryption := saml != nil && saml.RequireEncryptedAssertions && c.Features["saml_encrypted_assertions"]
	c.deferFeatures(spKeyMissing && requiresEncryption,
		"Configure admin.saml_service_provider keys for required encrypted assertions", "features/saml/", "saml_login")
	c.deferFeatures(spKeyMissing,
		"Configure admin.saml_service_provider keys", "features/saml/", "saml_encrypted_assertions", "saml_single_logout")
	c.deferFeatures(c.Admin.JIT == nil || len(c.Admin.JIT.AllowedEmailDomains)+len(c.Admin.JIT.AllowedGroups) == 0,
		"Configure the allowlist under admin.jit", "features/jit-provisioning/", "federated_jit")
	c.deferFeatures(c.JWTAuth == nil, "Configure jwt_auth issuer, audience and JWKS trust", "features/jwt-inference/", "jwt_inference")
	c.deferFeatures(c.ExternalAuthorization.Endpoint == "", "Set external_authorization.endpoint", "features/external-authorization/", "external_authorization")
	providerKeyMissing := !c.ProviderCurrentKeyAvailable()
	if !c.ProviderKeyringCaptured() {
		providerKeyMissing = Secret(c.Storage.ProviderEncryptionKeyEnv) == ""
	}
	c.deferFeatures(providerKeyMissing && c.Storage.ProviderEncryptionPreviousKeyEnv == "",
		"Set the encryption key named by storage.provider_encryption_key_env", "features/providers/", "provider_management",
		"provider_key_rotation", "license_management", "cache_backend_management", "mcp_user_oauth", "mcp_team_credentials", "eval_capture", "evaluation_results")
	c.deferFeatures(Secret(c.Storage.ContentEncryptionKeyEnv) == "" && c.Storage.ContentEncryptionPreviousKeyEnv == "",
		"Set the encryption key named by storage.content_encryption_key_env", "features/content-capture/", "content_capture", "content_key_rotation")
	c.deferFeatures(c.ContentCapture.Redaction.URL == "" && len(c.ContentCapture.Policies) == 0,
		"Set content_capture.redaction.url for strict redaction", "features/content-capture/", "stored_content_redaction")
	c.deferFeatures(!c.AnalyticsStore.Configured(), "Set analytics_store.engine and analytics_store.addresses", "features/analytics-store/",
		"analytics_store_usage", "analytics_store_request_logs", "analytics_store_spans")
	c.deferFeatures(c.CacheBackend.Kind() == "memory", "Configure a remote cache backend", "operate/cache-backends/", "distributed_exact_cache")
	c.deferFeatures(c.CacheBackend.Kind() != "redis", "Configure a Redis cache backend", "features/semantic-cache/", "distributed_semantic_cache")
	c.deferFeatures(len(c.SkillSigning.TrustedKeys) == 0, "Set skill_signing.trusted_keys", "features/skill-registry/", "skill_signing")
	c.deferFeatures(c.SkillMarketplace.PublicBaseURL == "", "Set skill_marketplace.public_base_url", "features/skill-registry/", "skill_marketplace")
	c.deferUnavailableDependencies()
}

// CaptureOTLPExports captures optional destinations once. A signal only starts
// exporting when its YAML or environment names a receiver.
func (c *Config) CaptureOTLPExports(getenv func(string) string) {
	c.Telemetry = c.Telemetry.Capture(c.Features["otlp_logs"], c.Features["otlp_traces"], getenv).
		CaptureMetrics(c.Features["otlp_metrics"], getenv)
	c.deferMissingOTLPEndpoints()
}

func (c *Config) deferMissingOTLPEndpoints() {
	if !c.Telemetry.boot.captured {
		return
	}
	for _, signal := range []struct {
		id, setting string
		selection   *otlpSelection
	}{
		{"otlp_logs", "logs_endpoint", &c.Telemetry.boot.logs},
		{"otlp_traces", "traces_endpoint", &c.Telemetry.boot.traces},
		{"otlp_metrics", "metrics_endpoint", &c.Telemetry.boot.metrics},
	} {
		if signal.selection.source == "default" || c.Features[signal.id] && !signal.selection.enabled {
			c.deferFeatures(true, "Set telemetry.otlp."+signal.setting, "features/observability/#send-telemetry-to-your-collector", signal.id)
			*signal.selection = otlpSelection{}
		}
	}
}
