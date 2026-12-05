package gateway

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/corekit"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const registryCompareMethod = "Selected original model/source facts; independently attributed base-rate, limit and date columns; optional literal-ID general ECI for published chat/completion modes; no combined-offer, workload or inference guarantee"

type registryCompareQuery struct {
	IDs               []string
	IncludeGeneralECI bool
}

func parseRegistryCompareQuery(r *http.Request) (registryCompareQuery, error) {
	out := registryCompareQuery{}
	q, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil {
		return out, e
	}
	for key, values := range q {
		if len(values) != 1 {
			return out, errors.New("duplicate comparison query")
		}
		switch key {
		case "models":
			if len(values[0]) > 401 {
				return out, errors.New("comparison selection too large")
			}
			seen := map[string]bool{}
			for _, id := range strings.Split(values[0], ",") {
				if !registryIDPattern.MatchString(id) || seen[id] {
					return out, errors.New("invalid comparison selection")
				}
				seen[id] = true
				out.IDs = append(out.IDs, id)
			}
		case "include_general_eci":
			if values[0] != "true" && values[0] != "false" {
				return out, errors.New("invalid benchmark selector")
			}
			out.IncludeGeneralECI = values[0] == "true"
		default:
			return out, errors.New("unknown comparison query")
		}
	}
	if len(out.IDs) < 1 || len(out.IDs) > 6 {
		return out, errors.New("comparison requires one to six unique models")
	}
	return out, nil
}

type registryECISource struct {
	Source      string    `json:"source"`
	SourceURL   string    `json:"source_url"`
	DataURL     string    `json:"data_url"`
	License     string    `json:"license"`
	LicenseURL  string    `json:"license_url"`
	Attribution string    `json:"attribution"`
	Method      string    `json:"method"`
	Window      string    `json:"window"`
	Unit        string    `json:"unit"`
	DataSHA256  string    `json:"data_sha256"`
	FetchedAt   time.Time `json:"fetched_at"`
	Stale       bool      `json:"stale"`
	Warnings    []string  `json:"warnings"`
}

func registryECIMetadata(source modelRankingsSnapshot) registryECISource {
	return registryECISource{Source: source.Source, SourceURL: source.SourceURL, DataURL: source.DataURL, License: source.License, LicenseURL: source.LicenseURL, Attribution: source.Attribution, Method: source.Method, Window: source.Window, Unit: source.Unit, DataSHA256: source.DataSHA256, FetchedAt: source.FetchedAt, Stale: source.Stale, Warnings: slices.Clone(source.Warnings)}
}

type registryECIResult struct {
	Status string        `json:"status"`
	Result *modelRanking `json:"result,omitempty"`
}
type registryComparedModel struct {
	Model      registryModel     `json:"model"`
	GeneralECI registryECIResult `json:"general_eci"`
}
type registryComparison struct {
	Sources                  []registrySource        `json:"sources"`
	Method                   string                  `json:"method"`
	Warnings                 []string                `json:"warnings"`
	GeneralBenchmarksEnabled bool                    `json:"general_benchmarks_enabled"`
	DocsEnabled              bool                    `json:"docs_enabled"`
	DocsURL                  string                  `json:"docs_site_url"`
	HubEnabled               bool                    `json:"hub_enabled"`
	LifecycleEnabled         bool                    `json:"lifecycle_enabled"`
	HistoryEnabled           bool                    `json:"history_enabled"`
	RSSEnabled               bool                    `json:"rss_enabled"`
	CodingBenchmarksEnabled  bool                    `json:"coding_benchmarks_enabled"`
	ValueBenchmarksEnabled   bool                    `json:"value_benchmarks_enabled"`
	CostComparisonEnabled    bool                    `json:"cost_comparison_enabled"`
	CompareEnabled           bool                    `json:"compare_enabled"`
	GeneralECIRequested      bool                    `json:"general_eci_requested"`
	GeneralECISource         *registryECISource      `json:"general_eci_source,omitempty"`
	Models                   []registryComparedModel `json:"models"`
}

func selectRegistryComparison(snapshot registryResearchSnapshot, query registryCompareQuery) (registryComparison, bool) {
	out := registryComparison{Sources: slices.Clone(snapshot.Sources), Method: registryCompareMethod, Warnings: append([]string{}, snapshot.Warnings...), CompareEnabled: true, GeneralECIRequested: query.IncludeGeneralECI, Models: []registryComparedModel{}}
	byID := map[string]registryModel{}
	for _, model := range snapshot.Models {
		byID[model.ID] = model
	}
	for _, id := range query.IDs {
		model, known := byID[id]
		if !known {
			return registryComparison{}, false
		}
		model = cloneRegistryModels([]registryModel{model})[0]
		model.MatchingOfferIDs = []string{}
		columns := registryColumns{}
		for _, offer := range model.Offers {
			model.MatchingOfferIDs = append(model.MatchingOfferIDs, offer.ID)
			registryOfferColumns(offer, columns)
		}
		model.Columns = &columns
		status := "not_requested"
		if query.IncludeGeneralECI {
			status = "not_applicable"
			if model.Mode == "chat" || model.Mode == "completion" {
				status = "unavailable"
			}
		}
		out.Models = append(out.Models, registryComparedModel{Model: model, GeneralECI: registryECIResult{Status: status}})
	}
	return out, true
}
func applyRegistryGeneralECI(out *registryComparison, source modelRankingsSnapshot) {
	metadata := registryECIMetadata(source)
	out.GeneralECISource = &metadata
	rows := map[string]modelRanking{}
	for _, row := range source.Models {
		rows[row.Model] = row
	}
	for i := range out.Models {
		model := &out.Models[i]
		if model.GeneralECI.Status != "unavailable" {
			continue
		}
		model.GeneralECI.Status = "unmatched"
		if row, known := rows[model.Model.ModelID]; known {
			copy := row
			model.GeneralECI.Status = "matched"
			model.GeneralECI.Result = &copy
		}
	}
	if source.Stale {
		out.Warnings = append(out.Warnings, "general_eci_refresh_failed")
	}
}
func (s *Server) publicRegistryCompare(w http.ResponseWriter, r *http.Request) {
	if !s.registryEnabled(w, r) {
		return
	}
	c := s.current(r)
	if !c.Features["model_registry_compare"] {
		problem(w, 404, "feature_disabled", "Public model comparison disabled")
		return
	}
	query, e := parseRegistryCompareQuery(r)
	if e != nil {
		problem(w, 400, "invalid_registry_query", "Comparison requires one to six unique ordered source IDs and an optional general ECI selector")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), c.ModelRegistry.Timeout())
	defer cancel()
	snapshot, e := s.registrySnapshotWithin(r, r.Context(), ctx)
	if e != nil {
		s.fail(w, r, 503, "registry_unavailable", "Public model comparison unavailable", e)
		return
	}
	out, known := selectRegistryComparison(snapshot, query)
	out.CostComparisonEnabled = c.Features["model_registry_cost_comparison"]
	out.GeneralBenchmarksEnabled = c.Features["model_registry_general_benchmarks"]
	out.DocsURL = c.DocsSite.Base()
	out.DocsEnabled = c.Features["docs_site"] && out.DocsURL != ""
	out.HubEnabled = c.Features["public_model_hub"]
	out.LifecycleEnabled = c.Features["model_registry_lifecycle"]
	out.HistoryEnabled = c.Features["model_registry_history"]
	out.RSSEnabled = c.Features["model_registry_rss"]
	out.CodingBenchmarksEnabled = c.Features["model_registry_coding_benchmarks"]
	out.ValueBenchmarksEnabled = c.Features["model_registry_value_benchmarks"]
	if !known {
		problem(w, 404, "not_found", "One or more research models were not found")
		return
	}
	needsECI := false
	for _, model := range out.Models {
		needsECI = needsECI || model.GeneralECI.Status == "unavailable"
	}
	if needsECI {
		epochCtx, stop := context.WithTimeout(ctx, c.ModelRankings.Timeout())
		source, e := s.lookupModelRankings(r.Context(), epochCtx, c.ModelRankings.Timeout(), c.ModelRankings.TTL())
		stop()
		if r.Context().Err() != nil {
			s.fail(w, r, 503, "comparison_cancelled", "Public comparison cancelled", r.Context().Err())
			return
		}
		if e != nil {
			out.Warnings = append(out.Warnings, "general_eci_unavailable")
		} else {
			applyRegistryGeneralECI(&out, source)
		}
	}
	if r.Context().Err() != nil {
		s.fail(w, r, 503, "comparison_cancelled", "Public comparison cancelled", r.Context().Err())
		return
	}
	registryStaleHeader(w, out.Sources)
	if out.GeneralECISource != nil && out.GeneralECISource.Stale {
		w.Header().Set("Warning", `110 - "Response is stale"`)
	}
	corekit.WriteManagedJSON(w, 200, out)
}
