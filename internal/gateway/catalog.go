package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Catalog data is advisory and never changes routing without an explicit config edit.
type catalogModel struct {
	ID               string          `json:"id"`
	Name             string          `json:"name"`
	Source           string          `json:"source"`
	Provider         string          `json:"provider,omitempty"`
	Mode             string          `json:"mode,omitempty"`
	ContextLength    *int            `json:"context_length,omitempty"`
	InputModalities  []string        `json:"input_modalities,omitempty"`
	OutputModalities []string        `json:"output_modalities,omitempty"`
	Tags             []string        `json:"tags,omitempty"`
	Parameters       []string        `json:"parameters,omitempty"`
	Pricing          json.RawMessage `json:"pricing,omitempty"`
	Metadata         json.RawMessage `json:"metadata,omitempty"`
	Active           *bool           `json:"active,omitempty"`
	Deprecated       json.RawMessage `json:"deprecated,omitempty"`
	ShutdownDate     string          `json:"shutdown_date,omitempty"`
	ReplacedBy       string          `json:"replaced_by,omitempty"`
	ExpirationDate   string          `json:"expiration_date,omitempty"`
	priceModes       json.RawMessage
	priceFamily      string
}

type catalogSnapshot struct {
	Source           string         `json:"source"`
	SourceURL        string         `json:"source_url"`
	FetchedAt        time.Time      `json:"fetched_at"`
	Stale            bool           `json:"stale"`
	Models           []catalogModel `json:"models"`
	CredentialDigest string         `json:"-"`
	estimateIndex    *catalogEstimateIndex
}

var catalogURLs = map[string]string{
	"deepinfra":  "https://api.deepinfra.com/models/list",
	"openrouter": "https://openrouter.ai/api/v1/models",
	"cost_map":   "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json",
	"modelsdev":  "https://models.dev/api.json",
	"groq":       "https://api.groq.com/openai/v1/models",
	"xai":        "https://api.x.ai/v1/models",
	"openai":     "https://api.openai.com/v1/models",
	"anthropic":  "https://api.anthropic.com/v1/models",
	"gemini":     "https://generativelanguage.googleapis.com/v1beta/models",
}

type catalogSourceAuth struct {
	Base, Protocol, DefaultVersion string
}

var authenticatedCatalogSources = map[string]catalogSourceAuth{
	"groq":      {Base: "https://api.groq.com/openai/v1", Protocol: "openai"},
	"xai":       {Base: "https://api.x.ai/v1", Protocol: "openai"},
	"openai":    {Base: "https://api.openai.com/v1", Protocol: "openai"},
	"anthropic": {Base: "https://api.anthropic.com/v1", Protocol: "anthropic", DefaultVersion: "2023-06-01"},
	"gemini":    {Base: "https://generativelanguage.googleapis.com/v1beta", Protocol: "gemini"},
}

type catalogAuth struct {
	Key, APIVersion string
	Provider        *config.Provider
	// Sign authorizes a connection-discovery request with the provider's own
	// auth (API key, Entra, ADC or SigV4) instead of Key.
	Sign func(*http.Request) error
}

type catalogProviderConnection struct {
	ID       string
	Auth     catalogAuth
	Identity string
	Err      error
}

func catalogConnections(c *config.Config, source string) []catalogProviderConnection {
	spec := authenticatedCatalogSources[source]
	connections := []catalogProviderConnection{}
	for _, provider := range c.Providers {
		if provider.Protocol != spec.Protocol || !sameCatalogBase(provider.BaseURL, spec.Base) {
			continue
		}
		captured, identity, captureErr := primaryCredentialCapture(&provider)
		if captureErr != nil {
			connections = append(connections, catalogProviderConnection{ID: provider.ID, Err: captureErr})
			continue
		}
		provider = *captured
		version := provider.APIVersion
		if version == "" {
			version = spec.DefaultVersion
		}
		if provider.APIKey != "" {
			connections = append(connections, catalogProviderConnection{ID: provider.ID, Auth: catalogAuth{Key: provider.APIKey, APIVersion: version, Provider: captured}, Identity: string(identity)})
			continue
		}
		if provider.APIKeyEnv != "" {
			if key := config.Secret(provider.APIKeyEnv); key != "" {
				connections = append(connections, catalogProviderConnection{ID: provider.ID, Auth: catalogAuth{Key: key, APIVersion: version, Provider: captured}, Identity: string(identity)})
			}
		}
	}
	return connections
}

func sameCatalogBase(value, expected string) bool {
	base, ok := catalogBase(value)
	return ok && base == expected
}

// catalogBase is the normalized form sameCatalogBase compares, so a caller
// matching one URL against many catalog bases parses it once.
func catalogBase(value string) (string, bool) {
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	return strings.TrimRight(u.String(), "/"), true
}

func (s *Server) externalModelCatalog(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	c := s.current(r)
	if !c.Features["external_model_catalog"] {
		problem(w, 404, "feature_disabled", "External model catalog is disabled")
		return
	}
	source := r.URL.Query().Get("source")
	if source == "connection" {
		s.connectionModelCatalog(w, r, c)
		return
	}
	endpoint, ok := catalogURLs[source]
	if !ok {
		problem(w, 400, "invalid_source", "Unknown catalog source")
		return
	}
	auth := catalogAuth{}
	digest := ""
	cacheKey := source
	if _, authenticated := authenticatedCatalogSources[source]; authenticated {
		if !c.Features["authenticated_provider_catalog"] {
			problem(w, 404, "feature_disabled", "Authenticated provider catalog is disabled")
			return
		}
		connections := catalogConnections(c, source)
		providerID := r.URL.Query().Get("provider_id")
		if providerID == "" && len(connections) > 1 {
			problem(w, 409, "provider_selection_required", "Select a provider connection for this catalog source")
			return
		}
		poolIdentity := ""
		for _, connection := range connections {
			if providerID == "" || connection.ID == providerID {
				if connection.Err != nil {
					// gateway:problem-policy captured pool primary is unavailable before any catalog send
					writeUpstreamProblem(w, r.Context(), connection.Err)
					return
				}
				providerID, auth = connection.ID, connection.Auth
				poolIdentity = connection.Identity
				break
			}
		}
		if auth.Key == "" {
			problem(w, 409, "provider_not_connected", "Connect the matching provider before discovering account models")
			return
		}
		cacheKey += ":" + providerID
		fingerprint := sha256.Sum256([]byte(auth.Key + "\x00" + auth.APIVersion + "\x00" + poolIdentity))
		digest = hex.EncodeToString(fingerprint[:])
		w.Header().Set("Cache-Control", "private, no-store")
	}
	entry, stale, err := s.cachedCatalog(r.Context(), source, cacheKey, digest, endpoint, auth)
	if providerNotSent(err) {
		// gateway:problem-policy selected provider transport is disabled or unavailable before catalog send
		writeUpstreamProblem(w, r.Context(), err)
		return
	}
	if err != nil {
		s.fail(w, r, 503, "catalog_unavailable", "Provider catalog is unavailable", err)
		return
	}
	if stale {
		w.Header().Set("Warning", `110 - "stale catalog snapshot"`)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(entry)
}

// catalogCacheLimit bounds the snapshots kept: the public sources plus one per
// discovered connection. It used to be 16, so with more than 16 connections
// behind wildcard aliases every /v1/models call evicted and refetched the
// listings it needed.
const catalogCacheLimit = 256

// cachedCatalog bounds fetch duration, cache size and refreshes independently by source.
// Stale snapshots remain explicit; credential rotation can never reuse an old account snapshot.
func (s *Server) cachedCatalog(ctx context.Context, source, cacheKey, digest, endpoint string, auth catalogAuth) (catalogSnapshot, bool, error) {
	// Bound the complete operation, including waiting for another connection's
	// source refresh, rather than starting the timeout only after admission.
	// timeout-policy:outbound the catalog fetch, waiting for another refresh of the same source included
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	client := s.catalogClient
	if auth.Provider != nil && auth.Provider.Network != nil {
		selected, release, err := s.providerNetworkClient(ctx, auth.Provider)
		if err != nil {
			return catalogSnapshot{}, false, err
		}
		defer release()
		copy := *selected
		copy.Timeout = 5 * time.Second // timeout-policy:outbound one model listing from the provider
		client = &copy
		// Captured network generations are part of private account-catalog identity.
		if auth.Provider.Network != nil {
			stamp, err := auth.Provider.Network.NetworkCaptureIdentity()
			if err != nil {
				return catalogSnapshot{}, false, &providerNetworkUnavailable{}
			}
			digest += hex.EncodeToString(stamp[:])
		}
	}
	// Unsaved connections use the same fetch path without sharing a cache
	// entry or leaving a lock keyed by an arbitrary draft ID.
	if cacheKey == "" {
		fresh, err := fetchCatalog(ctx, client, source, endpoint, auth)
		return fresh, false, err
	}
	// Serialize per cache entry, not per listing format: every OpenAI-style
	// connection shares the source "openai", and one slow provider must not
	// hold back the listings of the others.
	lock, _ := s.catalogFetchMu.LoadOrStore(cacheKey, make(chan struct{}, 1))
	refresh := lock.(chan struct{})
	select {
	case refresh <- struct{}{}:
		defer func() { <-refresh }()
	case <-ctx.Done():
		return catalogSnapshot{}, false, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return catalogSnapshot{}, false, err
	}
	s.catalogMu.Lock()
	entry, cached := s.catalogCache[cacheKey]
	cached = cached && entry.CredentialDigest == digest
	s.catalogMu.Unlock()
	if cached && time.Since(entry.FetchedAt) < 15*time.Minute {
		return entry, false, nil
	}
	fresh, err := fetchCatalog(ctx, client, source, endpoint, auth)
	if err != nil {
		if cached {
			if ctx.Err() == nil && !quietModelListing(ctx) {
				s.log.WarnContext(ctx, "catalog_refresh_stale", "source", source, "error", upstreamCause(err))
			}
			entry.Stale = true // Mark the returned copy, never the stored successful snapshot.
			return entry, true, nil
		}
		return catalogSnapshot{}, false, err
	}
	fresh.CredentialDigest = digest
	if cacheKey == source {
		fresh.estimateIndex = buildCatalogEstimateIndex(fresh)
	}
	s.catalogMu.Lock()
	if _, exists := s.catalogCache[cacheKey]; !exists && len(s.catalogCache) >= catalogCacheLimit {
		var oldestKey string
		var oldestAt time.Time
		for key, item := range s.catalogCache {
			if oldestKey == "" || item.FetchedAt.Before(oldestAt) {
				oldestKey, oldestAt = key, item.FetchedAt
			}
		}
		delete(s.catalogCache, oldestKey)
	}
	s.catalogCache[cacheKey] = fresh
	s.catalogMu.Unlock()
	return fresh, false, nil
}

func fetchCatalog(ctx context.Context, client *http.Client, source, endpoint string, auth catalogAuth) (catalogSnapshot, error) {
	const maxBytes, maxPages, maxModels = 16 << 20, 20, 5000
	currentURL := endpoint
	if source == "anthropic" {
		currentURL += "?limit=1000"
	} else if source == "gemini" {
		currentURL += "?pageSize=1000"
	} else if source == "openrouter" {
		currentURL += "?output_modalities=all&limit=1000&offset=0"
	}
	seen := map[string]bool{}
	seenIDs := map[string]bool{}
	models := []catalogModel{}
	remaining := maxBytes
	for page := 0; page < maxPages; page++ {
		data, err := fetchCatalogPage(ctx, client, source, currentURL, auth, remaining)
		if err != nil {
			return catalogSnapshot{}, err
		}
		remaining -= len(data)
		part, cursor, err := parseCatalogPage(source, data)
		if err != nil {
			if auth.Provider != nil && emptyConnectionCatalog(source, data) {
				return catalogSnapshot{Source: source, SourceURL: endpoint, FetchedAt: time.Now().UTC(), Models: models}, nil
			}
			return catalogSnapshot{}, err
		}
		if len(models)+len(part) > maxModels && source != "cost_map" && source != "modelsdev" {
			return catalogSnapshot{}, errors.New("catalog exceeds 5000 models")
		}
		for _, model := range part {
			if seenIDs[model.ID] {
				return catalogSnapshot{}, errors.New("catalog repeats model ID across pages")
			}
			seenIDs[model.ID] = true
		}
		models = append(models, part...)
		if source == "openrouter" && len(part) == 1000 {
			cursor = strconv.Itoa(len(models))
		}
		if cursor == "" {
			if len(models) == 0 {
				return catalogSnapshot{}, errors.New("catalog has no usable models")
			}
			return catalogSnapshot{Source: source, SourceURL: endpoint, FetchedAt: time.Now().UTC(), Models: models}, nil
		}
		if seen[cursor] || remaining <= 0 {
			return catalogSnapshot{}, errors.New("catalog pagination did not complete")
		}
		seen[cursor] = true
		next := url.Values{}
		switch source {
		case "anthropic":
			next.Set("limit", "1000")
			next.Set("after_id", cursor)
		case "openrouter":
			next.Set("output_modalities", "all")
			next.Set("limit", "1000")
			next.Set("offset", cursor)
		case "gemini":
			next.Set("pageSize", "1000")
			next.Set("pageToken", cursor)
		default:
			return catalogSnapshot{}, errors.New("unexpected catalog pagination")
		}
		currentURL = endpoint + "?" + next.Encode()
	}
	return catalogSnapshot{}, errors.New("catalog exceeds page limit")
}

// A provider can remove its last model. Accept an explicit empty array on a
// terminal connection page while preserving failures for missing arrays,
// invalid rows, or broken pagination.
func emptyConnectionCatalog(source string, data []byte) bool {
	var page struct {
		Data           []json.RawMessage `json:"data"`
		Models         []json.RawMessage `json:"models"`
		ModelSummaries []json.RawMessage `json:"modelSummaries"`
		HasMore        bool              `json:"has_more"`
		NextPageToken  string            `json:"nextPageToken"`
	}
	if json.Unmarshal(data, &page) != nil || page.HasMore || page.NextPageToken != "" {
		return false
	}
	var entries []json.RawMessage
	switch source {
	case "openai", "anthropic", "azure":
		entries = page.Data
	case "gemini", "systemone":
		entries = page.Models
	case "bedrock":
		entries = page.ModelSummaries
	}
	return entries != nil && len(entries) == 0
}

func fetchCatalogPage(ctx context.Context, client *http.Client, source, endpoint string, auth catalogAuth, remaining int) ([]byte, error) {
	if remaining <= 0 {
		return nil, errors.New("catalog response too large")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	// Correlate each page independently before a connection signer authorizes
	// the final request. Background calls without a request span add no invented
	// trace or request ID, and redirects remain prohibited below.
	parent := telemetry.FromContext(ctx)
	if _, _, _, ok := telemetry.ParseTraceparent(parent.Traceparent()); ok {
		child := parent.Child()
		req = req.WithContext(telemetry.ContextWithSpan(ctx, child))
		req.Header.Set("traceparent", child.Traceparent())
		if child.RequestID != "" {
			req.Header.Set("X-Request-Id", child.RequestID)
		}
	}
	if auth.Sign != nil {
		if err := auth.Sign(req); err != nil {
			return nil, err
		}
	} else if auth.Key != "" {
		if source == "gemini" {
			req.Header.Set("x-goog-api-key", auth.Key)
		} else if source == "anthropic" {
			// The documented API-key header, as the official SDK sends it.
			req.Header.Set("x-api-key", auth.Key)
		} else {
			req.Header.Set("Authorization", "Bearer "+auth.Key)
		}
	}
	if source == "anthropic" && req.Header.Get("anthropic-version") == "" {
		req.Header.Set("anthropic-version", auth.APIVersion)
	}
	noRedirectClient := *client
	noRedirectClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := noRedirectClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, catalogStatusError(response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, int64(remaining)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > remaining {
		return nil, errors.New("catalog response too large")
	}
	return data, nil
}

// catalogStatusError keeps the upstream status so a rejected credential is
// reported as such instead of as an unavailable catalog.
type catalogStatusError int

func (e catalogStatusError) Error() string { return fmt.Sprintf("catalog status %d", int(e)) }

func parseCatalogPage(source string, data []byte) ([]catalogModel, string, error) {
	switch source {
	case "anthropic":
		return parseAnthropicCatalog(data)
	case "gemini":
		return parseGeminiCatalog(data)
	default:
		if source == "openrouter" {
			var page struct {
				Data []json.RawMessage `json:"data"`
			}
			if json.Unmarshal(data, &page) == nil && page.Data != nil && len(page.Data) == 0 {
				return []catalogModel{}, "", nil
			}
		}
		models, err := parseCatalog(source, data)
		return models, "", err
	}
}

func parseCatalog(source string, data []byte) ([]catalogModel, error) {
	if source == "cost_map" {
		return parseCostMapCatalog(data)
	}
	if source == "modelsdev" {
		return parseModelsDevCatalog(data)
	}
	if source == "groq" || source == "xai" || source == "openai" {
		return parseAccountCatalog(source, data)
	}
	if source == "bedrock" {
		return parseBedrockCatalog(data)
	}
	if source == "azure" {
		return parseAzureDeployments(data)
	}
	if source == "systemone" {
		return parseSystemOneModels(data)
	}
	var raw []struct {
		ID            string `json:"id"`
		ModelName     string `json:"model_name"`
		Name          string `json:"name"`
		ContextLength *int   `json:"context_length"`
		Architecture  struct {
			Input  []string `json:"input_modalities"`
			Output []string `json:"output_modalities"`
		} `json:"architecture"`
		Tags                []string        `json:"tags"`
		SupportedParameters []string        `json:"supported_parameters"`
		Pricing             json.RawMessage `json:"pricing"`
		Deprecated          json.RawMessage `json:"deprecated"`
		ReplacedBy          string          `json:"replaced_by"`
		ExpirationDate      string          `json:"expiration_date"`
		Type                string          `json:"type"`
		MaxTokens           *int            `json:"max_tokens"`
		DefaultParameters   json.RawMessage `json:"default_parameters"`
		TopProvider         json.RawMessage `json:"top_provider"`
		PerRequestLimits    json.RawMessage `json:"per_request_limits"`
	}
	if source == "openrouter" {
		var envelope struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(data, &envelope); err != nil {
			return nil, err
		}
		data = envelope.Data
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	if len(raw) > 5000 {
		return nil, errors.New("catalog exceeds 5000 models")
	}
	models := make([]catalogModel, 0, len(raw))
	for _, row := range raw {
		id := row.ID
		if source == "deepinfra" {
			id = row.ModelName
		}
		if id == "" {
			continue
		}
		name := row.Name
		if name == "" {
			name = id
		}
		published := map[string]any{}
		if row.Type != "" {
			published["type"] = row.Type
		}
		if row.MaxTokens != nil {
			published["max_tokens"] = row.MaxTokens
		}
		for field, value := range map[string]json.RawMessage{"default_parameters": row.DefaultParameters, "top_provider": row.TopProvider, "per_request_limits": row.PerRequestLimits} {
			if len(value) > 0 && string(value) != "null" {
				published[field] = value
			}
		}
		var metadata json.RawMessage
		if len(published) > 0 {
			metadata, _ = json.Marshal(published)
		}
		mode := ""
		if source == "deepinfra" {
			mode = row.Type
		}
		models = append(models, catalogModel{ID: id, Name: name, Source: source, Mode: mode, Metadata: metadata, ContextLength: row.ContextLength, InputModalities: row.Architecture.Input, OutputModalities: row.Architecture.Output, Tags: row.Tags, Parameters: row.SupportedParameters, Pricing: row.Pricing, Deprecated: row.Deprecated, ReplacedBy: row.ReplacedBy, ExpirationDate: row.ExpirationDate})
	}
	if len(models) == 0 {
		return nil, errors.New("catalog has no usable models")
	}
	return models, nil
}

// OpenAI, Groq and xAI list models visible to the configured account. Preserve their
// published fields as advisory metadata; no capability is inferred from IDs.
func parseAccountCatalog(source string, data []byte) ([]catalogModel, error) {
	var envelope struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, err
	}
	if len(envelope.Data) == 0 || len(envelope.Data) > 5000 {
		return nil, errors.New("account catalog has invalid size")
	}
	models := make([]catalogModel, 0, len(envelope.Data))
	listed := map[string]bool{}
	for _, row := range envelope.Data {
		var id, owner string
		_ = json.Unmarshal(row["id"], &id)
		_ = json.Unmarshal(row["owned_by"], &owner)
		// Some servers list one ID per version (Azure lists two
		// text-embedding-ada-002); the first entry stands for the ID.
		if id == "" || listed[id] {
			continue
		}
		listed[id] = true
		var contextLength *int
		var context int
		if json.Unmarshal(row["context_window"], &context) == nil && context > 0 {
			contextLength = &context
		} else if json.Unmarshal(row["context_length"], &context) == nil && context > 0 {
			contextLength = &context
		}
		var active *bool
		if len(row["active"]) > 0 {
			var value bool
			if json.Unmarshal(row["active"], &value) == nil {
				active = &value
			}
		}
		var aliases []string
		_ = json.Unmarshal(row["aliases"], &aliases)
		var input, output []string
		_ = json.Unmarshal(row["input_modalities"], &input)
		_ = json.Unmarshal(row["output_modalities"], &output)
		pricing := map[string]json.RawMessage{}
		if source == "xai" {
			for field, value := range row {
				if (strings.HasSuffix(field, "_price") || strings.HasSuffix(field, "_price_long_context") || field == "long_context_threshold") && len(value) > 0 && string(value) != "null" {
					pricing[field] = value
				}
			}
		}
		var rawPricing json.RawMessage
		if len(pricing) > 0 {
			rawPricing, _ = json.Marshal(pricing)
		}
		model := catalogModel{ID: id, Name: id, Source: source, Provider: owner, ContextLength: contextLength, InputModalities: input, OutputModalities: output, Tags: aliases, Pricing: rawPricing, Active: active}
		if source == "openai" {
			var parameters []string
			if json.Unmarshal(row["supported_parameters"], &parameters) == nil && len(parameters) <= 64 {
				model.Parameters = parameters
			}
			_ = json.Unmarshal(row["shutdown_date"], &model.ShutdownDate)
		}
		models = append(models, model)
	}
	if len(models) == 0 {
		return nil, errors.New("account catalog has no usable models")
	}
	return models, nil
}

func parseAnthropicCatalog(data []byte) ([]catalogModel, string, error) {
	var envelope struct {
		Data []struct {
			ID             string                     `json:"id"`
			DisplayName    string                     `json:"display_name"`
			Line           string                     `json:"line"`
			MaxInputTokens int                        `json:"max_input_tokens"`
			Lifecycle      string                     `json:"lifecycle"`
			Capabilities   map[string]json.RawMessage `json:"capabilities"`
		} `json:"data"`
		HasMore bool   `json:"has_more"`
		LastID  string `json:"last_id"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, "", err
	}
	if len(envelope.Data) == 0 || len(envelope.Data) > 5000 || (envelope.HasMore && envelope.LastID == "") {
		return nil, "", errors.New("Anthropic catalog has invalid pagination")
	}
	models := make([]catalogModel, 0, len(envelope.Data))
	for _, row := range envelope.Data {
		if row.ID == "" {
			continue
		}
		name := row.DisplayName
		if name == "" {
			name = row.ID
		}
		model := catalogModel{ID: row.ID, Name: name, Source: "anthropic"}
		if row.MaxInputTokens > 0 {
			model.ContextLength = &row.MaxInputTokens
		}
		if row.Line != "" {
			model.Tags = append(model.Tags, row.Line)
		}
		if row.Lifecycle == "deprecated" {
			model.Deprecated = json.RawMessage(`"true"`)
		} else if row.Lifecycle == "retired" {
			inactive := false
			model.Active = &inactive
		}
		for _, capability := range []string{"batch", "citations", "code_execution", "image_input", "pdf_input", "structured_outputs", "thinking"} {
			var support struct {
				Supported bool `json:"supported"`
			}
			if json.Unmarshal(row.Capabilities[capability], &support) == nil && support.Supported {
				model.Tags = append(model.Tags, capability)
			}
		}
		models = append(models, model)
	}
	if len(models) == 0 {
		return nil, "", errors.New("Anthropic catalog has no usable models")
	}
	if envelope.HasMore {
		return models, envelope.LastID, nil
	}
	return models, "", nil
}

func parseGeminiCatalog(data []byte) ([]catalogModel, string, error) {
	var envelope struct {
		Models []struct {
			Name                       string   `json:"name"`
			DisplayName                string   `json:"displayName"`
			InputTokenLimit            int      `json:"inputTokenLimit"`
			SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
		NextPageToken string `json:"nextPageToken"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, "", err
	}
	if len(envelope.Models) == 0 || len(envelope.Models) > 5000 {
		return nil, "", errors.New("Gemini catalog has invalid size")
	}
	models := make([]catalogModel, 0, len(envelope.Models))
	for _, row := range envelope.Models {
		if !strings.HasPrefix(row.Name, "models/") || len(row.Name) <= len("models/") || strings.Contains(row.Name[len("models/"):], "/") {
			continue
		}
		id := strings.TrimPrefix(row.Name, "models/")
		name := row.DisplayName
		if name == "" {
			name = id
		}
		model := catalogModel{ID: id, Name: name, Source: "gemini", Tags: row.SupportedGenerationMethods}
		if row.InputTokenLimit > 0 {
			model.ContextLength = &row.InputTokenLimit
		}
		models = append(models, model)
	}
	if len(models) == 0 {
		return nil, "", errors.New("Gemini catalog has no usable models")
	}
	return models, envelope.NextPageToken, nil
}

// The cost map is community-maintained advisory metadata. Preserve the
// published rate fields without treating them as our billable price book.
func parseCostMapCatalog(data []byte) ([]catalogModel, error) {
	var entries map[string]map[string]json.RawMessage
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, err
	}
	if len(entries) == 0 || len(entries) > 10000 {
		return nil, errors.New("cost map catalog has invalid size")
	}
	ids := make([]string, 0, len(entries))
	for id := range entries {
		if id != "sample_spec" {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	models := make([]catalogModel, 0, len(ids))
	for _, id := range ids {
		entry := entries[id]
		if id == "" || entry == nil {
			continue
		}
		var provider, mode string
		_ = json.Unmarshal(entry["litellm_provider"], &provider)
		_ = json.Unmarshal(entry["mode"], &mode)
		if provider == "" || mode == "" {
			continue
		}
		var contextLength *int
		for _, field := range []string{"max_input_tokens", "max_tokens"} {
			var n int
			if json.Unmarshal(entry[field], &n) == nil && n > 0 {
				contextLength = &n
				break
			}
		}
		input, output := costMapModalities(mode, entry)
		tags := []string{mode}
		var tools bool
		_ = json.Unmarshal(entry["supports_function_calling"], &tools)
		if tools {
			tags = append(tags, "tools")
		}
		prices := map[string]json.RawMessage{}
		for key, value := range entry {
			if (strings.Contains(key, "_cost_per_") || strings.HasPrefix(key, "cost_per_") || strings.Contains(key, "_token_cost")) && len(value) > 0 && string(value) != "null" {
				prices[key] = value
			}
		}
		var pricing json.RawMessage
		if len(prices) > 0 {
			pricing, _ = json.Marshal(prices)
		}
		models = append(models, catalogModel{ID: id, Name: id, Source: "cost_map", Provider: provider, Mode: mode, ContextLength: contextLength, InputModalities: input, OutputModalities: output, Tags: tags, Pricing: pricing, Deprecated: entry["deprecation_date"], priceFamily: catalogPriceFamily(entry["family"])})
	}
	if len(models) == 0 {
		return nil, errors.New("cost map catalog has no usable models")
	}
	return models, nil
}

func costMapModalities(mode string, entry map[string]json.RawMessage) ([]string, []string) {
	var input, output []string
	switch mode {
	case "chat", "responses", "completion", "search", "extraction":
		input, output = []string{"text"}, []string{"text"}
	case "embedding":
		input, output = []string{"text"}, []string{"embedding"}
	case "image_generation":
		input, output = []string{"text"}, []string{"image"}
	case "image_edit":
		input, output = []string{"image"}, []string{"image"}
	case "video_generation":
		input, output = []string{"text"}, []string{"video"}
	case "audio_transcription":
		input, output = []string{"audio"}, []string{"text"}
	case "audio_speech":
		input, output = []string{"text"}, []string{"audio"}
	case "ocr":
		input, output = []string{"image"}, []string{"text"}
	case "moderation", "guardrail":
		input, output = []string{"text"}, []string{"classification"}
	case "rerank":
		input, output = []string{"text"}, []string{"ranking"}
	}
	for _, flag := range [][2]string{{"supports_vision", "image"}, {"supports_audio_input", "audio"}, {"supports_pdf_input", "file"}} {
		var on bool
		_ = json.Unmarshal(entry[flag[0]], &on)
		if on && !slices.Contains(input, flag[1]) {
			input = append(input, flag[1])
		}
	}
	return input, output
}

// parseModelsDevCatalog reads https://models.dev/api.json: providers, each
// with models priced in USD per million tokens. IDs are provider-qualified
// because the same model ID appears under many providers.
func parseModelsDevCatalog(data []byte) ([]catalogModel, error) {
	var providers map[string]struct {
		Models map[string]map[string]json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(data, &providers); err != nil {
		return nil, err
	}
	if len(providers) < 20 {
		return nil, errors.New("models.dev catalog has too few providers")
	}
	keys := make([]string, 0, len(providers))
	for k := range providers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	models := []catalogModel{}
	for _, provider := range keys {
		ids := make([]string, 0, len(providers[provider].Models))
		for id := range providers[provider].Models {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			entry := providers[provider].Models[id]
			if id == "" || entry == nil {
				continue
			}
			var name string
			_ = json.Unmarshal(entry["name"], &name)
			var limit struct {
				Context int `json:"context"`
			}
			var contextLength *int
			if json.Unmarshal(entry["limit"], &limit) == nil && limit.Context > 0 {
				contextLength = &limit.Context
			}
			var modalities struct {
				Input  []string `json:"input"`
				Output []string `json:"output"`
			}
			_ = json.Unmarshal(entry["modalities"], &modalities)
			tags := []string{}
			for _, flag := range []string{"tool_call", "reasoning", "attachment", "structured_output"} {
				var on bool
				if json.Unmarshal(entry[flag], &on) == nil && on {
					tags = append(tags, flag)
				}
			}
			var status string
			_ = json.Unmarshal(entry["status"], &status)
			var deprecated json.RawMessage
			if status == "deprecated" {
				deprecated = json.RawMessage(`true`)
			}
			models = append(models, catalogModel{ID: provider + "/" + id, Name: name, Source: "modelsdev", Provider: provider, ContextLength: contextLength, InputModalities: modalities.Input, OutputModalities: modalities.Output, Tags: tags, Pricing: entry["cost"], Metadata: modelsDevMetadata(entry), Deprecated: deprecated, priceModes: entry["experimental"], priceFamily: catalogPriceFamily(entry["family"])})
			if len(models) > 20000 {
				return nil, errors.New("models.dev catalog exceeds 20000 models")
			}
		}
	}
	if len(models) < 100 {
		return nil, errors.New("models.dev catalog has too few models")
	}
	return models, nil
}
