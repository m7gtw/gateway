package store

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// QuotaChildUsage is one child's use of a per-child template in the
// current windows. Committed USD includes open and unknown reservations,
// like the parent status; it is not confirmed spend.
type QuotaChildUsage struct {
	ChildID         string  `json:"child_id"`
	TokensUsed      *int64  `json:"tokens_used,omitempty"`
	TokensRemaining *int64  `json:"tokens_remaining,omitempty"`
	TokensDayUsed   *int64  `json:"tokens_day_used,omitempty"`
	TokensDayLeft   *int64  `json:"tokens_day_remaining,omitempty"`
	CommittedUSD    *string `json:"committed_usd,omitempty"`
	RemainingUSD    *string `json:"remaining_usd,omitempty"`
}

// QuotaChildStatus lists the children of one template policy.
type QuotaChildStatus struct {
	PolicyID     string                     `json:"policy_id"`
	Subject      string                     `json:"subject"`
	SubjectID    string                     `json:"subject_id"`
	Child        *config.QuotaChildTemplate `json:"child"`
	BudgetPeriod string                     `json:"budget_period,omitempty"`
	ObservedAt   time.Time                  `json:"observed_at"`
	Children     []QuotaChildUsage          `json:"children"`
	// Truncated says more children had counters than the limit returned.
	Truncated bool `json:"truncated"`
}

// maxQuotaChildRows bounds the counter rows one status read scans: each
// child has at most eight current windows.
const maxQuotaChildRows = 8 * 1000

// QuotaChildStatus reads the current windows of every child counter of the
// template policy id, highest use first, at most limit children. Children
// with no counter in the current windows have used nothing and are not
// listed.
func (s *Store) QuotaChildStatus(ctx context.Context, base config.QuotaConfig, id string, limit int) (QuotaChildStatus, error) {
	out := QuotaChildStatus{PolicyID: id, Children: []QuotaChildUsage{}}
	if limit < 1 || limit > 1000 {
		return out, ErrQuotaGovernanceInvalid
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	v, e := quotaControlTx(ctx, tx, base, false)
	if e != nil {
		return out, e
	}
	if v.BaseMismatch {
		return out, ErrQuotaBaseMismatch
	}
	var policy *config.QuotaPolicy
	for i := range v.Policies {
		if v.Policies[i].ID == id && v.Policies[i].Child != nil {
			p := config.CloneQuotaPolicies([]config.QuotaPolicy{v.Policies[i]})[0]
			policy = &p
		}
	}
	if policy == nil {
		return out, ErrQuotaPolicyNotFound
	}
	out.Subject, out.SubjectID, out.Child = policy.Subject, policy.SubjectID, policy.Child
	if e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&out.ObservedAt); e != nil {
		return out, e
	}
	period := policy.Child.EffectiveBudgetPeriod(policy.BudgetPeriod)
	if policy.Child.BudgetUSD != "" {
		out.BudgetPeriod = period
	}
	dims := []string{"tokens", "tokens_day"}
	if policy.Child.BudgetUSD != "" {
		dims = append(dims, period)
	}
	windows := make([]time.Time, len(dims))
	for i, d := range dims {
		windows[i], _ = quotaWindow(out.ObservedAt, d)
	}
	prefix := config.QuotaChildCounterID(*policy, "")
	rows, e := tx.Query(ctx, `SELECT c.subject_id,c.dimension,c.used FROM unnest($2::text[],$3::timestamptz[]) AS k(dimension,window_start)
JOIN gateway_quota_counters c ON c.subject=$1 AND c.dimension=k.dimension AND c.window_start=k.window_start
WHERE starts_with(c.subject_id,$4) ORDER BY c.used DESC,c.subject_id LIMIT $5`, config.QuotaChildSubject, dims, windows, prefix, maxQuotaChildRows+1)
	if e != nil {
		return out, e
	}
	used := map[string]map[string]int64{}
	n := 0
	for rows.Next() {
		var subjectID, dimension string
		var value int64
		if e = rows.Scan(&subjectID, &dimension, &value); e != nil {
			rows.Close()
			return out, e
		}
		n++
		child := strings.TrimPrefix(subjectID, prefix)
		if used[child] == nil {
			used[child] = map[string]int64{}
		}
		used[child][dimension] = value
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	out.Truncated = n > maxQuotaChildRows
	var budgetLimit int64
	if policy.Child.BudgetUSD != "" {
		if budgetLimit, e = config.QuotaDecimalUnits(policy.Child.BudgetUSD); e != nil {
			return out, e
		}
	}
	for child, values := range used {
		item := QuotaChildUsage{ChildID: child}
		if policy.Child.TPM > 0 {
			u, left := values["tokens"], max(0, policy.Child.TPM-values["tokens"])
			item.TokensUsed, item.TokensRemaining = &u, &left
		}
		if policy.Child.TPD > 0 {
			u, left := values["tokens_day"], max(0, policy.Child.TPD-values["tokens_day"])
			item.TokensDayUsed, item.TokensDayLeft = &u, &left
		}
		if policy.Child.BudgetUSD != "" {
			committed, left := config.QuotaUSD(values[period]), config.QuotaUSD(max(0, budgetLimit-values[period]))
			item.CommittedUSD, item.RemainingUSD = &committed, &left
		}
		out.Children = append(out.Children, item)
	}
	// Highest share of its own ceiling first, child ID as the tie-break, so
	// the order is deterministic.
	share := func(c QuotaChildUsage) float64 {
		best := 0.0
		values := used[c.ChildID]
		if policy.Child.TPM > 0 {
			best = max(best, float64(values["tokens"])/float64(policy.Child.TPM))
		}
		if policy.Child.TPD > 0 {
			best = max(best, float64(values["tokens_day"])/float64(policy.Child.TPD))
		}
		if budgetLimit > 0 {
			best = max(best, float64(values[period])/float64(budgetLimit))
		}
		return best
	}
	sort.Slice(out.Children, func(i, j int) bool {
		a, b := share(out.Children[i]), share(out.Children[j])
		if a != b {
			return a > b
		}
		return out.Children[i].ChildID < out.Children[j].ChildID
	})
	if len(out.Children) > limit {
		out.Children, out.Truncated = out.Children[:limit], true
	}
	return out, tx.Commit(ctx)
}
