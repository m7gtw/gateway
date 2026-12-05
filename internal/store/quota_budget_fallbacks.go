package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

// QuotaBudgetUse reads, for budget fallbacks, the counter of every
// budget policy with fallback tiers that applies to the admission: the
// same matching as ReserveQuota (effective policies, console overrides and
// subject lists included), the same subject identity and window. The
// counter holds what settled requests used plus every open reservation, so
// requests in flight count. Nothing is reserved, locked for update or
// written. Customer levels and per-child counters have no tiers.
func (s *Store) QuotaBudgetUse(ctx context.Context, base config.QuotaConfig, a QuotaAdmission) ([]quotarepo.QuotaBudgetUse, error) {
	if !a.EnforceBudget {
		return nil, nil
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback(ctx)
	_, matched, _, _, _, e := quotaMatchedTx(ctx, tx, base, a)
	if e != nil {
		return nil, e
	}
	var now time.Time
	if e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		return nil, e
	}
	var out []quotarepo.QuotaBudgetUse
	for _, p := range matched {
		if len(p.BudgetFallbacks) == 0 || p.BudgetUSD == "" || p.Source == "customer" {
			continue
		}
		limit, _, err := config.QuotaEffectiveBudget(p, now, a.TemporaryBudgetIncreasesEnabled)
		if err != nil {
			return nil, err
		}
		if limit <= 0 {
			continue
		}
		subjectID := p.SubjectID
		if p.Subject == "end_user" {
			subjectID = p.SubjectID + "/" + a.EndUser
		}
		window, _ := quotaWindow(now, p.BudgetPeriod)
		var used int64
		e = tx.QueryRow(ctx, `SELECT used FROM gateway_quota_counters WHERE subject=$1 AND subject_id=$2 AND dimension=$3 AND window_start=$4`, p.Subject, subjectID, p.BudgetPeriod, window).Scan(&used)
		if errors.Is(e, pgx.ErrNoRows) {
			used, e = 0, nil
		}
		if e != nil {
			return nil, e
		}
		out = append(out, quotarepo.QuotaBudgetUse{PolicyID: p.ID, Subject: p.Subject, SubjectID: subjectID, Period: p.BudgetPeriod, Used: used, Limit: limit, Fallbacks: config.CloneQuotaPolicies([]config.QuotaPolicy{p})[0].BudgetFallbacks})
	}
	return out, tx.Commit(ctx)
}
