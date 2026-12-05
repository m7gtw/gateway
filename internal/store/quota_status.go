package store

import (
	"context"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"time"
)

type QuotaStatusItem = quotarepo.QuotaStatusItem
type QuotaStatus = quotarepo.QuotaStatus

// quotaStatusCountersSQL reads the current windows of the listed subjects.
// Equality on subject and subject_id (rather than a concatenated key) lets
// each pair use the counters' primary key, however many windows the table
// keeps for other subjects.
const quotaStatusCountersSQL = `SELECT c.subject,c.subject_id,c.dimension,c.window_start,c.used
FROM unnest($1::text[],$2::text[]) AS k(subject,subject_id)
JOIN gateway_quota_counters c ON c.subject=k.subject AND c.subject_id=k.subject_id
WHERE c.window_start=ANY($3::timestamptz[])`

func quotaStatusTx(ctx context.Context, tx pgx.Tx, base config.QuotaConfig, tpm, budget, temporary bool) (QuotaStatus, quotaControl, error) {
	out := QuotaStatus{Items: []QuotaStatusItem{}, TPMEnabled: tpm, BudgetEnabled: budget}
	v, e := quotaControlTx(ctx, tx, base, false)
	if e != nil {
		return out, v, e
	}
	if v.BaseMismatch {
		return out, v, ErrQuotaBaseMismatch
	}
	if e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&out.ObservedAt); e != nil {
		return out, v, e
	}
	subjects, subjectIDs := []string{}, []string{}
	windows := []time.Time{}
	// A subject list shows one row per listed subject.
	// A clients policy shows one row per listed client.
	policies := config.ExpandQuotaClients(config.ExpandQuotaSubjects(v.Policies))
	// counter is the counter a policy row reads: the client's own under
	// the subject for a clients policy, the subject's otherwise.
	counter := func(p config.QuotaPolicy) (string, string) {
		if len(p.Clients) == 1 {
			return config.QuotaClientSubject, config.QuotaClientCounterID(p, p.Clients[0])
		}
		return p.Subject, p.SubjectID
	}
	for _, p := range policies {
		// End-user counters are keyed by team/end user and are not listed.
		if p.Subject == "end_user" || p.Disabled {
			continue
		}
		subject, subjectID := counter(p)
		subjects, subjectIDs = append(subjects, subject), append(subjectIDs, subjectID)
	}
	for _, dimension := range []string{"tokens", "tokens_day", "day", "week", "month", "quarter", "year", "lifetime"} {
		w, _ := quotaWindow(out.ObservedAt, dimension)
		windows = append(windows, w)
	}
	counts := map[string]int64{}
	rows, e := tx.Query(ctx, quotaStatusCountersSQL, subjects, subjectIDs, windows)
	if e != nil {
		return out, v, e
	}
	for rows.Next() {
		var subject, id, dimension string
		var window time.Time
		var used int64
		if e = rows.Scan(&subject, &id, &dimension, &window, &used); e != nil {
			rows.Close()
			return out, v, e
		}
		counts[subject+":"+id+":"+dimension+":"+window.UTC().Format(time.RFC3339)] = used
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, v, e
	}
	for _, p := range policies {
		// Per-end-user policies keep one counter per end user; a single
		// aggregate would be misleading, so they are not listed here.
		if p.Subject == "end_user" {
			continue
		}
		if p.Disabled {
			continue
		}
		item := QuotaStatusItem{ID: p.ID, Subject: p.Subject, SubjectID: p.SubjectID, TPM: p.TPM, TPD: p.TPD, BudgetUSD: p.BudgetUSD, BudgetPeriod: p.BudgetPeriod, SoftBudget: p.SoftBudget, AlertThresholds: append([]int(nil), p.AlertThresholds...), BudgetFallbacks: config.CloneQuotaPolicies([]config.QuotaPolicy{p})[0].BudgetFallbacks}
		if len(p.Clients) == 1 {
			item.Client = p.Clients[0]
		}
		read := func(d string) (int64, time.Time, error) {
			w, end := quotaWindow(out.ObservedAt, d)
			subject, subjectID := counter(p)
			used := counts[subject+":"+subjectID+":"+d+":"+w.UTC().Format(time.RFC3339)]
			return used, end, nil
		}
		if p.TPM > 0 {
			used, end, e := read("tokens")
			if e != nil {
				return out, v, e
			}
			remaining := max(0, p.TPM-used)
			item.TokensUsed = &used
			item.TokensRemaining = &remaining
			item.MinuteResetsAt = &end
		}
		if p.TPD > 0 {
			used, end, e := read("tokens_day")
			if e != nil {
				return out, v, e
			}
			remaining := max(0, p.TPD-used)
			item.TokensDayUsed = &used
			item.TokensDayRemaining = &remaining
			item.DayResetsAt = &end
		}
		if p.BudgetUSD != "" {
			used, end, e := read(p.BudgetPeriod)
			if e != nil {
				return out, v, e
			}
			limit, _, limitErr := config.QuotaEffectiveBudget(p, out.ObservedAt, temporary && budget)
			if limitErr != nil {
				return out, v, limitErr
			}
			committed, remaining := config.QuotaUSD(used), config.QuotaUSD(max(0, limit-used))
			item.CommittedUSD = &committed
			item.RemainingUSD = &remaining
			if !end.IsZero() {
				item.BudgetResetsAt = &end
			}
		}
		out.Items = append(out.Items, item)
	}
	return out, v, nil
}

func (s *Store) QuotaStatus(ctx context.Context, base config.QuotaConfig, tpm, budget bool) (QuotaStatus, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return QuotaStatus{}, err
	}
	defer tx.Rollback(ctx)
	out, v, err := quotaStatusTx(ctx, tx, base, tpm, budget, false)
	if err != nil {
		return out, err
	}
	visible := make([]QuotaStatusItem, 0, len(out.Items))
	for _, item := range out.Items {
		if quotaStatusModernItem(item) {
			continue
		}
		if quotaHasTemporaryPolicy(v.Policies, item.ID) || config.ExtendedQuotaBudgetPeriod(item.BudgetPeriod) || config.LifetimeQuotaBudgetPeriod(item.BudgetPeriod) {
			if item.TPM == 0 && item.TPD == 0 {
				continue
			}
			item.BudgetUSD = ""
			item.BudgetPeriod = ""
			item.SoftBudget = false
			item.AlertThresholds = nil
			item.BudgetFallbacks = nil
			item.CommittedUSD = nil
			item.RemainingUSD = nil
			item.BudgetResetsAt = nil
		}
		visible = append(visible, item)
	}
	out.Items = visible
	return out, tx.Commit(ctx)
}

type QuotaStatusV2 = quotarepo.QuotaStatusV2
type QuotaStatusItemV2 = quotarepo.QuotaStatusItemV2

func (s *Store) QuotaStatusV2(ctx context.Context, base config.QuotaConfig, tpm, budget, calendar bool) (QuotaStatusV2, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return QuotaStatusV2{}, err
	}
	defer tx.Rollback(ctx)
	legacy, v, err := quotaStatusTx(ctx, tx, base, tpm, budget, false)
	if err != nil {
		return QuotaStatusV2{}, err
	}
	out := QuotaStatusV2{SchemaVersion: 2, Version: v.Version, BaseFingerprint: v.BaseFingerprint, ObservedAt: legacy.ObservedAt, TPMEnabled: tpm, BudgetEnabled: budget, CalendarBudgetPeriodsEnabled: calendar, Items: []QuotaStatusItemV2{}}
	for _, item := range legacy.Items {
		if quotaStatusModernItem(item) {
			continue
		}
		if config.LifetimeQuotaBudgetPeriod(item.BudgetPeriod) || quotaHasTemporaryPolicy(v.Policies, item.ID) {
			if item.TPM == 0 && item.TPD == 0 {
				continue
			}
			item = quotaStatusTokensOnly(item)
		}
		row := QuotaStatusItemV2{QuotaStatusItem: item}
		if item.BudgetUSD != "" {
			start, _ := quotaWindow(legacy.ObservedAt, item.BudgetPeriod)
			row.BudgetWindowStart = &start
		}
		out.Items = append(out.Items, row)
	}
	return out, tx.Commit(ctx)
}

func quotaStatusTokensOnly(item QuotaStatusItem) QuotaStatusItem {
	item.BudgetUSD = ""
	item.BudgetPeriod = ""
	item.SoftBudget = false
	item.AlertThresholds = nil
	item.BudgetFallbacks = nil
	item.CommittedUSD = nil
	item.RemainingUSD = nil
	item.BudgetResetsAt = nil
	return item
}

type QuotaStatusV3 = quotarepo.QuotaStatusV3
type QuotaStatusItemV3 = quotarepo.QuotaStatusItemV3

func (s *Store) QuotaStatusV3(ctx context.Context, base config.QuotaConfig, tpm, budget, calendar, lifetime bool) (QuotaStatusV3, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return QuotaStatusV3{}, err
	}
	defer tx.Rollback(ctx)
	raw, v, err := quotaStatusTx(ctx, tx, base, tpm, budget, false)
	if err != nil {
		return QuotaStatusV3{}, err
	}
	out := QuotaStatusV3{SchemaVersion: 3, Version: v.Version, BaseFingerprint: v.BaseFingerprint, ObservedAt: raw.ObservedAt, TPMEnabled: tpm, BudgetEnabled: budget, CalendarBudgetPeriodsEnabled: calendar, LifetimeBudgetLimitsEnabled: lifetime, Items: []QuotaStatusItemV3{}}
	for _, item := range raw.Items {
		if quotaStatusModernItem(item) {
			continue
		}
		if quotaHasTemporaryPolicy(v.Policies, item.ID) {
			if item.TPM == 0 && item.TPD == 0 {
				continue
			}
			item = quotaStatusTokensOnly(item)
		}
		row := QuotaStatusItemV3{QuotaStatusItem: item}
		if item.BudgetUSD != "" && !config.LifetimeQuotaBudgetPeriod(item.BudgetPeriod) {
			start, end := quotaWindow(raw.ObservedAt, item.BudgetPeriod)
			row.BudgetWindowStart = &start
			row.BudgetResetsAt = &end
		}
		out.Items = append(out.Items, row)
	}
	return out, tx.Commit(ctx)
}

func quotaHasTemporaryPolicy(policies []config.QuotaPolicy, id string) bool {
	for _, p := range policies {
		if p.ID == id {
			return p.TemporaryBudgetIncrease != nil
		}
	}
	return false
}

type QuotaStatusV4 = quotarepo.QuotaStatusV4
type QuotaStatusItemV4 = quotarepo.QuotaStatusItemV4

func (s *Store) QuotaStatusV4(ctx context.Context, base config.QuotaConfig, tpm, budget, calendar, lifetime, temporary bool) (QuotaStatusV4, error) {
	return s.quotaStatusV4(ctx, base, tpm, budget, calendar, lifetime, temporary, false)
}
func (s *Store) quotaStatusV4(ctx context.Context, base config.QuotaConfig, tpm, budget, calendar, lifetime, temporary, scopes bool) (QuotaStatusV4, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return QuotaStatusV4{}, err
	}
	defer tx.Rollback(ctx)
	raw, v, err := quotaStatusTx(ctx, tx, base, tpm, budget, temporary)
	if err != nil {
		return QuotaStatusV4{}, err
	}
	out := QuotaStatusV4{SchemaVersion: 4, Version: v.Version, BaseFingerprint: v.BaseFingerprint, ObservedAt: raw.ObservedAt, TPMEnabled: tpm, BudgetEnabled: budget, CalendarBudgetPeriodsEnabled: calendar, LifetimeBudgetLimitsEnabled: lifetime, TemporaryBudgetIncreasesEnabled: temporary, Items: []QuotaStatusItemV4{}}
	policies := map[string]config.QuotaPolicy{}
	for _, p := range config.CloneQuotaPolicies(v.Policies) {
		policies[p.ID] = p
	}
	for _, item := range raw.Items {
		if !scopes && quotaStatusModernItem(item) {
			continue
		}
		p := policies[item.ID]
		row := QuotaStatusItemV4{QuotaStatusItemV3: QuotaStatusItemV3{QuotaStatusItem: item}, TemporaryBudgetIncrease: p.TemporaryBudgetIncrease, TemporaryIncreaseState: "not_configured"}
		if item.BudgetUSD != "" {
			effective, applied, e := config.QuotaEffectiveBudget(p, raw.ObservedAt, temporary && budget)
			if e != nil {
				return out, e
			}
			value := config.QuotaUSD(effective)
			row.EffectiveBudgetUSD = &value
			row.TemporaryIncreaseApplied = applied
			if !config.LifetimeQuotaBudgetPeriod(item.BudgetPeriod) {
				start, end := quotaWindow(raw.ObservedAt, item.BudgetPeriod)
				row.BudgetWindowStart = &start
				row.BudgetResetsAt = &end
			}
		}
		if p.TemporaryBudgetIncrease != nil {
			expiry, _ := config.QuotaTemporaryExpiry(p.TemporaryBudgetIncrease.ExpiresAt)
			switch {
			case !budget:
				row.TemporaryIncreaseState = "budget_disabled"
			case !raw.ObservedAt.Before(expiry):
				row.TemporaryIncreaseState = "expired"
			case !temporary:
				row.TemporaryIncreaseState = "staged"
			default:
				row.TemporaryIncreaseState = "active"
			}
		}
		out.Items = append(out.Items, row)
	}
	return out, tx.Commit(ctx)
}

type QuotaStatusV5 = quotarepo.QuotaStatusV5

func (s *Store) QuotaStatusV5(ctx context.Context, base config.QuotaConfig, tpm, budget, calendar, lifetime, temporary, global, provider bool) (QuotaStatusV5, error) {
	raw, err := s.quotaStatusV4(ctx, base, tpm, budget, calendar, lifetime, temporary, true)
	if err != nil {
		return QuotaStatusV5{}, err
	}
	return QuotaStatusV5{SchemaVersion: 5, Version: raw.Version, BaseFingerprint: raw.BaseFingerprint, ObservedAt: raw.ObservedAt, TPMEnabled: tpm, BudgetEnabled: budget, CalendarBudgetPeriodsEnabled: calendar, LifetimeBudgetLimitsEnabled: lifetime, TemporaryBudgetIncreasesEnabled: temporary, GlobalBudgetLimitsEnabled: global, ProviderBudgetLimitsEnabled: provider, Items: raw.Items}, nil
}

// quotaStatusModernSubject: subjects older status versions do not know
// (global and provider scopes; governed groups;
// memberships) are
// listed only from status version 5.
func quotaStatusModernItem(item QuotaStatusItem) bool {
	// A clients policy's rows are per client: an older version has
	// no field to tell them apart.
	return item.Client != "" || quotaStatusModernSubject(item.Subject)
}
func quotaStatusModernSubject(subject string) bool {
	return config.ScopedQuotaSubject(subject) || subject == config.QuotaGroupSubject || subject == config.MembershipSubject
}
