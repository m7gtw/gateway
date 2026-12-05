package gateway

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/corekit"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const registryQualityMethod = "Original general Epoch Capabilities Index points, source credible intervals and global ranks; filtering does not rerank or join private aliases, local usage or model-catalog labels. Source organization and dates retain their published meaning, not evaluation recency or inferred sampling."

type registryQualityQuery struct {
	Q, Organization string
	Limit, Offset   int
}

func parseRegistryQualityQuery(r *http.Request) (registryQualityQuery, error) {
	out := registryQualityQuery{Limit: 50}
	bad := func() (registryQualityQuery, error) { return out, errors.New("invalid public quality query") }
	q, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil {
		return bad()
	}
	for key, v := range q {
		if len(v) != 1 {
			return bad()
		}
		switch key {
		case "q":
			if len(v[0]) > 256 || !rankingText(v[0], false) {
				return bad()
			}
			out.Q = v[0]
		case "organization":
			if !rankingText(v[0], true) {
				return bad()
			}
			out.Organization = v[0]
		case "limit", "offset":
			n, e := strconv.Atoi(v[0])
			if e != nil || strconv.Itoa(n) != v[0] {
				return bad()
			}
			if key == "limit" {
				out.Limit = n
			} else {
				out.Offset = n
			}
		default:
			return bad()
		}
	}
	if out.Limit < 1 || out.Limit > 200 || out.Offset < 0 || out.Offset > 10000 {
		return bad()
	}
	return out, nil
}

type registryQualityFacets struct {
	Organizations []string `json:"organizations"`
}
type registryQualityResponse struct {
	Source                   registryECISource     `json:"source"`
	Method                   string                `json:"method"`
	Warnings                 []string              `json:"warnings"`
	Facets                   registryQualityFacets `json:"facets"`
	Total                    int                   `json:"total"`
	Limit                    int                   `json:"limit"`
	Offset                   int                   `json:"offset"`
	Rows                     []modelRanking        `json:"rows"`
	GeneralBenchmarksEnabled bool                  `json:"general_benchmarks_enabled"`
	DocsEnabled              bool                  `json:"docs_enabled"`
	DocsURL                  string                `json:"docs_site_url"`
	HubEnabled               bool                  `json:"hub_enabled"`
	ProvidersEnabled         bool                  `json:"providers_enabled"`
	CompareEnabled           bool                  `json:"compare_enabled"`
	CostComparisonEnabled    bool                  `json:"cost_comparison_enabled"`
	CodingBenchmarksEnabled  bool                  `json:"coding_benchmarks_enabled"`
	ValueBenchmarksEnabled   bool                  `json:"value_benchmarks_enabled"`
	LifecycleEnabled         bool                  `json:"lifecycle_enabled"`
	HistoryEnabled           bool                  `json:"history_enabled"`
	RSSEnabled               bool                  `json:"rss_enabled"`
}

func projectRegistryQuality(snapshot modelRankingsSnapshot, q registryQualityQuery) registryQualityResponse {
	out := registryQualityResponse{Source: registryECIMetadata(snapshot), Method: registryQualityMethod, Warnings: append(slices.Clone(snapshot.Warnings), "original_global_ranks_preserved_after_filtering", "unpublished_organization_and_sampling_remain_unknown"), Facets: registryQualityFacets{Organizations: []string{}}, Limit: q.Limit, Offset: q.Offset, Rows: []modelRanking{}}
	seen := map[string]bool{}
	for _, row := range snapshot.Models {
		if row.Organization != "" && !seen[row.Organization] {
			seen[row.Organization] = true
			out.Facets.Organizations = append(out.Facets.Organizations, row.Organization)
		}
		if q.Organization != "" && row.Organization != q.Organization {
			continue
		}
		if q.Q != "" && !strings.Contains(strings.ToLower(row.Model+" "+row.Name+" "+row.Organization), strings.ToLower(q.Q)) {
			continue
		}
		out.Rows = append(out.Rows, row)
	}
	sort.Strings(out.Facets.Organizations)
	out.Total = len(out.Rows)
	start := min(q.Offset, out.Total)
	end := min(start+q.Limit, out.Total)
	out.Rows = out.Rows[start:end]
	return out
}
func (s *Server) publicRegistryQuality(w http.ResponseWriter, r *http.Request) {
	c := s.current(r)
	if !c.Features["model_registry"] || !c.Features["model_registry_general_benchmarks"] {
		problem(w, 404, "feature_disabled", "Public general benchmarks are disabled")
		return
	}
	q, e := parseRegistryQualityQuery(r)
	if e != nil {
		problem(w, 400, "invalid_quality_query", "Invalid quality filters or pagination")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), c.ModelRegistry.Timeout())
	defer cancel()
	if e := r.Context().Err(); e != nil {
		s.fail(w, r, 503, "quality_cancelled", "Public quality request canceled", e)
		return
	}
	select {
	case s.heavyLimit <- struct{}{}:
		defer func() { <-s.heavyLimit }()
	case <-ctx.Done():
		s.fail(w, r, 503, "quality_unavailable", "Public quality source budget exhausted", ctx.Err())
		return
	default:
		// gateway:problem-policy bounded operation capacity is exhausted
		problem(w, 503, "busy", "Public quality capacity is exhausted")
		return
	}
	if e := r.Context().Err(); e != nil {
		s.fail(w, r, 503, "quality_cancelled", "Public quality request canceled", e)
		return
	}
	snapshot, e := s.lookupModelRankings(r.Context(), ctx, c.ModelRegistry.Timeout(), c.ModelRegistry.TTL())
	if e != nil {
		s.fail(w, r, 503, "quality_unavailable", "Original general benchmark source unavailable", e)
		return
	}
	out := projectRegistryQuality(snapshot, q)
	out.GeneralBenchmarksEnabled = c.Features["model_registry_general_benchmarks"]
	out.DocsURL = c.DocsSite.Base()
	out.DocsEnabled = c.Features["docs_site"] && out.DocsURL != ""
	out.HubEnabled = c.Features["public_model_hub"]
	out.ProvidersEnabled = c.Features["model_registry_providers"]
	out.CompareEnabled = c.Features["model_registry_compare"]
	out.CostComparisonEnabled = c.Features["model_registry_cost_comparison"]
	out.CodingBenchmarksEnabled = c.Features["model_registry_coding_benchmarks"]
	out.ValueBenchmarksEnabled = c.Features["model_registry_value_benchmarks"]
	out.LifecycleEnabled = c.Features["model_registry_lifecycle"]
	out.HistoryEnabled = c.Features["model_registry_history"]
	out.RSSEnabled = c.Features["model_registry_rss"]
	if e := r.Context().Err(); e != nil {
		s.fail(w, r, 503, "quality_cancelled", "Public quality request canceled", e)
		return
	}
	if snapshot.Stale {
		w.Header().Set("Warning", `110 - "Response is stale"`)
	}
	corekit.WriteManagedJSON(w, 200, out)
}
