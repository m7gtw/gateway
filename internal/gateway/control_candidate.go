package gateway

import (
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/controlrepo"
	"reflect"
	"strings"
)

// buildControlCandidate assembles an owned configuration without applying
// runtime controllers, publishing it, or logging before the caller commits.
func (s *Server) buildControlCandidate(snapshot controlrepo.Snapshot) (*config.Config, string, error) {
	// GitOps: with the file as the source of truth, the overrides of
	// every object the YAML declares are set aside; the file wins.
	snapshot = s.withoutFileOwnedOverrides(snapshot)
	overrides, providerOverrides, mcpOverrides, featureOverrides, ratePolicyOverrides, priceBookOverride := snapshot.Models, snapshot.Providers, snapshot.MCP, snapshot.Features, snapshot.RatePolicies, snapshot.PriceBook
	costIgnored := ""
	c, err := cloneConfig(s.base)
	if err != nil {
		return nil, "", err
	}
	keySecurityBase := s.base.EffectiveKeySecurity()
	c.KeySecurityBase = &keySecurityBase
	c.KeySecurityBaseFingerprint = s.base.Security.KeySecurityFingerprint()
	c.KeySecuritySource = "default"
	if s.base.Security.KeyPolicy != nil || s.base.Security.KeyLifecycle != nil {
		c.KeySecuritySource = "yaml"
	}
	if snapshot.KeySecurity != nil {
		p := snapshot.KeySecurity.Policy.Normalized()
		c.Security.KeyPolicy = &p.KeyPolicy
		c.Security.KeyLifecycle = &p.KeyLifecycle
		c.KeySecurityOverride = &p
		c.KeySecurityStoredBase = snapshot.KeySecurity.BaseFingerprint
		c.KeySecuritySource = "console"
	}
	if snapshot.OIDCProviders != nil {
		for i, p := range c.Admin.OIDCProviders {
			if policy, ok := snapshot.OIDCProviders.Overrides[p.ID]; ok {
				c.Admin.OIDCProviders[i] = p.WithPolicy(policy)
			}
		}
	}
	if snapshot.FederatedMFA != nil && snapshot.FederatedMFA.Override != nil {
		c.Admin.FederatedMFA = config.CloneFederatedMFAPolicies(*snapshot.FederatedMFA.Override)
	}
	c.DeclaredFeatures = s.base.DeclaredFeatures
	c.ApplyFeatureOverrides(featureOverrides)
	// Approved catalog rows are data the store owns; the snapshot's
	// slice is private to this candidate.
	c.CatalogArchive = append([]config.CatalogApproval(nil), snapshot.CatalogArchive...)
	for id, item := range providerOverrides {
		p := item.Provider
		p.Network = config.CloneProviderNetwork(p.Network)
		p.Credentials = config.CloneProviderCredentials(p.Credentials)
		if p.HasCredentialPool() {
			p.APIKey, p.APIKeyEnv = "", ""
			for i := range p.Credentials {
				entry := &p.Credentials[i]
				entry.APIKey, entry.APIKeyEnv, entry.Source = "", "", ""
				if cipher := item.CredentialSecrets[entry.ID]; len(cipher) > 0 {
					entry.APIKey, err = decryptProviderPoolSecret(s.base, id, entry.ID, cipher)
					if err != nil {
						return nil, "", fmt.Errorf("provider %q credential unavailable", id)
					}
					entry.Source = "console"
				} else {
					for _, base := range s.base.Providers {
						if base.ID == id && base.UsesStaticSecret() {
							for _, declared := range base.Credentials {
								if declared.ID == entry.ID {
									entry.APIKeyEnv, entry.Source = declared.APIKeyEnv, "yaml"
									break
								}
							}
						}
					}
				}
			}
		}
		if p.HasCredentialPool() {
			// Pool entries above own their exact ID-bound sources; scalar is inactive.
		} else if !p.UsesStaticSecret() {
			// Legacy identity rows may contain a cipher, but it is never active.
			p.APIKey, p.APIKeyEnv = "", ""
		} else if len(item.Secret) > 0 {
			p.APIKey, err = decryptProviderSecret(s.base, id, item.Secret)
			if err != nil {
				return nil, "", fmt.Errorf("provider %q credential unavailable: %w", id, err)
			}
		} else {
			for _, base := range s.base.Providers {
				if base.ID == id {
					p.APIKeyEnv = base.APIKeyEnv
					break
				}
			}
		}
		// The custom Bedrock endpoint comes from the YAML alone:
		// a stored override never carries it, whatever the row says, and
		// keeps it only while it matches the YAML connection.
		p.CustomEndpoint, p.AllowInsecureHTTP = false, false
		for _, base := range s.base.Providers {
			if base.ID == id && base.CustomEndpoint && base.Protocol == p.Protocol && base.BaseURL == p.BaseURL {
				p.CustomEndpoint, p.AllowInsecureHTTP = true, base.AllowInsecureHTTP
			}
		}
		p.Source = "console"
		found := false
		for i := range c.Providers {
			if c.Providers[i].ID == id {
				c.Providers[i] = p
				found = true
				break
			}
		}
		if !found {
			c.Providers = append(c.Providers, p)
		}
	}
	for id, m := range overrides {
		m.Hub = config.CloneModelHub(m.Hub)
		m.Passthrough = config.ClonePassthroughPolicy(m.Passthrough)
		m.SystemPrompt = config.CloneSystemPromptPolicy(m.SystemPrompt)
		m.Codex = config.CloneCodexModel(m.Codex)
		m.Speech = config.CloneSpeechPolicy(m.Speech)
		m.FileDefaults = config.CloneFileDefaults(m.FileDefaults)
		m.Source = "console"
		found := false
		for i := range c.Models {
			if c.Models[i].ID == id {
				c.Models[i] = m
				found = true
				break
			}
		}
		if !found {
			c.Models = append(c.Models, m)
		}
	}
	for id, m := range mcpOverrides {
		m.Source = "console"
		found := false
		for i := range c.MCP {
			if c.MCP[i].ID == id {
				c.MCP[i] = m
				found = true
				break
			}
		}
		if !found {
			c.MCP = append(c.MCP, m)
		}
	}
	for id, policy := range ratePolicyOverrides {
		policy.Source = "console"
		found := false
		for i := range c.RatePolicies {
			if c.RatePolicies[i].ID == id {
				c.RatePolicies[i] = policy
				found = true
				break
			}
		}
		if !found {
			c.RatePolicies = append(c.RatePolicies, policy)
		}
	}
	// A management flag turned off leaves only the YAML
	// in force: its stored override stays untouched and applies again when
	// the flag is turned back on. The checks read c.Features after the
	// feature overrides above, so a run-time flag change takes effect.
	if snapshot.UsageTags != nil && c.Features["usage_tag_management"] {
		c.UsageTags = config.CloneUsageTagPolicy(*snapshot.UsageTags)
		c.UsageTagsSource = "console"
	}
	if snapshot.LogDestinationPolicy != nil && c.Features["log_destination_management"] {
		if err = c.ApplyLogDestinationPolicy(s.base, snapshot.LogDestinationPolicy); err != nil {
			return nil, "", err
		}
	}
	if snapshot.SAML != nil {
		c.Admin.SAML = config.CloneSAML(snapshot.SAML)
	}
	// Publication data only; every listed kind stays gated by its flag at read time.
	if snapshot.ManagedKeyCache != nil {
		p := snapshot.ManagedKeyCache.Policy
		c.Security.ManagedKeyCache = &p
		c.ManagedKeyCacheOverride = &p
		c.ManagedKeyCacheSource = "console"
		c.ManagedKeyCacheStoredBase = snapshot.ManagedKeyCache.BaseFingerprint
	}
	if snapshot.LocalMFA != nil {
		p := snapshot.LocalMFA.Policy.Clone()
		c.LocalMFAOverride = &p
		c.LocalMFASource = "console"
		c.LocalMFAStoredBase = snapshot.LocalMFA.BaseFingerprint
	}
	if snapshot.PublicHub != nil {
		c.PublicHub = snapshot.PublicHub.Clone()
		c.PublicHubSource = "console"
	}
	if snapshot.ModelRegistry != nil && c.Features["model_registry_management"] {
		c.ModelRegistry, err = s.base.ModelRegistry.WithPolicy(snapshot.ModelRegistry)
		if err != nil {
			return nil, "", err
		}
	}
	if snapshot.ModelRankings != nil && c.Features["model_rankings_management"] {
		c.ModelRankings, err = s.base.ModelRankings.WithPolicy(snapshot.ModelRankings)
		if err != nil {
			return nil, "", err
		}
	}
	// The span store policy applies only while its flag is on, like the
	// other managed policies; turning the flag off keeps the stored row.
	if snapshot.SpanStore != nil && c.Features["span_store"] {
		c.Spans, err = s.base.Spans.WithPolicy(snapshot.SpanStore)
		if err != nil {
			return nil, "", err
		}
	}
	// The OTLP ingest policy applies only while its flag is on;
	// turning the flag off keeps the stored row.
	if snapshot.OTLPIngest != nil && c.Features[otlpIngestFlag] {
		c.OTLPIngest, err = s.base.OTLPIngest.WithPolicy(snapshot.OTLPIngest)
		if err != nil {
			return nil, "", err
		}
	}
	// The MCP Apps policy applies only while mcp_apps is on, like the
	// other managed policies; turning the flag off keeps the stored row.
	if snapshot.MCPApps != nil && c.Features["mcp_apps"] {
		c.MCPExecution.Apps, err = s.base.MCPExecution.Apps.WithPolicy(snapshot.MCPApps)
		if err != nil {
			return nil, "", err
		}
	}
	// The management MCP policy applies only while management_mcp is on;
	// turning the flag off keeps the stored row.
	if snapshot.ManagementMCP != nil && c.Features["management_mcp"] {
		c.ManagementMCP, err = s.base.ManagementMCP.WithPolicy(snapshot.ManagementMCP)
		if err != nil {
			return nil, "", err
		}
	}
	// Likewise the artifacts policy, while artifacts serves its tools.
	if snapshot.Artifacts != nil && artifactToolsOn(c) {
		c.Artifacts, err = s.base.Artifacts.WithPolicy(snapshot.Artifacts)
		if err != nil {
			return nil, "", err
		}
	}
	// The response headers policy is an operator setting with no flag: it
	// applies whenever one is stored.
	if snapshot.ResponseHeaders != nil {
		c.Server.ResponseHeaders, err = s.base.Server.ResponseHeaders.WithPolicy(snapshot.ResponseHeaders)
		if err != nil {
			return nil, "", err
		}
	}
	if snapshot.RealtimePolicy != nil && c.Features["realtime_management"] {
		c.Realtime, err = c.Realtime.WithRuntimePolicy(snapshot.RealtimePolicy)
		if err != nil {
			return nil, "", err
		}
	}
	// m7 ai's models apply whatever the flags: the override only
	// narrows which models a disabled m7 ai would use once turned back on.
	if snapshot.AskAI != nil {
		c.AskAI, c.AskAISource = snapshot.AskAI.Clone(), "console"
	}
	if snapshot.LoggingLevel != nil && c.Features["logging_management"] {
		c.Logging, err = c.Logging.WithRuntimeLevel(*snapshot.LoggingLevel)
		if err != nil {
			return nil, "", err
		}
	}
	if snapshot.StreamClocks != nil && c.Features["stream_timeout_management"] {
		applyStreamClockOverride(c, snapshot.StreamClocks)
	}
	if snapshot.Resiliency != nil && c.Features["resilience_management"] {
		c.Resiliency = snapshot.Resiliency.WithManagedOrigin()
		c.ResiliencySource = "console"
	}
	if err := applyLicenseOverride(c, snapshot.LicenseCiphertext, s.base); err != nil {
		return nil, "", err
	}
	if snapshot.CostAdjustments != nil {
		// An override that no longer validates (a provider removed from
		// the YAML, valuation turned off) is set aside, not allowed to fail
		// every refresh and boot: the YAML applies until it is fixed or
		// reverted, and GET says why.
		yaml := c.CostAdjustments
		known, dropped := config.KnownCostAdjustments(*snapshot.CostAdjustments, c.Providers)
		c.CostAdjustments = known
		reason := ""
		if err := c.ValidateCostAdjustments(); err != nil {
			c.CostAdjustments, reason = yaml, err.Error()
		} else {
			c.CostAdjustmentsSource = "console"
			if len(dropped) > 0 {
				reason = "entries for providers no longer configured are left out: " + strings.Join(dropped, ", ")
			}
		}
		costIgnored = reason
	}
	for id, g := range snapshot.AccessGroups {
		g.Source = "console"
		found := false
		for i := range c.AccessGroups {
			if c.AccessGroups[i].ID == id {
				c.AccessGroups[i] = g
				found = true
				break
			}
		}
		if !found {
			c.AccessGroups = append(c.AccessGroups, g)
		}
	}
	for id, g := range snapshot.Guardrails {
		g.Source = "console"
		found := false
		for i := range c.Guardrails {
			if c.Guardrails[i].ID == id {
				c.Guardrails[i], found = g, true
				break
			}
		}
		if !found {
			c.Guardrails = append(c.Guardrails, g)
		}
	}
	for id, p := range snapshot.Policies {
		p.Source = "console"
		found := false
		for i := range c.GuardrailPolicies {
			if c.GuardrailPolicies[i].ID == id {
				c.GuardrailPolicies[i], found = p, true
				break
			}
		}
		if !found {
			c.GuardrailPolicies = append(c.GuardrailPolicies, p)
		}
	}
	for id, a := range snapshot.Agents {
		a.Source = "console"
		found := false
		for i := range c.Agents {
			if c.Agents[i].ID == id {
				c.Agents[i], found = a, true
				break
			}
		}
		if !found {
			c.Agents = append(c.Agents, a)
		}
	}
	for id, ch := range snapshot.AlertChannels {
		ch.Source = "console"
		found := false
		for i := range c.Alerting.Channels {
			if c.Alerting.Channels[i].ID == id {
				// A console row never replaces a YAML channel; the API refuses
				// that, and a stale row is ignored here.
				found = true
				break
			}
		}
		if !found {
			c.Alerting.Channels = append(c.Alerting.Channels, ch)
		}
	}
	if snapshot.Branding != nil && c.Features["branding_management"] {
		c.Branding = *snapshot.Branding
		c.Branding.Source = "console"
	}
	// Local inference: a stored pool list replaces the YAML's. What
	// may be executed stays the YAML's (the clone of the base carries it).
	// The derivation runs again either way, after the feature overrides.
	// A stored list the boot settings no longer admit is set aside, never
	// run and never allowed to stop the refresh.
	stored, ignored := s.storedLocalInference(snapshot.LocalInference)
	s.localIgnored.Store(ignored)
	if stored != nil {
		c.LocalInference.Pools = stored
		c.LocalInference.Source = "console"
	}
	if err := c.ExpandLocalInference(false); err != nil {
		return nil, "", err
	}
	if snapshot.CacheBackend != nil && c.Features["cache_backend_management"] {
		managed, err := s.decodeCacheBackend(snapshot.CacheBackend)
		if err != nil {
			return nil, "", err
		}
		c.CacheBackend = managed
	}
	if priceBookOverride != nil && c.Features["price_book_management"] {
		c.PriceBook = *priceBookOverride
		c.PriceBookSource = "console"
	}
	if err := c.ValidateCandidate(); err != nil {
		return nil, "", fmt.Errorf("persisted control override invalid: %w", err)
	}
	if snapshot.BootSettings != nil {
		if err = validateBootSettingsCandidate(c, snapshot.BootSettings); err != nil {
			return nil, "", err
		}
	}
	owned, err := cloneConfig(c)
	if err != nil {
		return nil, "", err
	}
	return owned, costIgnored, nil
}

// ValidateControlSnapshot supplies native storage with the existing candidate contract.
func (s *Server) ValidateControlSnapshot(snapshot controlrepo.Snapshot) error {
	_, _, err := s.buildControlCandidate(snapshot)
	return err
}

// ValidateControlTransition preserves tolerant historical reads but rejects a
// newly edited cost policy that would otherwise be silently set aside.
func (s *Server) ValidateControlTransition(previous *controlrepo.Snapshot, proposed controlrepo.Snapshot) error {
	_, ignored, err := s.buildControlCandidate(proposed)
	if err != nil {
		return err
	}
	if previous != nil && proposed.CostAdjustments != nil && !reflect.DeepEqual(previous.CostAdjustments, proposed.CostAdjustments) && ignored != "" {
		return errors.New("cost adjustments candidate is invalid")
	}
	return nil
}
