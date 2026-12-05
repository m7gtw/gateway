package gateway

import (
	"errors"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
)

var registryFilterFeatures = map[string]string{"tools": "supports_function_calling", "json": "supports_response_schema", "reasoning": "supports_reasoning", "cache": "supports_prompt_caching"}
var registryPriceColumns = map[string]string{"input_price": "input_cost_per_token", "output_price": "output_cost_per_token", "cache_read_price": "cache_read_input_token_cost", "cache_write_price": "cache_creation_input_token_cost"}
var registrySortColumns = []string{"model", "release", "input_limit", "output_limit", "input_price", "output_price", "cache_read_price", "cache_write_price"}

type registryMetric struct {
	Value     string `json:"value"`
	OfferID   string `json:"offer_id"`
	Provider  string `json:"provider"`
	Parameter string `json:"parameter"`
	Unit      string `json:"unit"`
	Source    string `json:"source"`
	Currency  string `json:"currency,omitempty"`
}
type registryColumns map[string]registryMetric
type registryFacets struct {
	Providers        []string `json:"providers"`
	Modes            []string `json:"modes"`
	InputModalities  []string `json:"input_modalities"`
	OutputModalities []string `json:"output_modalities"`
}

func emptyRegistryFacets() registryFacets {
	return registryFacets{Providers: []string{}, Modes: []string{}, InputModalities: []string{}, OutputModalities: []string{}}
}

type registryFilters struct {
	Query                        string
	Limit, Offset                int
	Provider, Mode               string
	Input                        []string
	Output                       string
	MinInput, MinOutput          *int64
	Features                     map[string]bool
	ZeroUSD                      *bool
	Deprecation, Sort, Direction string
}

func registryListQuery(r *http.Request, enabled bool) (registryFilters, error) {
	f := registryFilters{Limit: 50, Sort: "model", Direction: "asc", Features: map[string]bool{}}
	q, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil {
		return f, e
	}
	basic := url.Values{}
	for key, values := range q {
		if len(values) != 1 {
			return f, errors.New("duplicate registry query")
		}
		if slices.Contains([]string{"q", "limit", "offset"}, key) {
			basic[key] = values
			continue
		}
		if !enabled {
			return f, errors.New("registry filters disabled")
		}
		value := values[0]
		switch key {
		case "provider", "mode":
			if !rankingText(value, true) || len(value) > 4096 {
				return f, errors.New("invalid registry label filter")
			}
			if key == "provider" {
				f.Provider = value
			} else {
				f.Mode = value
			}
		case "input_modalities":
			parts := strings.Split(value, ",")
			if len(parts) < 1 || len(parts) > 8 {
				return f, errors.New("invalid input modality filter")
			}
			for _, part := range parts {
				if !rankingText(part, true) || len(part) > 64 || slices.Contains(f.Input, part) {
					return f, errors.New("invalid input modality filter")
				}
				f.Input = append(f.Input, part)
			}
		case "output_modality":
			if !rankingText(value, true) || len(value) > 64 {
				return f, errors.New("invalid output modality filter")
			}
			f.Output = value
		case "min_input_tokens", "min_output_tokens":
			n, e := strconv.ParseInt(value, 10, 64)
			if e != nil || n < 0 || n > registrySafeInteger || strconv.FormatInt(n, 10) != value {
				return f, errors.New("invalid named token limit")
			}
			if key == "min_input_tokens" {
				f.MinInput = &n
			} else {
				f.MinOutput = &n
			}
		case "tools", "json", "reasoning", "cache", "zero_listed_price":
			if value != "true" && value != "false" {
				return f, errors.New("invalid published boolean filter")
			}
			b := value == "true"
			if key == "zero_listed_price" {
				f.ZeroUSD = &b
			} else {
				f.Features[key] = b
			}
		case "deprecation":
			if value != "published" && value != "unknown" {
				return f, errors.New("invalid deprecation metadata filter")
			}
			f.Deprecation = value
		case "sort":
			if !slices.Contains(registrySortColumns, value) {
				return f, errors.New("invalid registry sort")
			}
			f.Sort = value
		case "direction":
			if value != "asc" && value != "desc" {
				return f, errors.New("invalid registry sort direction")
			}
			f.Direction = value
		default:
			return f, errors.New("unknown registry query")
		}
	}
	copy := r.Clone(r.Context())
	u := *r.URL
	u.RawQuery = basic.Encode()
	copy.URL = &u
	f.Query, f.Limit, f.Offset, e = registryQuery(copy, false)
	return f, e
}
func registryOfferMatches(m registryModel, o registryOffer, f registryFilters) bool {
	needle := strings.ToLower(f.Query)
	if !strings.Contains(strings.ToLower(m.Name), needle) && !strings.Contains(strings.ToLower(m.ModelID), needle) && !strings.Contains(strings.ToLower(o.ID), needle) && !strings.Contains(strings.ToLower(o.Provider), needle) {
		return false
	}
	if f.Provider != "" && o.Provider != f.Provider || f.Mode != "" && o.Mode != f.Mode {
		return false
	}
	for _, modality := range f.Input {
		if !slices.Contains(o.InputModalities, modality) {
			return false
		}
	}
	if f.Output != "" && !slices.Contains(o.OutputModalities, f.Output) {
		return false
	}
	for field, minimum := range map[string]*int64{"max_input_tokens": f.MinInput, "max_output_tokens": f.MinOutput} {
		if minimum != nil {
			actual, known := o.Limits[field]
			if !known || actual < *minimum {
				return false
			}
		}
	}
	for key, wanted := range f.Features {
		actual, known := o.Features[registryFilterFeatures[key]]
		if !known || actual != wanted {
			return false
		}
	}
	if f.ZeroUSD != nil {
		known, zero := false, false
		for _, p := range o.Prices {
			if p.Currency != "USD" {
				continue
			}
			value, valid := registryComparableAmount(p.Amount)
			if !valid {
				continue
			}
			known = true
			zero = zero || value.Sign() == 0
		}
		if !known || zero != *f.ZeroUSD {
			return false
		}
	}
	if f.Deprecation == "published" && o.DeprecationDate == "" || f.Deprecation == "unknown" && o.DeprecationDate != "" {
		return false
	}
	return true
}
func registryComparableAmount(value string) (*big.Rat, bool) {
	if len(value) > 1024 || !registryJSONNumber.MatchString(value) {
		return nil, false
	}
	n, ok := new(big.Rat).SetString(value)
	return n, ok && n.Sign() >= 0 && n.Num().BitLen() <= 2048 && n.Denom().BitLen() <= 2048
}
func registryMetricTie(a, b registryMetric) bool {
	if a.Provider != b.Provider {
		return a.Provider < b.Provider
	}
	return a.OfferID < b.OfferID
}
func registryOfferColumns(o registryOffer, columns registryColumns) {
	for column, parameter := range map[string]string{"input_limit": "max_input_tokens", "output_limit": "max_output_tokens"} {
		if value, known := o.Limits[parameter]; known {
			candidate := registryMetric{Value: strconv.FormatInt(value, 10), OfferID: o.ID, Provider: o.Provider, Parameter: parameter, Unit: "tokens", Source: "cost_map"}
			current, exists := columns[column]
			if !exists || compareRegistryMetric(candidate, current) > 0 || compareRegistryMetric(candidate, current) == 0 && registryMetricTie(candidate, current) {
				columns[column] = candidate
			}
		}
	}
	if o.MetadataSource == "modelsdev" && o.ReleaseDate != "" {
		candidate := registryMetric{Value: o.ReleaseDate, OfferID: o.ID, Provider: o.Provider, Parameter: "release_date", Unit: "date", Source: "modelsdev"}
		current, exists := columns["release"]
		if !exists || candidate.Value > current.Value || candidate.Value == current.Value && registryMetricTie(candidate, current) {
			columns["release"] = candidate
		}
	}
	for column, parameter := range registryPriceColumns {
		for _, price := range o.Prices {
			if price.Parameter != parameter || price.Currency != "USD" || price.Unit != "per_token" || price.Condition != "" {
				continue
			}
			if _, valid := registryComparableAmount(price.Amount); !valid {
				continue
			}
			candidate := registryMetric{Value: price.Amount, OfferID: o.ID, Provider: o.Provider, Parameter: parameter, Unit: "per_token", Source: "cost_map", Currency: "USD"}
			current, exists := columns[column]
			if !exists || compareRegistryMetric(candidate, current) < 0 || compareRegistryMetric(candidate, current) == 0 && registryMetricTie(candidate, current) {
				columns[column] = candidate
			}
		}
	}
}
func compareRegistryMetric(a, b registryMetric) int {
	if a.Unit == "date" {
		return strings.Compare(a.Value, b.Value)
	}
	left, _ := new(big.Rat).SetString(a.Value)
	right, _ := new(big.Rat).SetString(b.Value)
	return left.Cmp(right)
}
func registryModelLess(a, b registryModel, sortColumn, direction string) bool {
	if sortColumn != "model" {
		left, lknown := (*a.Columns)[sortColumn]
		right, rknown := (*b.Columns)[sortColumn]
		if lknown != rknown {
			return lknown
		}
		if lknown {
			comparison := compareRegistryMetric(left, right)
			if comparison != 0 {
				if direction == "desc" {
					return comparison > 0
				}
				return comparison < 0
			}
		}
	}
	comparison := strings.Compare(a.ModelID, b.ModelID)
	if comparison == 0 {
		comparison = strings.Compare(a.ID, b.ID)
	}
	if sortColumn == "model" && direction == "desc" {
		return comparison > 0
	}
	return comparison < 0
}
func filterRegistryModels(models []registryModel, f registryFilters, enabled bool) ([]registryModel, registryFacets) {
	facets := emptyRegistryFacets()
	sets := map[string]map[string]bool{"providers": {}, "modes": {}, "input": {}, "output": {}}
	out := []registryModel{}
	for _, m := range models {
		matching := []string{}
		columns := registryColumns{}
		for _, o := range m.Offers {
			if enabled {
				sets["providers"][o.Provider] = true
				if o.Mode != "" {
					sets["modes"][o.Mode] = true
				}
				for _, v := range o.InputModalities {
					sets["input"][v] = true
				}
				for _, v := range o.OutputModalities {
					sets["output"][v] = true
				}
			}
			if registryOfferMatches(m, o, f) {
				matching = append(matching, o.ID)
				if enabled {
					registryOfferColumns(o, columns)
				}
			}
		}
		if len(matching) > 0 {
			if enabled {
				m.MatchingOfferIDs = matching
				m.Columns = &columns
			}
			out = append(out, m)
		}
	}
	if enabled {
		facets.Providers = slices.Sorted(maps.Keys(sets["providers"]))
		facets.Modes = slices.Sorted(maps.Keys(sets["modes"]))
		facets.InputModalities = slices.Sorted(maps.Keys(sets["input"]))
		facets.OutputModalities = slices.Sorted(maps.Keys(sets["output"]))
		sort.Slice(out, func(i, j int) bool { return registryModelLess(out[i], out[j], f.Sort, f.Direction) })
	}
	return out, facets
}
