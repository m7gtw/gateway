package gateway

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

var providerID = lazyregexp.New(`^[a-z][a-z0-9_-]{0,63}$`)

func (s *Server) providerEnabled(w http.ResponseWriter, r *http.Request) bool {
	if !s.requireSession(w, r, true) {
		return false
	}
	if !s.current(r).Features["provider_management"] {
		problem(w, 404, "feature_disabled", "Provider management is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	return true
}

func (s *Server) upsertProvider(w http.ResponseWriter, r *http.Request) {
	s.prepareProviderWrite(w, r, false)
}

func (s *Server) draftProviderCatalog(w http.ResponseWriter, r *http.Request) {
	s.prepareProviderWrite(w, r, true)
}

func (s *Server) prepareProviderWrite(w http.ResponseWriter, r *http.Request, listDraft bool) {
	if !s.providerEnabled(w, r) {
		return
	}
	if listDraft {
		const catalogRoute = "GET /api/admin/catalog/models"
		session, ok := r.Context().Value(adminSessionContextKey{}).(adminSession)
		access, _ := r.Context().Value(scopedFeatureKey{}).(*scopedFeatureRights)
		if !ok || !sessionRouteAllowed(session, catalogRoute) || !planAdmitsRoute(access, session, catalogRoute) {
			problem(w, 403, "role_forbidden", "Provider discovery requires catalog read access")
			return
		}
		if !modelListingEnabled(s.current(r)) {
			problem(w, 404, "feature_disabled", "Provider model discovery is disabled")
			return
		}
		if r.URL.Query().Get("source") != "connection" {
			problem(w, 400, "invalid_source", "Draft discovery requires source=connection")
			return
		}
	}
	id := r.PathValue("id")
	if listDraft {
		id = r.URL.Query().Get("provider_id")
	}
	if !providerID.MatchString(id) {
		problem(w, 400, "invalid_provider", "Invalid provider ID")
		return
	}
	input, ok := decodeProviderWriteInput(w, r)
	if !ok {
		return
	}
	if preset, ok := config.LookupProviderPreset(input.Provider.Preset); ok && input.Provider.Protocol == "" {
		input.Provider.Protocol = preset.Protocol
	}
	if input.Provider.ID != id || !config.KnownProviderProtocol(input.Provider.Protocol) || len(input.Secret) > 2048 || !config.ValidProviderCredentialHeaderValue(input.Secret) {
		problem(w, 400, "invalid_provider", "Invalid provider payload")
		return
	}
	ctx, cancel, ok := s.providerPoolWriteContext(w, r, id)
	if !ok {
		return
	}
	defer cancel()
	s.controlMu.Lock()
	current, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	if input.Version != version {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if !current.Features["provider_management"] {
		problem(w, 404, "feature_disabled", "Provider management is disabled")
		return
	}
	if listDraft {
		if !modelListingEnabled(current) {
			problem(w, 404, "feature_disabled", "Provider model discovery is disabled")
			return
		}
		for _, p := range current.Providers {
			if p.ID == id {
				problem(w, 409, "provider_exists", "This provider ID already exists")
				return
			}
		}
		session, _ := r.Context().Value(adminSessionContextKey{}).(adminSession)
		pool := s.providerCredentialAccessView(r, current, session)
		if (input.Provider.Network != nil && !s.providerNetworkCanWrite(r, current, session)) ||
			(input.Provider.Credentials != nil && !pool.PoolWrite) ||
			(input.Provider.Statuses != nil && !pool.CooldownWrite) {
			problem(w, 403, "forbidden", "Provider policy is read only")
			return
		}
		select {
		case s.heavyLimit <- struct{}{}:
			defer func() { <-s.heavyLimit }()
		default:
			// gateway:problem-policy bounded operation capacity is exhausted
			problem(w, 503, "busy", "Provider draft discovery capacity is exhausted")
			return
		}
	}
	if derivedReplica(current, id) {
		problem(w, 409, "provider_derived", "This connection is a replica of a local inference pool; change the pool instead")
		return
	}
	c, err := cloneConfig(current)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	p := config.Provider{ID: id, Protocol: input.Provider.Protocol, BaseURL: input.Provider.BaseURL, APIVersion: input.Provider.APIVersion, APIKey: input.Secret, Source: "console"}
	p.Preset, p.Auth, p.Headers, p.HTTPVersion = input.Provider.Preset, input.Provider.Auth, input.Provider.Headers, input.Provider.HTTP
	p.ForwardClientHeaders = input.Provider.Forward
	p.MetricsPath, p.MetricsCredential = input.Provider.MetricsPath, input.Provider.MetricsAuth
	p.RequestLabels = input.Provider.Labels
	p.PriorityPayGo = input.Provider.Priority
	if input.NetworkProvided {
		p.Network = config.CloneProviderNetwork(input.Provider.Network)
	} else {
		for _, old := range current.Providers {
			if old.ID == id {
				p.Network = config.CloneProviderNetwork(old.Network)
				break
			}
		}
	}
	if input.BatchProvided {
		if input.Provider.Batch != nil {
			copied := *input.Provider.Batch
			p.Batch = &copied
		}
	} else {
		for _, old := range current.Providers {
			if old.ID == id && old.Batch != nil {
				copied := *old.Batch
				p.Batch = &copied
			}
		}
	}
	if err := s.base.ValidateProviderNetworkRefs(id, p.Network); err != nil {
		problem(w, 422, "invalid_provider_network", "Provider network references must be admitted at process boot for this connection")
		return
	}
	if input.Provider.Credentials != nil {
		p.Credentials = config.CloneProviderCredentials(*input.Provider.Credentials)
		p.PrimaryCredentialID = input.Provider.Primary
		p.CredentialCooldownStatuses = input.Provider.Statuses
		p.CredentialSelectionMaxBodyBytes = input.Provider.MaxBody
	} else {
		for _, old := range c.Providers {
			if old.ID == id && old.HasCredentialPool() {
				if !p.UsesStaticSecret() || old.AuthType() != p.AuthType() {
					problem(w, 422, "invalid_provider", "Changing pool authentication requires an explicit credential list")
					return
				}
				p.Credentials = config.CloneProviderCredentials(old.Credentials)
				p.PrimaryCredentialID = old.PrimaryCredentialID
				p.CredentialCooldownStatuses = old.CredentialCooldownStatuses
				p.CredentialSelectionMaxBodyBytes = old.CredentialSelectionMaxBodyBytes
			}
		}
	}
	if p.HasCredentialPool() && input.Secret != "" {
		problem(w, 422, "invalid_provider", "Pool and scalar credentials are mutually exclusive")
		return
	}
	if len(input.CredentialSecrets) > 0 && !p.HasCredentialPool() {
		problem(w, 422, "invalid_provider", "Credential secrets require a pool")
		return
	}
	if s.control != nil && p.HasCredentialPool() {
		// gateway:problem-policy selected repository has no admitted pool writer; refuse this profile before mutation
		problem(w, 503, "provider_credentials_unavailable", "Selected configuration repository does not support managed provider pools")
		return
	}
	for i := range p.Credentials {
		entry := &p.Credentials[i]
		if fresh := input.CredentialSecrets[entry.ID]; fresh != "" {
			entry.APIKey, entry.APIKeyEnv, entry.Source = fresh, "", "console"
			continue
		}
		// Read-only snapshots own both sources. Never retain a different ID's key.
		found := false
		for _, old := range c.Providers {
			if old.ID == id && old.UsesStaticSecret() {
				for _, v := range old.Credentials {
					if v.ID == entry.ID {
						entry.APIKey, entry.APIKeyEnv, entry.Source = v.APIKey, v.APIKeyEnv, v.Source
						found = true
						break
					}
				}
			}
		}
		if !found {
			for _, declared := range s.base.Providers {
				if declared.ID == id && declared.UsesStaticSecret() {
					for _, v := range declared.Credentials {
						if v.ID == entry.ID && v.APIKeyEnv != "" {
							entry.APIKeyEnv, entry.Source = v.APIKeyEnv, "yaml"
							found = true
							break
						}
					}
				}
			}
		}
		if !found {
			problem(w, 422, "invalid_provider", "A new credential ID requires a fresh secret or its exact YAML declaration")
			return
		}
	}
	for credentialID := range input.CredentialSecrets {
		found := false
		for _, entry := range p.Credentials {
			if entry.ID == credentialID {
				found = true
			}
		}
		if !found {
			problem(w, 422, "invalid_provider", "Secret names must match credential IDs")
			return
		}
	}
	if err := config.ApplyPreset(&p); err != nil {
		problem(w, 422, "invalid_provider", err.Error())
		return
	}
	if !p.UsesStaticSecret() {
		if input.Secret != "" {
			problem(w, 422, "invalid_provider", "This authentication type does not use a stored secret")
			return
		}
		p.APIKey, p.APIKeyEnv = "", ""
	}
	// A console provider takes its key from the console, not a YAML variable.
	if p.Source == "console" && p.APIKey == "" {
		p.APIKeyEnv = ""
	}
	// A custom Bedrock endpoint sends the AWS credential to a host other
	// than AWS, so it is an operator decision in the YAML only:
	// the API has no field for it, and an override keeps the YAML choice
	// only while it keeps the YAML base_url and protocol. Anything else
	// falls back to the official-host rule and fails validation.
	for _, declared := range s.base.Providers {
		if declared.ID == id && declared.CustomEndpoint && declared.Protocol == p.Protocol && declared.BaseURL == p.BaseURL {
			p.CustomEndpoint, p.AllowInsecureHTTP = true, declared.AllowInsecureHTTP
		}
	}
	exists := false
	for i := range c.Providers {
		if c.Providers[i].ID == id {
			exists = true
			if !p.HasCredentialPool() && !c.Providers[i].HasCredentialPool() && input.Secret == "" && p.UsesStaticSecret() && c.Providers[i].UsesStaticSecret() {
				p.APIKey, p.APIKeyEnv = c.Providers[i].APIKey, c.Providers[i].APIKeyEnv
			}
			if c.Providers[i].HasCredentialPool() && !p.HasCredentialPool() && p.UsesStaticSecret() && input.Secret == "" {
				for _, declared := range s.base.Providers {
					if declared.ID == id && !declared.HasCredentialPool() && declared.UsesStaticSecret() {
						p.APIKeyEnv = declared.APIKeyEnv
					}
				}
			}
			c.Providers[i] = p
			break
		}
	}
	if !exists {
		c.Providers = append(c.Providers, p)
	}
	if listDraft {
		if err := c.ValidateCandidate(); err != nil {
			problem(w, 422, "invalid_provider", err.Error())
			return
		}
		// The new provider is the last entry. Validate captures its network
		// policy and fills the same defaults that a save would use.
		s.writeConnectionCatalog(w, r, &c.Providers[len(c.Providers)-1], "")
		return
	}
	if err := c.Validate(); err != nil {
		problem(w, 422, "invalid_provider", err.Error())
		return
	}
	// Persist metadata without the inherited YAML env name. It is resolved from
	// the current base on every refresh so operator key rotation remains effective.
	// The custom endpoint flags are re-derived from the YAML on refresh too.
	// The store strips inherited references only after checking admitted sources.
	p.CustomEndpoint, p.AllowInsecureHTTP = false, false
	var encrypted []byte
	if input.Secret != "" {
		encrypted, err = encryptProviderSecret(s.base, id, input.Secret)
		if err != nil {
			s.fail(w, r, 503, "credential_unavailable", "Provider credential cannot be encrypted", err)
			return
		}
	}
	poolSecrets := map[string][]byte{}
	for credentialID, secret := range input.CredentialSecrets {
		if secret == "" {
			continue
		}
		cipher, e := encryptProviderPoolSecret(s.base, id, credentialID, secret)
		if e != nil {
			s.fail(w, r, 503, "credential_unavailable", "Provider credential cannot be encrypted", e)
			return
		}
		poolSecrets[credentialID] = cipher
	}
	version, err = s.store.UpsertProviderCredentials(ctx, p, encrypted, poolSecrets, input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrTeamForbidden) {
		problem(w, 403, "forbidden", "Provider manager authority changed")
		return
	}
	if errors.Is(err, store.ErrEntitlementLicense) {
		problem(w, 403, "license_read_only", "Enterprise provider policy is read only; activate a valid license")
		return
	}
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if err != nil {
		s.failAs(w, r, "provider_update_failed", 503, "storage_unavailable", "Provider update failed", err, slog.String("provider", id))
		return
	}
	if err := s.RefreshControl(ctx); err != nil {
		s.failAs(w, r, "config_refresh_failed", 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if !exists {
		w.WriteHeader(201)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"version": version, "provider": map[string]string{"id": id, "protocol": p.Protocol, "base_url": sanitizedURL(p.BaseURL), "api_version": p.APIVersion, "source": "console"}})
}

func (s *Server) deleteProvider(w http.ResponseWriter, r *http.Request) {
	if !s.providerEnabled(w, r) {
		return
	}
	id := r.PathValue("id")
	if !providerID.MatchString(id) {
		problem(w, 400, "invalid_provider", "Invalid provider ID")
		return
	}
	var input struct {
		Version int64 `json:"version"`
	}
	if !decodeIdentity(w, r, &input) {
		return
	}
	ctx, cancel, ok := s.providerPoolWriteContext(w, r, id)
	if !ok {
		return
	}
	defer cancel()
	s.controlMu.Lock()
	current, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	if input.Version != version {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if derivedReplica(current, id) {
		problem(w, 409, "provider_derived", "This connection is a replica of a local inference pool; change the pool instead")
		return
	}
	if !current.Features["provider_management"] {
		problem(w, 404, "feature_disabled", "Provider management is disabled")
		return
	}
	c, err := cloneConfig(current)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	index := -1
	for i, p := range c.Providers {
		if p.ID == id {
			index = i
			break
		}
	}
	if index < 0 {
		problem(w, 404, "provider_not_found", "Provider not found")
		return
	}
	if c.Providers[index].Source != "console" {
		problem(w, 409, "yaml_owned", "Provider is controlled by YAML")
		return
	}
	baseFound := false
	for _, base := range s.base.Providers {
		if base.ID == id {
			c.Providers[index] = base
			baseFound = true
			break
		}
	}
	if !baseFound {
		c.Providers = append(c.Providers[:index], c.Providers[index+1:]...)
	}
	if err := c.Validate(); err != nil {
		problem(w, 422, "provider_in_use", err.Error())
		return
	}
	ctx = store.WithQuotaProviderDeletion(ctx, current.Quotas, config.QuotaProviderIDs(c.Providers))
	_, err = s.store.DeleteProviderOverride(ctx, id, input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrQuotaProviderInUse) {
		problem(w, 422, "provider_in_use", "Provider is referenced by a quota policy")
		return
	}
	if errors.Is(err, store.ErrTeamForbidden) {
		problem(w, 403, "forbidden", "Provider manager authority changed")
		return
	}
	if errors.Is(err, store.ErrEntitlementLicense) {
		problem(w, 403, "license_read_only", "Enterprise provider policy is read only; activate a valid license")
		return
	}
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if errors.Is(err, store.ErrProviderNotFound) {
		problem(w, 404, "provider_not_found", "Provider override not found")
		return
	}
	if err != nil {
		s.failAs(w, r, "provider_delete_failed", 503, "storage_unavailable", "Provider deletion failed", err, slog.String("provider", id))
		return
	}
	if err := s.RefreshControl(ctx); err != nil {
		s.failAs(w, r, "config_refresh_failed", 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	w.WriteHeader(204)
}

// listProviderPresets serves the known provider endpoints so the console can
// offer them instead of asking for base URLs and header names.
func (s *Server) listProviderPresets(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) || !s.featureRoute(w, r, "provider_presets", "Provider presets") {
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": config.ProviderPresets()})
}

// derivedReplica reports whether id is a connection the configuration
// derives from a local inference pool: it has no stored form.
func derivedReplica(c *config.Config, id string) bool {
	for _, p := range c.Providers {
		if p.ID == id {
			return p.Source == config.LocalInferenceSource
		}
	}
	return false
}
