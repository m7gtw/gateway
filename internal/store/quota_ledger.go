package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"regexp"
	"sort"
	"time"
)

type QuotaExceeded = quotarepo.QuotaExceeded

type QuotaAdmission = quotarepo.QuotaAdmission

// QuotaProfileLimit refuses a request over one of the effective quota
// settings; it is a profile refusal (errors.Is ErrQuotaProfile) that names
// the limit.
type QuotaProfileLimit = quotarepo.QuotaProfileLimit

type QuotaReservation = quotarepo.QuotaReservation
type quotaCharge = quotarepo.Charge

func quotaWindow(now time.Time, dimension string) (time.Time, time.Time) {
	return quotarepo.Window(now, dimension)
}

// Token dimensions settle with reported tokens; every other dimension is money.
func quotaTokenDimension(d string) bool { return quotarepo.TokenDimension(d) }

func quotaMatching(p config.QuotaPolicy, a QuotaAdmission, attribution QuotaAttribution) bool {
	return quotarepo.Matching(p, a, attribution)
}
func quotaCounterKey(c quotaCharge) string { return quotarepo.CounterKey(c) }

// quotaMatchedTx reads the effective policies and returns the ones that
// apply to the admission, and whether one of them is a budget.
func quotaMatchedTx(ctx context.Context, tx pgx.Tx, base config.QuotaConfig, a QuotaAdmission) (quotaControl, []config.QuotaPolicy, bool, QuotaAttribution, *customerSynthesis, error) {
	attribution := QuotaAttribution{KeyID: a.KeyID}
	v, e := quotaControlTx(ctx, tx, base, false)
	if e != nil {
		return v, nil, false, attribution, nil, e
	}
	if v.BaseMismatch {
		return v, nil, false, attribution, nil, ErrQuotaBaseMismatch
	}
	// Customer levels are synthesized from the customer records as
	// they are in this transaction and matched like every other policy.
	customer, overrides, e := customerPoliciesTx(ctx, tx, a)
	if e != nil {
		return v, nil, false, attribution, nil, e
	}
	needsAttribution := false
	// A policy over a subject list counts each listed subject on its own
	// counter: it is matched as one policy per subject.
	policies := config.ExpandQuotaSubjects(v.Policies)
	for _, p := range policies {
		if !p.Disabled && (p.Subject == "user" || p.Subject == "project" || p.Subject == "organization" || p.Subject == config.MembershipSubject || p.Child != nil && p.Child.Selector == "user") {
			needsAttribution = true
			break
		}
	}
	if needsAttribution {
		attribution, e = quotaAttributionTx(ctx, tx, a.KeyID, a.TeamID)
		if e != nil {
			return v, nil, false, attribution, nil, e
		}
	}
	if !a.AttributionGroupsEnabled {
		if e = quotaGroupsDisabledTx(ctx, tx, v.Policies, a); e != nil {
			return v, nil, false, attribution, nil, e
		}
	}
	matched := []config.QuotaPolicy{}
	budget := false
	for _, p := range append(config.CloneQuotaPolicies(policies), customer...) {
		if !a.HierarchicalQuotasEnabled && config.QuotaChildEnforced(p.Child, a.EnforceTPM, a.EnforceTPD, a.EnforceBudget) && quotaMatching(p, a, attribution) {
			return v, nil, false, attribution, nil, quotarepo.ErrQuotaHierarchyDisabled
		}
		if len(p.Clients) > 0 && !a.AIToolBudgetsEnabled && quotarepo.MatchingSubject(p, a, attribution) && ((a.EnforceTPM && config.QuotaPolicyTPM(p)) || (a.EnforceTPD && config.QuotaPolicyTPD(p)) || (a.EnforceBudget && config.QuotaPolicyBudget(p))) {
			// The client cannot be read with the flag off, so the tool's
			// ceiling cannot be shown to hold: fail closed.
			return v, nil, false, attribution, nil, quotarepo.ErrQuotaClientsDisabled
		}
		if quotaMatching(p, a, attribution) && ((a.EnforceTPM && config.QuotaPolicyTPM(p)) || (a.EnforceTPD && config.QuotaPolicyTPD(p)) || (a.EnforceBudget && config.QuotaPolicyBudget(p))) {
			if a.EnforceBudget && p.Subject == "global" && !a.GlobalBudgetsEnabled {
				return v, nil, false, attribution, nil, quotarepo.ErrQuotaGlobalDisabled
			}
			if a.EnforceBudget && p.Subject == "provider" && !a.ProviderBudgetsEnabled {
				return v, nil, false, attribution, nil, quotarepo.ErrQuotaProviderDisabled
			}
			for _, period := range config.QuotaPolicyBudgetPeriods(p) {
				if a.EnforceBudget && config.LifetimeQuotaBudgetPeriod(period) && !a.LifetimeBudgetsEnabled {
					return v, nil, false, attribution, nil, quotarepo.ErrQuotaLifetimeDisabled
				}
				if a.EnforceBudget && config.ExtendedQuotaBudgetPeriod(period) && !a.CalendarBudgetsEnabled {
					return v, nil, false, attribution, nil, quotarepo.ErrQuotaCalendarDisabled
				}
			}
			matched = append(matched, p)
			budget = budget || (a.EnforceBudget && config.QuotaPolicyBudget(p))
		}
	}
	return v, matched, budget, attribution, overrides, nil
}

// QuotaApplies says, without reserving or changing anything, whether any
// policy applies to the admission. A matching budget without an approved
// rate that can price the admission is ErrQuotaProfile, as ReserveQuota
// would answer. A realtime session asks once when it connects, so storage
// trouble and a misconfigured rate refuse it before the provider is called.
func (s *Store) QuotaApplies(ctx context.Context, base config.QuotaConfig, a QuotaAdmission) (bool, error) {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return false, e
	}
	defer tx.Rollback(ctx)
	v, matched, budget, _, _, e := quotaMatchedTx(ctx, tx, base, a)
	if e != nil {
		return false, e
	}
	if len(matched) == 0 {
		return false, tx.Commit(ctx)
	}
	if a.ProfileError != "" {
		return true, ErrQuotaProfile
	}
	if budget {
		found := false
		for _, r := range v.Rates {
			if r.ProviderID == a.ProviderID && r.Model == a.UpstreamModel && r.Connection == a.Connection && r.Unit == a.Unit && r.Variant == a.Variant {
				found = !a.Realtime || config.QuotaRateHasAudio(r)
				break
			}
		}
		if !found {
			return true, ErrQuotaProfile
		}
	}
	return true, tx.Commit(ctx)
}

// ReserveQuota serializes admission and administration on the quota-state row.
// Counters are identified by subject+dimension+window, never by policy revision.
func (s *Store) ReserveQuota(ctx context.Context, base config.QuotaConfig, a QuotaAdmission) (*QuotaReservation, error) {
	return s.reserveQuota(ctx, base, a, nil, nil)
}

// PrecheckQuota reports, without reserving or changing anything, a refusal
// that ReserveQuota is certain to make for any request whose reservation is
// at least a: the gateway asks it before a moderation guardrail
// calls a provider that may bill the check, with a lower bound of the
// guarded request, whose own estimate is known only after the guardrails
// rewrite its text. It runs the same matching, settings, rate and counter
// comparison as ReserveQuota on a, so a reservation it refuses is refused by
// ReserveQuota with any larger amount; the answer is a QuotaExceeded of a
// counter that certainly refuses it (when several would, ReserveQuota may
// name an earlier one). Anything else ReserveQuota would refuse (a profile
// or settings refusal, storage trouble) is not reported, so the normal
// admission still answers it.
//
// A counter can free room before the reservation runs, in two ways, and the
// comparison uses only what neither can take away. Open reservations
// (reserved or unknown) may settle below what they hold or be released, so
// the counter's content counts without them: what settled requests used,
// which only grows within a window. And the window can end, so a refusal
// that depends on that content is reported only for a day or month window
// that lasts at least margin longer (the time the guardrails and the
// admission may still take), never for a minute window; an amount over the
// limit by itself refuses in every window. A counter a billing
// reconciliation lowered below its open reservations counts as empty. Only
// an operator action (a billing import, a policy edit) can still lower a
// counter or raise a limit in the meantime.
func (s *Store) PrecheckQuota(ctx context.Context, base config.QuotaConfig, a QuotaAdmission, margin time.Duration) error {
	_, e := s.reserveQuota(ctx, base, a, &margin, nil)
	return e
}

// reserveQuota is ReserveQuota, or PrecheckQuota when precheck (its margin)
// is set: the precheck reads counters without creating or locking them and
// always rolls back.
//
// backfillAt records spend that already happened while budgets were
// off: the windows are those of that instant, the profile bounds and the
// limits are not applied (the request was served; the budget only learns
// of it), and the reservation is marked as a backfill.
func (s *Store) reserveQuota(ctx context.Context, base config.QuotaConfig, a QuotaAdmission, precheck *time.Duration, backfillAt *time.Time) (_ *QuotaReservation, err error) {
	var customerSynth *customerSynthesis
	defer func() {
		// A refusing per-model customer allowance names its fallback alias;
		// the gateway decides whether to use it.
		var exceeded *QuotaExceeded
		if customerSynth != nil && errors.As(err, &exceeded) {
			exceeded.Fallback = customerSynth.fallbacks[exceeded.PolicyID]
		}
	}()
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback(ctx)
	if e = durableCommitPolicy(ctx, tx); e != nil {
		return nil, e
	}
	v, matched, budget, attribution, customerOverrides, e := quotaMatchedTx(ctx, tx, base, a)
	customerSynth = customerOverrides
	if e != nil {
		return nil, e
	}
	if len(matched) == 0 {
		if precheck != nil {
			return nil, nil
		}
		return nil, tx.Commit(ctx)
	}
	if a.ProfileError != "" {
		return nil, ErrQuotaProfile
	}
	if !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(a.ID) || a.KeyID == "" || a.Model == "" || a.InputTokens < 0 || a.OutputTokens < 0 || a.OutputTokens > config.QuotaMaxOutputTokensBound {
		return nil, ErrQuotaProfile
	}
	settings := v.Settings
	switch {
	case backfillAt != nil:
	case a.InputTokens > settings.MaxInputTokens:
		return nil, &QuotaProfileLimit{Reason: "input_limit"}
	case a.OutputTokens > settings.MaxOutputTokens:
		return nil, &QuotaProfileLimit{Reason: "output_limit"}
	case a.Items > settings.MaxItems:
		return nil, &QuotaProfileLimit{Reason: "item_limit"}
	case a.Tools > settings.MaxTools:
		return nil, &QuotaProfileLimit{Reason: "tool_limit"}
	case a.ContentParts > settings.MaxContentParts:
		return nil, &QuotaProfileLimit{Reason: "content_part_limit"}
	}
	if a.Unit == "" {
		if a.InputTokens <= 0 || a.UnitCount != 0 || a.Variant != "" {
			return nil, ErrQuotaProfile
		}
	} else {
		if !config.ValidQuotaUnit(a.Unit) || a.UnitCount <= 0 || a.UnitCount > 1_000_000_000_000 || a.Variant == "" || a.InputTokens != 0 || a.OutputTokens != 0 {
			return nil, ErrQuotaProfile
		}
		for _, p := range matched {
			if (a.EnforceTPM && config.QuotaPolicyTPM(p)) || (a.EnforceTPD && config.QuotaPolicyTPD(p)) {
				return nil, ErrQuotaProfile
			}
		}
	}
	var approved *config.QuotaRate
	for _, r := range v.Rates {
		if r.ProviderID == a.ProviderID && r.Model == a.UpstreamModel && r.Connection == a.Connection && r.Unit == a.Unit && r.Variant == a.Variant {
			copy := config.CloneQuotaRates([]config.QuotaRate{r})[0]
			approved = &copy
			break
		}
	}
	if approved != nil && approved.Reasoning && !a.ReasoningBounded {
		return nil, ErrQuotaProfile
	}
	if approved != nil && approved.MaxOutputTokens > 0 && a.OutputTokens > approved.MaxOutputTokens {
		// Above what the model writes, as the operator declared it.
		return nil, &QuotaProfileLimit{Reason: "output_limit"}
	}
	if !config.ValidServiceTier(a.ServiceTier) || a.Unit != "" && a.ServiceTier != "" {
		return nil, ErrQuotaProfile
	}
	if a.Images != 0 {
		// The image ceiling comes from the approved rate even under a token
		// ceiling alone: no other source bounds what an image bills.
		ceiling, ok := int64(0), approved != nil && (a.ImageURLs == 0 || approved.ImageURLs)
		if ok {
			floors := a.ImageFloors
			if approved.ImageFloor == "ceiling" {
				// The operator overrides the provider's documented tokens.
				floors = nil
			}
			ceiling, ok = config.QuotaImageInput(*approved, a.Images, floors...)
		}
		if !ok || a.Unit != "" {
			return nil, ErrQuotaProfile
		}
		if a.InputTokens+ceiling > settings.MaxInputTokens {
			return nil, &QuotaProfileLimit{Reason: "input_limit"}
		}
		a.InputTokens += ceiling
	}
	if a.ImageOutputs != 0 {
		// A GPT Image request: only an approved image token
		// rate bounds what its images bill, under a token ceiling as
		// under a budget, and it has no service tier.
		ceiling, ok := int64(0), approved != nil && a.Unit == "" && a.ServiceTier == "" && a.OutputTokens == 0
		if ok {
			ceiling, ok = config.QuotaImageOutput(*approved, a.ImageOutputs)
		}
		if !ok || ceiling > 100_000 {
			// A GPT Image request's own bound: n images of at most
			// image_output_tokens each never come near it.
			return nil, ErrQuotaProfile
		}
		a.OutputTokens = ceiling
	}
	tokens := a.InputTokens + a.OutputTokens
	var rate *config.QuotaRate
	var units int64
	if budget {
		rate = approved
		if rate == nil || (a.Realtime && !config.QuotaRateHasAudio(*rate)) {
			return nil, ErrQuotaProfile
		}
		if !a.Realtime && a.Unit == "" && !config.QuotaServiceTierReservable(*rate, a.ServiceTier, a.InputTokens) {
			return nil, &QuotaProfileLimit{Reason: "service_tier_not_approved"}
		}
		if precheck != nil && rate.LongContext != nil && !config.StandardServiceTier(a.ServiceTier) {
			// A larger input can make this tier unreservable (a profile
			// refusal, not a 429): the lower bound proves nothing here.
			return nil, nil
		}
		if precheck == nil {
			if e = registerQuotaRates(ctx, tx, []config.QuotaRate{*rate}); e != nil {
				return nil, e
			}
		}
		if a.Realtime {
			units, e = config.QuotaRealtimeReserveCost(*rate, a.InputTokens, a.OutputTokens)
		} else if a.Unit == "" {
			units, e = config.QuotaReserveTierCost(*rate, a.ServiceTier, a.InputTokens, a.OutputTokens)
		} else {
			units, e = config.QuotaRateCost(*rate, a.InputTokens, a.OutputTokens, a.Unit, a.UnitCount)
		}
		if e != nil {
			return nil, e
		}
	}
	// The other models the request reaches, and its further iterations,
	// each at its own approved rate.
	partTokens, partUnits, partRates, e := quotaReserveParts(v.Rates, settings, a, budget)
	if e != nil {
		return nil, e
	}
	if budget && precheck == nil {
		for _, p := range partRates {
			if e = registerQuotaRates(ctx, tx, []config.QuotaRate{*p.Rate}); e != nil {
				return nil, e
			}
		}
	}
	tokens += partTokens
	units += partUnits
	var partRatesRaw []byte
	if len(partRates) > 0 {
		partRatesRaw, _ = json.Marshal(partRates)
	}
	var now time.Time
	if e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		return nil, e
	}
	if backfillAt != nil {
		now = *backfillAt
	}
	charges := map[string]quotaCharge{}
	limits := map[string]int64{}
	policyIDs := map[string]string{}
	resets := map[string]time.Time{}
	buildCharges := func(decisionAt time.Time) error {
		charges = map[string]quotaCharge{}
		limits = map[string]int64{}
		policyIDs = map[string]string{}
		resets = map[string]time.Time{}
		// A member override applies while unexpired at this
		// decision time; the captured policy then carries the ceiling used.
		applyCustomerOverrides(matched, customerOverrides, decisionAt)
		for _, p := range matched {
			subject, subjectID := p.Subject, p.SubjectID
			if p.Subject == "end_user" {
				// Team IDs never contain "/", so the first one separates.
				subjectID = p.SubjectID + "/" + a.EndUser
			}
			if len(p.Clients) > 0 {
				// A clients policy counts on the client's own
				// counter under its subject, never on the subject's.
				subject, subjectID = config.QuotaClientSubject, config.QuotaClientCounterID(p, a.Client)
			}
			add := func(dimension string, amount, limit int64) {
				w, end := quotaWindow(now, dimension)
				c := quotaCharge{Subject: subject, SubjectID: subjectID, Dimension: dimension, Window: w, Reserved: amount}
				key := quotaCounterKey(c)
				charges[key] = c
				if prev, ok := limits[key]; !ok || limit < prev {
					limits[key] = limit
					policyIDs[key] = p.ID
				}
				resets[key] = end
			}
			if config.QuotaChildEnforced(p.Child, a.EnforceTPM, a.EnforceTPD, a.EnforceBudget) {
				// Each child has its own counters under the parent's
				// identity. A request without the child's
				// server-owned identity is refused, never left unlimited.
				childID := map[string]string{"key": a.KeyID, "team": a.TeamID, "user": attribution.UserID}[p.Child.Selector]
				if childID == "" {
					return &QuotaProfileLimit{Reason: "child_identity_required"}
				}
				subject, subjectID = config.QuotaChildSubject, config.QuotaChildCounterID(p, childID)
				if a.EnforceTPM && p.Child.TPM > 0 {
					add("tokens", tokens, p.Child.TPM)
				}
				if a.EnforceTPD && p.Child.TPD > 0 {
					add("tokens_day", tokens, p.Child.TPD)
				}
				if a.EnforceBudget && p.Child.BudgetUSD != "" {
					period := p.Child.EffectiveBudgetPeriod(p.BudgetPeriod)
					limit, err := config.QuotaDecimalUnits(p.Child.BudgetUSD)
					if err != nil {
						return err
					}
					add(period, units, limit)
					for _, other := range config.MoneyQuotaBudgetPeriods() {
						if other != period {
							add(other, units, 9223372036854775807)
						}
					}
				}
				subject, subjectID = p.Subject, p.SubjectID
			}
			if a.EnforceTPM && p.TPM > 0 {
				add("tokens", tokens, p.TPM)
			}
			if a.EnforceTPD && p.TPD > 0 {
				add("tokens_day", tokens, p.TPD)
			}
			if a.EnforceBudget && p.BudgetUSD != "" {
				limit, _, err := config.QuotaEffectiveBudget(p, decisionAt, a.TemporaryBudgetIncreasesEnabled && a.EnforceBudget)
				if err != nil {
					return err
				}
				if p.SoftBudget {
					limit = 9223372036854775807
				}
				add(p.BudgetPeriod, units, limit)
				// Capture every protected money window even if its configurable
				// ceiling is inactive, so later period edits cannot reset spend.
				for _, period := range config.MoneyQuotaBudgetPeriods() {
					if period != p.BudgetPeriod {
						add(period, units, 9223372036854775807)
					}
				}
			}
		}
		if budget && rate != nil {
			for _, scope := range []struct{ subject, id string }{{"global", "gateway"}, {"provider", a.ProviderID}} {
				for _, dimension := range config.MoneyQuotaBudgetPeriods() {
					w, end := quotaWindow(now, dimension)
					charge := quotaCharge{Subject: scope.subject, SubjectID: scope.id, Dimension: dimension, Window: w, Reserved: units}
					key := quotaCounterKey(charge)
					charges[key] = charge
					if _, exists := limits[key]; !exists {
						limits[key] = 9223372036854775807
					}
					resets[key] = end
				}
			}
		}

		return nil
	}
	if e = buildCharges(now); e != nil {
		return nil, e
	}
	// A member override is a time-limited ceiling: decide it after the
	// counters are locked, as a temporary increase is.
	hasTemporary := customerOverrides != nil && len(customerOverrides.overrides) > 0
	for _, p := range matched {
		if p.TemporaryBudgetIncrease != nil {
			hasTemporary = true
			break
		}
	}
	decisionAt := now

	keys := []string{}
	for k := range charges {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if precheck != nil {
		err := quotaPrecheckTx(ctx, tx, keys, charges, limits, policyIDs, resets, now, *precheck)
		var exceeded *QuotaExceeded
		if errors.As(err, &exceeded) && hasTemporary {
			capture, ce := captureQuotaPolicies(matched, now, a.TemporaryBudgetIncreasesEnabled && a.EnforceBudget, v.Version, v.BaseFingerprint)
			if ce != nil {
				return nil, ce
			}
			for _, p := range capture {
				if p.ID == exceeded.PolicyID && !exceeded.Child {
					exceeded.TemporaryDecision = quotaTemporaryDenial(p)
					break
				}
			}
		}
		return nil, err
	}
	lockedUsage := map[string]int64{}
	if hasTemporary {
		for _, key := range keys {
			c := charges[key]
			if _, e = tx.Exec(ctx, `INSERT INTO gateway_quota_counters(subject,subject_id,dimension,window_start,used)VALUES($1,$2,$3,$4,0)ON CONFLICT DO NOTHING`, c.Subject, c.SubjectID, c.Dimension, c.Window); e != nil {
				return nil, e
			}
			var used int64
			if e = tx.QueryRow(ctx, `SELECT used FROM gateway_quota_counters WHERE subject=$1 AND subject_id=$2 AND dimension=$3 AND window_start=$4 FOR UPDATE`, c.Subject, c.SubjectID, c.Dimension, c.Window).Scan(&used); e != nil {
				return nil, e
			}
			lockedUsage[key] = used
		}
		if e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&decisionAt); e != nil {
			return nil, e
		}
		if e = buildCharges(decisionAt); e != nil {
			return nil, e
		}
	}
	captured, e := captureQuotaPolicies(matched, decisionAt, a.TemporaryBudgetIncreasesEnabled && a.EnforceBudget, v.Version, v.BaseFingerprint)
	if e != nil {
		return nil, e
	}
	byPolicy := map[string]quotaCapturedPolicy{}
	for _, p := range captured {
		byPolicy[p.ID] = p
	}
	ordered := []quotaCharge{}
	var remaining []quotarepo.QuotaRemaining
	for _, key := range keys {
		c := charges[key]
		used := lockedUsage[key]
		if !hasTemporary {
			if _, e = tx.Exec(ctx, `INSERT INTO gateway_quota_counters(subject,subject_id,dimension,window_start,used)VALUES($1,$2,$3,$4,0)ON CONFLICT DO NOTHING`, c.Subject, c.SubjectID, c.Dimension, c.Window); e != nil {
				return nil, e
			}
			if e = tx.QueryRow(ctx, `SELECT used FROM gateway_quota_counters WHERE subject=$1 AND subject_id=$2 AND dimension=$3 AND window_start=$4 FOR UPDATE`, c.Subject, c.SubjectID, c.Dimension, c.Window).Scan(&used); e != nil {
				return nil, e
			}
		}

		if backfillAt == nil && (used > limits[key] || c.Reserved > limits[key]-used) {
			refusal := quotaRefusal(c, key, limits, policyIDs, resets, now)
			if !refusal.Child {
				// A child counter has no temporary increase: the parent's
				// decision would misdescribe this refusal.
				refusal.TemporaryDecision = quotaTemporaryDenial(byPolicy[policyIDs[key]])
			}
			return nil, refusal
		}
		if _, e = tx.Exec(ctx, `UPDATE gateway_quota_counters SET used=used+$1 WHERE subject=$2 AND subject_id=$3 AND dimension=$4 AND window_start=$5`, c.Reserved, c.Subject, c.SubjectID, c.Dimension, c.Window); e != nil {
			return nil, e
		}
		if a.ReportRemaining {
			remaining = append(remaining, quotarepo.QuotaRemaining{PolicyID: policyIDs[key], Subject: c.Subject, Dimension: c.Dimension, Limit: limits[key], Used: used + c.Reserved})
		}
		ordered = append(ordered, c)
	}
	if e = quotaAlertsTx(ctx, tx, captured, ordered, "reservation", a.RequestID, a.TraceID); e != nil {
		return nil, e
	}
	attributionRaw, _ := json.Marshal(attribution)
	alertsRaw, _ := json.Marshal(captured)
	raw, _ := json.Marshal(ordered)
	var rateRaw []byte
	if rate != nil {
		rateRaw, _ = json.Marshal(rate)
	}
	// The overrun alert settings in force at reservation govern its
	// settlement, as its rate does.
	overrunRaw, _ := json.Marshal(quotaOverrunAlert{TolerancePercent: settings.OverrunAlertTolerancePercent, DedupeSeconds: settings.OverrunAlertDedupeSeconds})
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_quota_reservations(id,key_id,team_id,model,provider_id,upstream_model,state,reserved_tokens,reserved_units,rate,charges,request_id,trace_id,attribution,alert_policies,overrun_alert,calendar_captured,lifetime_captured,scope_captured,organization_id,part_rates,backfill,response_models) VALUES($1,$2,$3,$4,$5,$6,'reserved',$7,$8,$9,$10,$11,$12,$13,$14,$15,true,true,true,NULLIF($16,''),$17,$18,$19)`, a.ID, a.KeyID, a.TeamID, a.Model, a.ProviderID, a.UpstreamModel, tokens, units, rateRaw, raw, a.RequestID, a.TraceID, attributionRaw, alertsRaw, overrunRaw, a.Tenant, partRatesRaw, backfillAt != nil, a.ResponseModels); e != nil {
		return nil, e
	}
	r := &QuotaReservation{ID: a.ID, RequestID: a.RequestID, TraceID: a.TraceID, KeyID: a.KeyID, TeamID: a.TeamID, Model: a.Model, ProviderID: a.ProviderID, UpstreamModel: a.UpstreamModel, State: "reserved", ReservedTokens: tokens, ReservedUSD: config.QuotaUSD(units), ReservedUnits: units, BudgetApplied: rate != nil, CreatedAt: now, Rate: rate, PartRates: partRates, ResponseModels: a.ResponseModels}
	if a.Unit != "" {
		if _, e = tx.Exec(ctx, `UPDATE gateway_quota_reservations SET measurement_unit=$2,measurement_variant=$3,reserved_measurement=$4 WHERE id=$1`, a.ID, a.Unit, a.Variant, a.UnitCount); e != nil {
			return nil, e
		}
	}
	r.Unit, r.Variant, r.ReservedMeasurement, r.Attribution = a.Unit, a.Variant, a.UnitCount, &attribution
	r.Remaining = remaining
	return r, tx.Commit(ctx)
}

// quotaPrecheckTx applies ReserveQuota's counter comparison to the lower
// bound in charges, in the same order, and returns the first refusal that
// is certain (PrecheckQuota). A counter's content is read without locking
// and without the open reservations charged to it (a missing counter holds
// nothing). Open reservations of a window were created in it, so the
// created_at bound only narrows the scan.
//
// A request larger than the whole limit of one of the caller's own ceilings
// (quotarepo.OwnSubject) is refused at once. Over another subject's whole
// limit it takes the path of a full window, step for step (a token window
// or one about to reset is left to the admission, after the guardrails;
// any other is refused after its counter is read), so neither the answer
// nor its timing, a moderation call included, tells a ceiling the caller
// may not see from a window that is merely full.
func quotaPrecheckTx(ctx context.Context, tx pgx.Tx, keys []string, charges map[string]quotaCharge, limits map[string]int64, policyIDs map[string]string, resets map[string]time.Time, now time.Time, margin time.Duration) error {
	for _, key := range keys {
		c := charges[key]
		limit := limits[key]
		retry := quotaRefusal(c, key, limits, policyIDs, resets, now)
		if retry.ExceedsLimit && quotarepo.OwnSubject(c.Subject, retry.Child) {
			// Over the caller's own limit by the amount alone: every window
			// refuses it.
			return retry
		}
		if c.Dimension == "tokens" || (!resets[key].IsZero() && resets[key].Sub(now) < margin) {
			// The window may end before the reservation runs.
			continue
		}
		var settled int64
		e := tx.QueryRow(ctx, `SELECT COALESCE((SELECT used FROM gateway_quota_counters WHERE subject=$1 AND subject_id=$2 AND dimension=$3 AND window_start=$4),0)
 - COALESCE((SELECT sum((ch->>'reserved')::bigint) FROM gateway_quota_reservations r CROSS JOIN LATERAL jsonb_array_elements(r.charges) ch
     WHERE r.state IN('reserved','unknown') AND ($3='lifetime' OR r.created_at>=$4) AND ch->>'subject'=$1 AND ch->>'subject_id'=$2 AND ch->>'dimension'=$3 AND (ch->>'window')::timestamptz=$4),0)`, c.Subject, c.SubjectID, c.Dimension, c.Window).Scan(&settled)
		if e != nil {
			return e
		}
		// A billing reconciliation can lower a counter below the charges
		// its open reservations still list; nothing settled is then known.
		// The clamp also keeps limit-settled from overflowing.
		settled = max(settled, 0)
		if settled > limit || c.Reserved > limit-settled {
			return retry
		}
	}
	return nil
}

// quotaOverrunAlert is the overrun alert setting a reservation was taken
// under (quota settings): the share of the reservation an overrun must pass
// to raise an alert, and the window that folds one model's overruns.
type quotaOverrunAlert = quotarepo.OverrunSettings

// quotaOver says measured exceeds reserved by more than tolerance percent.
func quotaOver(measured, reserved int64, tolerance int) bool {
	return quotarepo.OverTolerance(measured, reserved, tolerance)
}

// quotaOverrunAlertTx records the quota_reservation_overrun event of a
// settlement above its reservation, in tokens or in USD (a budget without a
// token ceiling overruns only in money), inside the settlement's own
// transaction: the excess is debited in full, and no overrun past the
// tolerance settles without its alert, however many settle at once. With no
// dedupe window each reservation is its own subject. With one, the
// overruns of one model under the same policy subjects (team, key, end
// user) fold into one event while it waits for delivery: its count grows
// and it lists every reservation. Once the event is queued to a channel it
// is final, and the next overrun opens a new event, so every overrun
// reaches the channel.
func quotaOverrunAlertTx(ctx context.Context, tx pgx.Tx, id, request, model string, charges []quotaCharge, reservedTokens, tokens int64, rate *config.QuotaRate, reservedUnits *int64, units int64, alert quotaOverrunAlert) error {
	return quotaOverrunAlertAtTx(ctx, tx, id, request, model, charges, reservedTokens, tokens, rate, reservedUnits, units, alert, time.Now())
}

func quotaOverrunAlertAtTx(ctx context.Context, tx pgx.Tx, id, request, model string, charges []quotaCharge, reservedTokens, tokens int64, rate *config.QuotaRate, reservedUnits *int64, units int64, alert quotaOverrunAlert, at time.Time) error {
	money := rate != nil && reservedUnits != nil && quotaOver(units, *reservedUnits, alert.TolerancePercent)
	if !quotaOver(tokens, reservedTokens, alert.TolerancePercent) && !money {
		return nil
	}
	detail := map[string]string{"reservation_id": id, "request_id": request, "model": model, "reserved_tokens": fmt.Sprint(reservedTokens), "measured_tokens": fmt.Sprint(tokens)}
	if rate != nil && reservedUnits != nil {
		detail["reserved_usd"], detail["measured_usd"] = config.QuotaUSD(*reservedUnits), config.QuotaUSD(units)
	}
	if alert.DedupeSeconds == 0 {
		raw, e := json.Marshal(detail)
		if e != nil {
			return e
		}
		_, e = tx.Exec(ctx, `INSERT INTO gateway_alert_events(event,subject,detail,dedupe_key) VALUES('quota_reservation_overrun',$1,$2,$3) ON CONFLICT(dedupe_key) DO NOTHING`, id, raw, "quota_reservation_overrun:"+id)
		return e
	}
	window := at.UTC().Truncate(time.Duration(alert.DedupeSeconds) * time.Second).Unix()
	prefix := fmt.Sprintf("quota_reservation_overrun:%s:%s:%d", model, quotaOverrunSubjects(charges), window)
	// Fold into the newest event of this model, subjects and window while
	// no channel has queued it and its reservation list has room.
	var candidate string
	e := tx.QueryRow(ctx, `SELECT id FROM gateway_alert_events WHERE event='quota_reservation_overrun' AND starts_with(dedupe_key,$1) ORDER BY created_at DESC,id DESC LIMIT 1 FOR UPDATE`, prefix).Scan(&candidate)
	if e != nil && !errors.Is(e, pgx.ErrNoRows) {
		return e
	}
	if e == nil {
		// This statement gets a fresh READ COMMITTED snapshot after the
		// shared lock: a delivery committed while we waited is visible.
		result, err := tx.Exec(ctx, `UPDATE gateway_alert_events e SET detail=e.detail||jsonb_build_object('count',(COALESCE((e.detail->>'count')::bigint,1)+1)::text,'reservation_ids',(e.detail->>'reservation_ids')||','||$2::text,'reservation_id',$2::text,'request_id',$3::text,'measured_tokens',$4::text,'measured_usd',COALESCE($5::text,''),'reserved_tokens',$6::text,'reserved_usd',COALESCE($7::text,''))
WHERE e.id=$1 AND octet_length(e.detail::text)<1600 AND NOT EXISTS(SELECT 1 FROM gateway_alert_deliveries d WHERE d.alert_id=e.id)`,
			candidate, id, request, detail["measured_tokens"], nullable(detail["measured_usd"]), detail["reserved_tokens"], nullable(detail["reserved_usd"]))
		if err != nil || result.RowsAffected() == 1 {
			return err
		}
	}
	detail["count"], detail["reservation_ids"] = "1", id
	raw, e := json.Marshal(detail)
	if e != nil {
		return e
	}
	_, e = tx.Exec(ctx, `INSERT INTO gateway_alert_events(event,subject,detail,dedupe_key) VALUES('quota_reservation_overrun',$1,$2,$3) ON CONFLICT(dedupe_key) DO NOTHING`, model, raw, prefix+":"+id)
	return e
}

// quotaOverrunSubjects names the policy subjects a reservation was charged
// to (team, key, end user...), so folded overruns never mix two of them.
func quotaOverrunSubjects(charges []quotaCharge) string { return quotarepo.OverrunSubjects(charges) }
func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// SettleQuota never releases ambiguous work. First terminal decision wins; an
// uncertain reservation is permanently held until a future explicit reconciliation protocol.
func (s *Store) SettleQuota(ctx context.Context, id string, input, output *int64, known, noAttempt bool) error {
	return s.settleQuotaMeasurement(ctx, id, input, output, "", nil, known, noAttempt)
}

// SettleQuotaTokens settles a token measurement whose input may include
// prompt-cache reads and writes, each priced at its approved cache price.
// A cache category the captured rate does not price leaves the reservation
// held as unknown, never charged as plain input.
func (s *Store) SettleQuotaTokens(ctx context.Context, id string, t *config.QuotaTokens, known, noAttempt bool) error {
	if t == nil {
		return s.settleQuota(ctx, id, nil, nil, "", nil, known, noAttempt, nil, nil)
	}
	input, output := t.Input, t.Output
	return s.settleQuota(ctx, id, &input, &output, "", nil, known, noAttempt, nil, t)
}
func (s *Store) SettleQuotaUnits(ctx context.Context, id, unit string, count *int64, known, noAttempt bool) error {
	zero := int64(0)
	return s.settleQuotaMeasurement(ctx, id, &zero, &zero, unit, count, known, noAttempt)
}

// SettleQuotaRealtime settles one realtime response with its usage split by
// category: token dimensions take the totals, money is priced per category
// at the approved rate. Usage the rate cannot price (audio without an audio
// rate) leaves the reservation held as unknown, never charged as text.
func (s *Store) SettleQuotaRealtime(ctx context.Context, id string, t config.QuotaRealtimeTokens) error {
	input, output := t.TextInput+t.AudioInput, t.TextOutput+t.AudioOutput
	return s.settleQuota(ctx, id, &input, &output, "", nil, true, false, &t, nil)
}
func (s *Store) settleQuotaMeasurement(ctx context.Context, id string, input, output *int64, unit string, count *int64, known, noAttempt bool) error {
	return s.settleQuota(ctx, id, input, output, unit, count, known, noAttempt, nil, nil)
}
func (s *Store) settleQuota(ctx context.Context, id string, input, output *int64, unit string, count *int64, known, noAttempt bool, realtime *config.QuotaRealtimeTokens, cached *config.QuotaTokens) error {
	// Folding must see deliveries committed while it waited on their shared
	// event lock, regardless of the operator's session isolation default.
	tx, e := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = durableCommitPolicy(ctx, tx); e != nil {
		return e
	}
	if e = settleQuotaTx(ctx, tx, id, input, output, unit, count, known, noAttempt, realtime, cached); e != nil {
		return e
	}
	return tx.Commit(ctx)
}

// settleQuotaTx is the settlement inside a caller's READ COMMITTED
// transaction with the durable commit policy already applied: the separate
// settlement above and the single charge of a durable finalization
// run the same decision. It never commits.
func settleQuotaTx(ctx context.Context, tx pgx.Tx, id string, input, output *int64, unit string, count *int64, known, noAttempt bool, realtime *config.QuotaRealtimeTokens, cached *config.QuotaTokens) error {
	var e error
	var state string
	var settledInput, settledOutput, settledMeasurement *int64
	var reservedUnit string
	var chargeRaw, rateRaw, alertRaw, overrunRaw, partRatesRaw []byte
	var request, trace, model string
	var reservedTokens int64
	var reservedUnits *int64
	if e = tx.QueryRow(ctx, `SELECT state,charges,rate,input_tokens,output_tokens,alert_policies,request_id,trace_id,measurement_unit,actual_measurement,reserved_tokens,reserved_units,model,overrun_alert,part_rates FROM gateway_quota_reservations WHERE id=$1 FOR UPDATE`, id).Scan(&state, &chargeRaw, &rateRaw, &settledInput, &settledOutput, &alertRaw, &request, &trace, &reservedUnit, &settledMeasurement, &reservedTokens, &reservedUnits, &model, &overrunRaw, &partRatesRaw); e != nil {
		return e
	}
	// A reservation from before the setting existed alerts on every overrun.
	var overrun quotaOverrunAlert
	if overrunRaw != nil {
		if e = json.Unmarshal(overrunRaw, &overrun); e != nil {
			return e
		}
	}
	var chargeReconciled *int64
	var chargeAmount int64
	chargeErr := tx.QueryRow(ctx, `SELECT amount_units FROM gateway_quota_charge_reconciliation WHERE reservation_id=$1`, id).Scan(&chargeAmount)
	if chargeErr == nil {
		chargeReconciled = &chargeAmount
	} else if !errors.Is(chargeErr, pgx.ErrNoRows) {
		return chargeErr
	}
	if chargeReconciled != nil && noAttempt {
		return ErrConflict
	}
	if unit != reservedUnit && !noAttempt {
		known = false
	}
	if state != "reserved" {
		if state == "settled" && (unit != reservedUnit || (unit != "" && (count == nil || settledMeasurement == nil || *count != *settledMeasurement)) || noAttempt || !known || input == nil || output == nil || settledInput == nil || settledOutput == nil || *input != *settledInput || *output != *settledOutput) {
			return ErrConflict
		}
		if state == "released" && !noAttempt {
			return ErrConflict
		}
		return nil
	}
	var charges []quotaCharge
	if e = json.Unmarshal(chargeRaw, &charges); e != nil {
		return e
	}
	var rate *config.QuotaRate
	if rateRaw != nil {
		rate = &config.QuotaRate{}
		if e = json.Unmarshal(rateRaw, rate); e != nil {
			return e
		}
	}
	var units, tokens int64
	target := "unknown"
	if noAttempt {
		target = "released"
	} else if known && (unit == "" || (count != nil && *count >= 0 && *count <= 1_000_000_000_000)) && input != nil && output != nil && *input >= 0 && *output >= 0 && *input <= 100_000_000 && *output <= 100_000_000 && (cached == nil || cached.Valid()) {
		tokens = *input + *output
		target = "settled"
		if rate != nil {
			measurement := int64(0)
			if count != nil {
				measurement = *count
			}
			switch {
			case realtime != nil:
				units, e = config.QuotaRealtimeCost(*rate, *realtime)
			case cached != nil:
				units, e = config.QuotaMeasuredCost(*rate, *cached, unit, measurement)
			default:
				units, e = config.QuotaRateCost(*rate, *input, *output, unit, measurement)
			}
			if e != nil {
				target = "unknown"
			}
		}
		// The other models the answer reports, each at the rate the
		// reservation captured for it; one no captured rate prices leaves
		// the whole reservation unknown, never charged at zero.
		if target == "settled" && cached != nil && len(cached.ModelParts()) > 0 {
			captured, decodeErr := decodeQuotaPartRates(partRatesRaw)
			if decodeErr != nil {
				return decodeErr
			}
			extraTokens, extraUnits, priced := quotaPartsCost(cached, captured, rate != nil)
			if !priced || unit != "" {
				target = "unknown"
			} else {
				tokens += extraTokens
				units += extraUnits
			}
		}
	}
	if chargeReconciled != nil {
		units = *chargeReconciled
	}
	if target == "unknown" {
		_, e = tx.Exec(ctx, `UPDATE gateway_quota_reservations SET state='unknown',settled_at=clock_timestamp() WHERE id=$1`, id)
		if e != nil {
			return e
		}
		return nil
	}
	sort.Slice(charges, func(i, j int) bool { return quotaCounterKey(charges[i]) < quotaCounterKey(charges[j]) })
	for _, c := range charges {
		actual := units
		if quotaTokenDimension(c.Dimension) {
			actual = tokens
		}
		if target == "released" {
			actual = 0
		}
		reserved := c.Reserved
		if !quotaTokenDimension(c.Dimension) && chargeReconciled != nil {
			reserved = *chargeReconciled
		}
		result, e := tx.Exec(ctx, `UPDATE gateway_quota_counters SET used=used-$1+$2 WHERE subject=$3 AND subject_id=$4 AND dimension=$5 AND window_start=$6 AND used >= $1 AND used-$1 <= 9223372036854775807-$2`, reserved, actual, c.Subject, c.SubjectID, c.Dimension, c.Window)
		if e != nil {
			return e
		}
		if result.RowsAffected() != 1 {
			return errors.New("quota counter integrity failure")
		}
	}
	policies, decodeErr := decodeQuotaCapturedPolicies(alertRaw)
	if decodeErr != nil {
		e = decodeErr
		return e
	}
	if e = quotaAlertsTx(ctx, tx, policies, charges, "settlement", request, trace); e != nil {
		return e
	}
	if target == "settled" && unit == "" {
		if e = quotaOverrunAlertTx(ctx, tx, id, request, model, charges, reservedTokens, tokens, rate, reservedUnits, units, overrun); e != nil {
			return e
		}
	}
	var in, out *int64
	var actual *int64
	if target == "settled" {
		in = input
		out = output
		actual = &units
	}
	_, e = tx.Exec(ctx, `UPDATE gateway_quota_reservations SET state=$2,input_tokens=$3,output_tokens=$4,actual_units=$5,actual_measurement=$6,settled_at=clock_timestamp() WHERE id=$1`, id, target, in, out, actual, count)
	if e != nil {
		return e
	}
	return nil
}

// quotaCounterPruneBatch bounds each delete, so the pruner never holds many
// row locks or a long transaction while admission runs.
const quotaCounterPruneBatch = 1000

// quotaCounterPruneSQL deletes counters whose window ended more than an hour
// ago. Admission only ever writes the current window, so an ended window is
// never charged again; the exception is a reservation still open (reserved or
// unknown), which a later settlement or finance reconciliation updates in
// place, so its counters stay. SKIP LOCKED lets replicas prune concurrently
// without waiting on each other or on admission, and the window_start bound
// (every window is at least a minute long) lets the window index find the
// candidates.
const quotaCounterWindowEndSQL = `CASE c.dimension WHEN 'tokens' THEN c.window_start+interval '1 minute' WHEN 'tokens_day' THEN ((c.window_start AT TIME ZONE 'UTC')+interval '1 day') AT TIME ZONE 'UTC' WHEN 'day' THEN ((c.window_start AT TIME ZONE 'UTC')+interval '1 day') AT TIME ZONE 'UTC' WHEN 'month' THEN ((c.window_start AT TIME ZONE 'UTC')+interval '1 month') AT TIME ZONE 'UTC' WHEN 'week' THEN ((c.window_start AT TIME ZONE 'UTC')+interval '7 days') AT TIME ZONE 'UTC' WHEN 'quarter' THEN ((c.window_start AT TIME ZONE 'UTC')+interval '3 months') AT TIME ZONE 'UTC' WHEN 'year' THEN ((c.window_start AT TIME ZONE 'UTC')+interval '1 year') AT TIME ZONE 'UTC' ELSE NULL END`

const quotaCounterPruneSQL = `WITH open AS (
  SELECT DISTINCT ch->>'subject' AS subject,ch->>'subject_id' AS subject_id,ch->>'dimension' AS dimension,(ch->>'window')::timestamptz AS window_start
  FROM gateway_quota_reservations r,jsonb_array_elements(r.charges) ch WHERE r.state IN('reserved','unknown')
), victims AS (
  SELECT c.ctid FROM gateway_quota_counters c
  WHERE c.dimension<>'lifetime' AND c.window_start < clock_timestamp()-interval '1 hour 1 minute'
    AND ` + quotaCounterWindowEndSQL + ` < clock_timestamp()-interval '1 hour'
    AND NOT EXISTS(SELECT 1 FROM open o WHERE o.subject=c.subject AND o.subject_id=c.subject_id AND o.dimension=c.dimension AND o.window_start=c.window_start)
  ORDER BY c.window_start LIMIT $1 FOR UPDATE OF c SKIP LOCKED
)
DELETE FROM gateway_quota_counters WHERE ctid IN (SELECT ctid FROM victims)`

// PruneQuotaCounters removes the counters of ended windows in bounded
// batches until none is left or ctx ends, and returns how many it removed.
// Without it every window of every subject (including each end user a client
// declares) would stay in gateway_quota_counters forever.
func (s *Store) PruneQuotaCounters(ctx context.Context) (int64, error) {
	var total int64
	for {
		tag, err := s.pool.Exec(ctx, quotaCounterPruneSQL, quotaCounterPruneBatch)
		if err != nil {
			return total, err
		}
		total += tag.RowsAffected()
		if tag.RowsAffected() < quotaCounterPruneBatch {
			return total, nil
		}
	}
}

func (s *Store) QuotaLedger(ctx context.Context, limit, offset int) ([]QuotaReservation, error) {
	if limit < 1 || limit > 100 || offset < 0 || offset > 10000 {
		return nil, fmt.Errorf("invalid quota ledger page")
	}
	rows, e := s.pool.Query(ctx, `SELECT id,request_id,trace_id,key_id,team_id,model,provider_id,upstream_model,state,reserved_tokens,reserved_units,input_tokens,output_tokens,actual_units,created_at,settled_at,rate IS NOT NULL,measurement_unit,measurement_variant,reserved_measurement,actual_measurement,attribution,part_rates FROM gateway_quota_reservations ORDER BY created_at DESC,id DESC LIMIT $1 OFFSET $2`, limit, offset)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	items := []QuotaReservation{}
	for rows.Next() {
		var r QuotaReservation
		var units int64
		var actual *int64
		var attributionRaw, partRatesRaw []byte
		if e = rows.Scan(&r.ID, &r.RequestID, &r.TraceID, &r.KeyID, &r.TeamID, &r.Model, &r.ProviderID, &r.UpstreamModel, &r.State, &r.ReservedTokens, &units, &r.InputTokens, &r.OutputTokens, &actual, &r.CreatedAt, &r.SettledAt, &r.BudgetApplied, &r.Unit, &r.Variant, &r.ReservedMeasurement, &r.ActualMeasurement, &attributionRaw, &partRatesRaw); e != nil {
			return nil, e
		}
		// The models a reservation also holds, named without their
		// captured prices.
		parts, e := decodeQuotaPartRates(partRatesRaw)
		if e != nil {
			return nil, e
		}
		for _, p := range parts {
			r.PartRates = append(r.PartRates, QuotaPartRate{Kind: p.Kind, ProviderID: p.ProviderID, Model: p.Model})
		}
		if len(attributionRaw) > 0 && string(attributionRaw) != "{}" {
			r.Attribution = &QuotaAttribution{}
			if e = json.Unmarshal(attributionRaw, r.Attribution); e != nil {
				return nil, e
			}
		}
		r.ReservedUSD = config.QuotaUSD(units)
		if r.State == "settled" && r.InputTokens != nil && r.OutputTokens != nil && *r.InputTokens+*r.OutputTokens > r.ReservedTokens {
			r.OverrunTokens = *r.InputTokens + *r.OutputTokens - r.ReservedTokens
		}
		if r.State == "settled" && actual != nil && r.BudgetApplied && *actual > units {
			r.OverrunUSD = config.QuotaUSD(*actual - units)
		}
		if actual != nil && r.BudgetApplied {
			s := config.QuotaUSD(*actual)
			r.ActualUSD = &s
		}
		items = append(items, r)
	}
	return items, rows.Err()
}

// A permanent ceiling has no retry clock. Zero is private absence, never a
// promise that an operator edit or reconciliation will happen in one second.
// quotaRefusal is the refusal of counter key for charge c. A reservation
// larger than the whole limit is refused in every window at that limit:
// ExceedsLimit. Every refusal carries its window's RetryAfter all the same:
// the gateway answers a final refusal only over the caller's own ceiling,
// and over another subject's the ordinary retryable one, which must not
// differ from a refusal of a window that is merely full.
func quotaRefusal(c quotaCharge, key string, limits map[string]int64, policyIDs map[string]string, resets map[string]time.Time, now time.Time) *QuotaExceeded {
	return &QuotaExceeded{PolicyID: policyIDs[key], Dimension: c.Dimension, Child: c.Subject == config.QuotaChildSubject, Limit: limits[key], ResetsAt: resets[key], Subject: c.Subject, Reserved: c.Reserved, ExceedsLimit: c.Reserved > limits[key], RetryAfter: quotaRetryAfter(now, resets[key])}
}

func quotaRetryAfter(now, end time.Time) int {
	if end.IsZero() {
		return 0
	}
	return max(1, int(end.Sub(now).Seconds())+1)
}
