package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"sort"
)

var ErrQuotaBaseMismatch = quotarepo.ErrQuotaBaseMismatch
var ErrQuotaProfile = quotarepo.ErrQuotaProfile
var ErrQuotaPolicyNotFound = quotarepo.ErrQuotaPolicyNotFound
var ErrQuotaPolicyInvalid = quotarepo.ErrQuotaPolicyInvalid

type QuotaCatalog = quotarepo.QuotaCatalog
type quotaControl struct {
	QuotaCatalog
	overrides        map[string]config.QuotaPolicy
	ratesOverride    bool
	settingsOverride *config.QuotaSettings
	baseCalendar     bool
	baseLifetime     bool
	baseTemporary    []quotaTemporaryContext
	baseGlobal       bool
	baseProvider     bool
}

func quotaControlTx(ctx context.Context, tx pgx.Tx, base config.QuotaConfig, exclusive bool) (quotaControl, error) {
	v := quotaControl{overrides: map[string]config.QuotaPolicy{}}
	v.BaseFingerprint = config.QuotaBaseFingerprint(base)
	baseTemporaryRaw, _ := json.Marshal(quotaBaseTemporarySnapshot(base.Policies))
	if _, e := tx.Exec(ctx, `INSERT INTO gateway_quota_state(id,version,base_fingerprint,base_calendar_periods_present,base_lifetime_periods_present,base_temporary_snapshot,base_global_budgets_present,base_provider_budgets_present) VALUES(1,0,$1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, v.BaseFingerprint, quotaBaseHasCalendar(base.Policies), quotaBaseHasLifetime(base.Policies), baseTemporaryRaw, quotaBaseHasSubject(base.Policies, "global"), quotaBaseHasSubject(base.Policies, "provider")); e != nil {
		return v, e
	}
	var raw, rates, settings, temporary []byte
	lock := " FOR SHARE"
	if exclusive {
		lock = " FOR UPDATE"
	}
	if e := tx.QueryRow(ctx, `SELECT version,base_fingerprint,policy_overrides,rates_override,settings_override,base_calendar_periods_present,base_lifetime_periods_present,base_temporary_snapshot,base_global_budgets_present,base_provider_budgets_present FROM gateway_quota_state WHERE id=1`+lock).Scan(&v.Version, &v.StoredBaseFingerprint, &raw, &rates, &settings, &v.baseCalendar, &v.baseLifetime, &temporary, &v.baseGlobal, &v.baseProvider); e != nil {
		return v, e
	}
	var snapshotErr error
	v.baseTemporary, snapshotErr = decodeQuotaTemporarySnapshot(temporary)
	if snapshotErr != nil {
		return v, snapshotErr
	}
	v.BaseTemporaryIncreasePresent = len(v.baseTemporary) > 0
	v.BaseGlobalBudgetsPresent = v.baseGlobal
	v.BaseProviderBudgetsPresent = v.baseProvider
	v.BaseCalendarPeriodsPresent = v.baseCalendar
	v.BaseLifetimePeriodsPresent = v.baseLifetime
	v.SettingsSource = "yaml"
	if base.Settings != nil {
		v.Settings = *base.Settings
	}
	if settings != nil {
		v.settingsOverride = &config.QuotaSettings{}
		if e := json.Unmarshal(settings, v.settingsOverride); e != nil {
			return v, e
		}
		if e := config.ValidateQuotaSettings(*v.settingsOverride); e != nil {
			return v, e
		}
		v.Settings, v.SettingsSource = *v.settingsOverride, "console"
	}
	v.Settings = v.Settings.Effective()
	if e := json.Unmarshal(raw, &v.overrides); e != nil {
		return v, e
	}
	if v.overrides == nil {
		return v, errors.New("invalid quota policy override object")
	}
	for id, p := range v.overrides {
		if p.ID != id {
			return v, errors.New("quota override identity mismatch")
		}
	}
	q := config.CloneQuotaConfig(base)
	for i := range q.Policies {
		q.Policies[i].Source = "yaml"
	}
	for id, p := range v.overrides {
		p.Source = "console"
		found := false
		for i := range q.Policies {
			if q.Policies[i].ID == id {
				q.Policies[i] = p
				found = true
				break
			}
		}
		if !found {
			q.Policies = append(q.Policies, p)
		}
	}
	if rates != nil {
		if e := json.Unmarshal(rates, &q.Rates); e != nil {
			return v, e
		}
		v.ratesOverride = true
	}
	if e := config.ValidateQuotaConfig(q); e != nil {
		return v, e
	}
	sort.Slice(q.Policies, func(i, j int) bool { return q.Policies[i].ID < q.Policies[j].ID })
	v.RatesSource = "yaml"
	if v.ratesOverride {
		v.RatesSource = "console"
	}
	v.Policies = q.Policies
	v.Rates = q.Rates
	v.BaseMismatch = v.BaseFingerprint != v.StoredBaseFingerprint
	return v, nil
}
func (s *Store) QuotaCatalog(ctx context.Context, base config.QuotaConfig) (QuotaCatalog, error) {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return QuotaCatalog{}, e
	}
	defer tx.Rollback(ctx)
	v, e := quotaControlTx(ctx, tx, base, false)
	if e != nil {
		return v.QuotaCatalog, e
	}
	return v.QuotaCatalog, tx.Commit(ctx)
}

// Quota writes revalidate administrators under lock, not just at HTTP entry.
func quotaAdminTx(ctx context.Context, tx pgx.Tx) error {
	actor := auditActor(ctx)
	if scope := organizationScope(ctx); scope != "" {
		// An organization admin writes only its organization's policies;
		// writeQuota checks each one.
		return organizationAdminActorTx(ctx, tx, scope)
	}
	if actor == "bootstrap_admin" {
		return nil
	}
	var role string
	e := tx.QueryRow(ctx, `SELECT role FROM gateway_console_users WHERE id=$1 AND disabled_at IS NULL FOR UPDATE`, actor).Scan(&role)
	if errors.Is(e, pgx.ErrNoRows) || e == nil && role != "admin" {
		return ErrTeamForbidden
	}
	return e
}
func (s *Store) writeQuota(ctx context.Context, base config.QuotaConfig, expected int64, fingerprint, requestID, action, id string, edit func(*quotaControl) error) (int64, error) {
	if e := config.ValidateQuotaConfig(base); e != nil {
		return 0, e
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return 0, e
	}
	defer tx.Rollback(ctx)
	if e = quotaAdminTx(ctx, tx); e != nil {
		return 0, e
	}
	// After the actor's row and before quota state, as in rule set
	// publication, so a quota write and a publication never wait on each
	// other in opposite order.
	if e = lockAttribution(ctx, tx); e != nil {
		return 0, e
	}
	if e = lockQuotaCalendarMutation(ctx, tx); e != nil {
		return 0, e
	}

	v, e := quotaControlTx(ctx, tx, base, true)
	if e != nil {
		return 0, e
	}
	if v.Version != expected || fingerprint != v.BaseFingerprint {
		return v.Version, ErrConflict
	}
	if action != "quota.base.adopt" && v.BaseMismatch {
		return v.Version, ErrQuotaBaseMismatch
	}
	before := config.CloneQuotaPolicies(v.Policies)
	if e = edit(&v); e != nil {
		return v.Version, e
	}
	if e = checkScopedQuotaWrite(ctx, tx, base, action, id, before, v.Policies); e != nil {
		return v.Version, e
	}
	var auditOrg *string
	if action == "quota.policy.upsert" || action == "quota.policy.revert" {
		if auditOrg, e = quotaAuditOrganization(ctx, tx, findQuotaPolicy(v.Policies, id), findQuotaPolicy(before, id)); e != nil {
			return v.Version, e
		}
	}
	if e = checkQuotaGroupReferencesTx(ctx, tx, before, v.Policies); e != nil {
		return v.Version, e
	}
	newBaseCalendar := v.baseCalendar
	newBaseLifetime := v.baseLifetime
	newBaseTemporary := v.baseTemporary
	newBaseGlobal, newBaseProvider := v.baseGlobal, v.baseProvider
	if action == "quota.base.adopt" {
		newBaseCalendar = quotaBaseHasCalendar(base.Policies)
		newBaseLifetime = quotaBaseHasLifetime(base.Policies)
		newBaseTemporary = quotaBaseTemporarySnapshot(base.Policies)
		newBaseGlobal, newBaseProvider = quotaBaseHasSubject(base.Policies, "global"), quotaBaseHasSubject(base.Policies, "provider")
	}
	if e = checkQuotaCalendarMutation(ctx, tx, action, id, before, v.Policies, quotaBasePresence{Calendar: v.baseCalendar, Lifetime: v.baseLifetime, Temporary: len(v.baseTemporary) > 0, Global: v.baseGlobal, Provider: v.baseProvider}, quotaBasePresence{Calendar: newBaseCalendar, Lifetime: newBaseLifetime, Temporary: len(newBaseTemporary) > 0, Global: newBaseGlobal, Provider: newBaseProvider}); e != nil {
		return v.Version, e
	}
	if action == "quota.policy.upsert" || action == "quota.policy.revert" || action == "quota.base.adopt" {
		if e = checkQuotaProviderRegistry(ctx, v.Policies); e != nil {
			return v.Version, e
		}
	}
	q := config.QuotaConfig{Policies: v.Policies, Rates: v.Rates}
	if e = registerQuotaRates(ctx, tx, v.Rates); e != nil {
		return v.Version, e
	}
	if e = config.ValidateQuotaConfig(q); e != nil {
		return v.Version, e
	}
	raw, e := json.Marshal(v.overrides)
	if e != nil {
		return v.Version, e
	}
	var rates, settings []byte
	if v.ratesOverride {
		rates, e = json.Marshal(v.Rates)
		if e != nil {
			return v.Version, e
		}
	}
	if v.settingsOverride != nil {
		if e = config.ValidateQuotaSettings(*v.settingsOverride); e != nil {
			return v.Version, e
		}
		if settings, e = json.Marshal(v.settingsOverride); e != nil {
			return v.Version, e
		}
	}
	v.Version++
	temporaryRaw, _ := json.Marshal(newBaseTemporary)
	if _, e = tx.Exec(ctx, `UPDATE gateway_quota_state SET version=$1,base_fingerprint=$2,policy_overrides=$3,rates_override=$4,settings_override=$5,base_calendar_periods_present=$6,base_lifetime_periods_present=$7,base_temporary_snapshot=$8,base_global_budgets_present=$9,base_provider_budgets_present=$10 WHERE id=1`, v.Version, v.BaseFingerprint, raw, rates, settings, newBaseCalendar, newBaseLifetime, temporaryRaw, newBaseGlobal, newBaseProvider); e != nil {
		return 0, e
	}
	historyAfter := v.Policies
	if action == "quota.base.adopt" {
		historyAfter = base.Policies
	}
	if e = writeQuotaTemporaryHistory(ctx, tx, action, id, requestID, v.Version, before, historyAfter, v.baseTemporary, newBaseTemporary); e != nil {
		return 0, e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version,organization_id) VALUES($1,$2,$3,$4,$5,$6)`, action, id, auditActor(ctx), requestID, v.Version, auditOrg); e != nil {
		return 0, e
	}
	return v.Version, tx.Commit(ctx)
}
func (s *Store) UpsertQuotaPolicy(ctx context.Context, base config.QuotaConfig, p config.QuotaPolicy, version int64, fingerprint, requestID string) (int64, error) {
	p.Source = ""
	return s.writeQuota(ctx, base, version, fingerprint, requestID, "quota.policy.upsert", p.ID, func(v *quotaControl) error {
		var previous *config.QuotaPolicy
		for i := range v.Policies {
			if v.Policies[i].ID == p.ID {
				copy := v.Policies[i]
				previous = &copy
				break
			}
		}
		preserveOmittedQuotaTemporaryIncrease(ctx, previous, &p)
		p = config.CloneQuotaPolicies([]config.QuotaPolicy{p})[0]
		if config.ValidateQuotaTemporaryIncrease(p) != nil {
			return ErrQuotaPolicyInvalid
		}

		v.overrides[p.ID] = p
		for i := range v.Policies {
			if v.Policies[i].ID == p.ID {
				v.Policies[i] = p
				return nil
			}
		}
		v.Policies = append(v.Policies, p)
		return nil
	})
}
func (s *Store) DeleteQuotaPolicy(ctx context.Context, base config.QuotaConfig, id string, version int64, fingerprint, requestID string) (int64, error) {
	return s.writeQuota(ctx, base, version, fingerprint, requestID, "quota.policy.revert", id, func(v *quotaControl) error {
		if _, ok := v.overrides[id]; !ok {
			return ErrQuotaPolicyNotFound
		}
		delete(v.overrides, id)
		for i, p := range v.Policies {
			if p.ID == id {
				v.Policies = append(v.Policies[:i], v.Policies[i+1:]...)
				break
			}
		}
		for _, p := range base.Policies {
			if p.ID == id {
				v.Policies = append(v.Policies, p)
				break
			}
		}
		return nil
	})
}
func (s *Store) ReplaceQuotaRates(ctx context.Context, base config.QuotaConfig, rates []config.QuotaRate, version int64, fingerprint, requestID string) (int64, error) {
	return s.writeQuota(ctx, base, version, fingerprint, requestID, "quota.rates.replace", "quota_rates", func(v *quotaControl) error {
		v.Rates = config.CloneQuotaRates(rates)
		v.ratesOverride = true
		return nil
	})
}
func (s *Store) AdoptQuotaBase(ctx context.Context, base config.QuotaConfig, version int64, fingerprint, requestID string) (int64, error) {
	return s.writeQuota(ctx, base, version, fingerprint, requestID, "quota.base.adopt", "quotas", func(v *quotaControl) error { return nil })
}

// Approval revisions are immutable even after a catalog entry is removed.
func registerQuotaRates(ctx context.Context, tx pgx.Tx, rates []config.QuotaRate) error {
	rates = config.CloneQuotaRates(rates)
	sort.Slice(rates, func(i, j int) bool {
		return rates[i].ProviderID+"\x00"+rates[i].Model+"\x00"+rates[i].Revision < rates[j].ProviderID+"\x00"+rates[j].Model+"\x00"+rates[j].Revision
	})
	for _, r := range rates {
		raw, _ := json.Marshal(r)
		if _, e := tx.Exec(ctx, `INSERT INTO gateway_quota_approved_rates(provider_id,model,revision,body)VALUES($1,$2,$3,$4)ON CONFLICT DO NOTHING`, r.ProviderID, r.Model, r.Revision, raw); e != nil {
			return e
		}
		var equal bool
		if e := tx.QueryRow(ctx, `SELECT body=$4::jsonb FROM gateway_quota_approved_rates WHERE provider_id=$1 AND model=$2 AND revision=$3`, r.ProviderID, r.Model, r.Revision, raw).Scan(&equal); e != nil {
			return e
		}
		if !equal {
			return ErrConflict
		}
	}
	return nil
}

// ReplaceQuotaSettings stores the console's quota settings in place of the
// YAML base's, until reverted.
func (s *Store) ReplaceQuotaSettings(ctx context.Context, base config.QuotaConfig, settings config.QuotaSettings, version int64, fingerprint, requestID string) (int64, error) {
	if e := config.ValidateQuotaSettings(settings); e != nil {
		return 0, e
	}
	return s.writeQuota(ctx, base, version, fingerprint, requestID, "quota.settings.replace", "quota_settings", func(v *quotaControl) error {
		v.settingsOverride = &settings
		return nil
	})
}

// RevertQuotaSettings returns the quota settings to the YAML base.
func (s *Store) RevertQuotaSettings(ctx context.Context, base config.QuotaConfig, version int64, fingerprint, requestID string) (int64, error) {
	return s.writeQuota(ctx, base, version, fingerprint, requestID, "quota.settings.revert", "quota_settings", func(v *quotaControl) error {
		v.settingsOverride = nil
		return nil
	})
}

func (s *Store) RevertQuotaRates(ctx context.Context, base config.QuotaConfig, version int64, fingerprint, requestID string) (int64, error) {
	return s.writeQuota(ctx, base, version, fingerprint, requestID, "quota.rates.revert", "quota_rates", func(v *quotaControl) error {
		v.Rates = config.CloneQuotaRates(base.Rates)
		v.ratesOverride = false
		return nil
	})
}

func quotaBaseHasCalendar(policies []config.QuotaPolicy) bool {
	for _, p := range policies {
		if config.QuotaPolicyExtendedPeriod(p) {
			return true
		}
	}
	return false
}

func quotaBaseHasLifetime(policies []config.QuotaPolicy) bool {
	for _, p := range policies {
		if config.QuotaPolicyLifetimePeriod(p) {
			return true
		}
	}
	return false
}

func quotaBaseHasSubject(policies []config.QuotaPolicy, subject string) bool {
	for _, p := range policies {
		if p.Subject == subject {
			return true
		}
	}
	return false
}
