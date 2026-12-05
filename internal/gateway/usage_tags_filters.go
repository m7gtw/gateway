package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"net/url"
)

func (s *Server) applyUsageTagFilters(w http.ResponseWriter, r *http.Request, f *store.Filter, allowDimension bool) bool {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		problem(w, 400, "invalid_filter", "Invalid query encoding")
		return false
	}
	if len(q["tags"]) == 0 && len(q["tag_dimension"]) == 0 {
		return true
	}
	if !s.current(r).Features["usage_tags"] {
		problem(w, 404, "feature_disabled", "Usage tag filters are disabled")
		return false
	}
	if len(q["tags"]) > 1 || len(q["tag_dimension"]) > 1 {
		problem(w, 400, "invalid_tags", "Tag filters must be single exact values")
		return false
	}
	if len(q["tags"]) == 1 {
		tags, err := config.ParseUsageTags([]byte(q.Get("tags")), config.MaxUsageTagFilters)
		if err != nil {
			problem(w, 400, "invalid_tags", "Tag filter requires up to four exact ASCII slug pairs")
			return false
		}
		f.Tags = tags
	}
	if len(q["tag_dimension"]) == 1 {
		dimension := q.Get("tag_dimension")
		if !allowDimension || !config.ValidUsageTagToken(dimension) {
			problem(w, 400, "invalid_tag_dimension", "This operation requires a valid supported tag dimension")
			return false
		}
		f.TagDimension = dimension
	}
	// Historical filter values intentionally are not checked against today's enum.
	return true
}
func (s *Server) projectUsageTags(r *http.Request, events []store.UsageEvent) {
	if !s.current(r).Features["usage_tags"] {
		for i := range events {
			events[i].Tags = nil
		}
	}
	// The origin is shown with evaluation_tracing, for teams
	// whose plan includes it (as on the journey): otherwise a row reads as
	// it did before the column.
	shown := map[string]bool{}
	for i := range events {
		if events[i].Origin == "" {
			continue
		}
		on, ok := shown[events[i].Team]
		if !ok {
			on = s.sessionTracing(r, events[i].Team)
			shown[events[i].Team] = on
		}
		if !on {
			events[i].Origin = ""
		}
	}
}
