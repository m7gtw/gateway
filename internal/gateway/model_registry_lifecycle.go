package gateway

import (
	"context"
	"github.com/m7gtw/gateway/internal/corekit"
	"net/http"
	"sort"
	"time"
)

const lifecycleMethod = "Current original published deprecation dates, source links and replacement labels. Status compares the declared UTC date with this source capture date; a passed date is not proof a provider is unavailable. Missing dates remain unknown; no replacement or capability is inferred."

type registryLifecycleRow struct {
	Offer  registryOffer `json:"offer"`
	Status string        `json:"status"`
}
type registryLifecycleResponse struct {
	Sources                  []registrySource       `json:"sources"`
	Method                   string                 `json:"method"`
	Warnings                 []string               `json:"warnings"`
	AsOf                     time.Time              `json:"as_of"`
	GeneralBenchmarksEnabled bool                   `json:"general_benchmarks_enabled"`
	DocsEnabled              bool                   `json:"docs_enabled"`
	DocsURL                  string                 `json:"docs_site_url"`
	HubEnabled               bool                   `json:"hub_enabled"`
	LifecycleEnabled         bool                   `json:"lifecycle_enabled"`
	HistoryEnabled           bool                   `json:"history_enabled"`
	RSSEnabled               bool                   `json:"rss_enabled"`
	Total                    int                    `json:"total"`
	Limit                    int                    `json:"limit"`
	Offset                   int                    `json:"offset"`
	Rows                     []registryLifecycleRow `json:"rows"`
}

func projectRegistryLifecycle(snapshot registryResearchSnapshot, q registryHistoryQuery) registryLifecycleResponse {
	out := registryLifecycleResponse{Sources: snapshot.Sources, Method: lifecycleMethod, Warnings: append([]string{}, snapshot.Warnings...), Limit: q.Limit, Offset: q.Offset, Rows: []registryLifecycleRow{}}
	for _, source := range snapshot.Sources {
		if source.Source == "cost_map" {
			out.AsOf = source.FetchedAt
			break
		}
	}
	for _, m := range snapshot.Models {
		for _, o := range m.Offers {
			declared := o.DeprecationDate != "" || o.DeprecationURL != ""
			replacement := o.SuccessorModel != ""
			if !declared && !replacement || q.State == "declared" && !declared || q.State == "replacement" && !replacement || !historyOfferMatches(&o, q) {
				continue
			}
			status := "date_unpublished"
			if o.DeprecationDate != "" {
				status = "scheduled"
				if o.DeprecationDate <= out.AsOf.UTC().Format("2006-01-02") {
					status = "effective_date_passed"
				}
			}
			out.Rows = append(out.Rows, registryLifecycleRow{o, status})
		}
	}
	sort.Slice(out.Rows, func(i, j int) bool { return out.Rows[i].Offer.ID < out.Rows[j].Offer.ID })
	out.Total = len(out.Rows)
	start := min(q.Offset, out.Total)
	end := min(start+q.Limit, out.Total)
	out.Rows = out.Rows[start:end]
	out.Warnings = append(out.Warnings, "source_declared_date_not_confirmed_provider_availability", "replacement_label_not_inference_or_migration_authority")
	return out
}
func (s *Server) publicRegistryLifecycle(w http.ResponseWriter, r *http.Request) {
	c := s.current(r)
	if !c.Features["model_registry"] || !c.Features["model_registry_lifecycle"] {
		problem(w, 404, "feature_disabled", "Model lifecycle publication is disabled")
		return
	}
	q, e := parseRegistryHistoryQuery(r, true)
	if e != nil {
		problem(w, 400, "invalid_lifecycle_query", "Invalid lifecycle filters or pagination")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), c.ModelRegistry.Timeout())
	defer cancel()
	snapshot, e := s.registrySnapshotWithin(r, r.Context(), ctx)
	if e != nil {
		s.fail(w, r, 503, "lifecycle_unavailable", "Published lifecycle source unavailable", e)
		return
	}
	out := projectRegistryLifecycle(snapshot, q)
	out.GeneralBenchmarksEnabled = c.Features["model_registry_general_benchmarks"]
	out.DocsURL = c.DocsSite.Base()
	out.DocsEnabled = c.Features["docs_site"] && out.DocsURL != ""
	out.HubEnabled = c.Features["public_model_hub"]
	out.LifecycleEnabled = c.Features["model_registry_lifecycle"]
	out.HistoryEnabled = c.Features["model_registry_history"]
	out.RSSEnabled = c.Features["model_registry_rss"]
	if e := r.Context().Err(); e != nil {
		s.fail(w, r, 503, "lifecycle_unavailable", "Request canceled", e)
		return
	}
	registryStaleHeader(w, out.Sources)
	corekit.WriteManagedJSON(w, 200, out)
}
