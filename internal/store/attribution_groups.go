package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// Governed attribution groups. Every effective rule set is an
// immutable, numbered version: the YAML base is adopted as a version at
// boot when it changed, a console publication is a new version, and a
// revert publishes the YAML body again. Each request records the version
// it was attributed under, so history is never reinterpreted by a later
// rule change.

const (
	attributionLockSpace int32 = 714662138
	// MaxAttributionVersionList bounds one history page.
	MaxAttributionVersionList = 200
)

var ErrAttributionRuleSetMissing = errors.New("attribution rule set not adopted")
var ErrQuotaGroupUnknown = quotarepo.ErrQuotaGroupUnknown
var ErrAttributionVersionNotFound = errors.New("attribution rule set version not found")

// v147: rule set versions, the captured attribution on usage events and
// durable receipts, and the reservation charge bound with a group subject.
// The new columns have no default, so adding them rewrites nothing; their
// shape constraints are NOT VALID because every existing row has NULLs,
// which the rule admits, and validating would scan the usage tables under
// an exclusive lock. New rows are checked. The report reads by time
// through the existing occurred_at index; no new index is built here.
func migrateAttributionGroups(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=147)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, fmt.Sprintf(`CREATE TABLE gateway_attribution_rule_sets(
 version BIGINT PRIMARY KEY CHECK(version>0),
 source TEXT NOT NULL CHECK(source IN ('yaml','console')),
 fingerprint TEXT NOT NULL CHECK(fingerprint ~ '^[0-9a-f]{64}$'),
 body JSONB NOT NULL CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=%d),
 actor TEXT NOT NULL CHECK(char_length(actor)<=256),
 request_id TEXT NOT NULL CHECK(char_length(request_id)<=128),
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
CREATE FUNCTION gateway_attribution_shape(g TEXT, r TEXT, v BIGINT, s TEXT) RETURNS BOOLEAN LANGUAGE sql IMMUTABLE AS $$SELECT CASE WHEN s IS NULL THEN g IS NULL AND r IS NULL AND v IS NULL ELSE s IN ('rule','team_default','unmatched') AND v IS NOT NULL AND v>0 AND (s='rule')=(r IS NOT NULL) AND (s='unmatched')=(g IS NULL) AND (g IS NULL OR g ~ '^[a-z][a-z0-9_-]{1,63}$') AND (r IS NULL OR r ~ '^[a-z][a-z0-9_-]{1,63}$') END$$;
CREATE FUNCTION gateway_attribution_rule_sets_immutable() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'attribution rule set versions are immutable'; END$$;
CREATE TRIGGER gateway_attribution_rule_sets_immutable BEFORE UPDATE OR DELETE ON gateway_attribution_rule_sets FOR EACH ROW EXECUTE FUNCTION gateway_attribution_rule_sets_immutable();
ALTER TABLE gateway_usage_events ADD COLUMN attribution_group TEXT, ADD COLUMN attribution_rule TEXT, ADD COLUMN attribution_version BIGINT, ADD COLUMN attribution_source TEXT;
ALTER TABLE gateway_usage_events ADD CONSTRAINT gateway_usage_attribution_shape CHECK(gateway_attribution_shape(attribution_group,attribution_rule,attribution_version,attribution_source)) NOT VALID;
ALTER TABLE gateway_durable_usage ADD COLUMN attribution_group TEXT, ADD COLUMN attribution_rule TEXT, ADD COLUMN attribution_version BIGINT, ADD COLUMN attribution_source TEXT;
ALTER TABLE gateway_durable_usage ADD CONSTRAINT gateway_durable_attribution_shape CHECK(gateway_attribution_shape(attribution_group,attribution_rule,attribution_version,attribution_source)) NOT VALID;
ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_reservations_charges_check;
ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_reservations_charges_check CHECK(jsonb_typeof(charges)='array' AND jsonb_array_length(charges)<=%d AND octet_length(charges::text)<=%d);
INSERT INTO gateway_schema_migrations(version) VALUES(147)`, config.MaxAttributionPolicyBytes*2, quotarepo.MaxGroupCharges, quotarepo.MaxHierarchicalChargeBytes))
	return err
}

// AttributionRuleSet is one immutable version.
type AttributionRuleSet struct {
	Version     int64                         `json:"version"`
	Source      string                        `json:"source"`
	Fingerprint string                        `json:"fingerprint"`
	Policy      config.AttributionGroupPolicy `json:"policy"`
	Actor       string                        `json:"actor"`
	RequestID   string                        `json:"request_id"`
	CreatedAt   time.Time                     `json:"created_at"`
}

// AttributionRuleSetSummary is a history row without the body.
type AttributionRuleSetSummary struct {
	Version     int64     `json:"version"`
	Source      string    `json:"source"`
	Fingerprint string    `json:"fingerprint"`
	Groups      int       `json:"groups"`
	Rules       int       `json:"rules"`
	Teams       int       `json:"teams"`
	Actor       string    `json:"actor"`
	RequestID   string    `json:"request_id"`
	CreatedAt   time.Time `json:"created_at"`
}

// attributionCache keeps the parsed body of the latest version seen; the
// head version is still read on every call, so a publication by another
// replica is seen by the next request.
type attributionCache struct {
	mu  sync.Mutex
	set *AttributionRuleSet
}

func (s *Store) attributionCache() *attributionCache { return &s.attribution }

func scanAttributionRuleSet(row pgx.Row) (*AttributionRuleSet, error) {
	var out AttributionRuleSet
	var raw []byte
	if err := row.Scan(&out.Version, &out.Source, &out.Fingerprint, &raw, &out.Actor, &out.RequestID, &out.CreatedAt); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &out.Policy); err != nil {
		return nil, err
	}
	if config.ValidateAttributionGroupPolicy(out.Policy) != nil || config.AttributionGroupPolicyFingerprint(out.Policy) != out.Fingerprint {
		return nil, errors.New("stored attribution rule set fails validation")
	}
	return &out, nil
}

const attributionColumns = `version,source,fingerprint,body,actor,request_id,created_at`

// CurrentAttributionRuleSet returns the effective (latest) version.
func (s *Store) CurrentAttributionRuleSet(ctx context.Context) (*AttributionRuleSet, error) {
	var head int64
	err := s.pool.QueryRow(ctx, `SELECT coalesce(max(version),0) FROM gateway_attribution_rule_sets`).Scan(&head)
	if err != nil {
		return nil, err
	}
	if head == 0 {
		return nil, ErrAttributionRuleSetMissing
	}
	cache := s.attributionCache()
	cache.mu.Lock()
	cached := cache.set
	cache.mu.Unlock()
	if cached != nil && cached.Version == head {
		return cached, nil
	}
	set, err := scanAttributionRuleSet(s.pool.QueryRow(ctx, `SELECT `+attributionColumns+` FROM gateway_attribution_rule_sets WHERE version=$1`, head))
	if err != nil {
		return nil, err
	}
	cache.mu.Lock()
	if cache.set == nil || cache.set.Version < set.Version {
		cache.set = set
	}
	cache.mu.Unlock()
	return set, nil
}

// AttributionRuleSetVersion returns one stored version.
func (s *Store) AttributionRuleSetVersion(ctx context.Context, version int64) (*AttributionRuleSet, error) {
	set, err := scanAttributionRuleSet(s.pool.QueryRow(ctx, `SELECT `+attributionColumns+` FROM gateway_attribution_rule_sets WHERE version=$1`, version))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAttributionVersionNotFound
	}
	return set, err
}

// AttributionRuleSetHistory lists versions, newest first.
func (s *Store) AttributionRuleSetHistory(ctx context.Context, limit int) ([]AttributionRuleSetSummary, error) {
	if limit < 1 || limit > MaxAttributionVersionList {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `SELECT version,source,fingerprint,jsonb_array_length(coalesce(body->'groups','[]'::jsonb)),jsonb_array_length(coalesce(body->'rules','[]'::jsonb)),jsonb_array_length(coalesce(body->'teams','[]'::jsonb)),actor,request_id,created_at FROM gateway_attribution_rule_sets ORDER BY version DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AttributionRuleSetSummary{}
	for rows.Next() {
		var v AttributionRuleSetSummary
		if err = rows.Scan(&v.Version, &v.Source, &v.Fingerprint, &v.Groups, &v.Rules, &v.Teams, &v.Actor, &v.RequestID, &v.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func lockAttribution(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1,1)`, attributionLockSpace)
	return err
}

func headAttributionPolicy(ctx context.Context, tx pgx.Tx) (*config.AttributionGroupPolicy, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT body FROM gateway_attribution_rule_sets ORDER BY version DESC LIMIT 1`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var policy config.AttributionGroupPolicy
	if err = json.Unmarshal(raw, &policy); err != nil {
		return nil, err
	}
	return &policy, nil
}

// checkQuotaGroupReferencesTx runs inside a quota write, after its edit:
// every enabled group policy the write introduces must name a group of the
// effective rule set, read under the attribution lock so a concurrent
// publication cannot drop the group between the check and the commit.
// Unchanged policies are not rechecked.
func checkQuotaGroupReferencesTx(ctx context.Context, tx pgx.Tx, before, after []config.QuotaPolicy) error {
	known := map[string]bool{}
	for _, p := range before {
		if p.Subject == config.QuotaGroupSubject && !p.Disabled {
			known[p.ID+"\x00"+p.SubjectID] = true
		}
	}
	var introduced []string
	for _, p := range after {
		if p.Subject == config.QuotaGroupSubject && !p.Disabled && !known[p.ID+"\x00"+p.SubjectID] {
			introduced = append(introduced, p.SubjectID)
		}
	}
	if len(introduced) == 0 {
		return nil
	}
	if err := lockAttribution(ctx, tx); err != nil {
		return err
	}
	policy, err := headAttributionPolicy(ctx, tx)
	if err != nil {
		return err
	}
	for _, g := range introduced {
		if policy == nil || policy.GroupTeam(g) == "" {
			return quotarepo.ErrQuotaGroupUnknown
		}
	}
	return nil
}

func headAttribution(ctx context.Context, tx pgx.Tx) (int64, string, string, error) {
	var version int64
	var source, fingerprint string
	err := tx.QueryRow(ctx, `SELECT version,source,fingerprint FROM gateway_attribution_rule_sets ORDER BY version DESC LIMIT 1`).Scan(&version, &source, &fingerprint)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", "", nil
	}
	return version, source, fingerprint, err
}

func insertAttribution(ctx context.Context, tx pgx.Tx, version int64, source string, p config.AttributionGroupPolicy, actor, requestID string) error {
	normalized := config.NormalizeAttributionGroupPolicy(p)
	raw, err := json.Marshal(normalized)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO gateway_attribution_rule_sets(version,source,fingerprint,body,actor,request_id) VALUES($1,$2,$3,$4,$5,$6)`, version, source, config.AttributionGroupPolicyFingerprint(normalized), raw, actor, requestID)
	return err
}

// AdoptAttributionBase records the YAML base as a new version when no
// version exists yet, or when the effective version came from YAML and the
// YAML changed. A console version is never replaced by a YAML edit: the
// API reports the differing base until an administrator reverts.
func (s *Store) AdoptAttributionBase(ctx context.Context, base config.AttributionGroupPolicy, quotaBase config.QuotaConfig) (int64, error) {
	if err := config.ValidateAttributionGroupPolicy(base); err != nil {
		return 0, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err = lockAttribution(ctx, tx); err != nil {
		return 0, err
	}
	head, source, fingerprint, err := headAttribution(ctx, tx)
	if err != nil {
		return 0, err
	}
	baseFingerprint := config.AttributionGroupPolicyFingerprint(base)
	if head > 0 && (source == "console" || fingerprint == baseFingerprint) {
		return head, tx.Commit(ctx)
	}
	// A body some version already held is never adopted again: replicas
	// that still run an earlier YAML during a rolling change would
	// otherwise alternate versions. Returning to an earlier body is an
	// explicit revert.
	var seen bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_attribution_rule_sets WHERE fingerprint=$1)`, baseFingerprint).Scan(&seen); err != nil {
		return 0, err
	}
	if seen {
		return head, tx.Commit(ctx)
	}
	if head > 0 {
		control, err := quotaControlTx(ctx, tx, quotaBase, false)
		if err != nil {
			return 0, err
		}
		if err = config.ValidateQuotaGroupReferences(config.QuotaConfig{Policies: control.Policies}, base); err != nil {
			// The YAML would drop a budgeted group: keep the current
			// version; the API reports the differing base.
			return head, &AttributionReferenceError{Err: err}
		}
	}
	if err = insertAttribution(ctx, tx, head+1, "yaml", base, "gateway_boot", ""); err != nil {
		return 0, err
	}
	return head + 1, tx.Commit(ctx)
}

// PublishAttributionRuleSet adds a version under compare-and-set on the
// head. source is "console" for a publication and "yaml" for a revert to
// the base. The actor is revalidated as a live global administrator, and
// a version cannot drop a group that an enabled quota policy targets.
func (s *Store) PublishAttributionRuleSet(ctx context.Context, quotaBase config.QuotaConfig, p config.AttributionGroupPolicy, source string, expected int64, requestID string) (int64, error) {
	if source != "console" && source != "yaml" {
		return 0, ErrConflict
	}
	if err := config.ValidateAttributionGroupPolicy(p); err != nil {
		return 0, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	actor := auditActor(ctx)
	if actor != "bootstrap_admin" {
		var role string
		err = tx.QueryRow(ctx, `SELECT role FROM gateway_console_users WHERE id=$1 AND disabled_at IS NULL FOR UPDATE`, actor).Scan(&role)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && role != "admin" {
			return 0, ErrTeamForbidden
		}
		if err != nil {
			return 0, err
		}
	}
	if err = lockAttribution(ctx, tx); err != nil {
		return 0, err
	}
	head, _, _, err := headAttribution(ctx, tx)
	if err != nil {
		return 0, err
	}
	if head != expected {
		return 0, ErrConflict
	}
	control, err := quotaControlTx(ctx, tx, quotaBase, false)
	if err != nil {
		return 0, err
	}
	if err = config.ValidateQuotaGroupReferences(config.QuotaConfig{Policies: control.Policies}, p); err != nil {
		return 0, &AttributionReferenceError{Err: err}
	}
	if err = insertAttribution(ctx, tx, head+1, source, p, actor, requestID); err != nil {
		return 0, err
	}
	action := "attribution_groups.publish"
	if source == "yaml" {
		action = "attribution_groups.revert"
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,'attribution_groups',$2,$3,$4)`, action, actor, requestID, head+1); err != nil {
		return 0, err
	}
	return head + 1, tx.Commit(ctx)
}

// AttributionReferenceError: the rule set would drop a group that an
// enabled quota policy targets.
type AttributionReferenceError struct{ Err error }

func (e *AttributionReferenceError) Error() string { return e.Err.Error() }
func (e *AttributionReferenceError) Unwrap() error { return e.Err }

// AttributionReportFilter selects usage events for the group report. Team,
// when set, restricts the report to one team before any aggregation.
type AttributionReportFilter struct {
	From, To time.Time
	Team     string
	// BudgetCharges adds the budget charge of each group.
	BudgetCharges bool
}

// AttributionGroupRow is one group (or the unattributed bucket) of a
// report. EstimatedUSD sums only known valuations, priced from the price
// book (with discounts and margins) frozen in each event: it is an
// estimate, never a provider charge. BudgetCharge is what the group's
// budgets took for the same events.
type AttributionGroupRow struct {
	Team            string  `json:"team"`
	Group           string  `json:"group"`
	Source          string  `json:"source"`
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
	// TokensUnknown counts requests without a reported input or output
	// token count: the token sums leave them out, never as zero.
	TokensUnknown     int64                `json:"tokens_unknown"`
	RuleVersionsCount int64                `json:"rule_versions"`
	BudgetCharge      *BudgetChargeSummary `json:"budget_charge,omitempty"`
}

// AttributionCoverage counts every selected event by how it was
// attributed. not_evaluated are events recorded without attribution
// (before the feature, with the flag off, or outside an inference route).
type AttributionCoverage struct {
	Events       int64   `json:"events"`
	ByRule       int64   `json:"by_rule"`
	TeamDefault  int64   `json:"team_default"`
	Unmatched    int64   `json:"unmatched"`
	NotEvaluated int64   `json:"not_evaluated"`
	Versions     []int64 `json:"versions"`
}

type AttributionReport struct {
	From     time.Time             `json:"from"`
	To       time.Time             `json:"to"`
	Coverage AttributionCoverage   `json:"coverage"`
	Groups   []AttributionGroupRow `json:"groups"`
	// Truncated says more than the returned group rows exist.
	Truncated bool `json:"truncated"`
}

const maxAttributionReportRows = 500

// AttributionGroupReport aggregates usage events by captured group.
func (s *Store) AttributionGroupReport(ctx context.Context, f AttributionReportFilter) (*AttributionReport, error) {
	if !f.From.Before(f.To) || f.To.Sub(f.From) > 366*24*time.Hour {
		return nil, ErrConflict
	}
	out := &AttributionReport{From: f.From.UTC(), To: f.To.UTC(), Groups: []AttributionGroupRow{}, Coverage: AttributionCoverage{Versions: []int64{}}}
	where := `e.occurred_at>=$1 AND e.occurred_at<$2 AND ($3='' OR e.team=$3)`
	err := s.pool.QueryRow(ctx, `SELECT count(*),count(*) FILTER (WHERE attribution_source='rule'),count(*) FILTER (WHERE attribution_source='team_default'),count(*) FILTER (WHERE attribution_source='unmatched'),count(*) FILTER (WHERE attribution_source IS NULL),coalesce(array_agg(DISTINCT attribution_version) FILTER (WHERE attribution_version IS NOT NULL),'{}') FROM gateway_usage_events e WHERE `+where, f.From, f.To, f.Team).Scan(&out.Coverage.Events, &out.Coverage.ByRule, &out.Coverage.TeamDefault, &out.Coverage.Unmatched, &out.Coverage.NotEvaluated, &out.Coverage.Versions)
	if err != nil {
		return nil, err
	}
	budgetColumns, budgetJoin := "", ""
	if f.BudgetCharges {
		budgetColumns, budgetJoin = ","+budgetChargeColumns, budgetChargeJoin
	}
	rows, err := s.pool.Query(ctx, `SELECT e.team,coalesce(e.attribution_group,''),e.attribution_source,count(*),coalesce(sum(e.input_tokens),0),coalesce(sum(e.output_tokens),0),coalesce(sum(v.amount_usd) FILTER (WHERE v.state IN ('known','estimated')),0)::text,count(*) FILTER (WHERE v.state='known'),count(*) FILTER (WHERE v.state='estimated'),(coalesce(sum(v.amount_usd) FILTER (WHERE v.state='estimated'),0)/nullif(sum(v.amount_usd),0))::text,count(*) FILTER (WHERE v.state='partial'),count(*) FILTER (WHERE v.state='unknown'),count(*) FILTER (WHERE v.state='covered'),count(*) FILTER (WHERE v.usage_id IS NULL),count(*) FILTER (WHERE e.input_tokens IS NULL OR e.output_tokens IS NULL),count(DISTINCT e.attribution_version)`+budgetColumns+` FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id`+budgetJoin+` WHERE `+where+` AND e.attribution_source IS NOT NULL GROUP BY 1,2,3 ORDER BY 4 DESC,1,2,3 LIMIT $4`, f.From, f.To, f.Team, maxAttributionReportRows+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r AttributionGroupRow
		dest := []any{&r.Team, &r.Group, &r.Source, &r.Requests, &r.InputTokens, &r.OutputTokens, &r.EstimatedUSD, &r.ValuedKnown, &r.ValuedEstimated, &r.EstimatedShare, &r.ValuedPartial, &r.ValuedUnknown, &r.ValuedCovered, &r.NotValued, &r.TokensUnknown, &r.RuleVersionsCount}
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
		if len(out.Groups) == maxAttributionReportRows {
			out.Truncated = true
			break
		}
		out.Groups = append(out.Groups, r)
	}
	return out, rows.Err()
}

// trimDecimal removes trailing fractional zeros of a NUMERIC text.
func trimDecimal(v string) string {
	for i := 0; i < len(v); i++ {
		if v[i] == '.' {
			j := len(v)
			for j > i+1 && v[j-1] == '0' {
				j--
			}
			if j == i+1 {
				j = i
			}
			return v[:j]
		}
	}
	return v
}

// quotaGroupsDisabledTx fails closed when attribution_groups is off and an
// enabled group policy that limits an enforced dimension names a group of
// the request's team: without attribution the group ceiling would silently
// stop applying. Requests of other teams are unaffected.
func quotaGroupsDisabledTx(ctx context.Context, tx pgx.Tx, policies []config.QuotaPolicy, a QuotaAdmission) error {
	var groups []string
	for _, p := range policies {
		if p.Subject == config.QuotaGroupSubject && !p.Disabled && ((a.EnforceTPM && config.QuotaPolicyTPM(p)) || (a.EnforceTPD && config.QuotaPolicyTPD(p)) || (a.EnforceBudget && config.QuotaPolicyBudget(p))) {
			groups = append(groups, p.SubjectID)
		}
	}
	if len(groups) == 0 {
		return nil
	}
	policy, err := headAttributionPolicy(ctx, tx)
	if err != nil || policy == nil {
		return err
	}
	for _, g := range groups {
		if team := policy.GroupTeam(g); team != "" && team == a.TeamID {
			return quotarepo.ErrQuotaAttributionGroupsDisabled
		}
	}
	return nil
}
