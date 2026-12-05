package gateway

import (
	"context"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"strconv"
	"time"
)

// defaultTopRequests is how many of the most expensive requests a
// valuation report lists unless top_requests says otherwise.
const defaultTopRequests = 10

func (s *Server) adminUsageValuation(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	c := s.current(r)
	if !c.Features["usage_valuation"] {
		problem(w, 404, "feature_disabled", "Usage valuation is disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Usage valuation unavailable", errNoStorage)
		return
	}
	session, _ := s.readSession(r)
	team, ok := recordedScope(w, r, s.current(r), session)
	if !ok {
		return
	}
	filter, ok := analyticsFilter(w, r, team)
	if !ok {
		return
	}
	if !s.applyUsageTagFilters(w, r, &filter, true) {
		return
	}
	offset := 0
	var err error
	if raw := r.URL.Query().Get("offset"); raw != "" {
		offset, err = strconv.Atoi(raw)
		if err != nil || offset < 0 || offset > 100000 {
			problem(w, 400, "invalid_offset", "Offset must be 0–100000")
			return
		}
	}
	if c.Features["cost_request_insights"] {
		// The cost per request and the most expensive requests:
		// top_requests of them, 10 by default.
		filter.TopRequests = defaultTopRequests
		if raw := r.URL.Query().Get("top_requests"); raw != "" {
			n, convErr := strconv.Atoi(raw)
			if convErr != nil || n < 1 || n > store.MaxValuationTopRequests {
				problem(w, 400, "invalid_top_requests", "top_requests must be 1–50")
				return
			}
			filter.TopRequests = n
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	filter.BudgetCharges = c.Features["budget_charge_reports"]
	filter.OriginBreakdown = filter.OriginBreakdown && featureOutputAllowed(r, evaltypes.EvaluationTracingFlag)
	report, err := s.store.UsageValuations(ctx, filter, offset, 50)
	if err != nil {
		s.failAs(w, r, "valuation_query_failed", 503, "storage_unavailable", "Usage valuation temporarily unavailable", err)
		return
	}
	if !c.Features["usage_tags"] {
		for i := range report.Items {
			report.Items[i].Tags = nil
		}
	}
	if !c.Features["attempt_charge_lines"] {
		// Flag off: valuations read exactly as before.
		for i := range report.Items {
			report.Items[i].Lines = nil
		}
	}
	if corekit.ScopedConsoleRole(session.Role) {
		for i := range report.Items {
			report.Items[i].Rate = nil
			for j := range report.Items[i].Lines {
				report.Items[i].Lines[j].Rate = nil
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	// Fx_display: the known amount converted for display, labelled with
	// the rate date; every *_usd field is unchanged.
	if display := s.fxDisplayFor(ctx, r); display != nil {
		out := struct {
			store.ValuationReport
			DisplayCurrency    *fxDisplay `json:"display_currency"`
			KnownAmountDisplay *string    `json:"known_amount_display,omitempty"`
		}{ValuationReport: report, DisplayCurrency: display}
		if report.KnownAmountUSD != nil {
			if v := convertUSD(*report.KnownAmountUSD, display); v != "" {
				out.KnownAmountDisplay = &v
			}
		}
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	_ = json.NewEncoder(w).Encode(report)
}

// adminChargeConsistency compares the budget charge and the valuation
// estimate of the authorized events per UTC window.
func (s *Server) adminChargeConsistency(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	c := s.current(r)
	if !c.Features["usage_valuation"] || !c.Features["budget_charge_reports"] {
		problem(w, 404, "feature_disabled", "Budget charge reports are disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Charge consistency unavailable", errNoStorage)
		return
	}
	session, _ := s.readSession(r)
	team, ok := recordedScope(w, r, s.current(r), session)
	if !ok {
		return
	}
	filter, ok := analyticsFilter(w, r, team)
	if !ok {
		return
	}
	if !s.applyUsageTagFilters(w, r, &filter, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	report, err := s.store.ChargeConsistency(ctx, filter, c.ChargeAccounting.ConsistencyToleranceUnits())
	if err != nil {
		s.failAs(w, r, "charge_consistency_query_failed", 503, "storage_unavailable", "Charge consistency temporarily unavailable", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	_ = json.NewEncoder(w).Encode(report)
}

// budgetChargeCSVHeader and budgetChargeCSV are the budget charge columns of
// a report export.
var budgetChargeCSVHeader = []string{"budget_charged_usd", "budget_charged", "budget_held"}

func budgetChargeCSV(b *store.BudgetChargeSummary) []string {
	if b == nil {
		return nil
	}
	return []string{b.ChargedUSD, strconv.FormatInt(b.Charged, 10), strconv.FormatInt(b.Held, 10)}
}
