package gateway

import (
	"bytes"
	"encoding/csv"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

// Export the same bounded top-dimension report as the UI. It is deliberately
// not a complete usage dump, and never claims financial or token completeness.
func (s *Server) analyticsExport(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	if !s.current(r).Features["analytics_export"] {
		problem(w, 404, "feature_disabled", "Analytics export is disabled")
		return
	}
	report, filter, ok := s.loadAnalytics(w, r)
	if !ok {
		return
	}
	if report.ReadStore != nil {
		// The export follows the view's store; the CSV has no column for it.
		w.Header().Set("X-Analytics-Read-Store", report.ReadStore.Source)
	}
	current, previous := make([]string, 3), make([]string, 3)
	if s.current(r).Features["usage_valuation"] && featureOutputAllowed(r, "usage_valuation") {
		ctx, cancel := s.adminStoreContext(r.Context(), usageQueryTimeout)
		defer cancel()
		loadSpend := func(f store.Filter, cells []string) error {
			amount, estimated, share, err := s.store.ValuationSpend(ctx, f)
			for i, value := range []*string{amount, estimated, share} {
				if value != nil {
					cells[i] = *value
				}
			}
			return err
		}
		err := loadSpend(filter, current)
		if err == nil && report.PreviousSummary != nil {
			filter.From, filter.To = filter.From.Add(-filter.To.Sub(filter.From)), filter.From
			err = loadSpend(filter, previous)
		}
		if err != nil {
			s.failAs(w, r, "valuation_export_failed", 503, "storage_unavailable", "Usage valuation temporarily unavailable", err)
			return
		}
	}
	var buf bytes.Buffer
	writer := csv.NewWriter(&buf)
	_ = writer.Write([]string{"from", "to", "period", "dimension", "name", "requests", "errors", "input_tokens", "output_tokens", "token_reports", "average_latency_ms", "p95_latency_ms", "measurement_note", "calls", "cost_usd", "estimated_cost_usd", "estimated_share"})
	number := func(n int64) string { return strconv.FormatInt(n, 10) }
	from, to := report.From.UTC().Format(time.RFC3339Nano), report.To.UTC().Format(time.RFC3339Nano)
	summary := func(period, start, end string, value store.Summary, costs []string) {
		_ = writer.Write(append([]string{start, end, period, "summary", "all", number(value.Requests), number(value.Errors), number(value.InputTokens), number(value.OutputTokens), number(value.TokenReports), strconv.FormatFloat(value.AverageLatencyMS, 'g', -1, 64), p95(value.P95LatencyMS, value.P95Unavailable), "Persisted reported usage only; missing reports do not mean zero usage", number(value.Calls)}, costs...))
	}
	summary("current", from, to, report.Summary, current)
	if report.PreviousSummary != nil {
		duration := report.To.Sub(report.From)
		summary("previous", report.From.Add(-duration).UTC().Format(time.RFC3339Nano), from, *report.PreviousSummary, previous)
	}
	groups := []struct {
		name  string
		items []store.Breakdown
	}{{"model", report.ByModel}, {"provider", report.ByProvider}, {"principal", report.ByPrincipal}, {"team", report.ByTeam}, {"key", report.ByKey}, {"operation", report.ByOperation}, {"http_status", report.ByStatus}}
	if report.TagDimension != "" {
		groups = append(groups, struct {
			name  string
			items []store.Breakdown
		}{"tag:" + report.TagDimension, report.ByTag})
	}
	for _, group := range groups {
		for _, item := range group.items {
			_ = writer.Write([]string{from, to, "current", group.name, csvCell(item.Name), number(item.Requests), number(item.Errors), number(item.InputTokens), number(item.OutputTokens), number(item.TokenReports), strconv.FormatFloat(item.AverageLatencyMS, 'g', -1, 64), p95(item.P95LatencyMS, item.P95Unavailable), "Bounded top dimensions; reported tokens only; latency measures persisted gateway duration", number(item.Calls), "", "", ""})
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		s.fail(w, r, 500, "export_failed", "Cannot create analytics export", err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="m7gtw-analytics-summary.csv"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Analytics-Dimension-Limit", strconv.Itoa(report.DimensionLimit))
	w.Header().Set("X-Analytics-Bucket-Seconds", strconv.Itoa(report.BucketSeconds))
	w.Header().Set("X-Analytics-Truncated-Dimensions", strings.Join(report.TruncatedDimensions, ","))
	w.Header().Set("X-Analytics-Export-Scope", "summary-and-top-dimensions")
	_, _ = w.Write(buf.Bytes())
}

// p95 leaves the cell empty when the value came from rollups, where a
// percentile cannot be merged; an empty cell is not a zero latency.
func p95(v float64, unavailable bool) string {
	if unavailable {
		return ""
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}
