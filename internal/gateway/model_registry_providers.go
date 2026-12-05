package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

var registryProviderIDPattern = lazyregexp.New(`^p_[a-f0-9]{64}$`)
var registryEndpointPattern = lazyregexp.New(`^/[A-Za-z0-9/_{}.~:-]+$`)

const registryProviderMethod = "Full source snapshot; exact published mode and model label; minimum base USD per text token per distinct provider; at least two priced providers per eligible group; ties included, no workload or global-best claim"

type registryProviderMetadata struct{ Name, DocsURL, APIURL string }

func validRegistryEndpoint(value string) bool {
	if len(value) > 2048 || !registryEndpointPattern.MatchString(value) || strings.Contains(value, "//") {
		return false
	}
	for _, segment := range strings.Split(value, "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}
	return true
}
func registryPublishedEndpoints(raw json.RawMessage) []string {
	out := []string{}
	var values []string
	if json.Unmarshal(raw, &values) != nil || len(values) > 64 {
		return out
	}
	for _, value := range values {
		if !validRegistryEndpoint(value) {
			return []string{}
		}
		if !slices.Contains(out, value) {
			out = append(out, value)
		}
	}
	sort.Strings(out)
	return out
}
func registryProviderURL(raw json.RawMessage) string {
	value := registryURL(raw)
	parsed, err := url.Parse(value)
	if err != nil || strings.ContainsAny(value, "{}$") || strings.ContainsAny(parsed.Path, "{}$") {
		return ""
	}
	return value
}
func parseRegistryProviderMetadata(raw []byte) (map[string]registryProviderMetadata, error) {
	entries, e := registryObject(raw)
	if e != nil || len(entries) > 1000 {
		return nil, errors.New("invalid registry provider metadata")
	}
	out := map[string]registryProviderMetadata{}
	for id, raw := range entries {
		if !rankingText(id, true) {
			return nil, errors.New("invalid registry provider identity")
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil || fields == nil {
			return nil, errors.New("invalid registry provider fields")
		}
		if declared := registryString(fields["id"]); declared != "" && declared != id {
			continue
		}
		meta := registryProviderMetadata{Name: registryString(fields["name"]), DocsURL: registryProviderURL(fields["doc"]), APIURL: registryProviderURL(fields["api"])}
		if meta.Name != "" || meta.DocsURL != "" || meta.APIURL != "" {
			out[id] = meta
		}
	}
	return out, nil
}
func registryProviderID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return "p_" + hex.EncodeToString(sum[:])
}

type registryPriceCoverage struct {
	PricedModels   int `json:"priced_models"`
	EligibleModels int `json:"eligible_models"`
	LowestModels   int `json:"lowest_models"`
	TiedModels     int `json:"tied_models"`
}
type registryProvider struct {
	ID                 string                           `json:"id"`
	ProviderID         string                           `json:"provider_id"`
	Name               string                           `json:"name"`
	DocsURL            string                           `json:"docs_url,omitempty"`
	APIURL             string                           `json:"api_url,omitempty"`
	MetadataSource     string                           `json:"metadata_source,omitempty"`
	ModelCount         int                              `json:"model_count"`
	OfferCount         int                              `json:"offer_count"`
	Modes              []string                         `json:"modes"`
	SupportedEndpoints []string                         `json:"supported_endpoints"`
	PriceCoverage      map[string]registryPriceCoverage `json:"price_coverage"`
}
type registryProviderRow struct {
	ModelGroupID string        `json:"model_group_id"`
	ModelID      string        `json:"model_id"`
	Mode         string        `json:"mode,omitempty"`
	Offer        registryOffer `json:"offer"`
}
type registryProviderFacets struct {
	SupportedEndpoints []string `json:"supported_endpoints"`
}

func registryProviders(snapshot registryResearchSnapshot) ([]registryProvider, map[string][]registryProviderRow, registryProviderFacets) {
	byID := map[string]*registryProvider{}
	rows := map[string][]registryProviderRow{}
	allEndpoints := map[string]bool{}
	for _, model := range snapshot.Models {
		seen := map[string]bool{}
		columns := map[string]registryColumns{}
		for _, offer := range model.Offers {
			provider := byID[offer.Provider]
			if provider == nil {
				provider = &registryProvider{ID: registryProviderID(offer.Provider), ProviderID: offer.Provider, Name: offer.Provider, Modes: []string{}, SupportedEndpoints: []string{}, PriceCoverage: map[string]registryPriceCoverage{}}
				for column := range registryPriceColumns {
					provider.PriceCoverage[column] = registryPriceCoverage{}
				}
				if meta, known := snapshot.ProviderMetadata[offer.Provider]; known {
					if meta.Name != "" {
						provider.Name = meta.Name
					}
					provider.DocsURL = meta.DocsURL
					provider.APIURL = meta.APIURL
					provider.MetadataSource = "modelsdev"
				}
				byID[offer.Provider] = provider
			}
			if !seen[offer.Provider] {
				provider.ModelCount++
				seen[offer.Provider] = true
			}
			provider.OfferCount++
			if offer.Mode != "" && !slices.Contains(provider.Modes, offer.Mode) {
				provider.Modes = append(provider.Modes, offer.Mode)
			}
			for _, endpoint := range offer.SupportedEndpoints {
				allEndpoints[endpoint] = true
				if !slices.Contains(provider.SupportedEndpoints, endpoint) {
					provider.SupportedEndpoints = append(provider.SupportedEndpoints, endpoint)
				}
			}
			rows[offer.Provider] = append(rows[offer.Provider], registryProviderRow{model.ID, model.ModelID, model.Mode, offer})
			if columns[offer.Provider] == nil {
				columns[offer.Provider] = registryColumns{}
			}
			registryOfferColumns(offer, columns[offer.Provider])
		}
		for column := range registryPriceColumns {
			priced := map[string]registryMetric{}
			var minimum registryMetric
			for provider, metrics := range columns {
				if metric, known := metrics[column]; known {
					priced[provider] = metric
					coverage := byID[provider].PriceCoverage[column]
					coverage.PricedModels++
					byID[provider].PriceCoverage[column] = coverage
					if minimum.Value == "" || compareRegistryMetric(metric, minimum) < 0 {
						minimum = metric
					}
				}
			}
			if model.Mode == "" || len(priced) < 2 {
				continue
			}
			winners := 0
			for _, metric := range priced {
				if compareRegistryMetric(metric, minimum) == 0 {
					winners++
				}
			}
			for provider, metric := range priced {
				coverage := byID[provider].PriceCoverage[column]
				coverage.EligibleModels++
				if compareRegistryMetric(metric, minimum) == 0 {
					coverage.LowestModels++
					if winners > 1 {
						coverage.TiedModels++
					}
				}
				byID[provider].PriceCoverage[column] = coverage
			}
		}
	}
	out := make([]registryProvider, 0, len(byID))
	for _, provider := range byID {
		sort.Strings(provider.Modes)
		sort.Strings(provider.SupportedEndpoints)
		out = append(out, *provider)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ProviderID < out[j].ProviderID })
	facets := registryProviderFacets{SupportedEndpoints: slices.Sorted(maps.Keys(allEndpoints))}
	return out, rows, facets
}

var registryProviderSortColumns = map[string]string{"input_lowest": "input_price", "output_lowest": "output_price", "cache_read_lowest": "cache_read_price", "cache_write_lowest": "cache_write_price"}

type registryProviderQuery struct {
	Query                     string
	Limit, Offset             int
	Sort, Direction, Endpoint string
}

func parseRegistryProviderQuery(r *http.Request, detail bool) (registryProviderQuery, error) {
	f := registryProviderQuery{Limit: 50, Sort: "provider", Direction: "asc"}
	q, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil {
		return f, e
	}
	basic := url.Values{}
	for key, values := range q {
		if len(values) != 1 {
			return f, errors.New("duplicate provider query")
		}
		if slices.Contains([]string{"q", "limit", "offset"}, key) {
			basic[key] = values
			continue
		}
		value := values[0]
		if key == "endpoint" {
			if !validRegistryEndpoint(value) {
				return f, errors.New("invalid published endpoint")
			}
			f.Endpoint = value
			continue
		}
		if detail {
			return f, errors.New("unexpected provider detail query")
		}
		switch key {
		case "sort":
			if value != "provider" && value != "models" && value != "offers" {
				if _, known := registryProviderSortColumns[value]; !known {
					return f, errors.New("invalid provider sort")
				}
			}
			f.Sort = value
		case "direction":
			if value != "asc" && value != "desc" {
				return f, errors.New("invalid provider direction")
			}
			f.Direction = value
		default:
			return f, errors.New("unknown provider query")
		}
	}
	copy := r.Clone(r.Context())
	u := *r.URL
	u.RawQuery = basic.Encode()
	copy.URL = &u
	f.Query, f.Limit, f.Offset, e = registryQuery(copy, false)
	return f, e
}
func registryProviderLess(a, b registryProvider, f registryProviderQuery) bool {
	left, right := 0, 0
	switch f.Sort {
	case "models":
		left, right = a.ModelCount, b.ModelCount
	case "offers":
		left, right = a.OfferCount, b.OfferCount
	default:
		if column, known := registryProviderSortColumns[f.Sort]; known {
			ac, bc := a.PriceCoverage[column], b.PriceCoverage[column]
			if (ac.EligibleModels > 0) != (bc.EligibleModels > 0) {
				return ac.EligibleModels > 0
			}
			left, right = ac.LowestModels, bc.LowestModels
		}
	}
	if left != right {
		if f.Direction == "desc" {
			return left > right
		}
		return left < right
	}
	if f.Sort == "provider" && f.Direction == "desc" {
		return a.ProviderID > b.ProviderID
	}
	return a.ProviderID < b.ProviderID
}
func (s *Server) registryProvidersEnabled(w http.ResponseWriter, r *http.Request) bool {
	if !s.registryEnabled(w, r) {
		return false
	}
	if !s.current(r).Features["model_registry_providers"] {
		problem(w, 404, "feature_disabled", "Public provider research disabled")
		return false
	}
	return true
}
func (s *Server) publicRegistryProviderList(w http.ResponseWriter, r *http.Request) {
	if !s.registryProvidersEnabled(w, r) {
		return
	}
	f, e := parseRegistryProviderQuery(r, false)
	if e != nil {
		problem(w, 400, "invalid_registry_query", "Invalid provider research query")
		return
	}
	snapshot, e := s.registrySnapshot(r)
	if e != nil {
		s.fail(w, r, 503, "registry_unavailable", "Public provider research unavailable", e)
		return
	}
	all, _, facets := registryProviders(snapshot)
	providers := []registryProvider{}
	needle := strings.ToLower(f.Query)
	for _, provider := range all {
		if !strings.Contains(strings.ToLower(provider.ProviderID), needle) && !strings.Contains(strings.ToLower(provider.Name), needle) {
			continue
		}
		if f.Endpoint != "" && !slices.Contains(provider.SupportedEndpoints, f.Endpoint) {
			continue
		}
		providers = append(providers, provider)
	}
	sort.Slice(providers, func(i, j int) bool { return registryProviderLess(providers[i], providers[j], f) })
	total := len(providers)
	start := min(f.Offset, total)
	end := min(start+f.Limit, total)
	registryStaleHeader(w, snapshot.Sources)
	corekit.WriteManagedJSON(w, 200, map[string]any{"sources": snapshot.Sources, "method": registryProviderMethod, "warnings": snapshot.Warnings, "providers_enabled": true, "compare_enabled": s.current(r).Features["model_registry_compare"], "cost_comparison_enabled": s.current(r).Features["model_registry_cost_comparison"], "coding_benchmarks_enabled": s.current(r).Features["model_registry_coding_benchmarks"], "value_benchmarks_enabled": s.current(r).Features["model_registry_value_benchmarks"], "lifecycle_enabled": s.current(r).Features["model_registry_lifecycle"], "history_enabled": s.current(r).Features["model_registry_history"], "rss_enabled": s.current(r).Features["model_registry_rss"], "general_benchmarks_enabled": s.current(r).Features["model_registry_general_benchmarks"], "hub_enabled": s.current(r).Features["public_model_hub"], "docs_enabled": s.current(r).Features["docs_site"] && s.current(r).DocsSite.Base() != "", "docs_site_url": s.current(r).DocsSite.Base(), "total": total, "limit": f.Limit, "offset": f.Offset, "facets": facets, "providers": providers[start:end]})
}
func (s *Server) publicRegistryProviderDetail(w http.ResponseWriter, r *http.Request) {
	if !s.registryProvidersEnabled(w, r) {
		return
	}
	id := r.PathValue("id")
	if !registryProviderIDPattern.MatchString(id) {
		problem(w, 404, "not_found", "Research provider not found")
		return
	}
	f, e := parseRegistryProviderQuery(r, true)
	if e != nil {
		problem(w, 400, "invalid_registry_query", "Invalid provider offer query")
		return
	}
	snapshot, e := s.registrySnapshot(r)
	if e != nil {
		s.fail(w, r, 503, "registry_unavailable", "Public provider research unavailable", e)
		return
	}
	providers, rows, _ := registryProviders(snapshot)
	for _, provider := range providers {
		if provider.ID != id {
			continue
		}
		offers := []registryProviderRow{}
		needle := strings.ToLower(f.Query)
		for _, row := range rows[provider.ProviderID] {
			if !strings.Contains(strings.ToLower(row.ModelID), needle) && !strings.Contains(strings.ToLower(row.Offer.ID), needle) && !strings.Contains(strings.ToLower(row.Offer.Name), needle) {
				continue
			}
			if f.Endpoint != "" && !slices.Contains(row.Offer.SupportedEndpoints, f.Endpoint) {
				continue
			}
			offers = append(offers, row)
		}
		total := len(offers)
		start := min(f.Offset, total)
		end := min(start+f.Limit, total)
		registryStaleHeader(w, snapshot.Sources)
		corekit.WriteManagedJSON(w, 200, map[string]any{"sources": snapshot.Sources, "method": registryProviderMethod, "warnings": snapshot.Warnings, "providers_enabled": true, "compare_enabled": s.current(r).Features["model_registry_compare"], "cost_comparison_enabled": s.current(r).Features["model_registry_cost_comparison"], "coding_benchmarks_enabled": s.current(r).Features["model_registry_coding_benchmarks"], "value_benchmarks_enabled": s.current(r).Features["model_registry_value_benchmarks"], "lifecycle_enabled": s.current(r).Features["model_registry_lifecycle"], "history_enabled": s.current(r).Features["model_registry_history"], "rss_enabled": s.current(r).Features["model_registry_rss"], "general_benchmarks_enabled": s.current(r).Features["model_registry_general_benchmarks"], "hub_enabled": s.current(r).Features["public_model_hub"], "docs_enabled": s.current(r).Features["docs_site"] && s.current(r).DocsSite.Base() != "", "docs_site_url": s.current(r).DocsSite.Base(), "provider": provider, "total": total, "limit": f.Limit, "offset": f.Offset, "offers": offers[start:end]})
		return
	}
	problem(w, 404, "not_found", "Research provider not found")
}
