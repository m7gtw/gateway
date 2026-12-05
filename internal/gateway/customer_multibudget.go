package gateway

import (
	"math/big"
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Customer portal additions: budget windows, usage by model and
// member search and sort.

// customerUsageGroups are the groupings of GET /customer-portal/usage.
var customerUsageGroups = map[string]bool{"org": true, "team": true, "member": true, "day": true, "model": true, "day,model": true}

// customerWindowsAllowed checks a write's budget windows against the flags
// that enforce them, so a stored window is never silently unenforced:
// several windows need customer_budget_windows, and each period its own
// flag.
func (s *Server) customerWindowsAllowed(w http.ResponseWriter, r *http.Request, windows []store.CustomerBudgetWindow) bool {
	c := s.current(r)
	if len(windows) > 1 && !c.Features["customer_budget_windows"] {
		problem(w, 422, "feature_disabled", "More than one budget window needs customer_budget_windows")
		return false
	}
	if len(windows) > store.MaxCustomerBudgetWindows {
		problem(w, 422, "invalid_customer", "budgets holds at most four windows with distinct periods")
		return false
	}
	for _, win := range windows {
		if win.BudgetPeriod != "" && !customerPeriodAllowed(c, win.BudgetPeriod) {
			problem(w, 422, "feature_disabled", "week, quarter and year need calendar_budget_periods; lifetime needs lifetime_budget_limits")
			return false
		}
	}
	return true
}

// customerOverridePeriodAllowed checks the window an override names.
func (s *Server) customerOverridePeriodAllowed(w http.ResponseWriter, r *http.Request, period string) bool {
	if period == "" {
		return true
	}
	if !config.ValidQuotaBudgetPeriod(period) {
		problem(w, 422, "invalid_customer", "budget_period must be day, week, month, quarter, year or lifetime")
		return false
	}
	if !customerPeriodAllowed(s.current(r), period) {
		problem(w, 422, "feature_disabled", "week, quarter and year need calendar_budget_periods; lifetime needs lifetime_budget_limits")
		return false
	}
	return true
}

// customerUtilization is the largest committed share of a level's effective
// windows (committed / budget), and false when it has no budget.
func customerUtilization(v store.CustomerRecord) (*big.Rat, bool) {
	if v.Effective == nil {
		return nil, false
	}
	var top *big.Rat
	for _, win := range v.Effective.Windows {
		budget, ok := new(big.Rat).SetString(win.BudgetUSD)
		committed, ok2 := new(big.Rat).SetString(win.CommittedUSD)
		if !ok || !ok2 || budget.Sign() <= 0 {
			continue
		}
		share := committed.Quo(committed, budget)
		if top == nil || share.Cmp(top) > 0 {
			top = share
		}
	}
	return top, top != nil
}

// customerMoney reads a decimal USD string; false when it is absent.
func customerMoney(v string) (*big.Rat, bool) {
	if v == "" {
		return nil, false
	}
	return new(big.Rat).SetString(v)
}

// customerMemberView filters an organization's members by a
// case-insensitive substring of their ID or name and sorts them by ID
// (default), name, budget (the first effective window's ceiling), committed
// spend of that window, or utilization (the fullest window). Members
// without the sorted value (no budget) come last in either order; ties
// keep the ID order. It reports false for an invalid query.
func customerMemberView(members []store.CustomerRecord, q, by, order string) ([]store.CustomerRecord, bool) {
	if by == "" {
		by = "id"
	}
	if order == "" {
		order = "asc"
	}
	if utf8.RuneCountInString(q) > 120 || !utf8.ValidString(q) || order != "asc" && order != "desc" {
		return nil, false
	}
	switch by {
	case "id", "name", "budget", "committed", "utilization":
	default:
		return nil, false
	}
	out := make([]store.CustomerRecord, 0, len(members))
	needle := strings.ToLower(strings.TrimSpace(q))
	for _, m := range members {
		if needle == "" || strings.Contains(strings.ToLower(m.ID), needle) || strings.Contains(strings.ToLower(m.Name), needle) {
			out = append(out, m)
		}
	}
	if by == "id" && order == "asc" {
		return out, true
	}
	value := func(m store.CustomerRecord) (*big.Rat, bool) {
		switch by {
		case "budget":
			if m.Effective == nil {
				return nil, false
			}
			return customerMoney(m.Effective.BudgetUSD)
		case "committed":
			if m.Effective == nil {
				return nil, false
			}
			return customerMoney(m.Effective.CommittedUSD)
		}
		return customerUtilization(m)
	}
	desc := order == "desc"
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		switch by {
		case "id":
			return a.ID > b.ID
		case "name":
			an, bn := strings.ToLower(a.Name), strings.ToLower(b.Name)
			if an == bn {
				return false
			}
			// Unnamed members last in either order.
			if an == "" || bn == "" {
				return bn == ""
			}
			return (an < bn) != desc
		}
		av, aok := value(a)
		bv, bok := value(b)
		if !aok || !bok {
			return aok && !bok
		}
		if c := av.Cmp(bv); c != 0 {
			return (c < 0) != desc
		}
		return false
	})
	return out, true
}
