package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const registryCostMapURL = "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json"
const registryModelsDevURL = "https://models.dev/api.json"
const registryMethod = "Exact mode and source model label after one declared provider namespace; dates, regions, versions and quantization are preserved"
const registryByteLimit = 16 << 20
const registryModelLimit = 10000
const registrySafeInteger int64 = 9007199254740991

var registryIDPattern = lazyregexp.New(`^m_[a-f0-9]{64}$`)
var registryJSONNumber = lazyregexp.New(`^(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]{1,3})?$`)

type registryPrice struct {
	Parameter string `json:"parameter"`
	Amount    string `json:"amount"`
	Currency  string `json:"currency"`
	Unit      string `json:"unit"`
	Condition string `json:"condition,omitempty"`
}
type registryOffer struct {
	SupportedEndpoints []string         `json:"supported_endpoints"`
	ID                 string           `json:"id"`
	Provider           string           `json:"provider"`
	ModelID            string           `json:"model_id"`
	Mode               string           `json:"mode,omitempty"`
	Limits             map[string]int64 `json:"limits"`
	InputModalities    []string         `json:"input_modalities"`
	OutputModalities   []string         `json:"output_modalities"`
	Features           map[string]bool  `json:"features"`
	Prices             []registryPrice  `json:"prices"`
	SourceURL          string           `json:"source_url,omitempty"`
	DeprecationDate    string           `json:"deprecation_date,omitempty"`
	DeprecationURL     string           `json:"deprecation_url,omitempty"`
	SuccessorModel     string           `json:"successor_model,omitempty"`
	Name               string           `json:"name,omitempty"`
	ReleaseDate        string           `json:"release_date,omitempty"`
	MetadataSource     string           `json:"metadata_source,omitempty"`
	longContext        *store.RateSnapshotLongTier
	contextUnresolved  bool
}
type registryModel struct {
	MatchingOfferIDs []string         `json:"matching_offer_ids,omitempty"`
	Columns          *registryColumns `json:"columns,omitempty"`
	ID               string           `json:"id"`
	ModelID          string           `json:"model_id"`
	Name             string           `json:"name"`
	Mode             string           `json:"mode,omitempty"`
	Providers        []string         `json:"providers"`
	OfferCount       int              `json:"offer_count"`
	Offers           []registryOffer  `json:"offers"`
}
type registrySource struct {
	EntryCount         int       `json:"entry_count"`
	IncludedOfferCount int       `json:"included_offer_count,omitempty"`
	ExcludedEntryCount int       `json:"excluded_entry_count,omitempty"`
	Source             string    `json:"source"`
	SourceURL          string    `json:"source_url"`
	DataSHA256         string    `json:"data_sha256"`
	FetchedAt          time.Time `json:"fetched_at"`
	Stale              bool      `json:"stale"`
	License            string    `json:"license"`
	LicenseURL         string    `json:"license_url"`
	Attribution        string    `json:"attribution"`
	NoticeURL          string    `json:"notice_url"`
	LicenseNotice      string    `json:"license_notice"`
}
type registryMetadata struct{ Name, Date string }
type registrySourceSnapshot struct {
	Source           registrySource
	Models           []registryModel
	ProviderMetadata map[string]registryProviderMetadata
	Metadata         map[string]registryMetadata
}

func cloneRegistryModels(models []registryModel) []registryModel {
	out := slices.Clone(models)
	for i := range out {
		m := &out[i]
		m.MatchingOfferIDs = slices.Clone(m.MatchingOfferIDs)
		if m.Columns != nil {
			columns := maps.Clone(*m.Columns)
			m.Columns = &columns
		}
		m.Providers = slices.Clone(m.Providers)
		m.Offers = slices.Clone(m.Offers)
		for j := range m.Offers {
			o := &m.Offers[j]
			o.Limits = maps.Clone(o.Limits)
			o.Features = maps.Clone(o.Features)
			o.Prices = slices.Clone(o.Prices)
			if o.longContext != nil {
				tier := *o.longContext
				o.longContext = &tier
			}
			o.SupportedEndpoints = slices.Clone(o.SupportedEndpoints)
			o.InputModalities = slices.Clone(o.InputModalities)
			o.OutputModalities = slices.Clone(o.OutputModalities)
		}
	}
	return out
}
func (s registrySourceSnapshot) clone() registrySourceSnapshot {
	s.Models = cloneRegistryModels(s.Models)
	s.ProviderMetadata = maps.Clone(s.ProviderMetadata)
	s.Metadata = maps.Clone(s.Metadata)
	return s
}
func registryObject(raw []byte) (map[string]json.RawMessage, error) {
	if len(raw) == 0 || len(raw) > registryByteLimit || !utf8.Valid(raw) {
		return nil, errors.New("registry source bounds")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	remaining := 1000000
	if checkAdminJSON(d, 0, &remaining) != nil {
		return nil, errors.New("registry source ambiguous JSON")
	}
	if _, e := d.Token(); e != io.EOF {
		return nil, errors.New("registry source trailing JSON")
	}
	var out map[string]json.RawMessage
	if json.Unmarshal(raw, &out) != nil || out == nil {
		return nil, errors.New("registry source must be object")
	}
	return out, nil
}
func registryString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil || !rankingText(s, false) {
		return ""
	}
	return s
}
func registryURL(raw json.RawMessage) string {
	s := registryString(raw)
	u, e := url.Parse(s)
	if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return ""
	}
	return s
}
func registryDate(raw json.RawMessage) string {
	s := registryString(raw)
	d, e := time.Parse("2006-01-02", s)
	if e != nil || d.Format("2006-01-02") != s {
		return ""
	}
	return s
}
func registryModalities(raw json.RawMessage) []string {
	out := []string{}
	var values []string
	if json.Unmarshal(raw, &values) != nil || len(values) > 32 {
		return out
	}
	for _, s := range values {
		if !rankingText(s, true) || len(s) > 64 {
			return []string{}
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
func registryAmount(raw json.RawMessage) (string, bool) {
	s := string(raw)
	if len(s) > 128 || !registryJSONNumber.MatchString(s) {
		return "", false
	}
	v, ok := new(big.Rat).SetString(s)
	if !ok || v.Sign() < 0 || v.Num().BitLen() > 2048 || v.Denom().BitLen() > 2048 {
		return "", false
	}
	return exactQuoteDecimal(v), true
}
func registryPriceUnit(key string) string {
	switch {
	case strings.Contains(key, "_audio_token") || strings.Contains(key, "_audio_token_cost"):
		return "per_audio_token"
	case strings.Contains(key, "_image_token"):
		return "per_image_token"
	case strings.Contains(key, "_video_token"):
		return "per_video_token"
	case strings.Contains(key, "_reasoning_token"):
		return "per_reasoning_token"
	case strings.Contains(key, "_per_1k_tokens"):
		return "per_1k_tokens"
	case strings.Contains(key, "_token_cost") || strings.Contains(key, "_per_token"):
		return "per_token"
	case strings.Contains(key, "_per_audio_per_second"):
		return "per_audio_second"
	case strings.Contains(key, "_per_video_per_second"):
		return "per_video_second"
	case strings.Contains(key, "_per_second"):
		return "per_second"
	case strings.Contains(key, "_per_gb_per_day"):
		return "per_gb_per_day"
	case strings.Contains(key, "_per_1k_calls"):
		return "per_1k_calls"
	}
	for _, unit := range []string{"character", "image", "pixel", "query", "request", "text_message", "page", "credit", "session", "unit"} {
		if strings.Contains(key, "_per_"+unit) {
			return "per_" + unit
		}
	}
	return ""
}
func parseRegistryCostMap(raw []byte) ([]registryModel, error) {
	entries, e := registryObject(raw)
	if e != nil || len(entries) == 0 || len(entries) > registryModelLimit {
		return nil, errors.New("invalid registry cost map")
	}
	groups := map[string]*registryModel{}
	for _, key := range slices.Sorted(maps.Keys(entries)) {
		if key == "sample_spec" || key == "fallback_generalizations" {
			continue
		}
		if !rankingText(key, true) {
			return nil, errors.New("invalid registry offer identity")
		}
		var row map[string]json.RawMessage
		if json.Unmarshal(entries[key], &row) != nil || row == nil {
			return nil, errors.New("invalid registry offer")
		}
		provider := registryString(row["litellm_provider"])
		if provider == "" {
			continue
		}
		mode := registryString(row["mode"])
		modelID := strings.TrimPrefix(key, provider+"/")
		if modelID == "" {
			return nil, errors.New("empty registry model identity")
		}
		identity := mode + "\x00" + modelID
		sum := sha256.Sum256([]byte(identity))
		id := "m_" + hex.EncodeToString(sum[:])
		m := groups[id]
		if m == nil {
			m = &registryModel{ID: id, ModelID: modelID, Name: modelID, Mode: mode, Providers: []string{}, Offers: []registryOffer{}}
			groups[id] = m
		}
		o := registryOffer{SupportedEndpoints: registryPublishedEndpoints(row["supported_endpoints"]), ID: key, Provider: provider, ModelID: modelID, Mode: mode, Limits: map[string]int64{}, InputModalities: registryModalities(row["supported_modalities"]), OutputModalities: registryModalities(row["supported_output_modalities"]), Features: map[string]bool{}, Prices: []registryPrice{}, SourceURL: registryURL(row["source"]), DeprecationDate: registryDate(row["deprecation_date"]), DeprecationURL: registryURL(row["deprecation_source"]), SuccessorModel: registryString(row["successor_model"])}
		var contextPrices map[string]json.RawMessage
		for field, value := range row {
			if strings.Contains(field, "k_tokens") && catalogTierKey.MatchString(field) && string(value) != "null" {
				if contextPrices == nil {
					contextPrices = make(map[string]json.RawMessage)
				}
				contextPrices[field] = value
			}
		}
		if len(contextPrices) != 0 {
			var rate store.RateSnapshot
			o.contextUnresolved = !costMapLongContext(contextPrices, &rate)
			o.longContext = rate.LongContext
		}
		for _, field := range []string{"max_input_tokens", "max_output_tokens", "max_tokens"} {
			if r, ok := row[field]; ok {
				var n int64
				if json.Unmarshal(r, &n) == nil && n >= 0 && n <= registrySafeInteger {
					o.Limits[field] = n
				}
			}
		}
		for _, field := range registryFeatureFields {
			if r, ok := row[field]; ok {
				if string(r) == "null" {
					continue
				}
				var b bool
				if json.Unmarshal(r, &b) != nil {
					return nil, errors.New("invalid published registry capability")
				}
				o.Features[field] = b
			}
		}
		for _, field := range registryPriceFields {
			r, ok := row[field]
			if !ok || string(r) == "null" {
				continue
			}
			unit := registryPriceUnit(field)
			if unit == "" {
				continue
			}
			currency := "USD"
			if strings.Contains(field, "_dbu_cost_") {
				currency = "DBU"
			}
			if field == "search_context_cost_per_query" || field == "guardrail_cost_per_unit" {
				var conditions map[string]json.RawMessage
				if json.Unmarshal(r, &conditions) != nil {
					return nil, errors.New("invalid registry search rates")
				}
				conditionsAllowed := []string{"search_context_size_low", "search_context_size_medium", "search_context_size_high"}
				if field == "guardrail_cost_per_unit" {
					conditionsAllowed = []string{"contentPolicyUnits", "automatedReasoningPolicyUnits", "sensitiveInformationPolicyFreeUnits", "contentPolicyImageUnits", "sensitiveInformationPolicyUnits", "wordPolicyUnits", "contextualGroundingPolicyUnits", "topicPolicyUnits"}
				}
				for _, condition := range conditionsAllowed {
					if value, ok := conditions[condition]; ok {
						amount, valid := registryAmount(value)
						if !valid {
							return nil, errors.New("invalid registry price")
						}
						o.Prices = append(o.Prices, registryPrice{field, amount, currency, unit, condition})
					}
				}
				continue
			}
			amount, valid := registryAmount(r)
			if !valid {
				return nil, errors.New("invalid registry price")
			}
			o.Prices = append(o.Prices, registryPrice{Parameter: field, Amount: amount, Currency: currency, Unit: unit})
		}
		if !slices.Contains(m.Providers, provider) {
			m.Providers = append(m.Providers, provider)
		}
		m.Offers = append(m.Offers, o)
	}
	models := make([]registryModel, 0, len(groups))
	for _, m := range groups {
		sort.Strings(m.Providers)
		m.OfferCount = len(m.Offers)
		models = append(models, *m)
	}
	sort.Slice(models, func(i, j int) bool {
		if models[i].ModelID != models[j].ModelID {
			return models[i].ModelID < models[j].ModelID
		}
		return models[i].ID < models[j].ID
	})
	if len(models) == 0 {
		return nil, errors.New("registry source has no models")
	}
	return models, nil
}
func parseRegistryMetadata(raw []byte) (map[string]registryMetadata, error) {
	providers, e := registryObject(raw)
	if e != nil || len(providers) > 1000 {
		return nil, errors.New("invalid modelsdev registry metadata")
	}
	out := map[string]registryMetadata{}
	count := 0
	for provider, r := range providers {
		if !rankingText(provider, true) {
			return nil, errors.New("invalid metadata provider")
		}
		var p struct {
			Models map[string]json.RawMessage `json:"models"`
		}
		if json.Unmarshal(r, &p) != nil {
			return nil, errors.New("invalid metadata provider")
		}
		for id, m := range p.Models {
			count++
			if count > registryModelLimit || !rankingText(id, true) {
				return nil, errors.New("metadata model bounds")
			}
			var fields map[string]json.RawMessage
			if json.Unmarshal(m, &fields) != nil {
				return nil, errors.New("invalid model metadata")
			}
			out[provider+"\x00"+id] = registryMetadata{Name: registryString(fields["name"]), Date: registryDate(fields["release_date"])}
		}
	}
	return out, nil
}
func (s *Server) fetchRegistrySource(ctx context.Context, source string, timeout time.Duration) (registrySourceSnapshot, error) {
	endpoint := registryCostMapURL
	if source == "modelsdev" {
		endpoint = registryModelsDevURL
	} else if source != "cost_map" {
		return registrySourceSnapshot{}, errors.New("unsupported registry source")
	}
	req, e := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if e != nil {
		return registrySourceSnapshot{}, e
	}
	child := telemetry.FromContext(ctx).Child()
	started, status := time.Now(), 503
	defer func() {
		s.tracer.Record(telemetry.Span{Context: child, Name: "GET catalog.model_registry", Kind: 3, Started: started, Ended: time.Now(), StatusCode: status, RequestID: child.RequestID})
	}()
	req = req.WithContext(telemetry.ContextWithSpan(ctx, child))
	req.Header.Set("X-Request-Id", child.RequestID)
	req.Header.Set("traceparent", child.Traceparent())
	req.Header.Set("Accept", "application/json")
	client := *s.catalogClient
	client.Timeout = timeout
	client.Jar = nil
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, e := client.Do(req)
	if e != nil {
		return registrySourceSnapshot{}, errors.New("registry source transport failed")
	}
	defer resp.Body.Close()
	status = resp.StatusCode
	if status != 200 {
		return registrySourceSnapshot{}, fmt.Errorf("registry source returned status %d", status)
	}
	raw, e := io.ReadAll(io.LimitReader(resp.Body, registryByteLimit+1))
	if e != nil || len(raw) > registryByteLimit {
		return registrySourceSnapshot{}, errors.New("registry source read bounds")
	}
	snap := registrySourceSnapshot{}
	if source == "cost_map" {
		snap.Models, e = parseRegistryCostMap(raw)
	} else {
		snap.Metadata, e = parseRegistryMetadata(raw)
		if e == nil {
			snap.ProviderMetadata, e = parseRegistryProviderMetadata(raw)
		}
	}
	if e != nil {
		return registrySourceSnapshot{}, e
	}
	sum := sha256.Sum256(raw)
	licenseURL := "https://github.com/BerriAI/litellm/blob/main/LICENSE"
	attribution := "LiteLLM public model price catalog"
	if source == "modelsdev" {
		licenseURL = "https://github.com/anomalyco/models.dev/blob/dev/LICENSE"
		attribution = "models.dev public model metadata"
	}
	entries, _ := registryObject(raw)
	included, excluded, count := 0, 0, len(entries)
	if source == "cost_map" {
		for _, m := range snap.Models {
			included += len(m.Offers)
		}
		excluded = count - included
	} else {
		count = len(snap.Metadata)
	}
	snap.Source = registrySource{EntryCount: count, IncludedOfferCount: included, ExcludedEntryCount: excluded, Source: source, SourceURL: endpoint, DataSHA256: hex.EncodeToString(sum[:]), FetchedAt: time.Now().UTC(), License: "MIT", LicenseURL: licenseURL, Attribution: attribution, NoticeURL: "/docs/security/third-party/", LicenseNotice: registryMITNotices[source]}
	return snap, nil
}
func (s *Server) cachedRegistrySource(caller, ctx context.Context, source string, timeout, ttl time.Duration) (registrySourceSnapshot, error) {
	if e := caller.Err(); e != nil {
		return registrySourceSnapshot{}, e
	}
	if e := ctx.Err(); e != nil {
		return s.registrySourceFallback(caller, source, e)
	}
	lock, _ := s.catalogFetchMu.LoadOrStore("registry:"+source, make(chan struct{}, 1))
	sem := lock.(chan struct{})
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return s.registrySourceFallback(caller, source, ctx.Err())
	}
	if e := ctx.Err(); e != nil {
		return s.registrySourceFallback(caller, source, e)
	}
	s.catalogMu.Lock()
	cached, known := s.registryCache[source]
	cached = cached.clone()
	s.catalogMu.Unlock()
	if e := caller.Err(); e != nil {
		return registrySourceSnapshot{}, e
	}
	if known && time.Since(cached.Source.FetchedAt) < ttl {
		return cached, nil
	}
	fresh, e := s.fetchRegistrySource(ctx, source, timeout)
	if e != nil {
		return s.registrySourceFallback(caller, source, e)
	}
	s.catalogMu.Lock()
	if s.registryCache == nil {
		s.registryCache = map[string]registrySourceSnapshot{}
	}
	s.registryCache[source] = fresh.clone()
	s.catalogMu.Unlock()
	return fresh, nil
}

// Internal queue/fetch budget expiration can reuse only an original immutable
// publication. Caller cancellation always wins, including warm-cache lookups.
func (s *Server) registrySourceFallback(caller context.Context, source string, cause error) (registrySourceSnapshot, error) {
	if e := caller.Err(); e != nil {
		return registrySourceSnapshot{}, e
	}
	s.catalogMu.Lock()
	cached, known := s.registryCache[source]
	cached = cached.clone()
	s.catalogMu.Unlock()
	if e := caller.Err(); e != nil {
		return registrySourceSnapshot{}, e
	}
	if !known {
		return registrySourceSnapshot{}, cause
	}
	cached.Source.Stale = true
	return cached, nil
}

type registryResearchSnapshot struct {
	Models           []registryModel
	Sources          []registrySource
	Warnings         []string
	ProviderMetadata map[string]registryProviderMetadata
}

func (s *Server) registryProjection(r *http.Request) ([]registryModel, []registrySource, []string, error) {
	v, e := s.registrySnapshot(r)
	return v.Models, v.Sources, v.Warnings, e
}
func (s *Server) registrySnapshot(r *http.Request) (registryResearchSnapshot, error) {
	c := s.current(r)
	ctx, cancel := context.WithTimeout(r.Context(), c.ModelRegistry.Timeout())
	defer cancel()
	return s.registrySnapshotWithin(r, r.Context(), ctx)
}
func (s *Server) registrySnapshotWithin(r *http.Request, caller, ctx context.Context) (registryResearchSnapshot, error) {
	c := s.current(r)
	base, e := s.cachedRegistrySource(caller, ctx, "cost_map", c.ModelRegistry.Timeout(), c.ModelRegistry.TTL())
	if e != nil {
		return registryResearchSnapshot{}, e
	}
	providerMetadata := map[string]registryProviderMetadata{}
	sources := []registrySource{base.Source}
	warnings := []string{"advisory_public_source_not_routing_or_billing", "source_labels_do_not_certify_identical_weights", "discovery_does_not_certify_gateway_adapter_support", "unpublished_fields_are_unknown"}
	if base.Source.ExcludedEntryCount > 0 {
		warnings = append(warnings, "non_model_and_unidentified_source_entries_excluded")
	}
	for _, m := range base.Models {
		if m.Mode == "" {
			warnings = append(warnings, "unpublished_model_modes_are_unknown")
			break
		}
	}
	if base.Source.Stale {
		warnings = append(warnings, "cost_map_refresh_failed")
	}
	if c.ModelRegistry.Effective().Sources.ModelsDev {
		meta, e := s.cachedRegistrySource(caller, ctx, "modelsdev", c.ModelRegistry.Timeout(), c.ModelRegistry.TTL())
		if caller.Err() != nil {
			return registryResearchSnapshot{}, caller.Err()
		}
		if e != nil {
			warnings = append(warnings, "modelsdev_unavailable")
		} else {
			providerMetadata = meta.ProviderMetadata
			sources = append(sources, meta.Source)
			if meta.Source.Stale {
				warnings = append(warnings, "modelsdev_refresh_failed")
			}
			for i := range base.Models {
				for j := range base.Models[i].Offers {
					o := &base.Models[i].Offers[j]
					if v, ok := meta.Metadata[o.Provider+"\x00"+o.ModelID]; ok && (v.Name != "" || v.Date != "") {
						o.Name = v.Name
						o.ReleaseDate = v.Date
						o.MetadataSource = "modelsdev"
					}
				}
			}
		}
	}
	return registryResearchSnapshot{Models: base.Models, Sources: sources, Warnings: warnings, ProviderMetadata: providerMetadata}, nil
}
func registryQuery(r *http.Request, detail bool) (string, int, int, error) {
	q, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil {
		return "", 0, 0, e
	}
	search := ""
	limit, offset := 50, 0
	for k, v := range q {
		if detail || len(v) != 1 {
			return "", 0, 0, errors.New("unexpected registry query")
		}
		switch k {
		case "q":
			search = v[0]
			if !utf8.ValidString(search) || len(search) > 256 || strings.ContainsFunc(search, unicode.IsControl) {
				return "", 0, 0, errors.New("invalid search")
			}
		case "limit", "offset":
			n, e := strconv.Atoi(v[0])
			if e != nil || strconv.Itoa(n) != v[0] || k == "limit" && (n < 1 || n > 200) || k == "offset" && (n < 0 || n > 10000) {
				return "", 0, 0, errors.New("invalid pagination")
			}
			if k == "limit" {
				limit = n
			} else {
				offset = n
			}
		default:
			return "", 0, 0, errors.New("unknown registry query")
		}
	}
	return search, limit, offset, nil
}
func (s *Server) registryEnabled(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if !s.current(r).Features["model_registry"] || !s.current(r).Features["ui"] {
		problem(w, 404, "feature_disabled", "Public model registry disabled")
		return false
	}
	return true
}
func registryStaleHeader(w http.ResponseWriter, sources []registrySource) {
	for _, source := range sources {
		if source.Stale {
			w.Header().Set("Warning", `110 - "Response is stale"`)
			return
		}
	}
}
func (s *Server) publicRegistryList(w http.ResponseWriter, r *http.Request) {
	if !s.registryEnabled(w, r) {
		return
	}
	filtersEnabled := s.current(r).Features["model_registry_filters"]
	filters, e := registryListQuery(r, filtersEnabled)
	if e != nil {
		problem(w, 400, "invalid_registry_query", "Invalid registry search or pagination")
		return
	}
	models, sources, warnings, e := s.registryProjection(r)
	if e != nil {
		s.fail(w, r, 503, "registry_unavailable", "Public model research unavailable", e)
		return
	}
	filtered, facets := filterRegistryModels(models, filters, filtersEnabled)
	limit, offset := filters.Limit, filters.Offset
	total := len(filtered)
	start := min(offset, total)
	end := min(start+limit, total)
	registryStaleHeader(w, sources)
	corekit.WriteManagedJSON(w, 200, map[string]any{"sources": sources, "method": registryMethod, "warnings": warnings, "total": total, "limit": limit, "offset": offset, "models": filtered[start:end], "filters_enabled": filtersEnabled, "facets": facets, "providers_enabled": s.current(r).Features["model_registry_providers"], "compare_enabled": s.current(r).Features["model_registry_compare"], "cost_comparison_enabled": s.current(r).Features["model_registry_cost_comparison"], "coding_benchmarks_enabled": s.current(r).Features["model_registry_coding_benchmarks"], "value_benchmarks_enabled": s.current(r).Features["model_registry_value_benchmarks"], "lifecycle_enabled": s.current(r).Features["model_registry_lifecycle"], "history_enabled": s.current(r).Features["model_registry_history"], "rss_enabled": s.current(r).Features["model_registry_rss"], "general_benchmarks_enabled": s.current(r).Features["model_registry_general_benchmarks"], "hub_enabled": s.current(r).Features["public_model_hub"], "docs_enabled": s.current(r).Features["docs_site"] && s.current(r).DocsSite.Base() != "", "docs_site_url": s.current(r).DocsSite.Base()})
}
func (s *Server) publicRegistryDetail(w http.ResponseWriter, r *http.Request) {
	if !s.registryEnabled(w, r) {
		return
	}
	if _, _, _, e := registryQuery(r, true); e != nil {
		problem(w, 400, "invalid_registry_query", "Model detail accepts no query")
		return
	}
	id := r.PathValue("id")
	if !registryIDPattern.MatchString(id) {
		problem(w, 404, "not_found", "Research model not found")
		return
	}
	models, sources, warnings, e := s.registryProjection(r)
	if e != nil {
		s.fail(w, r, 503, "registry_unavailable", "Public model research unavailable", e)
		return
	}
	for _, m := range models {
		if m.ID == id {
			registryStaleHeader(w, sources)
			corekit.WriteManagedJSON(w, 200, map[string]any{"sources": sources, "method": registryMethod, "warnings": warnings, "model": m, "providers_enabled": s.current(r).Features["model_registry_providers"], "compare_enabled": s.current(r).Features["model_registry_compare"], "cost_comparison_enabled": s.current(r).Features["model_registry_cost_comparison"], "coding_benchmarks_enabled": s.current(r).Features["model_registry_coding_benchmarks"], "value_benchmarks_enabled": s.current(r).Features["model_registry_value_benchmarks"], "lifecycle_enabled": s.current(r).Features["model_registry_lifecycle"], "history_enabled": s.current(r).Features["model_registry_history"], "rss_enabled": s.current(r).Features["model_registry_rss"], "general_benchmarks_enabled": s.current(r).Features["model_registry_general_benchmarks"], "hub_enabled": s.current(r).Features["public_model_hub"], "docs_enabled": s.current(r).Features["docs_site"] && s.current(r).DocsSite.Base() != "", "docs_site_url": s.current(r).DocsSite.Base()})
			return
		}
	}
	problem(w, 404, "not_found", "Research model not found")
}
func (s *Server) servePublicModelRegistry(w http.ResponseWriter, r *http.Request) {
	if !s.registryEnabled(w, r) {
		return
	}
	copy := r.Clone(r.Context())
	u := *r.URL
	u.Path = "/ui"
	copy.URL = &u
	s.serveUI(w, copy)
}
