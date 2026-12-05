package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

// Member override approval requests. A team administrator or a
// managing customer credential asks for a member override; a person other
// than the requester (a global administrator or a team administrator of the
// team) approves or denies it. Approval applies the override in the same
// transaction, at the member's current version, so the decision and the
// ceiling never diverge. Request and decision write an alert event, so an
// alert channel subscribed to them is notified.

var (
	// ErrCustomerRequestPending: the member already has a pending request.
	ErrCustomerRequestPending = errors.New("customer override request already pending")
	// ErrCustomerRequestClosed: the request was decided or has lapsed.
	ErrCustomerRequestClosed = errors.New("customer override request is no longer pending")
	// ErrCustomerSelfApproval: the requester cannot decide its own request.
	ErrCustomerSelfApproval = errors.New("customer override request cannot be decided by its requester")
)

const (
	// CustomerOverrideRequestedEvent and CustomerOverrideDecidedEvent are
	// the alert events of the approval flow.
	CustomerOverrideRequestedEvent = "customer_override_requested"
	CustomerOverrideDecidedEvent   = "customer_override_decided"
	// maxCustomerPendingRequests bounds the pending requests of one team.
	maxCustomerPendingRequests = 1000
)

// v163: override approval requests. decide_by is captured at creation
// (created_at plus the configured lifetime) so a later lifetime change
// never revives or shortens an open request.
func migrateCustomerOverrideRequests(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=163)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_customer_override_requests(
 id TEXT PRIMARY KEY CHECK(id ~ '^cor_[a-f0-9]{16}$'),
 team_id TEXT NOT NULL CHECK(team_id ~ '^[a-z][a-z0-9_-]{1,63}$'),
 org_id TEXT NOT NULL CHECK(org_id ~ '^[A-Za-z0-9][A-Za-z0-9._@:-]{0,63}$'),
 member TEXT NOT NULL CHECK(member ~ '^[A-Za-z0-9][A-Za-z0-9._@:-]{0,63}$'),
 budget_units BIGINT NOT NULL CHECK(budget_units>0),
 expires_at TIMESTAMPTZ NOT NULL,
 reason TEXT NOT NULL DEFAULT '' CHECK(char_length(reason)<=200),
 state TEXT NOT NULL DEFAULT 'pending' CHECK(state IN('pending','approved','denied','expired')),
 requested_by TEXT NOT NULL CHECK(char_length(requested_by)<=256),
 decided_by TEXT CHECK(decided_by IS NULL OR char_length(decided_by)<=256),
 decision_note TEXT NOT NULL DEFAULT '' CHECK(char_length(decision_note)<=200),
 applied_version BIGINT,
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 decide_by TIMESTAMPTZ NOT NULL,
 decided_at TIMESTAMPTZ,
 CHECK((state='pending')=(decided_at IS NULL)));
CREATE INDEX gateway_customer_override_requests_scope ON gateway_customer_override_requests(team_id,org_id,state,created_at DESC);
CREATE UNIQUE INDEX gateway_customer_override_requests_pending ON gateway_customer_override_requests(team_id,org_id,member) WHERE state='pending';
INSERT INTO gateway_schema_migrations(version) VALUES(163)`)
	return err
}

// CustomerOverrideRequest is one approval request. State is pending,
// approved, denied, or expired (pending past DecideBy, by the database
// clock; it can no longer be decided).
type CustomerOverrideRequest struct {
	ID        string    `json:"id"`
	TeamID    string    `json:"team_id"`
	OrgID     string    `json:"org_id"`
	Member    string    `json:"member"`
	BudgetUSD string    `json:"budget_usd"`
	ExpiresAt time.Time `json:"expires_at"`
	Reason    string    `json:"reason,omitempty"`
	// BudgetPeriod is the budget window the override would replace
	// (empty: the member's first window).
	BudgetPeriod   string     `json:"budget_period,omitempty"`
	State          string     `json:"state"`
	RequestedBy    string     `json:"requested_by"`
	DecidedBy      string     `json:"decided_by,omitempty"`
	DecisionNote   string     `json:"decision_note,omitempty"`
	AppliedVersion *int64     `json:"applied_version,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	DecideBy       time.Time  `json:"decide_by"`
	DecidedAt      *time.Time `json:"decided_at,omitempty"`
}

const customerRequestColumns = `id,team_id,org_id,member,budget_units,expires_at,reason,CASE WHEN state='pending' AND decide_by<=clock_timestamp() THEN 'expired' ELSE state END,requested_by,coalesce(decided_by,''),decision_note,applied_version,created_at,decide_by,decided_at,coalesce(budget_period,'')`

func scanCustomerRequest(row pgx.Row) (CustomerOverrideRequest, error) {
	var v CustomerOverrideRequest
	var units int64
	err := row.Scan(&v.ID, &v.TeamID, &v.OrgID, &v.Member, &units, &v.ExpiresAt, &v.Reason, &v.State, &v.RequestedBy, &v.DecidedBy, &v.DecisionNote, &v.AppliedVersion, &v.CreatedAt, &v.DecideBy, &v.DecidedAt, &v.BudgetPeriod)
	v.BudgetUSD = config.QuotaUSD(units)
	return v, err
}

func customerRequestEvent(ctx context.Context, tx pgx.Tx, event string, v CustomerOverrideRequest, request string) error {
	detail := map[string]string{"team": v.TeamID, "org": v.OrgID, "member": v.Member, "request": v.ID, "budget_usd": v.BudgetUSD, "expires_at": v.ExpiresAt.UTC().Format(time.RFC3339), "state": v.State, "requested_by": v.RequestedBy, "request_id": request}
	if v.BudgetPeriod != "" {
		detail["budget_period"] = v.BudgetPeriod
	}
	if v.DecidedBy != "" {
		detail["decided_by"] = v.DecidedBy
	}
	_, err := tx.Exec(ctx, `INSERT INTO gateway_alert_events(event,subject,detail,dedupe_key) VALUES($1,$2,$3,$4) ON CONFLICT(dedupe_key) DO NOTHING`, event, v.OrgID, detail, event+":"+v.ID)
	return err
}

// RequestCustomerOverride records a pending request for a member's
// override, alive for ttl. One pending request per member.
func (s *Store) RequestCustomerOverride(ctx context.Context, team, org, member string, o CustomerOverride, ttl time.Duration, request string) (CustomerOverrideRequest, error) {
	n, err := config.QuotaDecimalUnits(o.BudgetUSD)
	if err != nil || n <= 0 || !validCustomerReason(o.Reason) || o.ExpiresAt.IsZero() || ttl <= 0 || o.BudgetPeriod != "" && !config.ValidQuotaBudgetPeriod(o.BudgetPeriod) {
		return CustomerOverrideRequest{}, ErrCustomerInvalid
	}
	raw := make([]byte, 8)
	if _, err = rand.Read(raw); err != nil {
		return CustomerOverrideRequest{}, err
	}
	id := "cor_" + hex.EncodeToString(raw)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CustomerOverrideRequest{}, err
	}
	defer tx.Rollback(ctx)
	if err = customerAdminTx(ctx, tx, team, true); err != nil {
		return CustomerOverrideRequest{}, err
	}
	if err = lockCustomerOrg(ctx, tx, team, org); err != nil {
		return CustomerOverrideRequest{}, err
	}
	if ok, e := customerRecordExistsTx(ctx, tx, team, org, CustomerKindMember, member); e != nil || !ok {
		return CustomerOverrideRequest{}, errors.Join(ErrCustomerNotFound, e)
	}
	if err = customerOverrideWindowTx(ctx, tx, team, org, member, o.BudgetPeriod); err != nil {
		return CustomerOverrideRequest{}, err
	}
	var valid bool
	if err = tx.QueryRow(ctx, `SELECT $1::timestamptz>clock_timestamp() AND $1::timestamptz<=clock_timestamp()+$2::interval`, o.ExpiresAt, fmt.Sprintf("%d seconds", int64(MaxCustomerOverride/time.Second))).Scan(&valid); err != nil {
		return CustomerOverrideRequest{}, err
	}
	if !valid {
		return CustomerOverrideRequest{}, ErrCustomerInvalid
	}
	// A lapsed pending request no longer blocks a new one.
	if _, err = tx.Exec(ctx, `UPDATE gateway_customer_override_requests SET state='expired',decided_at=clock_timestamp() WHERE team_id=$1 AND org_id=$2 AND member=$3 AND state='pending' AND decide_by<=clock_timestamp()`, team, org, member); err != nil {
		return CustomerOverrideRequest{}, err
	}
	var pending int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_customer_override_requests WHERE team_id=$1 AND state='pending'`, team).Scan(&pending); err != nil {
		return CustomerOverrideRequest{}, err
	}
	if pending >= maxCustomerPendingRequests {
		return CustomerOverrideRequest{}, ErrCustomerInvalid
	}
	tag, err := tx.Exec(ctx, `INSERT INTO gateway_customer_override_requests(id,team_id,org_id,member,budget_units,expires_at,reason,requested_by,decide_by,budget_period) VALUES($1,$2,$3,$4,$5,$6,$7,$8,clock_timestamp()+$9::interval,NULLIF($10,'')) ON CONFLICT(team_id,org_id,member) WHERE state='pending' DO NOTHING`, id, team, org, member, n, o.ExpiresAt, o.Reason, auditActor(ctx), fmt.Sprintf("%d seconds", int64(ttl/time.Second)), o.BudgetPeriod)
	if err != nil {
		return CustomerOverrideRequest{}, err
	}
	if tag.RowsAffected() != 1 {
		return CustomerOverrideRequest{}, ErrCustomerRequestPending
	}
	v, err := scanCustomerRequest(tx.QueryRow(ctx, `SELECT `+customerRequestColumns+` FROM gateway_customer_override_requests WHERE id=$1`, id))
	if err != nil {
		return v, err
	}
	if err = quotaGovernanceAudit(ctx, tx, "customer.override_request.create", team+"/"+org+"/member/"+member+"/"+id, request, 1); err != nil {
		return v, err
	}
	if err = customerRequestEvent(ctx, tx, CustomerOverrideRequestedEvent, v, request); err != nil {
		return v, err
	}
	return v, tx.Commit(ctx)
}

// customerApproverTx authorizes a decision: a person (the bootstrap or a
// global administrator, or a team administrator of team), never a
// credential.
func customerApproverTx(ctx context.Context, tx pgx.Tx, team string) error {
	if customerCredentialActor(auditActor(ctx)) {
		return ErrTeamForbidden
	}
	return customerAdminTx(ctx, tx, team, true)
}

// DecideCustomerOverride approves (applying the override at the member's
// current version) or denies a pending request.
func (s *Store) DecideCustomerOverride(ctx context.Context, id string, approve bool, note, request string) (CustomerOverrideRequest, error) {
	if !validCustomerReason(note) {
		return CustomerOverrideRequest{}, ErrCustomerInvalid
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CustomerOverrideRequest{}, err
	}
	defer tx.Rollback(ctx)
	var team, org string
	err = tx.QueryRow(ctx, `SELECT team_id,org_id FROM gateway_customer_override_requests WHERE id=$1`, id).Scan(&team, &org)
	if errors.Is(err, pgx.ErrNoRows) {
		return CustomerOverrideRequest{}, ErrCustomerNotFound
	}
	if err != nil {
		return CustomerOverrideRequest{}, err
	}
	if err = customerApproverTx(ctx, tx, team); err != nil {
		return CustomerOverrideRequest{}, err
	}
	// The organization row first, as every customer write locks it.
	if err = lockCustomerOrg(ctx, tx, team, org); err != nil {
		return CustomerOverrideRequest{}, err
	}
	v, err := scanCustomerRequest(tx.QueryRow(ctx, `SELECT `+customerRequestColumns+` FROM gateway_customer_override_requests WHERE id=$1 FOR UPDATE`, id))
	if err != nil {
		return v, err
	}
	if v.State != "pending" {
		return v, ErrCustomerRequestClosed
	}
	if v.RequestedBy == auditActor(ctx) {
		return v, ErrCustomerSelfApproval
	}
	// A request filed with a credential belongs to the person who issued
	// it too: that person cannot decide it either.
	if customerCredentialActor(v.RequestedBy) {
		var issuer string
		if err = tx.QueryRow(ctx, `SELECT created_by FROM gateway_customer_credentials WHERE id=$1`, v.RequestedBy).Scan(&issuer); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return v, err
		}
		if issuer == auditActor(ctx) {
			return v, ErrCustomerSelfApproval
		}
	}
	state := "denied"
	var applied *int64
	if approve {
		state = "approved"
		var valid bool
		if err = tx.QueryRow(ctx, `SELECT $1::timestamptz>clock_timestamp()`, v.ExpiresAt).Scan(&valid); err != nil {
			return v, err
		}
		if !valid {
			return v, ErrCustomerRequestClosed
		}
		units, _ := config.QuotaDecimalUnits(v.BudgetUSD)
		var version int64
		err = tx.QueryRow(ctx, `UPDATE gateway_customer_records SET override_units=$4,override_expires_at=$5,override_reason=$6,override_period=NULLIF($7,''),version=version+1,updated_at=clock_timestamp() WHERE team_id=$1 AND org_id=$2 AND kind='member' AND id=$3 RETURNING version`, team, org, v.Member, units, v.ExpiresAt, v.Reason, v.BudgetPeriod).Scan(&version)
		if errors.Is(err, pgx.ErrNoRows) {
			return v, ErrCustomerNotFound
		}
		if err != nil {
			return v, err
		}
		applied = &version
		if err = customerAudit(ctx, tx, "customer.member.override", CustomerRecord{TeamID: team, OrgID: org, Kind: CustomerKindMember, ID: v.Member}, request, version); err != nil {
			return v, err
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_customer_override_requests SET state=$2,decided_by=$3,decision_note=$4,applied_version=$5,decided_at=clock_timestamp() WHERE id=$1`, id, state, auditActor(ctx), note, applied); err != nil {
		return v, err
	}
	if err = quotaGovernanceAudit(ctx, tx, "customer.override_request."+map[bool]string{true: "approve", false: "deny"}[approve], team+"/"+org+"/member/"+v.Member+"/"+id, request, 1); err != nil {
		return v, err
	}
	v, err = scanCustomerRequest(tx.QueryRow(ctx, `SELECT `+customerRequestColumns+` FROM gateway_customer_override_requests WHERE id=$1`, id))
	if err != nil {
		return v, err
	}
	if err = customerRequestEvent(ctx, tx, CustomerOverrideDecidedEvent, v, request); err != nil {
		return v, err
	}
	return v, tx.Commit(ctx)
}

// CustomerOverrideRequests lists requests of the given teams (nil: all),
// optionally of one organization and state, newest first, at most 500.
func (s *Store) CustomerOverrideRequests(ctx context.Context, teams []string, org, state string) ([]CustomerOverrideRequest, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+customerRequestColumns+` FROM gateway_customer_override_requests WHERE ($1::text[] IS NULL OR team_id=ANY($1)) AND ($2='' OR org_id=$2) AND ($3='' OR (CASE WHEN state='pending' AND decide_by<=clock_timestamp() THEN 'expired' ELSE state END)=$3) ORDER BY created_at DESC,id LIMIT 500`, teams, org, state)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CustomerOverrideRequest{}
	for rows.Next() {
		v, err := scanCustomerRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
