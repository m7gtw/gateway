package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
)

// Alert rules and alerts (features.alert_rules).
//
// gateway_alert_rules holds the rules created through the API and console
// (YAML rules stay in the configuration). gateway_alert_rule_state holds,
// for every rule of either source, its schedule (next due time and the
// lease of the replica scanning it, on the database clock), its last scan
// and its mute. gateway_alerts holds what the rules found: at most one
// active (open or acknowledged) alert per rule and group, enforced by a
// partial unique index, so concurrent replicas fold into one row.
//
// Every read and write takes an AlertVisibility: the teams and the
// organization the caller may see or manage, applied in WHERE before any
// count, page or change.

// migrateAlertOrganization (v236): a team's alert
// records the organization the team was in when it fired, so the team's
// alert list is what it raised in its current organization. Nullable with
// no default: no table rewrite; an alert from before has none recorded and
// stays with its team.
func migrateAlertOrganization(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=236)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_alerts ADD COLUMN recorded_organization_id TEXT CHECK(char_length(recorded_organization_id)<=64);
INSERT INTO gateway_schema_migrations(version) VALUES(236)`)
	return e
}

// v207: rules, their schedule state and the alerts.
func migrateAlertRules(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=207)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_alert_rules(
 id TEXT PRIMARY KEY CHECK(id ~ '^[a-z][a-z0-9_-]{0,63}$'),
 scope TEXT NOT NULL CHECK(scope IN('global','organization','team')),
 organization_id TEXT NOT NULL DEFAULT '' CHECK(char_length(organization_id)<=64),
 team_id TEXT NOT NULL DEFAULT '' CHECK(char_length(team_id)<=64),
 body JSONB NOT NULL CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=32768),
 version BIGINT NOT NULL DEFAULT 1 CHECK(version>=1),
 created_by TEXT NOT NULL DEFAULT '' CHECK(char_length(created_by)<=256),
 updated_by TEXT NOT NULL DEFAULT '' CHECK(char_length(updated_by)<=256),
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 CHECK((scope='global' AND organization_id='' AND team_id='') OR (scope='organization' AND organization_id<>'' AND team_id='') OR (scope='team' AND team_id<>'' AND organization_id='')));
CREATE INDEX gateway_alert_rules_team ON gateway_alert_rules(team_id) WHERE team_id<>'';
CREATE INDEX gateway_alert_rules_organization ON gateway_alert_rules(organization_id) WHERE organization_id<>'';
CREATE TABLE gateway_alert_rule_state(
 rule_id TEXT PRIMARY KEY CHECK(char_length(rule_id) BETWEEN 1 AND 64),
 next_due_at TIMESTAMPTZ,
 lease_token TEXT CHECK(lease_token IS NULL OR char_length(lease_token)=32),
 lease_until TIMESTAMPTZ,
 evaluated_at TIMESTAMPTZ,
 outcome TEXT CHECK(outcome IS NULL OR outcome IN('ok','firing','no_data','error')),
 error_class TEXT CHECK(error_class IS NULL OR error_class ~ '^[a-z][a-z0-9_]{0,63}$'),
 value DOUBLE PRECISION,
 duration_ms INTEGER CHECK(duration_ms IS NULL OR duration_ms>=0),
 read_store TEXT CHECK(read_store IS NULL OR char_length(read_store)<=32),
 muted_until TIMESTAMPTZ,
 muted_by TEXT NOT NULL DEFAULT '' CHECK(char_length(muted_by)<=256),
 CHECK((lease_token IS NULL)=(lease_until IS NULL)));
CREATE TABLE gateway_alerts(
 id TEXT PRIMARY KEY DEFAULT 'alrt_'||replace(gen_random_uuid()::text,'-',''),
 rule_id TEXT NOT NULL CHECK(char_length(rule_id) BETWEEN 1 AND 128),
 rule_name TEXT NOT NULL CHECK(char_length(rule_name) BETWEEN 1 AND 200),
 source TEXT NOT NULL DEFAULT 'rule' CHECK(source ~ '^[a-z][a-z0-9_]{0,31}$'),
 scope TEXT NOT NULL CHECK(scope IN('global','organization','team')),
 organization_id TEXT NOT NULL DEFAULT '' CHECK(char_length(organization_id)<=64),
 team_id TEXT NOT NULL DEFAULT '' CHECK(char_length(team_id)<=64),
 group_key TEXT NOT NULL DEFAULT '' CHECK(char_length(group_key)<=256),
 severity TEXT NOT NULL CHECK(severity IN('info','warning','critical')),
 state TEXT NOT NULL DEFAULT 'open' CHECK(state IN('open','acknowledged','resolved')),
 title TEXT NOT NULL CHECK(char_length(title) BETWEEN 1 AND 300),
 detail JSONB NOT NULL DEFAULT '{}' CHECK(jsonb_typeof(detail)='object' AND octet_length(detail::text)<=16384),
 occurrences BIGINT NOT NULL DEFAULT 1 CHECK(occurrences>=1),
 first_seen_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 last_seen_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 notified_at TIMESTAMPTZ,
 notifications INTEGER NOT NULL DEFAULT 0 CHECK(notifications>=0),
 acknowledged_at TIMESTAMPTZ,
 acknowledged_by TEXT NOT NULL DEFAULT '' CHECK(char_length(acknowledged_by)<=256),
 resolved_at TIMESTAMPTZ,
 resolved_by TEXT NOT NULL DEFAULT '' CHECK(char_length(resolved_by)<=256),
 muted_until TIMESTAMPTZ,
 muted_by TEXT NOT NULL DEFAULT '' CHECK(char_length(muted_by)<=256),
 CHECK((scope='global' AND organization_id='' AND team_id='') OR (scope='organization' AND organization_id<>'' AND team_id='') OR (scope='team' AND team_id<>'' AND organization_id='')),
 CHECK((state='resolved')=(resolved_at IS NOT NULL)));
CREATE UNIQUE INDEX gateway_alerts_active ON gateway_alerts(rule_id,group_key) WHERE state<>'resolved';
CREATE INDEX gateway_alerts_recent ON gateway_alerts(last_seen_at DESC,id DESC);
CREATE INDEX gateway_alerts_team ON gateway_alerts(team_id,last_seen_at DESC) WHERE team_id<>'';
CREATE INDEX gateway_alerts_organization ON gateway_alerts(organization_id,last_seen_at DESC) WHERE organization_id<>'';
CREATE INDEX gateway_alerts_rule ON gateway_alerts(rule_id,group_key,notified_at DESC);
INSERT INTO gateway_schema_migrations(version) VALUES(207)`)
	return err
}

// AlertVisibility is what a caller may see or change: everything (All), or
// the team-scoped objects of Teams and the organization-scoped objects of
// Organization. Global objects need All.
type AlertVisibility struct {
	All          bool
	Teams        []string
	Organization string
	// Recorded also shows the team alerts recorded in Organization,
	// whichever team raised them: the read of an organization
	// administrator, who keeps what a team raised there after the team
	// moved away. It is a read only: the visibility a write uses leaves it
	// off, so nobody acts on an alert of a team that is not theirs.
	Recorded bool
}

// Allows reports whether an object of the given scope is inside v.
func (v AlertVisibility) Allows(scope, organization, team string) bool {
	if v.All {
		return true
	}
	switch scope {
	case config.AlertScopeTeam:
		return containsString(v.Teams, team)
	case config.AlertScopeOrganization:
		return v.Organization != "" && v.Organization == organization
	}
	return false
}

// clause is the predicate of v over a table alias with scope,
// organization_id and team_id; args are appended to the statement's.
func (v AlertVisibility) clause(alias string, args *[]any) string {
	if v.All {
		return "true"
	}
	teams := v.Teams
	if teams == nil {
		teams = []string{}
	}
	*args = append(*args, teams, v.Organization)
	n := len(*args)
	return "((" + alias + "scope='team' AND " + alias + "team_id=ANY($" + strconv.Itoa(n-1) + "::text[])) OR (" + alias + "scope='organization' AND $" + strconv.Itoa(n) + "<>'' AND " + alias + "organization_id=$" + strconv.Itoa(n) + "))"
}

// alertClause is clause for the alerts themselves. A team's alert belongs
// to the organization the team was in when the alert last fired
// (recorded_organization_id, migration 236): the team, and the readers of
// the organization it is in now, see the alerts raised there; an alert
// raised under a former organization is not part of the team's list any
// more. An alert that records none (organizations off, or raised before
// the column) stays with its team.
func (v AlertVisibility) alertClause(alias string, args *[]any) string {
	if v.All {
		return "true"
	}
	base := v.clause(alias, args)
	n := len(*args)
	teams, organization := "$"+strconv.Itoa(n-1), "$"+strconv.Itoa(n)
	rule := "(" + alias + "scope<>'team' OR " + teamsCurrentOrganization(alias+"team_id", alias+"recorded_organization_id", teams) + ")"
	if !v.Recorded {
		return "(" + base + " AND " + rule + ")"
	}
	return "((" + base + " AND " + rule + ") OR (" + alias + "scope='team' AND " + organization + "<>'' AND " + alias + "recorded_organization_id=" + organization + "))"
}

// StoredAlertRule is a rule of the API and console with its row metadata.
type StoredAlertRule struct {
	config.AlertRule
	Version   int64     `json:"version"`
	CreatedBy string    `json:"created_by,omitempty"`
	UpdatedBy string    `json:"updated_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ErrAlertRuleLimit is a create past the stored rule limit.
var ErrAlertRuleLimit = errors.New("alert rule limit reached")

// MaxStoredAlertRules bounds the rules the API and console may store, and
// MaxAlertRulesPerOwner those of one team, one organization or the global
// scope, so one tenant cannot use up the room of the others.
const (
	MaxStoredAlertRules   = 500
	MaxAlertRulesPerOwner = 50
)

// NewAlertRuleID returns a fresh identifier for a stored rule. Stored rules
// never take a caller's identifier: a global name space of chosen names
// would tell one tenant which names another uses.
func NewAlertRuleID() (string, error) {
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "ar_" + hex.EncodeToString(b[:]), nil
}

func alertRuleAudit(ctx context.Context, tx pgx.Tx, action, id, requestID string) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES($1,$2,$3,$4)`, action, id, auditActor(ctx), requestID)
	return err
}

func scanAlertRule(row pgx.Row) (StoredAlertRule, error) {
	var r StoredAlertRule
	var body []byte
	var id, scope, org, team string
	if err := row.Scan(&id, &scope, &org, &team, &body, &r.Version, &r.CreatedBy, &r.UpdatedBy, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return r, err
	}
	if err := json.Unmarshal(body, &r.AlertRule); err != nil {
		return r, err
	}
	// The columns are the authority for identity and scope.
	r.ID, r.Scope, r.OrganizationID, r.TeamID, r.Source = id, scope, org, team, "console"
	return r, nil
}

const alertRuleColumns = `id,scope,organization_id,team_id,body,version,created_by,updated_by,created_at,updated_at`

// ListAlertRules returns the stored rules inside v, oldest first.
func (s *Store) ListAlertRules(ctx context.Context, v AlertVisibility) ([]StoredAlertRule, error) {
	args := []any{}
	rows, err := s.pool.Query(ctx, `SELECT `+alertRuleColumns+` FROM gateway_alert_rules r WHERE `+v.clause("r.", &args)+` ORDER BY created_at,id LIMIT `+strconv.Itoa(MaxStoredAlertRules), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StoredAlertRule{}
	for rows.Next() {
		r, err := scanAlertRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AlertRule returns one stored rule inside v, or ErrIdentityNotFound.
func (s *Store) AlertRule(ctx context.Context, id string, v AlertVisibility) (StoredAlertRule, error) {
	args := []any{id}
	r, err := scanAlertRule(s.pool.QueryRow(ctx, `SELECT `+alertRuleColumns+` FROM gateway_alert_rules r WHERE id=$1 AND `+v.clause("r.", &args), args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrIdentityNotFound
	}
	return r, err
}

func alertRuleBody(r config.AlertRule) ([]byte, error) {
	r.Source = ""
	return json.Marshal(r)
}

// CreateAlertRule stores a new rule under r.ID and audits it.
func (s *Store) CreateAlertRule(ctx context.Context, r config.AlertRule, requestID string) (StoredAlertRule, error) {
	body, err := alertRuleBody(r)
	if err != nil {
		return StoredAlertRule{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return StoredAlertRule{}, err
	}
	defer tx.Rollback(ctx)
	// One writer at a time decides the limit.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(720202207)`); err != nil {
		return StoredAlertRule{}, err
	}
	var n int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_alert_rules`).Scan(&n); err != nil {
		return StoredAlertRule{}, err
	}
	var owned int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_alert_rules WHERE scope=$1 AND organization_id=$2 AND team_id=$3`, r.Scope, r.OrganizationID, r.TeamID).Scan(&owned); err != nil {
		return StoredAlertRule{}, err
	}
	if owned >= MaxAlertRulesPerOwner || n >= MaxStoredAlertRules {
		return StoredAlertRule{}, ErrAlertRuleLimit
	}
	actor := auditActor(ctx)
	out, err := scanAlertRule(tx.QueryRow(ctx, `INSERT INTO gateway_alert_rules(id,scope,organization_id,team_id,body,created_by,updated_by) VALUES($1,$2,$3,$4,$5,$6,$6) RETURNING `+alertRuleColumns, r.ID, r.Scope, r.OrganizationID, r.TeamID, body, actor))
	if err != nil {
		if uniqueViolation(err) {
			return StoredAlertRule{}, ErrIdentityExists
		}
		return StoredAlertRule{}, err
	}
	if err = alertRuleAudit(ctx, tx, "alert_rule.create", r.ID, requestID); err != nil {
		return StoredAlertRule{}, err
	}
	return out, tx.Commit(ctx)
}

// UpdateAlertRule replaces the body of a rule inside v at the expected
// version. The scope, organization and team of a stored rule never change:
// moving a rule would move its alerts' history to another reader.
func (s *Store) UpdateAlertRule(ctx context.Context, r config.AlertRule, expected int64, v AlertVisibility, requestID string) (StoredAlertRule, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return StoredAlertRule{}, err
	}
	defer tx.Rollback(ctx)
	args := []any{r.ID}
	current, err := scanAlertRule(tx.QueryRow(ctx, `SELECT `+alertRuleColumns+` FROM gateway_alert_rules r WHERE id=$1 AND `+v.clause("r.", &args)+` FOR UPDATE`, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return StoredAlertRule{}, ErrIdentityNotFound
	}
	if err != nil {
		return StoredAlertRule{}, err
	}
	if current.Version != expected {
		return StoredAlertRule{}, ErrConflict
	}
	r.Scope, r.OrganizationID, r.TeamID = current.Scope, current.OrganizationID, current.TeamID
	body, err := alertRuleBody(r)
	if err != nil {
		return StoredAlertRule{}, err
	}
	out, err := scanAlertRule(tx.QueryRow(ctx, `UPDATE gateway_alert_rules SET body=$2,version=version+1,updated_by=$3,updated_at=clock_timestamp() WHERE id=$1 RETURNING `+alertRuleColumns, r.ID, body, auditActor(ctx)))
	if err != nil {
		return StoredAlertRule{}, err
	}
	// A changed schedule applies from now, not from the old next run.
	if _, err = tx.Exec(ctx, `UPDATE gateway_alert_rule_state SET next_due_at=NULL WHERE rule_id=$1`, r.ID); err != nil {
		return StoredAlertRule{}, err
	}
	if err = alertRuleAudit(ctx, tx, "alert_rule.update", r.ID, requestID); err != nil {
		return StoredAlertRule{}, err
	}
	return out, tx.Commit(ctx)
}

// DeleteAlertRule removes a rule inside v at the expected version, with its
// schedule state, and resolves its active alerts: nothing would ever close
// them otherwise. The resolved alerts stay in the history.
func (s *Store) DeleteAlertRule(ctx context.Context, id string, expected int64, v AlertVisibility, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	args := []any{id}
	var version int64
	err = tx.QueryRow(ctx, `SELECT version FROM gateway_alert_rules r WHERE id=$1 AND `+v.clause("r.", &args)+` FOR UPDATE`, args...).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrIdentityNotFound
	}
	if err != nil {
		return err
	}
	if version != expected {
		return ErrConflict
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_alert_rules WHERE id=$1`, id); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_alert_rule_state WHERE rule_id=$1`, id); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_alerts SET state='resolved',resolved_at=clock_timestamp(),resolved_by='rule_deleted' WHERE rule_id=$1 AND state<>'resolved'`, id); err != nil {
		return err
	}
	if err = alertRuleAudit(ctx, tx, "alert_rule.delete", id, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AlertRuleState is a rule's schedule, last scan and mute.
type AlertRuleState struct {
	RuleID      string     `json:"-"`
	NextDueAt   *time.Time `json:"next_due_at,omitempty"`
	Scanning    bool       `json:"scanning"`
	EvaluatedAt *time.Time `json:"evaluated_at,omitempty"`
	Outcome     string     `json:"outcome,omitempty"`
	ErrorClass  string     `json:"error_class,omitempty"`
	Value       *float64   `json:"value,omitempty"`
	DurationMS  *int       `json:"duration_ms,omitempty"`
	ReadStore   string     `json:"read_store,omitempty"`
	MutedUntil  *time.Time `json:"muted_until,omitempty"`
	MutedBy     string     `json:"muted_by,omitempty"`
}

// AlertRuleStates reads the state of the given rules.
func (s *Store) AlertRuleStates(ctx context.Context, ids []string) (map[string]AlertRuleState, error) {
	out := map[string]AlertRuleState{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT rule_id,next_due_at,lease_until IS NOT NULL AND lease_until>clock_timestamp(),evaluated_at,coalesce(outcome,''),coalesce(error_class,''),value,duration_ms,coalesce(read_store,''),CASE WHEN muted_until>clock_timestamp() THEN muted_until END,muted_by FROM gateway_alert_rule_state WHERE rule_id=ANY($1::text[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var st AlertRuleState
		if err := rows.Scan(&st.RuleID, &st.NextDueAt, &st.Scanning, &st.EvaluatedAt, &st.Outcome, &st.ErrorClass, &st.Value, &st.DurationMS, &st.ReadStore, &st.MutedUntil, &st.MutedBy); err != nil {
			return nil, err
		}
		if st.MutedUntil == nil {
			st.MutedBy = ""
		}
		out[st.RuleID] = st
	}
	return out, rows.Err()
}

// ErrAlertRuleNotDue is a claim that found the rule not due, or scanned by
// another replica.
var ErrAlertRuleNotDue = errors.New("alert rule is not due or is being scanned by another replica")

// ClaimAlertRule takes the rule's scan lease when it is due and no
// unexpired lease exists. Both are judged on the database clock, so across
// replicas one process scans a rule at a time and a lease left by a crashed
// process expires. It returns the database time of the claim: the end of
// the scanned window.
func (s *Store) ClaimAlertRule(ctx context.Context, ruleID, token string, lease time.Duration) (time.Time, error) {
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_alert_rule_state(rule_id) VALUES($1) ON CONFLICT(rule_id) DO NOTHING`, ruleID); err != nil {
		return time.Time{}, err
	}
	var now time.Time
	err := s.pool.QueryRow(ctx, `UPDATE gateway_alert_rule_state SET lease_token=$2,lease_until=clock_timestamp()+make_interval(secs=>$3)
WHERE rule_id=$1 AND (next_due_at IS NULL OR next_due_at<=clock_timestamp()) AND (lease_until IS NULL OR lease_until<=clock_timestamp()) RETURNING clock_timestamp()`, ruleID, token, lease.Seconds()).Scan(&now)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ErrAlertRuleNotDue
	}
	return now, err
}

// ScheduleAlertRule sets the first due time of a rule that has none (a new
// or edited cron rule), without scanning it.
func (s *Store) ScheduleAlertRule(ctx context.Context, ruleID string, next time.Time) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_alert_rule_state(rule_id,next_due_at) VALUES($1,$2)
ON CONFLICT(rule_id) DO UPDATE SET next_due_at=EXCLUDED.next_due_at WHERE gateway_alert_rule_state.next_due_at IS NULL`, ruleID, next)
	return err
}

// AlertRuleScan is the outcome a finished scan records.
type AlertRuleScan struct {
	Outcome, ErrorClass, ReadStore string
	Value                          *float64
	Duration                       time.Duration
	NextDue                        time.Time
}

// FinishAlertRule stores the scan's outcome and the next due time, only
// while this replica still holds the lease.
func (s *Store) FinishAlertRule(ctx context.Context, ruleID, token string, scan AlertRuleScan) error {
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_alert_rule_state SET outcome=$3,error_class=NULLIF($4,''),value=$5,duration_ms=$6,read_store=NULLIF($7,''),evaluated_at=clock_timestamp(),next_due_at=$8,lease_token=NULL,lease_until=NULL
WHERE rule_id=$1 AND lease_token=$2 AND lease_until>clock_timestamp()`, ruleID, token, scan.Outcome, scan.ErrorClass, scan.Value, scan.Duration.Milliseconds(), scan.ReadStore, scan.NextDue)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return err
}

// HoldsAlertRuleLease reports whether this replica still holds the lease,
// before a scan writes its alerts.
func (s *Store) HoldsAlertRuleLease(ctx context.Context, ruleID, token string) bool {
	var held bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_alert_rule_state WHERE rule_id=$1 AND lease_token=$2 AND lease_until>clock_timestamp())`, ruleID, token).Scan(&held)
	return err == nil && held
}

// MuteAlertRule silences every notification of a rule until the given time
// (nil ends the mute) and audits it. The caller has already checked that
// the rule is inside the session's scope.
func (s *Store) MuteAlertRule(ctx context.Context, ruleID string, until *time.Time, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	actor := auditActor(ctx)
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_alert_rule_state(rule_id,muted_until,muted_by) VALUES($1,$2,$3)
ON CONFLICT(rule_id) DO UPDATE SET muted_until=EXCLUDED.muted_until,muted_by=EXCLUDED.muted_by`, ruleID, until, actor); err != nil {
		return err
	}
	action := "alert_rule.mute"
	if until == nil {
		action = "alert_rule.unmute"
	}
	if err = alertRuleAudit(ctx, tx, action, ruleID, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// PruneAlertRuleState drops the state of rules that no longer exist in
// either source (keep lists the YAML rule IDs).
func (s *Store) PruneAlertRuleState(ctx context.Context, keep []string) error {
	if keep == nil {
		keep = []string{}
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM gateway_alert_rule_state st WHERE NOT (st.rule_id=ANY($1::text[])) AND NOT EXISTS(SELECT 1 FROM gateway_alert_rules r WHERE r.id=st.rule_id) AND (st.lease_until IS NULL OR st.lease_until<=clock_timestamp())`, keep)
	return err
}

// Alert is one finding of a rule (or of another source that raises through
// the same interface, such as an evaluation monitor).
type Alert struct {
	ID             string          `json:"id"`
	RuleID         string          `json:"rule_id"`
	RuleName       string          `json:"rule_name"`
	Source         string          `json:"source"`
	Scope          string          `json:"scope"`
	OrganizationID string          `json:"organization_id,omitempty"`
	TeamID         string          `json:"team_id,omitempty"`
	Group          string          `json:"group,omitempty"`
	Severity       string          `json:"severity"`
	State          string          `json:"state"`
	Title          string          `json:"title"`
	Detail         json.RawMessage `json:"detail"`
	Occurrences    int64           `json:"occurrences"`
	FirstSeenAt    time.Time       `json:"first_seen_at"`
	LastSeenAt     time.Time       `json:"last_seen_at"`
	NotifiedAt     *time.Time      `json:"notified_at,omitempty"`
	Notifications  int             `json:"notifications"`
	AcknowledgedAt *time.Time      `json:"acknowledged_at,omitempty"`
	AcknowledgedBy string          `json:"acknowledged_by,omitempty"`
	ResolvedAt     *time.Time      `json:"resolved_at,omitempty"`
	ResolvedBy     string          `json:"resolved_by,omitempty"`
	MutedUntil     *time.Time      `json:"muted_until,omitempty"`
	MutedBy        string          `json:"muted_by,omitempty"`
}

const alertColumns = `id,rule_id,rule_name,source,scope,organization_id,team_id,group_key,severity,state,title,detail,occurrences,first_seen_at,last_seen_at,notified_at,notifications,acknowledged_at,acknowledged_by,resolved_at,resolved_by,CASE WHEN muted_until>clock_timestamp() THEN muted_until END,muted_by`

func scanAlert(row pgx.Row) (Alert, error) {
	var a Alert
	var detail []byte
	err := row.Scan(&a.ID, &a.RuleID, &a.RuleName, &a.Source, &a.Scope, &a.OrganizationID, &a.TeamID, &a.Group, &a.Severity, &a.State, &a.Title, &detail, &a.Occurrences, &a.FirstSeenAt, &a.LastSeenAt, &a.NotifiedAt, &a.Notifications, &a.AcknowledgedAt, &a.AcknowledgedBy, &a.ResolvedAt, &a.ResolvedBy, &a.MutedUntil, &a.MutedBy)
	a.Detail = detail
	if a.MutedUntil == nil {
		a.MutedBy = ""
	}
	return a, err
}

// AlertRaise is one finding to record.
type AlertRaise struct {
	RuleID, RuleName, Source    string
	Scope, OrganizationID, Team string
	Group, Severity, Title      string
	Detail                      map[string]any
	Occurrences                 int64
	Cooldown                    time.Duration
	Channels                    []string
	// RuleMuted suppresses the notification (the rule is muted); the alert
	// is still recorded.
	RuleMuted bool
	// RequireRule records the finding only while the stored rule exists:
	// a match queued before a delete must not reopen an alert that
	// nothing would ever close. The answer is then ErrIdentityNotFound.
	RequireRule bool
	// Summary are the bounded fields a channel delivery carries.
	Summary map[string]string
	// RecordedOrganization is the organization a team's alert is raised
	// in: the team's organization of now, or none with organizations off.
	RecordedOrganization string
}

// AlertRaised is what RaiseAlert did.
type AlertRaised struct {
	Alert    Alert
	Opened   bool
	Notified bool
}

// MaxAlertDetailBytes bounds an alert's detail; a larger one is replaced by
// a marker instead of failing the write.
const MaxAlertDetailBytes = 12 << 10

// RaiseAlert opens the alert of the rule and group, or adds the occurrences
// to the active one, in one transaction. It notifies (marks the alert and
// queues one delivery per channel) only when the alert is not muted and no
// alert of the same rule and group was notified within the cooldown, both
// on the database clock, so replicas that match at once notify once.
func (s *Store) RaiseAlert(ctx context.Context, in AlertRaise) (AlertRaised, error) {
	var out AlertRaised
	if in.Occurrences < 1 {
		in.Occurrences = 1
	}
	if in.Source == "" {
		in.Source = "rule"
	}
	detail, err := json.Marshal(in.Detail)
	if err != nil || len(detail) > MaxAlertDetailBytes || in.Detail == nil {
		detail = []byte(`{"detail_dropped":true}`)
		if in.Detail == nil {
			detail = []byte(`{}`)
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	if in.RequireRule {
		// The share lock holds a concurrent delete until this commits.
		var one int
		err = tx.QueryRow(ctx, `SELECT 1 FROM gateway_alert_rules WHERE id=$1 FOR SHARE`, in.RuleID).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return out, ErrIdentityNotFound
		}
		if err != nil {
			return out, err
		}
	}
	var id string
	// An alert that fires again takes the organization of this occurrence
	// with its detail: both describe the last one.
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_alerts(rule_id,rule_name,source,scope,organization_id,team_id,group_key,severity,title,detail,occurrences,recorded_organization_id)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,NULLIF($12,''))
ON CONFLICT(rule_id,group_key) WHERE state<>'resolved' DO UPDATE SET occurrences=gateway_alerts.occurrences+EXCLUDED.occurrences,last_seen_at=clock_timestamp(),rule_name=EXCLUDED.rule_name,severity=EXCLUDED.severity,title=EXCLUDED.title,detail=EXCLUDED.detail,recorded_organization_id=EXCLUDED.recorded_organization_id
RETURNING id,(xmax=0)`, in.RuleID, in.RuleName, in.Source, in.Scope, in.OrganizationID, in.Team, in.Group, in.Severity, in.Title, detail, in.Occurrences, in.RecordedOrganization).Scan(&id, &out.Opened); err != nil {
		return out, err
	}
	if !in.RuleMuted {
		tag, e := tx.Exec(ctx, `UPDATE gateway_alerts a SET notified_at=clock_timestamp(),notifications=notifications+1 WHERE a.id=$1 AND (a.muted_until IS NULL OR a.muted_until<=clock_timestamp())
AND NOT EXISTS(SELECT 1 FROM gateway_alerts p WHERE p.rule_id=a.rule_id AND p.group_key=a.group_key AND p.notified_at>clock_timestamp()-make_interval(secs=>$2))`, id, in.Cooldown.Seconds())
		if e != nil {
			return out, e
		}
		out.Notified = tag.RowsAffected() == 1
	}
	if out.Alert, err = scanAlert(tx.QueryRow(ctx, `SELECT `+alertColumns+` FROM gateway_alerts WHERE id=$1`, id)); err != nil {
		return out, err
	}
	if out.Notified {
		if err = queueAlertRuleDeliveries(ctx, tx, out.Alert, "firing", in.Channels, in.Summary); err != nil {
			return out, err
		}
	}
	return out, tx.Commit(ctx)
}

// queueAlertRuleDeliveries writes the channel event of an alert and one
// outbox delivery per channel. The channels are the rule's own: unlike
// other events, nothing fans an alert_rule event out to subscribers.
func queueAlertRuleDeliveries(ctx context.Context, tx pgx.Tx, a Alert, state string, channels []string, summary map[string]string) error {
	if len(channels) == 0 {
		return nil
	}
	detail := map[string]string{}
	for k, v := range summary {
		detail[k] = truncateText(v, 240)
	}
	detail["alert_id"], detail["rule_id"], detail["rule"], detail["severity"], detail["state"], detail["scope"] = a.ID, a.RuleID, truncateText(a.RuleName, 120), a.Severity, state, a.Scope
	detail["title"] = truncateText(a.Title, 240)
	if a.TeamID != "" {
		detail["team"] = a.TeamID
	}
	if a.OrganizationID != "" {
		detail["organization"] = a.OrganizationID
	}
	if a.Group != "" {
		detail["group"] = truncateText(a.Group, 120)
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	if len(raw) > 2048 {
		raw, _ = json.Marshal(map[string]string{"alert_id": a.ID, "rule_id": a.RuleID, "rule": detail["rule"], "severity": a.Severity, "state": state, "scope": a.Scope, "title": detail["title"]})
	}
	var eventID string
	// One event per alert, state and notification: a retried transaction
	// reuses it.
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_alert_events(event,subject,detail,dedupe_key) VALUES($1,$2,$3,$4)
ON CONFLICT(dedupe_key) DO UPDATE SET event=EXCLUDED.event RETURNING id`, config.AlertRuleEvent, a.RuleID, raw, config.AlertRuleEvent+":"+a.ID+":"+state+":"+strconv.Itoa(a.Notifications)).Scan(&eventID); err != nil {
		return err
	}
	for _, ch := range channels {
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_alert_deliveries(channel_id,alert_id,event) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, ch, eventID, config.AlertRuleEvent); err != nil {
			return err
		}
	}
	return nil
}

func truncateText(v string, limit int) string {
	if len(v) <= limit {
		return v
	}
	cut := limit
	for cut > 0 && !utf8Start(v[cut]) {
		cut--
	}
	return v[:cut]
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

// AlertFilter narrows a page of alerts.
type AlertFilter struct {
	States, Severities []string
	RuleID, Team       string
	// Source keeps the alerts one raiser raised: rule, or a feature's
	// own name (topics, insights, evaluation_monitor).
	Source       string
	Organization string
	Scope        string
	Query        string
	// Before is the keyset cursor: alerts last seen before (At, ID).
	BeforeAt time.Time
	BeforeID string
	Limit    int
}

// AlertPage is one page, newest first.
type AlertPage struct {
	Items      []Alert `json:"data"`
	NextCursor string  `json:"next_cursor,omitempty"`
}

// AlertCounts are the alerts inside a visibility by state.
type AlertCounts struct {
	Open         int64 `json:"open"`
	Acknowledged int64 `json:"acknowledged"`
	Resolved     int64 `json:"resolved"`
}

// ListAlerts returns a page inside v. The visibility is part of WHERE, so
// it precedes the page and the cursor.
func (s *Store) ListAlerts(ctx context.Context, f AlertFilter, v AlertVisibility) (AlertPage, error) {
	page := AlertPage{Items: []Alert{}}
	if f.Limit < 1 || f.Limit > 200 {
		f.Limit = 50
	}
	args := []any{}
	where := []string{v.alertClause("a.", &args)}
	add := func(clause string, value any) {
		args = append(args, value)
		where = append(where, strings.ReplaceAll(clause, "?", "$"+strconv.Itoa(len(args))))
	}
	if len(f.States) > 0 {
		add("a.state=ANY(?::text[])", f.States)
	}
	if len(f.Severities) > 0 {
		add("a.severity=ANY(?::text[])", f.Severities)
	}
	if f.RuleID != "" {
		add("a.rule_id=?", f.RuleID)
	}
	if f.Source != "" {
		add("a.source=?", f.Source)
	}
	if f.Team != "" {
		add("a.team_id=?", f.Team)
	}
	if f.Organization != "" {
		add("a.organization_id=?", f.Organization)
	}
	if f.Scope != "" {
		add("a.scope=?", f.Scope)
	}
	if f.Query != "" {
		add("(position(lower(?) in lower(a.title))>0 OR position(lower(?) in lower(a.rule_name))>0 OR position(lower(?) in lower(a.group_key))>0)", f.Query)
	}
	if f.BeforeID != "" {
		args = append(args, f.BeforeAt, f.BeforeID)
		where = append(where, "(a.last_seen_at,a.id)<($"+strconv.Itoa(len(args)-1)+",$"+strconv.Itoa(len(args))+")")
	}
	args = append(args, f.Limit+1)
	rows, err := s.pool.Query(ctx, `SELECT `+alertColumns+` FROM gateway_alerts a WHERE `+strings.Join(where, " AND ")+` ORDER BY a.last_seen_at DESC,a.id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return page, err
		}
		page.Items = append(page.Items, a)
	}
	if err = rows.Err(); err != nil {
		return page, err
	}
	if len(page.Items) > f.Limit {
		page.Items = page.Items[:f.Limit]
		last := page.Items[len(page.Items)-1]
		page.NextCursor = strconv.FormatInt(last.LastSeenAt.UnixMicro(), 10) + "." + last.ID
	}
	return page, nil
}

// CountAlerts counts the alerts inside v by state.
func (s *Store) CountAlerts(ctx context.Context, v AlertVisibility) (AlertCounts, error) {
	var c AlertCounts
	args := []any{}
	err := s.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE state='open'),count(*) FILTER (WHERE state='acknowledged'),count(*) FILTER (WHERE state='resolved') FROM gateway_alerts a WHERE `+v.alertClause("a.", &args), args...).Scan(&c.Open, &c.Acknowledged, &c.Resolved)
	return c, err
}

// AlertByID returns one alert inside v, or ErrIdentityNotFound.
func (s *Store) AlertByID(ctx context.Context, id string, v AlertVisibility) (Alert, error) {
	args := []any{id}
	a, err := scanAlert(s.pool.QueryRow(ctx, `SELECT `+alertColumns+` FROM gateway_alerts a WHERE a.id=$1 AND `+v.alertClause("a.", &args), args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrIdentityNotFound
	}
	return a, err
}

// AlertChange is an operator's action on an alert.
type AlertChange struct {
	// Action is acknowledge, resolve, mute or unmute.
	Action string
	// Until ends a mute.
	Until time.Time
	// Channels and Summary deliver the resolution of a notified alert.
	Channels []string
	Summary  map[string]string
}

// ErrAlertState is an action the alert's state does not allow.
var ErrAlertState = errors.New("alert state does not allow this action")

// ChangeAlert applies one action to an alert inside v and audits it. An
// alert outside v answers ErrIdentityNotFound, exactly as a missing one.
func (s *Store) ChangeAlert(ctx context.Context, id string, change AlertChange, v AlertVisibility, requestID string) (Alert, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Alert{}, err
	}
	defer tx.Rollback(ctx)
	args := []any{id}
	current, err := scanAlert(tx.QueryRow(ctx, `SELECT `+alertColumns+` FROM gateway_alerts a WHERE a.id=$1 AND `+v.alertClause("a.", &args)+` FOR UPDATE`, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return Alert{}, ErrIdentityNotFound
	}
	if err != nil {
		return Alert{}, err
	}
	actor := auditActor(ctx)
	var statement string
	params := []any{id, actor}
	switch change.Action {
	case "acknowledge":
		if current.State != "open" {
			return Alert{}, ErrAlertState
		}
		statement = `UPDATE gateway_alerts SET state='acknowledged',acknowledged_at=clock_timestamp(),acknowledged_by=$2 WHERE id=$1`
	case "resolve":
		if current.State == "resolved" {
			return Alert{}, ErrAlertState
		}
		statement = `UPDATE gateway_alerts SET state='resolved',resolved_at=clock_timestamp(),resolved_by=$2 WHERE id=$1`
	case "mute":
		if current.State == "resolved" {
			return Alert{}, ErrAlertState
		}
		statement = `UPDATE gateway_alerts SET muted_until=$3,muted_by=$2 WHERE id=$1`
		params = append(params, change.Until)
	case "unmute":
		statement, params = `UPDATE gateway_alerts SET muted_until=NULL,muted_by='' WHERE id=$1`, []any{id}
	default:
		return Alert{}, ErrAlertState
	}
	if _, err = tx.Exec(ctx, statement, params...); err != nil {
		return Alert{}, err
	}
	out, err := scanAlert(tx.QueryRow(ctx, `SELECT `+alertColumns+` FROM gateway_alerts WHERE id=$1`, id))
	if err != nil {
		return Alert{}, err
	}
	if change.Action == "resolve" && current.Notifications > 0 {
		if err = queueAlertRuleDeliveries(ctx, tx, out, "resolved", change.Channels, change.Summary); err != nil {
			return Alert{}, err
		}
	}
	if err = alertRuleAudit(ctx, tx, "alert."+change.Action, id, requestID); err != nil {
		return Alert{}, err
	}
	return out, tx.Commit(ctx)
}

// ResolveClearedAlerts resolves the active alerts of a scheduled rule whose
// group no longer fires (keep lists the groups that still do), as the
// system, and queues the resolution of the notified ones. It returns the
// alerts it resolved.
func (s *Store) ResolveClearedAlerts(ctx context.Context, ruleID string, keep, channels []string) ([]Alert, error) {
	return s.ResolveClearedAlertsOf(ctx, ruleID, "", keep, channels)
}

// ResolveClearedAlertsOf is ResolveClearedAlerts for the groups that start
// with prefix only: a signal raised for several owners under one rule
// (each owner's groups prefixed by it) resolves one owner's alerts and
// leaves the others' alone.
func (s *Store) ResolveClearedAlertsOf(ctx context.Context, ruleID, prefix string, keep, channels []string) ([]Alert, error) {
	if keep == nil {
		keep = []string{}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `UPDATE gateway_alerts SET state='resolved',resolved_at=clock_timestamp(),resolved_by='system' WHERE rule_id=$1 AND state<>'resolved' AND NOT (group_key=ANY($2::text[])) AND starts_with(group_key,$3) RETURNING `+alertColumns, ruleID, keep, prefix)
	if err != nil {
		return nil, err
	}
	out := []Alert{}
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, a)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}
	for _, a := range out {
		if a.Notifications > 0 {
			if err = queueAlertRuleDeliveries(ctx, tx, a, "resolved", channels, nil); err != nil {
				return nil, err
			}
		}
	}
	return out, tx.Commit(ctx)
}

// PurgeResolvedAlerts deletes resolved alerts older than the cutoff, a
// bounded batch at a time, and reports how many it removed.
func (s *Store) PurgeResolvedAlerts(ctx context.Context, before time.Time, limit int) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_alerts WHERE id IN (SELECT id FROM gateway_alerts WHERE state='resolved' AND resolved_at<$1 ORDER BY resolved_at LIMIT $2)`, before, limit)
	return tag.RowsAffected(), err
}

// ActiveAlertGroups lists the groups of a rule's active alerts.
func (s *Store) ActiveAlertGroups(ctx context.Context, ruleID string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT group_key FROM gateway_alerts WHERE rule_id=$1 AND state<>'resolved' LIMIT 1000`, ruleID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
