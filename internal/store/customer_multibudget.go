package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

// Customer budget windows and organization auto-registration.
//
// A customer level (organization, customer team, member, profile) may carry
// up to four budget windows with distinct periods, for example 1 USD a day
// and 5 USD a month. Every money window of a level is already charged by
// each reservation (so a period change never resets spend); a window is
// therefore only one more ceiling on a counter the reservation locks
// anyway. Each window becomes its own synthesized quota policy, so the
// request fits all of them or none in one transaction, settlement moves
// them together and a refusal names the window's policy and dimension.

// MaxCustomerBudgetWindows bounds the budget windows of one level.
const MaxCustomerBudgetWindows = 4

// ErrCustomerWindowsDisabled refuses a request of a level that holds
// several budget windows while customer_budget_windows is off: the stored
// ceilings are never silently reduced to the first one.
var ErrCustomerWindowsDisabled = errors.New("customer budget windows are disabled while a customer level holds several")

// CustomerBudgetWindow is one ceiling of a level: a positive USD amount in
// one period.
type CustomerBudgetWindow struct {
	BudgetUSD    string `json:"budget_usd"`
	BudgetPeriod string `json:"budget_period"`
}

// CustomerEffectiveWindow is one effective window with its committed spend
// (settled plus open holds) and where its ceiling comes from (override,
// own or profile).
type CustomerEffectiveWindow struct {
	BudgetUSD    string    `json:"budget_usd"`
	BudgetPeriod string    `json:"budget_period"`
	CommittedUSD string    `json:"committed_usd"`
	WindowStart  time.Time `json:"window_start"`
	Source       string    `json:"source"`
}

// v300: budget windows of a customer record, the window a member override
// replaces, the auto-registered mark of an organization, and the captured
// policies of a reservation with four windows per customer level. The new
// columns have constant defaults (no rewrite); the widened bound is NOT
// VALID because every existing row satisfies the narrower one.
func migrateCustomerBudgetWindows(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=300)`).Scan(&exists); e != nil || exists {
		return e
	}
	const periods = `'day','week','month','quarter','year','lifetime'`
	_, err := tx.Exec(ctx, fmt.Sprintf(`ALTER TABLE gateway_customer_records ADD COLUMN budgets JSONB NOT NULL DEFAULT '[]' CHECK(jsonb_typeof(budgets)='array' AND jsonb_array_length(budgets)<=%d AND octet_length(budgets::text)<=1024), ADD COLUMN override_period TEXT CHECK(override_period IS NULL OR override_period IN(%s)), ADD COLUMN auto_registered BOOLEAN NOT NULL DEFAULT false CHECK(NOT auto_registered OR kind='org');
ALTER TABLE gateway_customer_override_requests ADD COLUMN budget_period TEXT CHECK(budget_period IS NULL OR budget_period IN(%s));
ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_reservations_alert_policies_check;
ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_reservations_alert_policies_check CHECK(jsonb_typeof(alert_policies)='array' AND jsonb_array_length(alert_policies)<=%d AND octet_length(alert_policies::text)<=393216) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(300)`, MaxCustomerBudgetWindows, periods, periods, quotarepo.MaxCustomerWindowCapturedPolicies))
	return err
}

// customerPeriodOrder sorts windows shortest period first.
func customerPeriodOrder(period string) int {
	for i, p := range config.MoneyQuotaBudgetPeriods() {
		if p == period {
			return i
		}
	}
	return -1
}

// normalizeCustomerWindows validates a budget's windows and settles its two
// spellings, so that a client written for one budget keeps working when it
// reads a record and writes it back:
//   - no Budgets: BudgetUSD and BudgetPeriod are the one window, or none;
//   - one entry and no BudgetUSD: that entry is the window;
//   - one entry beside the same BudgetUSD and BudgetPeriod: one window;
//   - one entry beside a different BudgetUSD: one of the two is what the
//     client read and the other what it changed, which only the stored
//     record tells apart. The entry is kept in conflict and
//     resolveCustomerWindowConflict decides inside the write;
//   - several entries: they are the whole list, and a BudgetUSD sent with
//     them must be their first window's (as a read returns it). A different
//     one is a client changing one budget of a level that has several: it
//     is refused, never silently dropped.
func normalizeCustomerWindows(b *CustomerBudget) error {
	b.conflict = nil
	if len(b.Budgets) == 1 && b.BudgetUSD != "" {
		one := b.Budgets[0]
		if one.BudgetPeriod == "" {
			one.BudgetPeriod = "month"
		}
		n, err := config.QuotaDecimalUnits(one.BudgetUSD)
		own, e := config.QuotaDecimalUnits(b.BudgetUSD)
		if err != nil || e != nil || n <= 0 || own <= 0 || !config.ValidQuotaBudgetPeriod(one.BudgetPeriod) {
			return ErrCustomerInvalid
		}
		if n != own || one.BudgetPeriod != b.BudgetPeriod {
			b.conflict = &CustomerBudgetWindow{BudgetUSD: config.QuotaUSD(n), BudgetPeriod: one.BudgetPeriod}
		}
		b.Budgets = nil
	}
	if len(b.Budgets) == 0 {
		b.Budgets = []CustomerBudgetWindow{}
		if b.BudgetUSD == "" {
			return nil
		}
		n, err := config.QuotaDecimalUnits(b.BudgetUSD)
		if err != nil || n <= 0 {
			return ErrCustomerInvalid
		}
		b.BudgetUSD = config.QuotaUSD(n)
		b.Budgets = append(b.Budgets, CustomerBudgetWindow{BudgetUSD: b.BudgetUSD, BudgetPeriod: b.BudgetPeriod})
		return nil
	}
	if len(b.Budgets) > MaxCustomerBudgetWindows {
		return ErrCustomerInvalid
	}
	out := make([]CustomerBudgetWindow, 0, len(b.Budgets))
	seen := map[string]bool{}
	for _, w := range b.Budgets {
		if w.BudgetPeriod == "" {
			w.BudgetPeriod = "month"
		}
		n, err := config.QuotaDecimalUnits(w.BudgetUSD)
		if err != nil || n <= 0 || !config.ValidQuotaBudgetPeriod(w.BudgetPeriod) || seen[w.BudgetPeriod] {
			return ErrCustomerInvalid
		}
		seen[w.BudgetPeriod] = true
		out = append(out, CustomerBudgetWindow{BudgetUSD: config.QuotaUSD(n), BudgetPeriod: w.BudgetPeriod})
	}
	sort.Slice(out, func(i, j int) bool {
		return customerPeriodOrder(out[i].BudgetPeriod) < customerPeriodOrder(out[j].BudgetPeriod)
	})
	if b.BudgetUSD != "" && len(out) > 1 {
		if n, err := config.QuotaDecimalUnits(b.BudgetUSD); err != nil || config.QuotaUSD(n) != out[0].BudgetUSD || b.BudgetPeriod != out[0].BudgetPeriod {
			return ErrCustomerInvalid
		}
	}
	b.Budgets, b.BudgetUSD, b.BudgetPeriod = out, out[0].BudgetUSD, out[0].BudgetPeriod
	return nil
}

// resolveCustomerWindowConflict settles a write that sent one budgets entry
// beside a different budget_usd, against the record as stored (locked by
// the write): the side that still equals what a read returned is the stale
// echo and the other side is the change. budget_usd and budget_period echo
// the stored first window; the one entry echoes a stored single window.
// When neither side is an echo (also on a create) the write is refused: it
// names two different budgets and nothing says which one is meant.
func resolveCustomerWindowConflict(b *CustomerBudget, stored []CustomerBudgetWindow, found bool) error {
	if b.conflict == nil {
		return nil
	}
	entry := *b.conflict
	b.conflict = nil
	if !found || len(stored) == 0 {
		return ErrCustomerInvalid
	}
	sent := CustomerBudgetWindow{BudgetUSD: b.BudgetUSD, BudgetPeriod: b.BudgetPeriod}
	switch {
	case len(stored) == 1 && entry == stored[0]:
		// The list is what was read; budget_usd is the change (already set).
		return nil
	case sent == stored[0]:
		// budget_usd is what was read; the list (one window now) is the change.
		b.Budgets, b.BudgetUSD, b.BudgetPeriod = []CustomerBudgetWindow{entry}, entry.BudgetUSD, entry.BudgetPeriod
		return nil
	}
	return ErrCustomerInvalid
}

// customerWindowsJSON is the stored form: only a level with several
// windows stores the list; one window lives in budget_units and
// budget_period alone, as it always did.
func customerWindowsJSON(list []CustomerBudgetWindow) []byte {
	if len(list) < 2 {
		return []byte(`[]`)
	}
	raw, _ := json.Marshal(list)
	return raw
}

// scanCustomerWindows reads a record's windows: the stored list, else the
// single budget, else none. A stored list that cannot be read is an error,
// never one window: a reservation must not enforce fewer ceilings than the
// record holds.
func scanCustomerWindows(raw []byte, usd, period string) ([]CustomerBudgetWindow, error) {
	out := []CustomerBudgetWindow{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, fmt.Errorf("customer record budgets: %w", err)
		}
	}
	for _, w := range out {
		if n, err := config.QuotaDecimalUnits(w.BudgetUSD); err != nil || n <= 0 || !config.ValidQuotaBudgetPeriod(w.BudgetPeriod) {
			return nil, errors.New("customer record budgets: invalid stored window")
		}
	}
	if len(out) == 0 && usd != "" {
		out = append(out, CustomerBudgetWindow{BudgetUSD: usd, BudgetPeriod: period})
	}
	return out, nil
}

// customerOverrideWindowTx refuses an override that names a period none of
// the member's current windows has (own, else its profile's): it would
// change nothing while reading as applied. A member without a budget takes
// any period (the override is then its one ceiling), and no period is the
// first window. Windows that change later are handled at reservation: an
// override whose window is gone changes nothing.
func customerOverrideWindowTx(ctx context.Context, tx pgx.Tx, team, org, member, period string) error {
	if period == "" {
		return nil
	}
	v, err := scanCustomerRecord(tx.QueryRow(ctx, `SELECT `+customerColumns+` FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind='member' AND id=$3`, team, org, member))
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrCustomerNotFound
	}
	if err != nil {
		return err
	}
	profiles := map[string]CustomerRecord{}
	if v.ProfileID != "" {
		p, err := scanCustomerRecord(tx.QueryRow(ctx, `SELECT `+customerColumns+` FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind='profile' AND id=$3`, team, org, v.ProfileID))
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil {
			profiles[p.ID] = p
		}
	}
	b, _ := customerBaseBudget(v, profiles)
	if customerOverrideTarget(b, &CustomerOverride{BudgetPeriod: period}) < 0 {
		return ErrCustomerInvalid
	}
	return nil
}

// customerOverrideTarget is the index of the window a member override
// replaces: the one of its period, or the first when it names none (also
// the single unlimited ceiling of a member without a budget). -1: the
// override names a period none of the member's windows has, or is absent.
func customerOverrideTarget(b CustomerBudget, o *CustomerOverride) int {
	if o == nil {
		return -1
	}
	if len(b.Budgets) == 0 || o.BudgetPeriod == "" {
		return 0
	}
	for i, w := range b.Budgets {
		if w.BudgetPeriod == o.BudgetPeriod {
			return i
		}
	}
	return -1
}

// customerApplyOverride replaces the targeted window's ceiling in b and
// reports whether the override changed anything.
func customerApplyOverride(b *CustomerBudget, o CustomerOverride) bool {
	target := customerOverrideTarget(*b, &o)
	if target < 0 {
		return false
	}
	if len(b.Budgets) == 0 {
		period := b.BudgetPeriod
		if o.BudgetPeriod != "" {
			period = o.BudgetPeriod
		}
		b.BudgetUSD, b.BudgetPeriod = o.BudgetUSD, period
		b.Budgets = []CustomerBudgetWindow{{BudgetUSD: o.BudgetUSD, BudgetPeriod: period}}
		return true
	}
	b.Budgets = append([]CustomerBudgetWindow(nil), b.Budgets...)
	b.Budgets[target].BudgetUSD = o.BudgetUSD
	b.BudgetUSD = b.Budgets[0].BudgetUSD
	return true
}

// customerWindowPolicyID names a level's synthesized policy. A level with
// one window keeps "customer:<level>"; with several, each window is
// "customer:<level>:<period>", so a refusal and an alert name the window.
func customerWindowPolicyID(kind, period string, windows int) string {
	if windows < 2 {
		return customerPolicyID(kind)
	}
	return customerPolicyID(kind) + ":" + period
}

// CustomerAutoOrganization is what auto-registration gives a new
// organization: its default member profile.
type CustomerAutoOrganization struct {
	// Budget is the organization's own ceiling. It is required: a request
	// never creates an organization without one.
	Budget  CustomerBudget
	Profile CustomerRecord
	// Max bounds the auto-registered organizations of one operator team.
	Max int
}

// AutoRegisterCustomerOrganization registers an unknown organization named
// by a trusted key of team, with its default member profile, while the
// team holds fewer than Max auto-registered organizations. It reports
// whether it registered one; an existing organization is left untouched.
// Concurrent first requests of one organization register it once: the
// team's registrations are serialized, so the cap holds under any load.
func (s *Store) AutoRegisterCustomerOrganization(ctx context.Context, team, org string, auto CustomerAutoOrganization, request string) (bool, error) {
	if !config.ValidTeamID(team) || !config.ValidCustomerID(org) || auto.Max < 1 {
		return false, ErrCustomerUnknown
	}
	profile := auto.Profile
	profile.TeamID, profile.OrgID, profile.Kind = team, org, CustomerKindProfile
	profile, err := normalizeCustomerRecord(profile)
	if err != nil {
		return false, err
	}
	ctx = WithAuditActor(ctx, "system:customer-auto-register")
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	// An organization that exists needs no registration and no lock: only
	// first requests of new organizations queue on the team.
	exists, err := customerRecordExistsTx(ctx, tx, team, org, CustomerKindOrg, org)
	if err != nil || exists {
		return false, err
	}
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('customer-auto-organization:'||$1,0))`, team); err != nil {
		return false, err
	}
	// Again under the lock: a concurrent first request may have won.
	if exists, err = customerRecordExistsTx(ctx, tx, team, org, CustomerKindOrg, org); err != nil || exists {
		return false, err
	}
	var count int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_customer_records WHERE team_id=$1 AND kind='org' AND auto_registered`, team).Scan(&count); err != nil {
		return false, err
	}
	if count >= auto.Max {
		return false, ErrCustomerAutoCap
	}
	record, err := normalizeCustomerRecord(CustomerRecord{TeamID: team, OrgID: org, Kind: CustomerKindOrg, ID: org, CustomerBudget: auto.Budget})
	if err != nil {
		return false, err
	}
	if record.BudgetUSD == "" || record.SoftBudget {
		// Checked again here, whatever the caller validated: no ceiling,
		// no organization.
		return false, ErrCustomerInvalid
	}
	if _, err = putCustomerRecordTx(ctx, tx, &record, nil, false, false); err != nil {
		return false, err
	}
	if _, err = putCustomerRecordTx(ctx, tx, &profile, nil, false, false); err != nil {
		return false, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_customer_records SET profile_id=$3,auto_registered=true WHERE team_id=$1 AND org_id=$2 AND kind='org' AND id=$2`, team, org, profile.ID); err != nil {
		return false, err
	}
	if err = customerAudit(ctx, tx, "customer.org.auto_register", record, request, 1); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// ErrCustomerAutoCap: the team already holds its maximum of auto-registered
// organizations; the organization stays unknown.
var ErrCustomerAutoCap = errors.New("the team's auto-registered customer organizations are at their maximum")
