package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

// Customer portal: customer organizations, customer teams, members
// and default budget profiles of an operator's own end customers, stored
// under the operator's gateway team. Every record is keyed by IDs the
// operator chooses. Budgets are enforced by the quota reservation: each
// customer level becomes one synthesized quota policy of the request, so
// the organization, team and member ceilings are reserved in the same
// PostgreSQL transaction as every other budget, settled exactly and alerted
// with the existing threshold contract.

var (
	ErrCustomerInvalid    = errors.New("invalid customer record")
	ErrCustomerNotFound   = errors.New("customer record not found")
	ErrCustomerExists     = errors.New("customer record already exists")
	ErrCustomerInUse      = errors.New("customer record is referenced")
	ErrCustomerNotTrusted = errors.New("key is not trusted to assert customer identity")
	ErrCustomerUnknown    = errors.New("customer identity does not name a registered customer")
	ErrCustomerDisabled   = errors.New("customer is disabled")
	// ErrCustomerMismatch: the team header disagrees with the member's
	// registered team.
	ErrCustomerMismatch = errors.New("customer team does not match the member's team")
)

const (
	CustomerKindOrg     = "org"
	CustomerKindTeam    = "team"
	CustomerKindMember  = "member"
	CustomerKindProfile = "profile"
	// MaxCustomerRecords bounds the records of one customer organization
	// (teams, members and profiles together) and one listing page.
	MaxCustomerRecords = 10000
	maxCustomerList    = 1000
	// customerUnlimitedUSD is the ceiling of a level without a budget: its
	// counters are still charged, so spend is known when a budget is set
	// later, but nothing is refused or alerted.
	customerUnlimitedUSD = "1000000"
)

var DefaultCustomerAlertThresholds = []int{80, 100}

// v160: customer records, the trust list, the captured customer identity
// on usage events and durable receipts, and the reservation bounds with
// three customer levels. The new usage columns have no default (no table
// rewrite) and their shape checks are NOT VALID: existing rows hold NULLs.
// The widened reservation bounds are NOT VALID too: every existing row
// already satisfies the narrower bound they replace, so scanning the
// reservations under an exclusive lock would prove nothing new.
func migrateCustomerPortal(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=160)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, fmt.Sprintf(`CREATE TABLE gateway_customer_records(
 team_id TEXT NOT NULL CHECK(team_id ~ '^[a-z][a-z0-9_-]{1,63}$'),
 org_id TEXT NOT NULL CHECK(org_id ~ '^[A-Za-z0-9][A-Za-z0-9._@:-]{0,63}$'),
 kind TEXT NOT NULL CHECK(kind IN('org','team','member','profile')),
 id TEXT NOT NULL CHECK(id ~ '^[A-Za-z0-9][A-Za-z0-9._@:-]{0,63}$'),
 name TEXT NOT NULL DEFAULT '' CHECK(char_length(name)<=120),
 customer_team TEXT CHECK(customer_team IS NULL OR kind='member'),
 profile_id TEXT CHECK(profile_id IS NULL OR kind IN('org','team','member')),
 budget_units BIGINT CHECK(budget_units IS NULL OR budget_units>0),
 budget_period TEXT NOT NULL DEFAULT 'month' CHECK(budget_period IN('day','week','month','quarter','year','lifetime')),
 soft_budget BOOLEAN NOT NULL DEFAULT false,
 alert_thresholds INTEGER[] NOT NULL DEFAULT '{}' CHECK(cardinality(alert_thresholds)<=5 AND 1<=ALL(alert_thresholds) AND 100>=ALL(alert_thresholds)),
 override_units BIGINT CHECK(override_units IS NULL OR override_units>0),
 override_expires_at TIMESTAMPTZ,
 override_reason TEXT NOT NULL DEFAULT '' CHECK(char_length(override_reason)<=200),
 disabled BOOLEAN NOT NULL DEFAULT false,
 version BIGINT NOT NULL DEFAULT 1 CHECK(version>0),
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 CHECK(kind<>'org' OR id=org_id),
 CHECK(kind<>'profile' OR budget_units IS NOT NULL),
 CHECK((override_units IS NULL)=(override_expires_at IS NULL) AND (override_units IS NULL OR kind='member')),
 PRIMARY KEY(team_id,org_id,kind,id));
CREATE TABLE gateway_customer_trusted_keys(
 key_id TEXT PRIMARY KEY CHECK(char_length(key_id) BETWEEN 1 AND 128),
 team_id TEXT NOT NULL CHECK(team_id ~ '^[a-z][a-z0-9_-]{1,63}$'),
 require_identity BOOLEAN NOT NULL DEFAULT false,
 actor TEXT NOT NULL CHECK(char_length(actor)<=256),
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
CREATE FUNCTION gateway_customer_shape(o TEXT, t TEXT, m TEXT) RETURNS BOOLEAN LANGUAGE sql IMMUTABLE AS $$SELECT (o IS NOT NULL OR (t IS NULL AND m IS NULL)) AND (o IS NULL OR o ~ '^[A-Za-z0-9][A-Za-z0-9._@:-]{0,63}$') AND (t IS NULL OR t ~ '^[A-Za-z0-9][A-Za-z0-9._@:-]{0,63}$') AND (m IS NULL OR m ~ '^[A-Za-z0-9][A-Za-z0-9._@:-]{0,63}$')$$;
ALTER TABLE gateway_usage_events ADD COLUMN customer_org TEXT, ADD COLUMN customer_team TEXT, ADD COLUMN customer_member TEXT;
ALTER TABLE gateway_usage_events ADD CONSTRAINT gateway_usage_customer_shape CHECK(gateway_customer_shape(customer_org,customer_team,customer_member)) NOT VALID;
ALTER TABLE gateway_durable_usage ADD COLUMN customer_org TEXT, ADD COLUMN customer_team TEXT, ADD COLUMN customer_member TEXT;
ALTER TABLE gateway_durable_usage ADD CONSTRAINT gateway_durable_customer_shape CHECK(gateway_customer_shape(customer_org,customer_team,customer_member)) NOT VALID;
ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_reservations_charges_check;
ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_reservations_charges_check CHECK(jsonb_typeof(charges)='array' AND jsonb_array_length(charges)<=%d AND octet_length(charges::text)<=%d) NOT VALID;
ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_reservations_alert_policies_check;
ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_reservations_alert_policies_check CHECK(jsonb_typeof(alert_policies)='array' AND jsonb_array_length(alert_policies)<=%d AND octet_length(alert_policies::text)<=262144) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(160)`, quotarepo.MaxCustomerCharges, quotarepo.MaxHierarchicalChargeBytes+16384, quotarepo.MaxCapturedPolicies))
	return err
}

// v162: per-level token ceilings and per-model allowances, and
// the reservation bounds with their charges and captured policies. The new
// columns have constant defaults (no rewrite); the widened bounds are NOT
// VALID because every existing row satisfies the narrower ones.
func migrateCustomerAllowances(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=162)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, fmt.Sprintf(`ALTER TABLE gateway_customer_records ADD COLUMN tpm_limit BIGINT CHECK(tpm_limit IS NULL OR tpm_limit>0), ADD COLUMN tpd_limit BIGINT CHECK(tpd_limit IS NULL OR tpd_limit>0), ADD COLUMN model_allowances JSONB NOT NULL DEFAULT '[]' CHECK(jsonb_typeof(model_allowances)='array' AND jsonb_array_length(model_allowances)<=%d AND octet_length(model_allowances::text)<=16384);
ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_reservations_charges_check;
ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_reservations_charges_check CHECK(jsonb_typeof(charges)='array' AND jsonb_array_length(charges)<=%d AND octet_length(charges::text)<=%d) NOT VALID;
ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_reservations_alert_policies_check;
ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_reservations_alert_policies_check CHECK(jsonb_typeof(alert_policies)='array' AND jsonb_array_length(alert_policies)<=%d AND octet_length(alert_policies::text)<=327680) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(162)`, config.MaxCustomerAllowances, quotarepo.MaxCustomerModelCharges, quotarepo.MaxHierarchicalChargeBytes+32768, quotarepo.MaxCustomerCapturedPolicies))
	return err
}

// CustomerBudget is the budget shape shared by every customer level and
// profile. BudgetUSD empty means no ceiling (spend is still counted).
type CustomerBudget struct {
	BudgetUSD       string `json:"budget_usd,omitempty"`
	BudgetPeriod    string `json:"budget_period"`
	SoftBudget      bool   `json:"soft_budget"`
	AlertThresholds []int  `json:"alert_thresholds"`
	// Budgets are the level's budget windows, shortest period first:
	// up to four ceilings with distinct periods, all enforced together.
	// BudgetUSD and BudgetPeriod mirror the first one, so a level with one
	// window reads and writes exactly as before. See customer_multibudget.go.
	Budgets []CustomerBudgetWindow `json:"budgets"`
	// conflict holds, between validation and the write, one budgets entry
	// sent beside a different budget_usd (resolveCustomerWindowConflict).
	conflict *CustomerBudgetWindow
}

// CustomerRecord is one organization, customer team, member or profile.
type CustomerRecord struct {
	TeamID  string `json:"team_id"`
	OrgID   string `json:"org_id"`
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version int64  `json:"version"`
	// CustomerTeam is a member's customer team (empty: none).
	CustomerTeam string `json:"customer_team,omitempty"`
	// ProfileID: for a member, the budget profile it follows; for an
	// organization or customer team, the profile new members get.
	ProfileID string `json:"profile_id,omitempty"`
	CustomerBudget
	// TPM and TPD are token ceilings of the level; zero is none.
	// A member without its own follows its profile's.
	TPM int64 `json:"tpm,omitempty"`
	TPD int64 `json:"tpd,omitempty"`
	// ModelAllowances are per-model USD allowances of the level; a member
	// without its own follows its profile's.
	ModelAllowances []CustomerModelAllowance `json:"model_allowances"`
	Override        *CustomerOverride        `json:"override,omitempty"`
	Disabled        bool                     `json:"disabled"`
	// AutoRegistered: the organization was registered by a trusted
	// key's request (customer_portal.auto_register_organizations).
	AutoRegistered bool      `json:"auto_registered,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	// Status fields, filled by CustomerOrganization: the effective ceiling
	// now and the committed spend (settled plus open holds) of its window.
	Effective *CustomerEffective `json:"effective,omitempty"`
}

// CustomerModelAllowance is a hard USD allowance for one model alias. When
// it is exhausted a chat request falls back to FallbackModel (a cheaper
// alias) through the semantic fallback path, or is refused.
type CustomerModelAllowance struct {
	Model         string `json:"model"`
	BudgetUSD     string `json:"budget_usd"`
	BudgetPeriod  string `json:"budget_period"`
	FallbackModel string `json:"fallback_model,omitempty"`
}

// validCustomerAllowances normalizes and bounds a record's allowances.
func validCustomerAllowances(list []CustomerModelAllowance) ([]CustomerModelAllowance, error) {
	if len(list) > config.MaxCustomerAllowances {
		return nil, ErrCustomerInvalid
	}
	out := make([]CustomerModelAllowance, 0, len(list))
	seen := map[string]bool{}
	alias := func(v string) bool {
		return v != "" && len(v) <= 128 && utf8.ValidString(v) && strings.TrimSpace(v) == v && !strings.ContainsAny(v, "#\r\n\t\x00 ")
	}
	for _, a := range list {
		if a.BudgetPeriod == "" {
			a.BudgetPeriod = "month"
		}
		n, err := config.QuotaDecimalUnits(a.BudgetUSD)
		if !alias(a.Model) || seen[a.Model] || err != nil || n <= 0 || !config.ValidQuotaBudgetPeriod(a.BudgetPeriod) || a.FallbackModel != "" && (!alias(a.FallbackModel) || a.FallbackModel == a.Model) {
			return nil, ErrCustomerInvalid
		}
		seen[a.Model] = true
		a.BudgetUSD = config.QuotaUSD(n)
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Model < out[j].Model })
	return out, nil
}

// CustomerOverride temporarily replaces a member's budget until ExpiresAt
// (database clock). It never resets spend.
type CustomerOverride struct {
	BudgetUSD string    `json:"budget_usd"`
	ExpiresAt time.Time `json:"expires_at"`
	Reason    string    `json:"reason,omitempty"`
	// BudgetPeriod names the budget window the override replaces;
	// empty is the member's first window. An override that names a period
	// none of the member's windows has changes nothing.
	BudgetPeriod string `json:"budget_period,omitempty"`
}

type CustomerEffective struct {
	BudgetUSD    string    `json:"budget_usd,omitempty"`
	BudgetPeriod string    `json:"budget_period"`
	Source       string    `json:"source"`
	SoftBudget   bool      `json:"soft_budget"`
	CommittedUSD string    `json:"committed_usd"`
	WindowStart  time.Time `json:"window_start"`
	// Windows lists every effective budget window with its own
	// committed spend; the fields above describe the first one. Empty for
	// a level without a budget.
	Windows []CustomerEffectiveWindow `json:"windows"`
}

// CustomerIdentity is what a trusted key's request was resolved to.
type CustomerIdentity struct {
	Org, Team, Member string
}

// CustomerTrustedKey is one stored trust entry.
type CustomerTrustedKey struct {
	KeyID           string    `json:"key_id"`
	TeamID          string    `json:"team_id"`
	RequireIdentity bool      `json:"require_identity"`
	Source          string    `json:"source"`
	Actor           string    `json:"actor,omitempty"`
	CreatedAt       time.Time `json:"created_at,omitempty"`
}

func validCustomerBudget(b *CustomerBudget, required bool) error {
	if b.BudgetPeriod == "" {
		b.BudgetPeriod = "month"
	}
	if !config.ValidQuotaBudgetPeriod(b.BudgetPeriod) {
		return ErrCustomerInvalid
	}
	if err := normalizeCustomerWindows(b); err != nil {
		return err
	}
	if b.BudgetUSD == "" && required {
		return ErrCustomerInvalid
	}
	if b.AlertThresholds == nil {
		b.AlertThresholds = append([]int(nil), DefaultCustomerAlertThresholds...)
	}
	if len(b.AlertThresholds) > 5 {
		return ErrCustomerInvalid
	}
	seen := map[int]bool{}
	for _, t := range b.AlertThresholds {
		if t < 1 || t > 100 || seen[t] {
			return ErrCustomerInvalid
		}
		seen[t] = true
	}
	sort.Ints(b.AlertThresholds)
	return nil
}

func validCustomerName(n string) bool {
	return utf8.ValidString(n) && len(n) <= 120 && strings.TrimSpace(n) == n && !strings.ContainsAny(n, "\r\n\t\x00")
}

// validCustomerReason bounds an override reason (200 characters, one line).
func validCustomerReason(n string) bool {
	return utf8.ValidString(n) && utf8.RuneCountInString(n) <= 200 && strings.TrimSpace(n) == n && !strings.ContainsAny(n, "\r\n\t\x00")
}

func customerAudit(ctx context.Context, tx pgx.Tx, action string, v CustomerRecord, request string, version int64) error {
	return quotaGovernanceAudit(ctx, tx, action, v.TeamID+"/"+v.OrgID+"/"+v.Kind+"/"+v.ID, request, version)
}

// lockCustomerOrg serializes every write of one customer organization on
// its row, after the actor's live role check.
func lockCustomerOrg(ctx context.Context, tx pgx.Tx, team, org string) error {
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind='org' AND id=$2 FOR UPDATE`, team, org).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrCustomerNotFound
	}
	return err
}

func customerRecordExistsTx(ctx context.Context, tx pgx.Tx, team, org, kind, id string) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind=$3 AND id=$4)`, team, org, kind, id).Scan(&ok)
	return ok, err
}

// PutCustomerRecord creates (expected nil: refused when it exists) or
// replaces (expected = current version) one record. A member without an
// explicit profile and budget gets its team's, then its organization's,
// default profile, once, at creation.
func (s *Store) PutCustomerRecord(ctx context.Context, v CustomerRecord, expected *int64, request string) (CustomerRecord, error) {
	v, err := normalizeCustomerRecord(v)
	if err != nil {
		return v, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return v, err
	}
	defer tx.Rollback(ctx)
	if err = customerAdminTx(ctx, tx, v.TeamID, true); err != nil {
		return v, err
	}
	version, err := putCustomerRecordTx(ctx, tx, &v, expected, false, true)
	if err != nil {
		return v, err
	}
	if err = customerAudit(ctx, tx, "customer."+v.Kind+".put", v, request, version); err != nil {
		return v, err
	}
	if err = tx.Commit(ctx); err != nil {
		return v, err
	}
	return s.CustomerRecordByID(ctx, v.TeamID, v.OrgID, v.Kind, v.ID)
}

// normalizeCustomerRecord validates one record and fills its defaults.
func normalizeCustomerRecord(v CustomerRecord) (CustomerRecord, error) {
	if !config.ValidTeamID(v.TeamID) || !config.ValidCustomerID(v.OrgID) || !config.ValidCustomerID(v.ID) || !validCustomerName(v.Name) {
		return v, ErrCustomerInvalid
	}
	switch v.Kind {
	case CustomerKindOrg:
		if v.ID != v.OrgID || v.CustomerTeam != "" {
			return v, ErrCustomerInvalid
		}
	case CustomerKindTeam:
		if v.CustomerTeam != "" {
			return v, ErrCustomerInvalid
		}
	case CustomerKindProfile:
		if v.CustomerTeam != "" || v.ProfileID != "" || v.Disabled {
			return v, ErrCustomerInvalid
		}
	case CustomerKindMember:
	default:
		return v, ErrCustomerInvalid
	}
	if v.CustomerTeam != "" && !config.ValidCustomerID(v.CustomerTeam) || v.ProfileID != "" && !config.ValidCustomerID(v.ProfileID) {
		return v, ErrCustomerInvalid
	}
	if err := validCustomerBudget(&v.CustomerBudget, v.Kind == CustomerKindProfile); err != nil {
		return v, err
	}
	if v.TPM < 0 || v.TPD < 0 || v.TPM > 1_000_000_000_000 || v.TPD > 1_000_000_000_000 {
		return v, ErrCustomerInvalid
	}
	allowances, err := validCustomerAllowances(v.ModelAllowances)
	if err != nil {
		return v, err
	}
	v.ModelAllowances = allowances
	return v, nil
}

// putCustomerRecordTx creates (expected nil) or replaces (expected = the
// current version) one normalized record inside an authorized transaction
// and returns its new version. upsert replaces whatever version exists;
// bounded checks the organization's record bound (an import checks it
// once for the whole document).
func putCustomerRecordTx(ctx context.Context, tx pgx.Tx, v *CustomerRecord, expected *int64, upsert, bounded bool) (int64, error) {
	allowanceJSON, _ := json.Marshal(v.ModelAllowances)
	var err error
	if v.Kind != CustomerKindOrg {
		if err = lockCustomerOrg(ctx, tx, v.TeamID, v.OrgID); err != nil {
			return 0, err
		}
		if bounded {
			var count int
			if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind<>'org'`, v.TeamID, v.OrgID).Scan(&count); err != nil {
				return 0, err
			}
			if expected == nil && count >= MaxCustomerRecords {
				return 0, ErrCustomerInvalid
			}
		}
	}
	var current int64
	var storedUnits *int64
	var storedPeriod string
	var storedWindows []byte
	err = tx.QueryRow(ctx, `SELECT version,budget_units,budget_period,budgets FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind=$3 AND id=$4 FOR UPDATE`, v.TeamID, v.OrgID, v.Kind, v.ID).Scan(&current, &storedUnits, &storedPeriod, &storedWindows)
	found := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	if v.conflict != nil {
		// One budgets entry beside a different budget_usd: the stored
		// record says which of the two the client changed.
		storedUSD := ""
		if storedUnits != nil {
			storedUSD = config.QuotaUSD(*storedUnits)
		}
		stored, e := scanCustomerWindows(storedWindows, storedUSD, storedPeriod)
		if e != nil {
			return 0, e
		}
		if e = resolveCustomerWindowConflict(&v.CustomerBudget, stored, found); e != nil {
			return 0, e
		}
	}
	windowsJSON := customerWindowsJSON(v.Budgets)
	var units *int64
	if v.BudgetUSD != "" {
		n, _ := config.QuotaDecimalUnits(v.BudgetUSD)
		units = &n
	}
	switch {
	case upsert:
	case expected == nil && found:
		return 0, ErrCustomerExists
	case expected != nil && !found:
		return 0, ErrCustomerNotFound
	case expected != nil && *expected != current:
		return 0, ErrConflict
	}
	if v.Kind == CustomerKindMember && !found && v.ProfileID == "" && v.BudgetUSD == "" {
		// Default profile: the customer team's, then the organization's.
		var profile *string
		if v.CustomerTeam != "" {
			_ = tx.QueryRow(ctx, `SELECT profile_id FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind='team' AND id=$3`, v.TeamID, v.OrgID, v.CustomerTeam).Scan(&profile)
		}
		if profile == nil {
			_ = tx.QueryRow(ctx, `SELECT profile_id FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind='org' AND id=$2`, v.TeamID, v.OrgID).Scan(&profile)
		}
		if profile != nil {
			v.ProfileID = *profile
		}
	}
	if v.CustomerTeam != "" {
		if ok, e := customerRecordExistsTx(ctx, tx, v.TeamID, v.OrgID, CustomerKindTeam, v.CustomerTeam); e != nil || !ok {
			return 0, errors.Join(ErrCustomerNotFound, e)
		}
	}
	if v.ProfileID != "" {
		if ok, e := customerRecordExistsTx(ctx, tx, v.TeamID, v.OrgID, CustomerKindProfile, v.ProfileID); e != nil || !ok {
			return 0, errors.Join(ErrCustomerNotFound, e)
		}
	}
	version := int64(1)
	if found {
		version = current + 1
		_, err = tx.Exec(ctx, `UPDATE gateway_customer_records SET name=$5,customer_team=NULLIF($6,''),profile_id=NULLIF($7,''),budget_units=$8,budget_period=$9,soft_budget=$10,alert_thresholds=$11,disabled=$12,version=$13,tpm_limit=NULLIF($14,0),tpd_limit=NULLIF($15,0),model_allowances=$16,budgets=$17,updated_at=clock_timestamp() WHERE team_id=$1 AND org_id=$2 AND kind=$3 AND id=$4`, v.TeamID, v.OrgID, v.Kind, v.ID, v.Name, v.CustomerTeam, v.ProfileID, units, v.BudgetPeriod, v.SoftBudget, v.AlertThresholds, v.Disabled, version, v.TPM, v.TPD, allowanceJSON, windowsJSON)
	} else {
		_, err = tx.Exec(ctx, `INSERT INTO gateway_customer_records(team_id,org_id,kind,id,name,customer_team,profile_id,budget_units,budget_period,soft_budget,alert_thresholds,disabled,tpm_limit,tpd_limit,model_allowances,budgets) VALUES($1,$2,$3,$4,$5,NULLIF($6,''),NULLIF($7,''),$8,$9,$10,$11,$12,NULLIF($13,0),NULLIF($14,0),$15,$16)`, v.TeamID, v.OrgID, v.Kind, v.ID, v.Name, v.CustomerTeam, v.ProfileID, units, v.BudgetPeriod, v.SoftBudget, v.AlertThresholds, v.Disabled, v.TPM, v.TPD, allowanceJSON, windowsJSON)
	}
	return version, err
}

// DeleteCustomerRecord removes one record; an organization takes all of
// its records with it. A customer team with members, or a profile that a
// member, team or the organization still names, is refused. Counters and
// usage events keep their history.
func (s *Store) DeleteCustomerRecord(ctx context.Context, team, org, kind, id string, expected int64, request string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = customerAdminTx(ctx, tx, team, true); err != nil {
		return err
	}
	if err = lockCustomerOrg(ctx, tx, team, org); err != nil {
		return err
	}
	var current int64
	err = tx.QueryRow(ctx, `SELECT version FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind=$3 AND id=$4 FOR UPDATE`, team, org, kind, id).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrCustomerNotFound
	}
	if err != nil {
		return err
	}
	if current != expected {
		return ErrConflict
	}
	var inUse bool
	switch kind {
	case CustomerKindTeam:
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind='member' AND customer_team=$3)`, team, org, id).Scan(&inUse)
	case CustomerKindProfile:
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND profile_id=$3)`, team, org, id).Scan(&inUse)
	}
	if err != nil {
		return err
	}
	if inUse {
		return ErrCustomerInUse
	}
	if kind == CustomerKindOrg {
		_, err = tx.Exec(ctx, `DELETE FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2`, team, org)
		if err == nil {
			// A later organization reusing the ID never inherits the old
			// one's view links or pending requests.
			if _, err = tx.Exec(ctx, `DELETE FROM gateway_customer_view_tokens WHERE team_id=$1 AND org_id=$2`, team, org); err == nil {
				_, err = tx.Exec(ctx, `DELETE FROM gateway_customer_override_requests WHERE team_id=$1 AND org_id=$2`, team, org)
			}
		}
	} else {
		_, err = tx.Exec(ctx, `DELETE FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind=$3 AND id=$4`, team, org, kind, id)
		if err == nil && kind == CustomerKindMember {
			if _, err = tx.Exec(ctx, `DELETE FROM gateway_customer_view_tokens WHERE team_id=$1 AND org_id=$2 AND member=$3`, team, org, id); err == nil {
				_, err = tx.Exec(ctx, `DELETE FROM gateway_customer_override_requests WHERE team_id=$1 AND org_id=$2 AND member=$3`, team, org, id)
			}
		}
	}
	if err != nil {
		return err
	}
	if err = customerAudit(ctx, tx, "customer."+kind+".delete", CustomerRecord{TeamID: team, OrgID: org, Kind: kind, ID: id}, request, current); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// MaxCustomerOverride bounds how long an override may last.
const MaxCustomerOverride = 366 * 24 * time.Hour

// SetCustomerOverride replaces a member's temporary budget; ExpiresAt must
// be in the future by the database clock. A nil override clears it.
func (s *Store) SetCustomerOverride(ctx context.Context, team, org, member string, o *CustomerOverride, expected int64, request string) (CustomerRecord, error) {
	var units *int64
	var expires *time.Time
	var period *string
	reason := ""
	if o != nil {
		n, err := config.QuotaDecimalUnits(o.BudgetUSD)
		if err != nil || n <= 0 || !validCustomerReason(o.Reason) || o.ExpiresAt.IsZero() || o.BudgetPeriod != "" && !config.ValidQuotaBudgetPeriod(o.BudgetPeriod) {
			return CustomerRecord{}, ErrCustomerInvalid
		}
		units, expires, reason = &n, &o.ExpiresAt, o.Reason
		if o.BudgetPeriod != "" {
			period = &o.BudgetPeriod
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CustomerRecord{}, err
	}
	defer tx.Rollback(ctx)
	if err = customerAdminTx(ctx, tx, team, true); err != nil {
		return CustomerRecord{}, err
	}
	if err = lockCustomerOrg(ctx, tx, team, org); err != nil {
		return CustomerRecord{}, err
	}
	if expires != nil {
		var valid bool
		if err = tx.QueryRow(ctx, `SELECT $1::timestamptz>clock_timestamp() AND $1::timestamptz<=clock_timestamp()+$2::interval`, *expires, fmt.Sprintf("%d seconds", int64(MaxCustomerOverride/time.Second))).Scan(&valid); err != nil {
			return CustomerRecord{}, err
		}
		if !valid {
			return CustomerRecord{}, ErrCustomerInvalid
		}
	}
	var current int64
	err = tx.QueryRow(ctx, `SELECT version FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind='member' AND id=$3 FOR UPDATE`, team, org, member).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return CustomerRecord{}, ErrCustomerNotFound
	}
	if err != nil {
		return CustomerRecord{}, err
	}
	if current != expected {
		return CustomerRecord{}, ErrConflict
	}
	if o != nil {
		if err = customerOverrideWindowTx(ctx, tx, team, org, member, o.BudgetPeriod); err != nil {
			return CustomerRecord{}, err
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_customer_records SET override_units=$4,override_expires_at=$5,override_reason=$6,override_period=$7,version=version+1,updated_at=clock_timestamp() WHERE team_id=$1 AND org_id=$2 AND kind='member' AND id=$3`, team, org, member, units, expires, reason, period); err != nil {
		return CustomerRecord{}, err
	}
	action := "customer.member.override"
	if o == nil {
		action = "customer.member.override_clear"
	}
	if err = customerAudit(ctx, tx, action, CustomerRecord{TeamID: team, OrgID: org, Kind: CustomerKindMember, ID: member}, request, current+1); err != nil {
		return CustomerRecord{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return CustomerRecord{}, err
	}
	return s.CustomerRecordByID(ctx, team, org, CustomerKindMember, member)
}

const customerColumns = `team_id,org_id,kind,id,name,version,coalesce(customer_team,''),coalesce(profile_id,''),budget_units,budget_period,soft_budget,alert_thresholds,override_units,override_expires_at,override_reason,disabled,created_at,updated_at,coalesce(tpm_limit,0),coalesce(tpd_limit,0),model_allowances,budgets,coalesce(override_period,''),auto_registered`

func scanCustomerRecord(row pgx.Row) (CustomerRecord, error) {
	var v CustomerRecord
	var units, overrideUnits *int64
	var expires *time.Time
	var reason string
	var allowances, windows []byte
	var overridePeriod string
	err := row.Scan(&v.TeamID, &v.OrgID, &v.Kind, &v.ID, &v.Name, &v.Version, &v.CustomerTeam, &v.ProfileID, &units, &v.BudgetPeriod, &v.SoftBudget, &v.AlertThresholds, &overrideUnits, &expires, &reason, &v.Disabled, &v.CreatedAt, &v.UpdatedAt, &v.TPM, &v.TPD, &allowances, &windows, &overridePeriod, &v.AutoRegistered)
	v.ModelAllowances = []CustomerModelAllowance{}
	if len(allowances) > 0 {
		_ = json.Unmarshal(allowances, &v.ModelAllowances)
	}
	if units != nil {
		v.BudgetUSD = config.QuotaUSD(*units)
	}
	if err == nil {
		v.Budgets, err = scanCustomerWindows(windows, v.BudgetUSD, v.BudgetPeriod)
	}
	if overrideUnits != nil && expires != nil {
		v.Override = &CustomerOverride{BudgetUSD: config.QuotaUSD(*overrideUnits), ExpiresAt: *expires, Reason: reason, BudgetPeriod: overridePeriod}
	}
	if v.AlertThresholds == nil {
		v.AlertThresholds = []int{}
	}
	return v, err
}

func (s *Store) CustomerRecordByID(ctx context.Context, team, org, kind, id string) (CustomerRecord, error) {
	v, err := scanCustomerRecord(s.pool.QueryRow(ctx, `SELECT `+customerColumns+` FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind=$3 AND id=$4`, team, org, kind, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrCustomerNotFound
	}
	return v, err
}

// CustomerOrganizations lists organizations, of one team when team is set,
// with their effective budget and committed spend.
// teams (non-nil) limits the listing to a scoped session's teams, before
// the page bound.
func (s *Store) CustomerOrganizations(ctx context.Context, team string, teams ...[]string) ([]CustomerRecord, bool, error) {
	var scope []string
	if len(teams) != 0 {
		scope = append([]string{}, teams[0]...)
	}
	rows, err := s.pool.Query(ctx, `SELECT `+customerColumns+` FROM gateway_customer_records WHERE kind='org' AND ($1='' OR team_id=$1) AND ($3::text[] IS NULL OR team_id=ANY($3)) ORDER BY team_id,org_id LIMIT $2`, team, maxCustomerList+1, scope)
	if err != nil {
		return nil, false, err
	}
	out, err := collectCustomerRecords(rows)
	if err != nil {
		return nil, false, err
	}
	truncated := len(out) > maxCustomerList
	if truncated {
		out = out[:maxCustomerList]
	}
	return out, truncated, s.customerStatus(ctx, out, nil)
}

func collectCustomerRecords(rows pgx.Rows) ([]CustomerRecord, error) {
	defer rows.Close()
	out := []CustomerRecord{}
	for rows.Next() {
		v, err := scanCustomerRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// CustomerOrganizationDetail is one organization with its records.
type CustomerOrganizationDetail struct {
	Organization CustomerRecord   `json:"organization"`
	Teams        []CustomerRecord `json:"teams"`
	Members      []CustomerRecord `json:"members"`
	Profiles     []CustomerRecord `json:"profiles"`
	Truncated    bool             `json:"truncated"`
	ObservedAt   time.Time        `json:"observed_at"`
}

func (s *Store) CustomerOrganization(ctx context.Context, team, org string) (*CustomerOrganizationDetail, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+customerColumns+` FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 ORDER BY kind='org' DESC,kind,id LIMIT $3`, team, org, MaxCustomerRecords+2)
	if err != nil {
		return nil, err
	}
	all, err := collectCustomerRecords(rows)
	if err != nil {
		return nil, err
	}
	if len(all) == 0 || all[0].Kind != CustomerKindOrg {
		return nil, ErrCustomerNotFound
	}
	out := &CustomerOrganizationDetail{Organization: all[0], Teams: []CustomerRecord{}, Members: []CustomerRecord{}, Profiles: []CustomerRecord{}, Truncated: len(all) > MaxCustomerRecords+1}
	profiles := map[string]CustomerRecord{}
	for _, v := range all[1:] {
		if v.Kind == CustomerKindProfile {
			profiles[v.ID] = v
		}
	}
	levels := []CustomerRecord{all[0]}
	for _, v := range all[1:] {
		switch v.Kind {
		case CustomerKindTeam, CustomerKindMember:
			levels = append(levels, v)
		case CustomerKindProfile:
			out.Profiles = append(out.Profiles, v)
		}
	}
	if err = s.customerStatus(ctx, levels, profiles); err != nil {
		return nil, err
	}
	out.Organization = levels[0]
	for _, v := range levels[1:] {
		if v.Kind == CustomerKindTeam {
			out.Teams = append(out.Teams, v)
		} else {
			out.Members = append(out.Members, v)
		}
	}
	out.ObservedAt = time.Now().UTC()
	return out, nil
}

// customerEffectiveBudget is the ceiling of one level at a database time:
// an unexpired member override, then its own budget, then its profile.
func customerEffectiveBudget(v CustomerRecord, profiles map[string]CustomerRecord, at time.Time) (CustomerBudget, string) {
	if v.Kind == CustomerKindMember && v.Override != nil && at.Before(v.Override.ExpiresAt) {
		b, source := customerBaseBudget(v, profiles)
		if customerApplyOverride(&b, *v.Override) {
			return b, "override"
		}
		return b, source
	}
	return customerBaseBudget(v, profiles)
}

// customerBaseBudget ignores any override: own budget, then profile.
func customerBaseBudget(v CustomerRecord, profiles map[string]CustomerRecord) (CustomerBudget, string) {
	if v.BudgetUSD != "" {
		return v.CustomerBudget, "own"
	}
	if v.Kind == CustomerKindMember {
		if p, ok := profiles[v.ProfileID]; ok {
			return p.CustomerBudget, "profile"
		}
	}
	return CustomerBudget{BudgetPeriod: v.BudgetPeriod, AlertThresholds: []int{}, Budgets: []CustomerBudgetWindow{}}, "none"
}

func customerSubject(kind string) string {
	switch kind {
	case CustomerKindOrg:
		return config.QuotaCustomerOrgSubject
	case CustomerKindTeam:
		return config.QuotaCustomerTeamSubject
	}
	return config.QuotaCustomerMemberSubject
}

// customerPolicyID names a synthesized policy in refusals and alerts. The
// colon keeps it outside the quota policy ID grammar, so no written policy
// can share it.
func customerPolicyID(kind string) string { return "customer:" + kind }

func customerCounterID(v CustomerRecord) string {
	if v.Kind == CustomerKindOrg {
		return v.TeamID + "/" + v.OrgID
	}
	return v.TeamID + "/" + v.OrgID + "/" + v.ID
}

// customerStatus fills Effective for each level from one counter read:
// one counter per effective budget window, or the counter of the level's
// period when it has no budget.
func (s *Store) customerStatus(ctx context.Context, levels []CustomerRecord, profiles map[string]CustomerRecord) error {
	if len(levels) == 0 {
		return nil
	}
	var now time.Time
	if err := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return err
	}
	type slot struct{ level, window int }
	slots := []slot{}
	subjects, ids, dims, windows := []string{}, []string{}, []string{}, []time.Time{}
	for i := range levels {
		b, source := customerEffectiveBudget(levels[i], profiles, now)
		base, baseSource := customerBaseBudget(levels[i], profiles)
		w, _ := quotaWindow(now, b.BudgetPeriod)
		e := &CustomerEffective{BudgetUSD: b.BudgetUSD, BudgetPeriod: b.BudgetPeriod, Source: source, SoftBudget: b.SoftBudget, CommittedUSD: "0", WindowStart: w, Windows: []CustomerEffectiveWindow{}}
		levels[i].Effective = e
		for n, win := range b.Budgets {
			start, _ := quotaWindow(now, win.BudgetPeriod)
			// Only the window an override replaced is sourced from it.
			from := source
			if source == "override" && n < len(base.Budgets) && base.Budgets[n] == win {
				from = baseSource
			}
			e.Windows = append(e.Windows, CustomerEffectiveWindow{BudgetUSD: win.BudgetUSD, BudgetPeriod: win.BudgetPeriod, CommittedUSD: "0", WindowStart: start, Source: from})
			slots = append(slots, slot{i, n})
			subjects, ids, dims, windows = append(subjects, customerSubject(levels[i].Kind)), append(ids, customerCounterID(levels[i])), append(dims, win.BudgetPeriod), append(windows, start)
		}
		if len(b.Budgets) == 0 {
			slots = append(slots, slot{i, -1})
			subjects, ids, dims, windows = append(subjects, customerSubject(levels[i].Kind)), append(ids, customerCounterID(levels[i])), append(dims, b.BudgetPeriod), append(windows, w)
		}
	}
	rows, err := s.pool.Query(ctx, `SELECT k.n,coalesce(c.used,0) FROM unnest($1::text[],$2::text[],$3::text[],$4::timestamptz[]) WITH ORDINALITY AS k(s,i,d,w,n) LEFT JOIN gateway_quota_counters c ON c.subject=k.s AND c.subject_id=k.i AND c.dimension=k.d AND c.window_start=k.w`, subjects, ids, dims, windows)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var n, used int64
		if err = rows.Scan(&n, &used); err != nil {
			return err
		}
		at := slots[n-1]
		e := levels[at.level].Effective
		if at.window >= 0 {
			e.Windows[at.window].CommittedUSD = config.QuotaUSD(used)
		}
		if at.window <= 0 {
			e.CommittedUSD = config.QuotaUSD(used)
		}
	}
	return rows.Err()
}

// PutCustomerTrustedKey marks a key as trusted to assert the identity of
// its own team's customers (or updates require_identity). The team is the
// key's: yamlTeam for a YAML key, else the managed key's stored team. A
// trust entry never moves to another team.
func (s *Store) PutCustomerTrustedKey(ctx context.Context, keyID, yamlTeam string, require bool, request string) (string, error) {
	if !config.ValidCustomerKeyID(keyID) {
		return "", ErrCustomerInvalid
	}
	// Trust is a security setting: only people change it.
	if customerCredentialActor(auditActor(ctx)) {
		return "", ErrTeamForbidden
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	team := yamlTeam
	if team == "" {
		err = tx.QueryRow(ctx, `SELECT team_id FROM gateway_managed_keys WHERE id=$1`, keyID).Scan(&team)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ErrCustomerNotFound
		}
		if err != nil {
			return "", err
		}
	}
	if !config.ValidTeamID(team) {
		return "", ErrCustomerInvalid
	}
	// The actor must administer the key's team: a team administrator trusts
	// only keys of its own team.
	if err = customerAdminTx(ctx, tx, team, true); err != nil {
		return "", err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO gateway_customer_trusted_keys(key_id,team_id,require_identity,actor) VALUES($1,$2,$3,$4) ON CONFLICT(key_id) DO UPDATE SET require_identity=EXCLUDED.require_identity WHERE gateway_customer_trusted_keys.team_id=EXCLUDED.team_id`, keyID, team, require, auditActor(ctx))
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() != 1 {
		return "", ErrConflict
	}
	if err = quotaGovernanceAudit(ctx, tx, "customer.trusted_key.put", keyID, request, 1); err != nil {
		return "", err
	}
	return team, tx.Commit(ctx)
}

func (s *Store) DeleteCustomerTrustedKey(ctx context.Context, keyID, request string) error {
	if customerCredentialActor(auditActor(ctx)) {
		return ErrTeamForbidden
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var team string
	err = tx.QueryRow(ctx, `SELECT team_id FROM gateway_customer_trusted_keys WHERE key_id=$1`, keyID).Scan(&team)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrCustomerNotFound
	}
	if err != nil {
		return err
	}
	if err = customerAdminTx(ctx, tx, team, true); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_customer_trusted_keys WHERE key_id=$1 AND team_id=$2`, keyID, team)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrCustomerNotFound
	}
	if err = quotaGovernanceAudit(ctx, tx, "customer.trusted_key.delete", keyID, request, 1); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// CustomerTrustedKeys lists the trusted keys of the reader's teams (nil:
// every team), at most 1000. The teams filter before the bound, so another
// organization's keys never fill a reader's page.
func (s *Store) CustomerTrustedKeys(ctx context.Context, teams []string) ([]CustomerTrustedKey, error) {
	rows, err := s.pool.Query(ctx, `SELECT key_id,team_id,require_identity,actor,created_at FROM gateway_customer_trusted_keys WHERE $1::text[] IS NULL OR team_id=ANY($1) ORDER BY team_id,key_id LIMIT 1000`, teams)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CustomerTrustedKey{}
	for rows.Next() {
		v := CustomerTrustedKey{Source: "console"}
		if err = rows.Scan(&v.KeyID, &v.TeamID, &v.RequireIdentity, &v.Actor, &v.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// CustomerKeyTrust reports whether a key of team is trusted in storage.
func (s *Store) CustomerKeyTrust(ctx context.Context, keyID, team string) (trusted, require bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT require_identity FROM gateway_customer_trusted_keys WHERE key_id=$1 AND team_id=$2`, keyID, team).Scan(&require)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	return err == nil, require, err
}

// ResolveCustomer checks that the named levels exist under team and are
// enabled, and derives a member's customer team. Trust is checked by the
// caller first.
func (s *Store) ResolveCustomer(ctx context.Context, team string, id CustomerIdentity) (CustomerIdentity, error) {
	if !config.ValidCustomerID(id.Org) || id.Team != "" && !config.ValidCustomerID(id.Team) || id.Member != "" && !config.ValidCustomerID(id.Member) {
		return id, ErrCustomerUnknown
	}
	rows, err := s.pool.Query(ctx, `SELECT kind,id,coalesce(customer_team,''),disabled FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND ((kind='org' AND id=$2) OR (kind='team' AND id=$3) OR (kind='member' AND id=$4))`, team, id.Org, id.Team, id.Member)
	if err != nil {
		return id, err
	}
	defer rows.Close()
	found := map[string]bool{}
	memberTeam := ""
	disabled := false
	for rows.Next() {
		var kind, rid, ct string
		var off bool
		if err = rows.Scan(&kind, &rid, &ct, &off); err != nil {
			return id, err
		}
		found[kind] = true
		disabled = disabled || off
		if kind == CustomerKindMember {
			memberTeam = ct
		}
	}
	if err = rows.Err(); err != nil {
		return id, err
	}
	if !found[CustomerKindOrg] || id.Team != "" && !found[CustomerKindTeam] || id.Member != "" && !found[CustomerKindMember] {
		return id, ErrCustomerUnknown
	}
	if id.Member != "" {
		if id.Team != "" && id.Team != memberTeam {
			return id, ErrCustomerMismatch
		}
		if id.Team == "" && memberTeam != "" {
			// The member's registered team is charged too.
			id.Team = memberTeam
			var off bool
			if err = s.pool.QueryRow(ctx, `SELECT disabled FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind='team' AND id=$3`, team, id.Org, memberTeam).Scan(&off); err != nil {
				return id, err
			}
			disabled = disabled || off
		}
	}
	if disabled {
		return id, ErrCustomerDisabled
	}
	return id, nil
}

// customerOverride is a member's temporary ceiling, decided at the
// reservation's post-lock database time.
type customerOverride struct {
	base config.QuotaPolicy
	// unlimited: the base has no budget (not a budget equal to the
	// sentinel), so the override applies as a hard default ceiling.
	unlimited bool
	override  string
	// period is the window an override over an unlimited base counts in
	// (empty: the level's own period).
	period    string
	expiresAt time.Time
}

// customerPoliciesTx synthesizes one quota policy per customer level of the
// admission, from the records as they are inside the reservation
// transaction. A level deleted or disabled since the request was resolved
// refuses the request. Levels without a budget are charged against an
// unlimited soft ceiling so their spend stays known.
// customerSynthesis is what the reservation needs besides the policies:
// member overrides decided post-lock and the fallback alias of each
// synthesized per-model allowance policy.
type customerSynthesis struct {
	overrides map[string]customerOverride
	fallbacks map[string]string
}

func customerPoliciesTx(ctx context.Context, tx pgx.Tx, a QuotaAdmission) ([]config.QuotaPolicy, *customerSynthesis, error) {
	if a.CustomerOrg == "" {
		return nil, &customerSynthesis{}, nil
	}
	// The organization row first, as every administrative write locks it
	// first, so a reservation and a write never wait on each other in
	// opposite order.
	var one int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind='org' AND id=$2 FOR SHARE`, a.TeamID, a.CustomerOrg).Scan(&one); errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, ErrCustomerUnknown
	} else if err != nil {
		return nil, nil, err
	}
	rows, err := tx.Query(ctx, `SELECT `+customerColumns+` FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND ((kind='org' AND id=$2) OR (kind='team' AND id=$3) OR (kind='member' AND id=$4)) FOR SHARE`, a.TeamID, a.CustomerOrg, a.CustomerTeam, a.CustomerMember)
	if err != nil {
		return nil, nil, err
	}
	levels, err := collectCustomerRecords(rows)
	if err != nil {
		return nil, nil, err
	}
	want := 1
	if a.CustomerTeam != "" {
		want++
	}
	if a.CustomerMember != "" {
		want++
	}
	if len(levels) != want {
		return nil, nil, ErrCustomerUnknown
	}
	profiles := map[string]CustomerRecord{}
	for _, v := range levels {
		if v.Disabled {
			return nil, nil, ErrCustomerDisabled
		}
		if v.Kind == CustomerKindMember && v.CustomerTeam != a.CustomerTeam {
			return nil, nil, ErrCustomerMismatch
		}
		if v.Kind == CustomerKindMember && v.ProfileID != "" {
			p, err := scanCustomerRecord(tx.QueryRow(ctx, `SELECT `+customerColumns+` FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind='profile' AND id=$3`, a.TeamID, a.CustomerOrg, v.ProfileID))
			if err != nil {
				return nil, nil, err
			}
			profiles[p.ID] = p
		}
	}
	out := make([]config.QuotaPolicy, 0, 2*len(levels))
	synth := &customerSynthesis{overrides: map[string]customerOverride{}, fallbacks: map[string]string{}}
	for _, v := range levels {
		// An override is decided later, at the post-lock database time.
		b, _ := customerBaseBudget(v, profiles)
		if len(b.Budgets) > 1 && !a.CustomerBudgetWindowsEnabled {
			// Several stored windows are never silently reduced to one.
			return nil, nil, ErrCustomerWindowsDisabled
		}
		// One policy per budget window, on the level's own counters (every
		// money window of a level is always charged): the request fits all
		// of them or none, and a refusal names the window's policy.
		windows := b.Budgets
		if len(windows) == 0 {
			windows = []CustomerBudgetWindow{{BudgetPeriod: b.BudgetPeriod}}
		}
		target := customerOverrideTarget(b, v.Override)
		for n, win := range windows {
			p := config.QuotaPolicy{ID: customerWindowPolicyID(v.Kind, win.BudgetPeriod, len(windows)), Subject: customerSubject(v.Kind), SubjectID: customerCounterID(v), BudgetUSD: win.BudgetUSD, BudgetPeriod: win.BudgetPeriod, SoftBudget: b.SoftBudget, AlertThresholds: append([]int(nil), b.AlertThresholds...), Source: "customer"}
			if p.BudgetUSD == "" {
				p.BudgetUSD, p.SoftBudget, p.AlertThresholds = customerUnlimitedUSD, true, nil
			}
			if n == 0 {
				// Token ceilings: the level's own, else (a member) its
				// profile's, followed live. They ride on the first window.
				p.TPM, p.TPD = v.TPM, v.TPD
				if prof, ok := profiles[v.ProfileID]; ok && v.Kind == CustomerKindMember && p.TPM == 0 && p.TPD == 0 {
					p.TPM, p.TPD = prof.TPM, prof.TPD
				}
			}
			if v.Kind == CustomerKindMember && v.Override != nil && n == target {
				synth.overrides[p.ID] = customerOverride{base: p, unlimited: win.BudgetUSD == "", override: v.Override.BudgetUSD, period: v.Override.BudgetPeriod, expiresAt: v.Override.ExpiresAt}
			}
			out = append(out, p)
		}
		allowances := v.ModelAllowances
		if prof, ok := profiles[v.ProfileID]; ok && v.Kind == CustomerKindMember && len(allowances) == 0 {
			allowances = prof.ModelAllowances
		}
		for _, al := range allowances {
			if al.Model != a.Model && (a.CanonicalModel == "" || al.Model != a.CanonicalModel) {
				continue
			}
			id := customerPolicyID("model:" + v.Kind)
			out = append(out, config.QuotaPolicy{ID: id, Subject: config.QuotaCustomerModelSubject, SubjectID: customerCounterID(v) + "#" + v.Kind + "#" + al.Model, BudgetUSD: al.BudgetUSD, BudgetPeriod: al.BudgetPeriod, Source: "customer"})
			synth.fallbacks[id] = al.FallbackModel
		}
	}
	return out, synth, nil
}

// applyCustomerOverrides sets each overridden member policy's ceiling at
// the decision time: the override while unexpired, else the base. An
// override applies as a hard ceiling even over an unlimited base.
func applyCustomerOverrides(matched []config.QuotaPolicy, synth *customerSynthesis, at time.Time) {
	if synth == nil {
		return
	}
	for i := range matched {
		o, ok := synth.overrides[matched[i].ID]
		if !ok || matched[i].Subject != config.QuotaCustomerMemberSubject || matched[i].Source != "customer" {
			continue
		}
		p := o.base
		p.AlertThresholds = append([]int(nil), o.base.AlertThresholds...)
		if at.Before(o.expiresAt) {
			if o.unlimited {
				p.SoftBudget = false
				p.AlertThresholds = append([]int(nil), DefaultCustomerAlertThresholds...)
				if o.period != "" {
					p.BudgetPeriod = o.period
				}
			}
			p.BudgetUSD = o.override
		}
		matched[i] = p
	}
}

// CustomerUsageFilter selects usage of one operator team's customers.
type CustomerUsageFilter struct {
	From, To time.Time
	Team     string
	Org      string
	// By groups rows: org (default), team, member, day, model or
	// "day,model".
	By string
	// Member limits the report to one member (the self-service
	// view).
	Member string
	// BudgetCharges adds what the customer budgets took.
	BudgetCharges bool
}

// CustomerUsageRow aggregates usage events. EstimatedUSD sums known
// valuations only (an estimate priced from the price book with discounts
// and margins, never a provider charge); BudgetCharge is what the
// customer's budgets took for the same events, at the approved rates;
// TokensUnknown counts events without a reported token count.
type CustomerUsageRow struct {
	Org          string     `json:"org"`
	CustomerTeam string     `json:"customer_team,omitempty"`
	Member       string     `json:"member,omitempty"`
	Day          *time.Time `json:"day,omitempty"`
	// Model is the served model alias (by=model and by=day, model).
	Model           string  `json:"model,omitempty"`
	Requests        int64   `json:"requests"`
	InputTokens     int64   `json:"input_tokens"`
	OutputTokens    int64   `json:"output_tokens"`
	EstimatedUSD    string  `json:"estimated_usd"`
	ValuedEstimated int64   `json:"valued_estimated"`
	EstimatedShare  *string `json:"estimated_share"`
	ValuedKnown     int64   `json:"valued_known"`
	ValuedPartial   int64   `json:"valued_partial"`
	ValuedUnknown   int64   `json:"valued_unknown"`
	// ValuedCovered counts requests paid by the person's own provider plan
	//: no dollar amount, and not an unknown one.
	ValuedCovered int64 `json:"valued_covered"`
	NotValued     int64 `json:"not_valued"`
	TokensUnknown int64 `json:"tokens_unknown"`
	// BudgetCharge is present with budget_charge_reports.
	BudgetCharge *BudgetChargeSummary `json:"budget_charge,omitempty"`
}

type CustomerUsageReport struct {
	From      time.Time          `json:"from"`
	To        time.Time          `json:"to"`
	Team      string             `json:"team"`
	Org       string             `json:"org,omitempty"`
	By        string             `json:"by"`
	Rows      []CustomerUsageRow `json:"rows"`
	Truncated bool               `json:"truncated"`
}

const maxCustomerUsageRows = 1000

func (s *Store) CustomerUsage(ctx context.Context, f CustomerUsageFilter) (*CustomerUsageReport, error) {
	if !f.From.Before(f.To) || f.To.Sub(f.From) > 366*24*time.Hour || !config.ValidTeamID(f.Team) || f.Org != "" && !config.ValidCustomerID(f.Org) {
		return nil, ErrCustomerInvalid
	}
	const day = `date_trunc('day',e.occurred_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`
	group := map[string]string{"org": `e.customer_org,'','',NULL::timestamptz,''`, "team": `e.customer_org,coalesce(e.customer_team,''),'',NULL::timestamptz,''`, "member": `e.customer_org,coalesce(e.customer_team,''),coalesce(e.customer_member,''),NULL::timestamptz,''`, "day": `e.customer_org,'','',` + day + `,''`, "model": `e.customer_org,'','',NULL::timestamptz,e.model`, "day,model": `e.customer_org,'','',` + day + `,e.model`}[f.By]
	if group == "" {
		return nil, ErrCustomerInvalid
	}
	// by=day,model lists the newest day first, so a report cut at the row
	// bound keeps the recent days; every other grouping keeps its order.
	order := `1,2,3,4,5`
	if f.By == "day,model" {
		order = `1,4 DESC,5`
	}
	budgetColumns, budgetJoin := "", ""
	if f.BudgetCharges {
		budgetColumns, budgetJoin = ","+budgetChargeColumns, budgetChargeJoin
	}
	rows, err := s.pool.Query(ctx, `SELECT `+group+`,count(*),coalesce(sum(e.input_tokens),0),coalesce(sum(e.output_tokens),0),coalesce(sum(v.amount_usd) FILTER (WHERE v.state IN ('known','estimated')),0)::text,count(*) FILTER (WHERE v.state='known'),count(*) FILTER (WHERE v.state='estimated'),(coalesce(sum(v.amount_usd) FILTER (WHERE v.state='estimated'),0)/nullif(sum(v.amount_usd),0))::text,count(*) FILTER (WHERE v.state='partial'),count(*) FILTER (WHERE v.state='unknown'),count(*) FILTER (WHERE v.state='covered'),count(*) FILTER (WHERE v.usage_id IS NULL),count(*) FILTER (WHERE e.input_tokens IS NULL OR e.output_tokens IS NULL)`+budgetColumns+` FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id`+budgetJoin+` WHERE e.occurred_at>=$1 AND e.occurred_at<$2 AND e.team=$3 AND e.customer_org IS NOT NULL AND ($4='' OR e.customer_org=$4) AND ($6='' OR e.customer_member=$6) GROUP BY 1,2,3,4,5 ORDER BY `+order+` LIMIT $5`, f.From, f.To, f.Team, f.Org, maxCustomerUsageRows+1, f.Member)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &CustomerUsageReport{From: f.From.UTC(), To: f.To.UTC(), Team: f.Team, Org: f.Org, By: f.By, Rows: []CustomerUsageRow{}}
	for rows.Next() {
		var r CustomerUsageRow
		dest := []any{&r.Org, &r.CustomerTeam, &r.Member, &r.Day, &r.Model, &r.Requests, &r.InputTokens, &r.OutputTokens, &r.EstimatedUSD, &r.ValuedKnown, &r.ValuedEstimated, &r.EstimatedShare, &r.ValuedPartial, &r.ValuedUnknown, &r.ValuedCovered, &r.NotValued, &r.TokensUnknown}
		if f.BudgetCharges {
			r.BudgetCharge = &BudgetChargeSummary{}
			dest = append(dest, &r.BudgetCharge.ChargedUSD, &r.BudgetCharge.Held, &r.BudgetCharge.Charged)
		}
		if err = rows.Scan(dest...); err != nil {
			return nil, err
		}
		if r.BudgetCharge != nil {
			r.BudgetCharge.finish()
		}
		r.EstimatedUSD = trimDecimal(r.EstimatedUSD)
		if len(out.Rows) == maxCustomerUsageRows {
			out.Truncated = true
			break
		}
		out.Rows = append(out.Rows, r)
	}
	return out, rows.Err()
}

// CustomerBudgetCrossedEvent is the alert event of a customer level
// reaching one of its thresholds. It is written in the same
// transaction as the threshold alert, once per level, window and
// threshold, so a retried or concurrent request never repeats it.
const CustomerBudgetCrossedEvent = "customer_budget_crossed"

func customerBudgetCrossedTx(ctx context.Context, tx pgx.Tx, alertID string, p config.QuotaPolicy, c quotaCharge, threshold int, used, limit int64, basis, request, trace string) error {
	parts := strings.SplitN(c.SubjectID, "/", 3)
	if len(parts) < 2 {
		return nil
	}
	level := map[string]string{config.QuotaCustomerOrgSubject: CustomerKindOrg, config.QuotaCustomerTeamSubject: CustomerKindTeam, config.QuotaCustomerMemberSubject: CustomerKindMember}[c.Subject]
	detail := map[string]string{"team": parts[0], "org": parts[1], "level": level, "threshold": fmt.Sprint(threshold), "budget_usd": config.QuotaUSD(limit), "committed_usd": config.QuotaUSD(used), "budget_period": c.Dimension, "window_start": c.Window.UTC().Format(time.RFC3339), "soft_budget": fmt.Sprint(p.SoftBudget), "basis": basis, "quota_alert_id": alertID, "request_id": request, "trace_id": trace}
	if len(parts) == 3 {
		detail["customer_id"] = parts[2]
	}
	_, err := tx.Exec(ctx, `INSERT INTO gateway_alert_events(event,subject,detail,dedupe_key) VALUES($1,$2,$3,$4) ON CONFLICT(dedupe_key) DO NOTHING`, CustomerBudgetCrossedEvent, parts[1], detail, CustomerBudgetCrossedEvent+":"+alertID)
	return err
}
