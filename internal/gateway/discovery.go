package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Connection discovery lists the models a configured provider connection
// serves, through that connection's own auth (API key, Entra ID, ADC or
// SigV4). It feeds the console catalog and expands "provider/*" aliases in
// /v1/models, also for Bedrock
// and keyless local servers.

var (
	errDiscoveryUnsupported = errors.New("model discovery is unsupported for this connection")
	bedrockRuntimeHost      = lazyregexp.New(`^bedrock-runtime(-fips)?\.([a-z]{2}(-gov)?-[a-z]+-[0-9])\.amazonaws\.com$`)
	vertexHost              = lazyregexp.New(`^(([a-z0-9-]+-)?aiplatform\.googleapis\.com|aiplatform\.(us|eu)\.rep\.googleapis\.com)$`)
	azureOpenAIHost         = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,62}\.(openai\.azure\.com|cognitiveservices\.azure\.com|services\.ai\.azure\.com)$`)
)

// providerListsModels says whether the live model listing ("Configured
// connection · live models") can answer for a connection: one with a
// credential of its own (a client_subscription connection holds none) and
// a listing the gateway reads.
func providerListsModels(p *config.Provider) bool {
	if p.AuthType() == config.AuthClientSubscription {
		return false
	}
	_, _, err := discoveryTarget(p)
	return err == nil
}

// discoveryTarget maps a connection to the listing parser and endpoint. Bedrock
// lists through its control plane, the same AWS identity on bedrock.<region>.
func discoveryTarget(p *config.Provider) (kind, endpoint string, err error) {
	u, err := url.Parse(p.BaseURL)
	if err != nil || u.Host == "" {
		return "", "", errDiscoveryUnsupported
	}
	base := strings.TrimRight(p.BaseURL, "/")
	if m := bedrockRuntimeHost.FindStringSubmatch(u.Hostname()); m != nil {
		return "bedrock", "https://bedrock" + m[1] + "." + m[2] + ".amazonaws.com/foundation-models", nil
	}
	if azureOpenAIHost.MatchString(u.Hostname()) && strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/openai/v1") {
		// On Azure the request's model is a deployment name. /openai/v1/models
		// lists base models open to deploy, which would not answer; the
		// deployments listing (data plane, only on 2022-12-01) is what routes.
		return "azure", "https://" + u.Host + "/openai/deployments?api-version=2022-12-01", nil
	}
	if vertexHost.MatchString(u.Hostname()) {
		// Neither Vertex's OpenAI-compatible endpoint nor its publisher path
		// (Gemini native) lists the models a project can call.
		return "", "", errDiscoveryUnsupported
	}
	switch p.Protocol {
	case "", "openai":
		return "openai", base + "/models", nil
	case "anthropic":
		if !strings.HasSuffix(base, "/v1") {
			base += "/v1"
		}
		return "anthropic", base + "/models", nil
	case "gemini":
		if !strings.HasSuffix(base, "/v1beta") && !strings.HasSuffix(base, "/v1") {
			base += "/v1beta"
		}
		return "gemini", base + "/models", nil
	case "systemone":
		// System One services (TypeSafe, vLLM Semantic Router) list
		// {models: [{name, description, release_date}]}.
		return "systemone", base + "/models", nil
	}
	return "", "", errDiscoveryUnsupported
}

// discoverConnection returns the cached listing of one connection. The cache
// key changes with anything that could change what the connection sees.
func (s *Server) discoverConnection(ctx context.Context, p *config.Provider) (catalogSnapshot, bool, error) {
	return s.discoverConnectionListing(ctx, p, "connection:"+p.ID)
}

func (s *Server) discoverConnectionListing(ctx context.Context, p *config.Provider, cacheKey string) (catalogSnapshot, bool, error) {
	if p.AuthType() == config.AuthClientSubscription {
		return catalogSnapshot{}, false, errDiscoveryUnsupported
	}
	captured, poolIdentity, captureErr := primaryCredentialCapture(p)
	if captureErr != nil {
		return catalogSnapshot{}, false, captureErr
	}
	p = captured

	kind, endpoint, err := discoveryTarget(p)
	if err != nil {
		return catalogSnapshot{}, false, err
	}
	key := p.APIKey
	if key == "" && p.APIKeyEnv != "" {
		key = config.Secret(p.APIKeyEnv)
	}
	authJSON, _ := json.Marshal(p.Auth)
	// Fixed headers can select an upstream account or project. Include them
	// only in the private cache fingerprint, just like the credential.
	headersJSON, _ := json.Marshal(p.Headers)
	fingerprint := sha256.Sum256([]byte(strings.Join([]string{p.ID, p.BaseURL, p.Protocol, p.APIVersion, string(authJSON), string(headersJSON), key, string(poolIdentity)}, "\x00")))
	version := p.APIVersion
	if version == "" {
		version = "2023-06-01"
	}
	// The listing is cached and shared by every caller: it must not carry
	// one client's forwarded headers, even when a /v1/models request
	// triggered the refresh.
	auth := catalogAuth{Provider: p, APIVersion: version, Sign: func(req *http.Request) error {
		return s.authorizeUpstream(withoutClientHeaders(req.Context()), req, p, nil)
	}}
	snapshot, stale, err := s.cachedCatalog(ctx, kind, cacheKey, hex.EncodeToString(fingerprint[:]), endpoint, auth)
	if err != nil {
		return snapshot, stale, err
	}
	// snapshot is a copy; its Models slice is shared with the cache and
	// must stay read-only.
	snapshot.Source, snapshot.SourceURL = "connection", sanitizedURL(endpoint)
	return snapshot, stale, nil
}

func (s *Server) connectionModelCatalog(w http.ResponseWriter, r *http.Request, c *config.Config) {
	if !c.Features["provider_model_discovery"] {
		problem(w, 404, "feature_disabled", "Provider model discovery is disabled")
		return
	}
	var provider *config.Provider
	for i := range c.Providers {
		if c.Providers[i].ID == r.URL.Query().Get("provider_id") {
			provider = &c.Providers[i]
		}
	}
	if provider == nil {
		problem(w, 404, "provider_not_found", "Provider connection not found")
		return
	}
	s.writeConnectionCatalog(w, r, provider, "connection:"+provider.ID)
}

func (s *Server) writeConnectionCatalog(w http.ResponseWriter, r *http.Request, provider *config.Provider, cacheKey string) {
	w.Header().Set("Cache-Control", "private, no-store")
	snapshot, stale, err := s.discoverConnectionListing(r.Context(), provider, cacheKey)
	if providerNotSent(err) {
		// gateway:problem-policy pool primary unavailable is not-sent admission, not provider health failure
		writeUpstreamProblem(w, r.Context(), err)
		return
	}
	switch {
	case errors.Is(err, errDiscoveryUnsupported):
		problem(w, 422, "discovery_unsupported", "This connection does not publish a model listing")
		return
	case errors.Is(err, errProviderAuth), errors.Is(err, catalogStatusError(401)), errors.Is(err, catalogStatusError(403)):
		s.failAs(w, r, "provider_discovery_failed", 502, "provider_auth_failed", "The connection could not authenticate to its provider", errors.New(upstreamCause(err)), slog.String("provider", provider.ID))
		return
	case err != nil:
		s.failAs(w, r, "provider_discovery_failed", 503, "catalog_unavailable", "Provider catalog is unavailable", errors.New(upstreamCause(err)), slog.String("provider", provider.ID))
		return
	}
	if stale {
		w.Header().Set("Warning", `110 - "stale catalog snapshot"`)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(snapshot)
}

// wildcardListing expands "prefix/*" aliases into the concrete models a key
// may call. A failing listing keeps the plain wildcard and is retried after a
// minute, so a down provider never slows every /v1/models call.
func (s *Server) wildcardListing(ctx context.Context, c *config.Config, k *config.Key, model config.Model) []catalogModel {
	if !c.Features["provider_model_discovery"] || len(model.Targets) == 0 {
		return nil
	}
	prefix := strings.TrimSuffix(model.ID, "*")
	if !keyMayUsePrefix(k, prefix) {
		return nil
	}
	var provider *config.Provider
	for i := range c.Providers {
		if c.Providers[i].ID == model.Targets[0].Provider {
			provider = &c.Providers[i]
		}
	}
	if provider == nil {
		return nil
	}
	if failed, ok := s.discoveryFailures.Load(provider.ID); ok && time.Since(failed.(time.Time)) < time.Minute {
		return nil
	}
	snapshot, _, err := s.discoverConnection(ctx, provider)
	if err != nil {
		s.discoveryFailures.Store(provider.ID, time.Now())
		return nil
	}
	s.discoveryFailures.Delete(provider.ID)
	models := []catalogModel{}
	for _, m := range snapshot.Models {
		id := prefix + m.ID
		// An inactive entry (an Azure deployment still creating, a retired
		// Groq model) would not answer, so it is not advertised. routedBy
		// also rejects an ID that is not a valid wildcard suffix.
		// Connections under model review advertise only approved entries.
		if (m.Active == nil || *m.Active) && allowed(k, id) && routedBy(c, id) == model.ID && (!catalogReviewOn(c) || resolvesModel(c, id)) {
			m.ID = id
			models = append(models, m)
		}
	}
	sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
	return models
}

// routedBy names the alias that serves id: itself when exact, else the
// longest wildcard. A model shadowed by an exact or longer alias is listed
// by that alias, not by the wildcard that discovered it.
func routedBy(c *config.Config, id string) string {
	best := ""
	for _, m := range c.Models {
		if m.ID == id {
			return id
		}
		if config.IsWildcardAlias(m.ID) && len(m.ID) > len(best) {
			if rest, ok := strings.CutPrefix(id, strings.TrimSuffix(m.ID, "*")); ok && config.ValidWildcardSuffix(rest) {
				best = m.ID
			}
		}
	}
	return best
}

func keyMayUsePrefix(k *config.Key, prefix string) bool {
	for _, entry := range k.AllowedModels {
		if entry == "*" || strings.HasPrefix(entry, prefix) {
			return true
		}
		if config.IsWildcardAlias(entry) && strings.HasPrefix(prefix, strings.TrimSuffix(entry, "*")) {
			return true
		}
	}
	return false
}

func parseAzureDeployments(data []byte) ([]catalogModel, error) {
	var envelope struct {
		Data []struct {
			ID     string `json:"id"`
			Model  string `json:"model"`
			Status string `json:"status"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil || envelope.Data == nil {
		return nil, errors.New("azure deployments listing is malformed")
	}
	if len(envelope.Data) > 5000 {
		return nil, errors.New("azure deployments listing has invalid size")
	}
	models := []catalogModel{}
	for _, row := range envelope.Data {
		if row.ID == "" {
			continue
		}
		active := row.Status == "succeeded"
		metadata, _ := json.Marshal(map[string]string{"model": row.Model, "status": row.Status})
		models = append(models, catalogModel{ID: row.ID, Name: row.ID, Source: "azure", Provider: row.Model, Active: &active, Metadata: metadata})
	}
	if len(models) == 0 {
		return nil, errors.New("azure resource has no deployments")
	}
	return models, nil
}

func parseBedrockCatalog(data []byte) ([]catalogModel, error) {
	var envelope struct {
		Models []struct {
			ID        string   `json:"modelId"`
			Name      string   `json:"modelName"`
			Provider  string   `json:"providerName"`
			Input     []string `json:"inputModalities"`
			Output    []string `json:"outputModalities"`
			Inference []string `json:"inferenceTypesSupported"`
			Streaming *bool    `json:"responseStreamingSupported"`
			Lifecycle struct {
				Status string `json:"status"`
			} `json:"modelLifecycle"`
		} `json:"modelSummaries"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, err
	}
	if len(envelope.Models) == 0 || len(envelope.Models) > 5000 {
		return nil, errors.New("bedrock catalog has invalid size")
	}
	lower := func(values []string) []string {
		out := make([]string, len(values))
		for i, v := range values {
			out[i] = strings.ToLower(v)
		}
		return out
	}
	models := make([]catalogModel, 0, len(envelope.Models))
	for _, row := range envelope.Models {
		if row.ID == "" {
			continue
		}
		name := row.Name
		if name == "" {
			name = row.ID
		}
		active := row.Lifecycle.Status != "LEGACY"
		// INFERENCE_PROFILE-only models answer through a "us."/"eu." profile
		// ID, not the bare model ID; the tag tells the operator which to use.
		model := catalogModel{ID: row.ID, Name: name, Source: "bedrock", Provider: row.Provider, InputModalities: lower(row.Input), OutputModalities: lower(row.Output), Tags: lower(row.Inference), Active: &active}
		if row.Streaming != nil {
			model.Metadata, _ = json.Marshal(map[string]bool{"streaming": *row.Streaming})
		}
		models = append(models, model)
	}
	return models, nil
}

// parseSystemOneModels reads a System One listing. It names no vendor: the
// same shape comes from TypeSafe and from vLLM Semantic Router.
func parseSystemOneModels(data []byte) ([]catalogModel, error) {
	var envelope struct {
		Models []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			ReleaseDate string `json:"release_date"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil || len(envelope.Models) == 0 || len(envelope.Models) > 5000 {
		return nil, errors.New("system one model listing is malformed")
	}
	models := make([]catalogModel, 0, len(envelope.Models))
	for _, row := range envelope.Models {
		if row.Name == "" {
			continue
		}
		metadata, _ := json.Marshal(map[string]string{"description": row.Description, "release_date": row.ReleaseDate})
		models = append(models, catalogModel{ID: row.Name, Name: row.Name, Source: "systemone", Metadata: metadata})
	}
	if len(models) == 0 {
		return nil, errors.New("system one model listing is empty")
	}
	return models, nil
}

// resolvesModel says a listed name would be served (catalog_review:
// every wildcard target must be approved).
func resolvesModel(c *config.Config, id string) bool {
	_, ok := c.ResolveModel(id)
	return ok
}
