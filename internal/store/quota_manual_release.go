package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

// Audited manual release of an unknown reservation.
//
// A reservation left unknown stays held until a validated measurement or an
// attested provider charge reconciles it. Some never can be: the provider
// gives no native request ID to match a charge line against, or there is no
// billing export. Their hold then lasts until each window ends, and forever
// on a lifetime window. This is the one explicit way out. It is a decision
// of a named administrator, never of the gateway: nothing here runs on a
// timer, a window end or an import. The release proves nothing about the
// provider, so every row says the provider may still have charged, and the
// reservation's counters are given back in their original windows only.

// QuotaManualReleaseConfirmation is the phrase a release request repeats.
const QuotaManualReleaseConfirmation = "RELEASE_UNKNOWN_PROVIDER_MAY_HAVE_CHARGED"

// QuotaManualReleaseMax bounds one release operation.
const QuotaManualReleaseMax = 100

var (
	// ErrQuotaReleaseState: a named reservation is not held as unknown.
	ErrQuotaReleaseState = errors.New("reservation is not held as unknown")
	// ErrQuotaReleaseMeasured: a validated measurement exists, so the
	// reservation settles by reconciliation, not by a manual release.
	ErrQuotaReleaseMeasured = errors.New("reservation has a validated measurement; reconcile it instead")
	// ErrQuotaReleaseCharged: an attested provider charge already owns the
	// reservation's budget.
	ErrQuotaReleaseCharged = errors.New("reservation has an attested provider charge")
	// ErrQuotaReleaseCount: a filtered release did not match the count the
	// administrator reviewed.
	ErrQuotaReleaseCount = errors.New("filtered release does not match the expected count")
)

// QuotaUnknownFilter selects held unknown reservations. Empty members do not
// filter. OrganizationID is forced to the session's organization for an
// organization admin.
type QuotaUnknownFilter struct {
	OrganizationID string     `json:"organization_id,omitempty"`
	TeamID         string     `json:"team_id,omitempty"`
	KeyID          string     `json:"key_id,omitempty"`
	ProviderID     string     `json:"provider_id,omitempty"`
	Model          string     `json:"model,omitempty"`
	CreatedAfter   *time.Time `json:"created_after,omitempty"`
	CreatedBefore  *time.Time `json:"created_before,omitempty"`
}

func (f QuotaUnknownFilter) empty() bool {
	return f.OrganizationID == "" && f.TeamID == "" && f.KeyID == "" && f.ProviderID == "" && f.Model == "" && f.CreatedAfter == nil && f.CreatedBefore == nil
}

func (f QuotaUnknownFilter) valid() bool {
	for _, v := range []string{f.OrganizationID, f.TeamID, f.KeyID, f.ProviderID, f.Model} {
		if len(v) > 256 || strings.ContainsFunc(v, unicode.IsControl) {
			return false
		}
	}
	return f.CreatedAfter == nil || f.CreatedBefore == nil || f.CreatedAfter.Before(*f.CreatedBefore)
}

// QuotaReleasedWindow is one counter a release gave back: the subject and
// dimension, the window the reservation was admitted in, the amount, and
// whether that window was still the current one when it was given back. An
// ended window changes no current balance; a lifetime window is always open.
type QuotaReleasedWindow struct {
	Subject     string    `json:"subject"`
	SubjectID   string    `json:"subject_id"`
	Dimension   string    `json:"dimension"`
	WindowStart time.Time `json:"window_start"`
	// Amount is tokens on a token dimension and 1e-12 USD on a money one.
	Amount int64 `json:"amount"`
	// AmountUSD is the decimal USD of a money dimension; empty on a token one.
	AmountUSD string `json:"amount_usd,omitempty"`
	Open      bool   `json:"open"`
}

// QuotaUnknownReservation is a held unknown reservation and whether a manual
// release may take it.
type QuotaUnknownReservation struct {
	ID             string     `json:"id"`
	RequestID      string     `json:"request_id"`
	OrganizationID string     `json:"organization_id"`
	TeamID         string     `json:"team_id"`
	KeyID          string     `json:"key_id"`
	Model          string     `json:"model"`
	ProviderID     string     `json:"provider_id"`
	UpstreamModel  string     `json:"upstream_model"`
	ReservedTokens int64      `json:"reserved_tokens"`
	ReservedUSD    string     `json:"reserved_usd"`
	BudgetApplied  bool       `json:"budget_applied"`
	CreatedAt      time.Time  `json:"created_at"`
	UnknownSince   *time.Time `json:"unknown_since,omitempty"`
	// Releasable is false with Blocked naming why: measurement_available,
	// charge_reconciled or, for an organization admin, outside_organization
	// (the reservation also holds a ceiling set from above).
	Releasable bool                  `json:"releasable"`
	Blocked    string                `json:"blocked,omitempty"`
	Windows    []QuotaReleasedWindow `json:"windows"`
}

// QuotaUnknownPage is one page of held unknown reservations.
type QuotaUnknownPage struct {
	Items   []QuotaUnknownReservation `json:"items"`
	Total   int64                     `json:"total"`
	Limit   int                       `json:"limit"`
	Offset  int                       `json:"offset"`
	Version int64                     `json:"version"`
}

// QuotaManualReleaseInput names the reservations by ID, or by a filter with
// the count the administrator reviewed; exactly one of the two.
type QuotaManualReleaseInput struct {
	ID             string              `json:"id"`
	Version        int64               `json:"version"`
	Reason         string              `json:"reason"`
	Confirmation   string              `json:"confirmation"`
	ReservationIDs []string            `json:"reservation_ids,omitempty"`
	Filter         *QuotaUnknownFilter `json:"filter,omitempty"`
	ExpectedCount  int                 `json:"expected_count,omitempty"`
}

// QuotaManualRelease is one finance-trail row: who released which
// reservation, when, why, how much and which windows it gave back.
type QuotaManualRelease struct {
	ReservationID         string                `json:"reservation_id"`
	OperationID           string                `json:"operation_id"`
	OrganizationID        string                `json:"organization_id"`
	TeamID                string                `json:"team_id"`
	KeyID                 string                `json:"key_id"`
	ProviderID            string                `json:"provider_id"`
	Model                 string                `json:"model"`
	UpstreamModel         string                `json:"upstream_model"`
	Reason                string                `json:"reason"`
	ReservedTokens        int64                 `json:"reserved_tokens"`
	ReservedUSD           string                `json:"reserved_usd"`
	BudgetApplied         bool                  `json:"budget_applied"`
	Windows               []QuotaReleasedWindow `json:"windows"`
	ProviderMayHaveCharge bool                  `json:"provider_may_have_charged"`
	ReservationCreatedAt  time.Time             `json:"reservation_created_at"`
	Actor                 string                `json:"actor"`
	RequestID             string                `json:"request_id"`
	ReleasedAt            time.Time             `json:"released_at"`
	// Charge is the provider charge applied after the release, if one was.
	Charge *QuotaReleaseCharge `json:"charge,omitempty"`
}

// QuotaManualReleaseResult answers a release.
type QuotaManualReleaseResult struct {
	ID         string               `json:"id"`
	Version    int64                `json:"version"`
	Idempotent bool                 `json:"idempotent,omitempty"`
	Released   []QuotaManualRelease `json:"released"`
	// Notice repeats, in every answer, what a manual release does not prove.
	Notice string `json:"notice"`
}

// QuotaManualReleaseNotice is the statement every release carries.
const QuotaManualReleaseNotice = "A manual release proves nothing about the provider: the provider may still have charged for these calls. Only the gateway's holds were given back, in their original windows."

// migrateQuotaManualRelease (325) creates the finance trail of manual
// releases. One row per reservation, written once and never changed.
func migrateQuotaManualRelease(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=325)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_quota_manual_releases(
 reservation_id TEXT PRIMARY KEY CHECK(reservation_id ~ '^[a-f0-9]{32}$'),
 operation_id TEXT NOT NULL CHECK(operation_id ~ '^[a-z][a-z0-9_-]{1,63}$'),
 input_fingerprint TEXT NOT NULL CHECK(input_fingerprint ~ '^[a-f0-9]{64}$'),
 organization_id TEXT NOT NULL DEFAULT '' CHECK(char_length(organization_id)<=256),
 team_id TEXT NOT NULL,
 key_id TEXT NOT NULL,
 provider_id TEXT NOT NULL,
 model TEXT NOT NULL,
 upstream_model TEXT NOT NULL,
 reason TEXT NOT NULL CHECK(char_length(reason) BETWEEN 10 AND 500),
 reserved_tokens BIGINT NOT NULL CHECK(reserved_tokens>=0),
 reserved_units BIGINT NOT NULL CHECK(reserved_units>=0),
 budget_applied BOOLEAN NOT NULL,
 windows JSONB NOT NULL CHECK(jsonb_typeof(windows)='array' AND octet_length(windows::text)<=131072),
 provider_may_have_charged BOOLEAN NOT NULL DEFAULT true CHECK(provider_may_have_charged),
 reservation_created_at TIMESTAMPTZ NOT NULL,
 actor TEXT NOT NULL,
 request_id TEXT NOT NULL,
 released_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
CREATE INDEX gateway_quota_manual_releases_operation_idx ON gateway_quota_manual_releases(operation_id);
CREATE INDEX gateway_quota_manual_releases_released_idx ON gateway_quota_manual_releases(released_at DESC,reservation_id);
CREATE INDEX gateway_quota_manual_releases_organization_idx ON gateway_quota_manual_releases(organization_id,released_at DESC);
CREATE INDEX gateway_quota_reservations_unknown_idx ON gateway_quota_reservations(created_at,id) WHERE state='unknown';
INSERT INTO gateway_schema_migrations(version) VALUES(325)`)
	return e
}

// quotaReleaseReason normalizes the written reason: trimmed, one line of
// 10 to 500 characters, no control characters.
func quotaReleaseReason(raw string) (string, bool) {
	reason := strings.TrimSpace(raw)
	n := utf8.RuneCountInString(reason)
	if n < 10 || n > 500 || !utf8.ValidString(reason) || strings.ContainsFunc(reason, unicode.IsControl) {
		return "", false
	}
	return reason, true
}

// QuotaWiderBudgets names the budgets in force above every organization:
// an enabled global budget, and the providers that have an enabled provider
// budget. The handler reads them from the effective quota catalog.
type QuotaWiderBudgets struct {
	Global    bool
	Providers map[string]bool
}

// QuotaWiderBudgetsOf reads them from the effective policies.
func QuotaWiderBudgetsOf(policies []config.QuotaPolicy) QuotaWiderBudgets {
	out := QuotaWiderBudgets{Providers: map[string]bool{}}
	for _, p := range policies {
		if p.Disabled || p.BudgetUSD == "" {
			continue
		}
		switch p.Subject {
		case "global":
			out.Global = true
		case "provider":
			out.Providers[p.SubjectID] = true
		}
	}
	return out
}

// quotaReleaseScopeSubjects are the charge subjects an organization admin
// may give back: the ones that live inside one organization. A release
// returns every hold of a reservation, so one that also holds a ceiling set
// from above needs the global administrator: a tenant ceiling, an attribution
// group, a subject list, a hierarchy account, or a global or provider budget
// that is in force. Every budget reservation also keeps its share of the
// gateway-wide and provider history (their protected windows); with no such
// budget in force that share bounds nobody, and goes back with the rest.
var quotaReleaseScopeSubjects = map[string]bool{
	"key": true, "key_model": true, "team": true, "end_user": true, "user": true,
	config.MembershipSubject:          true,
	config.QuotaCustomerOrgSubject:    true,
	config.QuotaCustomerTeamSubject:   true,
	config.QuotaCustomerMemberSubject: true,
	config.QuotaCustomerModelSubject:  true,
}

func quotaReleaseInScope(wider QuotaWiderBudgets, charges []quotaCharge) bool {
	for _, c := range charges {
		switch c.Subject {
		case "global":
			if wider.Global {
				return false
			}
		case "provider":
			if wider.Providers[c.SubjectID] {
				return false
			}
		default:
			if !quotaReleaseScopeSubjects[c.Subject] {
				return false
			}
		}
	}
	return true
}

func quotaReleasedWindows(charges []quotaCharge, now time.Time) []QuotaReleasedWindow {
	out := make([]QuotaReleasedWindow, 0, len(charges))
	for _, c := range charges {
		start, _ := quotaWindow(now, c.Dimension)
		w := QuotaReleasedWindow{Subject: c.Subject, SubjectID: c.SubjectID, Dimension: c.Dimension, WindowStart: c.Window.UTC(), Amount: c.Reserved, Open: c.Dimension == "lifetime" || start.Equal(c.Window)}
		if !quotaTokenDimension(c.Dimension) {
			w.AmountUSD = config.QuotaUSD(c.Reserved)
		}
		out = append(out, w)
	}
	return out
}

// quotaUnknownWhere builds the predicate of a filter over alias r, with the
// organization read from the reservation's team as stored. A team that is
// not in gateway_teams (declared in the YAML) has no organization.
const quotaUnknownOrganization = `COALESCE((SELECT t.organization_id FROM gateway_teams t WHERE t.id=r.team_id),'')`

func quotaUnknownWhere(f QuotaUnknownFilter) (string, []any) {
	where := `r.state='unknown'`
	args := []any{}
	add := func(clause string, v any) {
		args = append(args, v)
		where += ` AND ` + strings.ReplaceAll(clause, "?", "$"+strconv.Itoa(len(args)))
	}
	if f.OrganizationID != "" {
		add(quotaUnknownOrganization+`=?`, f.OrganizationID)
	}
	if f.TeamID != "" {
		add(`r.team_id=?`, f.TeamID)
	}
	if f.KeyID != "" {
		add(`r.key_id=?`, f.KeyID)
	}
	if f.ProviderID != "" {
		add(`r.provider_id=?`, f.ProviderID)
	}
	if f.Model != "" {
		add(`r.model=?`, f.Model)
	}
	if f.CreatedAfter != nil {
		add(`r.created_at>=?`, f.CreatedAfter.UTC())
	}
	if f.CreatedBefore != nil {
		add(`r.created_at<?`, f.CreatedBefore.UTC())
	}
	return where, args
}

// QuotaUnknownReservations lists the held unknown reservations a filter
// selects, oldest first, with what each one holds. An organization admin
// reads only its organization's.
func (s *Store) QuotaUnknownReservations(ctx context.Context, f QuotaUnknownFilter, wider QuotaWiderBudgets, limit, offset int) (QuotaUnknownPage, error) {
	out := QuotaUnknownPage{Items: []QuotaUnknownReservation{}, Limit: limit, Offset: offset}
	if limit < 1 || limit > 100 || offset < 0 || offset > 1000000 || !f.valid() {
		return out, ErrQuotaFinanceInvalid
	}
	scope := organizationScope(ctx)
	if scope != "" {
		if f.OrganizationID != "" && f.OrganizationID != scope {
			return out, ErrOrganizationScope
		}
		f.OrganizationID = scope
	}
	tx, e := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	var now time.Time
	if e = tx.QueryRow(ctx, `SELECT clock_timestamp(),(SELECT version FROM gateway_quota_finance_state WHERE id=1)`).Scan(&now, &out.Version); e != nil {
		return out, e
	}
	where, args := quotaUnknownWhere(f)
	if e = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_reservations r WHERE `+where, args...).Scan(&out.Total); e != nil {
		return out, e
	}
	args = append(args, limit, offset)
	rows, e := tx.Query(ctx, `SELECT r.id,r.request_id,`+quotaUnknownOrganization+`,r.team_id,r.key_id,r.model,r.provider_id,r.upstream_model,r.reserved_tokens,r.reserved_units,r.rate IS NOT NULL AND r.rate<>'null'::jsonb,r.created_at,r.settled_at,r.charges,
 EXISTS(SELECT 1 FROM gateway_quota_measurements m WHERE m.id=r.id),
 EXISTS(SELECT 1 FROM gateway_quota_charge_reconciliation c WHERE c.reservation_id=r.id)
 FROM gateway_quota_reservations r WHERE `+where+` ORDER BY r.created_at,r.id LIMIT $`+strconv.Itoa(len(args)-1)+` OFFSET $`+strconv.Itoa(len(args)), args...)
	if e != nil {
		return out, e
	}
	defer rows.Close()
	for rows.Next() {
		var item QuotaUnknownReservation
		var units int64
		var raw []byte
		var measured, charged bool
		if e = rows.Scan(&item.ID, &item.RequestID, &item.OrganizationID, &item.TeamID, &item.KeyID, &item.Model, &item.ProviderID, &item.UpstreamModel, &item.ReservedTokens, &units, &item.BudgetApplied, &item.CreatedAt, &item.UnknownSince, &raw, &measured, &charged); e != nil {
			return out, e
		}
		var charges []quotaCharge
		if e = json.Unmarshal(raw, &charges); e != nil {
			return out, e
		}
		item.ReservedUSD = config.QuotaUSD(units)
		item.Windows = quotaReleasedWindows(charges, now)
		switch {
		case measured:
			item.Blocked = "measurement_available"
		case charged:
			item.Blocked = "charge_reconciled"
		case scope != "" && !quotaReleaseInScope(wider, charges):
			item.Blocked = "outside_organization"
		}
		item.Releasable = item.Blocked == ""
		out.Items = append(out.Items, item)
	}
	return out, rows.Err()
}

// quotaReleaseFingerprint identifies one operation's content, with the scope
// it ran in: the same body sent by another organization's admin, or by the
// global administrator, is another operation.
func quotaReleaseFingerprint(in QuotaManualReleaseInput, reason, scope string) string {
	ids := append([]string(nil), in.ReservationIDs...)
	sort.Strings(ids)
	raw, _ := json.Marshal(struct {
		Reason string              `json:"reason"`
		IDs    []string            `json:"ids"`
		Filter *QuotaUnknownFilter `json:"filter"`
		Count  int                 `json:"count"`
		Scope  string              `json:"scope"`
	}{reason, ids, in.Filter, in.ExpectedCount, scope})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

const quotaManualReleaseColumns = `reservation_id,operation_id,organization_id,team_id,key_id,provider_id,model,upstream_model,reason,reserved_tokens,reserved_units,budget_applied,windows,reservation_created_at,actor,request_id,released_at`

func scanQuotaManualRelease(row pgx.Row) (QuotaManualRelease, error) {
	var out QuotaManualRelease
	var units int64
	var windows []byte
	if e := row.Scan(&out.ReservationID, &out.OperationID, &out.OrganizationID, &out.TeamID, &out.KeyID, &out.ProviderID, &out.Model, &out.UpstreamModel, &out.Reason, &out.ReservedTokens, &units, &out.BudgetApplied, &windows, &out.ReservationCreatedAt, &out.Actor, &out.RequestID, &out.ReleasedAt); e != nil {
		return out, e
	}
	out.ReservedUSD, out.ProviderMayHaveCharge = config.QuotaUSD(units), true
	return out, json.Unmarshal(windows, &out.Windows)
}

// ReleaseUnknownQuotaReservations gives back the holds of the named unknown
// reservations and records each release in the finance trail and the audit
// log, in one transaction: all of them or none. The actor is revalidated
// under lock; an organization admin releases only reservations of its
// organization's teams that hold no ceiling set from above (wider names the
// global and provider budgets in force).
func (s *Store) ReleaseUnknownQuotaReservations(ctx context.Context, in QuotaManualReleaseInput, wider QuotaWiderBudgets, requestID string) (QuotaManualReleaseResult, error) {
	out := QuotaManualReleaseResult{ID: in.ID, Released: []QuotaManualRelease{}, Notice: QuotaManualReleaseNotice}
	reason, ok := quotaReleaseReason(in.Reason)
	byFilter := in.Filter != nil
	if !ok || !financeID(in.ID) || in.Version < 0 || in.Confirmation != QuotaManualReleaseConfirmation || byFilter == (len(in.ReservationIDs) > 0) {
		return out, ErrQuotaFinanceInvalid
	}
	if byFilter && (in.Filter.empty() || !in.Filter.valid() || in.ExpectedCount < 1 || in.ExpectedCount > QuotaManualReleaseMax) {
		// A filter that selects everything is refused: a mass release names
		// at least one dimension it was reviewed by.
		return out, ErrQuotaFinanceInvalid
	}
	if !byFilter {
		if len(in.ReservationIDs) > QuotaManualReleaseMax || in.ExpectedCount != 0 {
			return out, ErrQuotaFinanceInvalid
		}
		seen := map[string]bool{}
		for _, id := range in.ReservationIDs {
			if !valuationEventID.MatchString(id) || seen[id] {
				return out, ErrQuotaFinanceInvalid
			}
			seen[id] = true
		}
	}
	scope := organizationScope(ctx)
	if byFilter && scope != "" {
		if in.Filter.OrganizationID != "" && in.Filter.OrganizationID != scope {
			return out, ErrOrganizationScope
		}
	}
	fingerprint := quotaReleaseFingerprint(in, reason, scope)
	tx, e := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if e = durableCommitPolicy(ctx, tx); e != nil {
		return out, e
	}
	if e = quotaAdminTx(ctx, tx); e != nil {
		return out, e
	}
	if out.Version, e = financeVersionTx(ctx, tx); e != nil {
		return out, e
	}
	// The same operation repeated answers what it did; the same ID with
	// another reason or another set is a conflict. An organization admin
	// reads only its own organization's operations here: another
	// organization's operation ID is, to it, an unused one.
	rows, e := tx.Query(ctx, `SELECT `+quotaManualReleaseColumns+`,input_fingerprint FROM gateway_quota_manual_releases WHERE operation_id=$1 AND ($2='' OR organization_id=$2) ORDER BY reservation_id`, in.ID, scope)
	if e != nil {
		return out, e
	}
	conflict := false
	for rows.Next() {
		var item QuotaManualRelease
		var units int64
		var windows []byte
		var previous string
		if e = rows.Scan(&item.ReservationID, &item.OperationID, &item.OrganizationID, &item.TeamID, &item.KeyID, &item.ProviderID, &item.Model, &item.UpstreamModel, &item.Reason, &item.ReservedTokens, &units, &item.BudgetApplied, &windows, &item.ReservationCreatedAt, &item.Actor, &item.RequestID, &item.ReleasedAt, &previous); e != nil {
			rows.Close()
			return out, e
		}
		if previous != fingerprint {
			conflict = true
			continue
		}
		item.ReservedUSD, item.ProviderMayHaveCharge = config.QuotaUSD(units), true
		if e = json.Unmarshal(windows, &item.Windows); e != nil {
			rows.Close()
			return out, e
		}
		out.Released = append(out.Released, item)
	}
	rows.Close()
	if e = rows.Err(); e != nil {
		return out, e
	}
	if conflict {
		out.Released = []QuotaManualRelease{}
		return out, ErrConflict
	}
	if len(out.Released) > 0 {
		out.Idempotent = true
		return out, tx.Commit(ctx)
	}
	if out.Version != in.Version {
		return out, ErrConflict
	}
	ids := append([]string(nil), in.ReservationIDs...)
	if byFilter {
		f := *in.Filter
		if scope != "" {
			f.OrganizationID = scope
		}
		where, args := quotaUnknownWhere(f)
		args = append(args, QuotaManualReleaseMax+1)
		found, e := tx.Query(ctx, `SELECT r.id FROM gateway_quota_reservations r WHERE `+where+` ORDER BY r.id LIMIT $`+strconv.Itoa(len(args)), args...)
		if e != nil {
			return out, e
		}
		ids, e = pgx.CollectRows(found, pgx.RowTo[string])
		if e != nil {
			return out, e
		}
		if len(ids) != in.ExpectedCount {
			return out, ErrQuotaReleaseCount
		}
	}
	// One lock order for the whole set: every reservation row first, by
	// ID, then the union of their counters by key. A settlement holds one
	// reservation and then its counters in that same key order, so neither
	// can wait on the other in a cycle.
	sort.Strings(ids)
	var now time.Time
	if e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		return out, e
	}
	actor := auditActor(ctx)
	type held struct {
		item           QuotaManualRelease
		units          int64
		charges        []quotaCharge
		alerts         []byte
		request, trace string
	}
	set := make([]held, 0, len(ids))
	giveBack := map[string]quotaCharge{}
	for _, id := range ids {
		h := held{}
		var state string
		var chargeRaw []byte
		e = tx.QueryRow(ctx, `SELECT r.state,`+quotaUnknownOrganization+`,r.team_id,r.key_id,r.provider_id,r.model,r.upstream_model,r.reserved_tokens,r.reserved_units,r.rate IS NOT NULL AND r.rate<>'null'::jsonb,r.charges,r.alert_policies,r.created_at,r.request_id,r.trace_id FROM gateway_quota_reservations r WHERE r.id=$1 FOR UPDATE OF r`, id).Scan(&state, &h.item.OrganizationID, &h.item.TeamID, &h.item.KeyID, &h.item.ProviderID, &h.item.Model, &h.item.UpstreamModel, &h.item.ReservedTokens, &h.units, &h.item.BudgetApplied, &chargeRaw, &h.alerts, &h.item.ReservationCreatedAt, &h.request, &h.trace)
		if errors.Is(e, pgx.ErrNoRows) {
			// Unknown to the caller and outside its organization answer alike.
			return out, ErrQuotaReleaseState
		}
		if e != nil {
			return out, e
		}
		if scope != "" && h.item.OrganizationID != scope || state != "unknown" {
			return out, ErrQuotaReleaseState
		}
		if e = json.Unmarshal(chargeRaw, &h.charges); e != nil {
			return out, e
		}
		if scope != "" && !quotaReleaseInScope(wider, h.charges) {
			return out, ErrOrganizationScope
		}
		var blocked bool
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_quota_measurements WHERE id=$1)`, id).Scan(&blocked); e != nil {
			return out, e
		}
		if blocked {
			return out, ErrQuotaReleaseMeasured
		}
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_quota_charge_reconciliation WHERE reservation_id=$1)`, id).Scan(&blocked); e != nil {
			return out, e
		}
		if blocked {
			return out, ErrQuotaReleaseCharged
		}
		for _, c := range h.charges {
			// A counter row is its key and its window: reservations of
			// different days or months give back to different rows.
			key := quotaCounterKey(c) + "\x00" + c.Window.UTC().Format(time.RFC3339Nano)
			total := giveBack[key]
			if total.Reserved > 9223372036854775807-c.Reserved {
				return out, errors.New("quota counter integrity failure")
			}
			c.Reserved += total.Reserved
			giveBack[key] = c
		}
		h.item.ReservationID, h.item.OperationID, h.item.Reason, h.item.ReservedUSD = id, in.ID, reason, config.QuotaUSD(h.units)
		h.item.Windows, h.item.ProviderMayHaveCharge, h.item.Actor, h.item.RequestID = quotaReleasedWindows(h.charges, now), true, actor, requestID
		set = append(set, h)
	}
	keys := make([]string, 0, len(giveBack))
	for key := range giveBack {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		c := giveBack[key]
		tag, e := tx.Exec(ctx, `UPDATE gateway_quota_counters SET used=used-$1 WHERE subject=$2 AND subject_id=$3 AND dimension=$4 AND window_start=$5 AND used>=$1`, c.Reserved, c.Subject, c.SubjectID, c.Dimension, c.Window)
		if e != nil {
			return out, e
		}
		if tag.RowsAffected() != 1 {
			// The counter no longer covers the holds: nothing is given
			// back on a ledger that disagrees with itself.
			return out, errors.New("quota counter integrity failure")
		}
	}
	for _, h := range set {
		item := h.item
		windows, e := json.Marshal(item.Windows)
		if e != nil {
			return out, e
		}
		if e = tx.QueryRow(ctx, `INSERT INTO gateway_quota_manual_releases(reservation_id,operation_id,input_fingerprint,organization_id,team_id,key_id,provider_id,model,upstream_model,reason,reserved_tokens,reserved_units,budget_applied,windows,reservation_created_at,actor,request_id)VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17) RETURNING released_at`, item.ReservationID, in.ID, fingerprint, item.OrganizationID, item.TeamID, item.KeyID, item.ProviderID, item.Model, item.UpstreamModel, reason, item.ReservedTokens, h.units, item.BudgetApplied, windows, item.ReservationCreatedAt, actor, requestID).Scan(&item.ReleasedAt); e != nil {
			return out, e
		}
		if _, e = tx.Exec(ctx, `UPDATE gateway_quota_reservations SET state='released',settled_at=clock_timestamp() WHERE id=$1`, item.ReservationID); e != nil {
			return out, e
		}
		out.Version++
		var organization *string
		if item.OrganizationID != "" {
			organization = &item.OrganizationID
		}
		if _, e = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version,organization_id)VALUES('quota.reservation.release_unknown',$1,$2,$3,$4,$5)`, item.ReservationID, actor, requestID, out.Version, organization); e != nil {
			return out, e
		}
		// The balance moved, so the captured alert policies are evaluated
		// as after any other settlement.
		if len(h.alerts) > 0 {
			policies, decodeErr := decodeQuotaCapturedPolicies(h.alerts)
			if decodeErr != nil {
				return out, decodeErr
			}
			if e = quotaAlertsTx(ctx, tx, policies, h.charges, "settlement", h.request, h.trace); e != nil {
				return out, e
			}
		}
		out.Released = append(out.Released, item)
	}
	if _, e = tx.Exec(ctx, `UPDATE gateway_quota_finance_state SET version=$1 WHERE id=1`, out.Version); e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}

// QuotaManualReleases reads the finance trail of manual releases, newest
// first. An organization admin reads only its organization's rows.
func (s *Store) QuotaManualReleases(ctx context.Context, organizationID string, limit, offset int) ([]QuotaManualRelease, error) {
	if limit < 1 || limit > 100 || offset < 0 || offset > 1000000 || len(organizationID) > 256 {
		return nil, ErrQuotaFinanceInvalid
	}
	if scope := organizationScope(ctx); scope != "" {
		if organizationID != "" && organizationID != scope {
			return nil, ErrOrganizationScope
		}
		organizationID = scope
	}
	rows, e := s.pool.Query(ctx, `SELECT `+quotaManualReleaseColumns+` FROM gateway_quota_manual_releases WHERE ($1='' OR organization_id=$1) ORDER BY released_at DESC,reservation_id LIMIT $2 OFFSET $3`, organizationID, limit, offset)
	if e != nil {
		return nil, e
	}
	out := []QuotaManualRelease{}
	for rows.Next() {
		item, e := scanQuotaManualRelease(rows)
		if e != nil {
			rows.Close()
			return nil, e
		}
		out = append(out, item)
	}
	rows.Close()
	if e = rows.Err(); e != nil {
		return nil, e
	}
	for i := range out {
		charge, e := scanQuotaReleaseCharge(s.pool.QueryRow(ctx, `SELECT `+quotaReleaseChargeColumns+` FROM gateway_quota_release_charges WHERE reservation_id=$1`, out[i].ReservationID))
		if errors.Is(e, pgx.ErrNoRows) {
			continue
		}
		if e != nil {
			return nil, e
		}
		out[i].Charge = &charge
	}
	return out, nil
}

// A provider charge that arrives after a manual release (owner
// decision 2026-11-27). A release is the administrator's decision without
// proof; when the provider's charge for that call is later imported, matched
// by the server's native request ID and attested, the charged amount goes
// back into the budget: into each money window the release gave back that is
// still the current one. A window that has rolled over takes nothing and is
// recorded as skipped; token windows are never re-held, since a dollar
// charge proves no tokens. It is applied once per reservation and per
// charge line.

// QuotaReleaseChargeWindow is one money window of a released reservation and
// what a later charge did to it.
type QuotaReleaseChargeWindow struct {
	Subject     string    `json:"subject"`
	SubjectID   string    `json:"subject_id"`
	Dimension   string    `json:"dimension"`
	WindowStart time.Time `json:"window_start"`
	// Applied is the 1e-12 USD added back; zero when the window was skipped.
	Applied    int64  `json:"applied"`
	AppliedUSD string `json:"applied_usd"`
	// Skipped is empty, window_rolled_over or zero_charge.
	Skipped string `json:"skipped,omitempty"`
}

// QuotaReleaseCharge is the finance-trail row of a charge applied to a
// released reservation.
type QuotaReleaseCharge struct {
	ID             string                     `json:"id"`
	ImportID       string                     `json:"import_id"`
	LineID         string                     `json:"line_id"`
	ChargedUSD     string                     `json:"charged_usd"`
	Windows        []QuotaReleaseChargeWindow `json:"windows"`
	WindowsApplied int                        `json:"windows_applied"`
	WindowsSkipped int                        `json:"windows_skipped"`
	Actor          string                     `json:"actor"`
	RequestID      string                     `json:"request_id"`
	AppliedAt      time.Time                  `json:"applied_at"`
}

// migrateQuotaReleaseCharges (326) creates the trail of provider charges
// applied to manually released reservations: one per reservation and one per
// charge line, written once.
func migrateQuotaReleaseCharges(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=326)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_quota_release_charges(
 reservation_id TEXT PRIMARY KEY REFERENCES gateway_quota_manual_releases(reservation_id),
 id TEXT NOT NULL UNIQUE CHECK(id ~ '^[a-z][a-z0-9_-]{1,63}$'),
 import_id TEXT NOT NULL,
 line_id TEXT NOT NULL,
 amount_units BIGINT NOT NULL CHECK(amount_units>=0),
 organization_id TEXT NOT NULL DEFAULT '' CHECK(char_length(organization_id)<=256),
 windows JSONB NOT NULL CHECK(jsonb_typeof(windows)='array' AND octet_length(windows::text)<=131072),
 actor TEXT NOT NULL,
 request_id TEXT NOT NULL,
 applied_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(import_id,line_id),
 FOREIGN KEY(import_id,line_id) REFERENCES gateway_quota_billing_lines(import_id,id));
INSERT INTO gateway_schema_migrations(version) VALUES(326)`)
	return e
}

func scanQuotaReleaseCharge(row pgx.Row) (QuotaReleaseCharge, error) {
	var out QuotaReleaseCharge
	var units int64
	var windows []byte
	if e := row.Scan(&out.ID, &out.ImportID, &out.LineID, &units, &windows, &out.Actor, &out.RequestID, &out.AppliedAt); e != nil {
		return out, e
	}
	if e := json.Unmarshal(windows, &out.Windows); e != nil {
		return out, e
	}
	out.ChargedUSD = config.QuotaUSD(units)
	for _, w := range out.Windows {
		if w.Skipped == "" {
			out.WindowsApplied++
		} else {
			out.WindowsSkipped++
		}
	}
	return out, nil
}

const quotaReleaseChargeColumns = `id,import_id,line_id,amount_units,windows,actor,request_id,applied_at`

// reapplyReleasedChargeTx applies a matched provider charge to a reservation
// released by hand. handled is false when the reservation has no manual
// release, and the ordinary charge reconciliation goes on.
func reapplyReleasedChargeTx(ctx context.Context, tx pgx.Tx, in QuotaChargeReconcileInput, reservation string, amount, version int64, request string) (map[string]any, bool, error) {
	var organization string
	var windowsRaw []byte
	e := tx.QueryRow(ctx, `SELECT organization_id,windows FROM gateway_quota_manual_releases WHERE reservation_id=$1 FOR UPDATE`, reservation).Scan(&organization, &windowsRaw)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if e != nil {
		return nil, true, e
	}
	out := map[string]any{"id": in.ID, "reservation_id": reservation, "budget_basis": "manual_release_charge_attested", "token_usage_proven": false, "state": "released_charge_reapplied", "amount_usd": financeDecimalInt(amount), "version": version}
	previous, e := scanQuotaReleaseCharge(tx.QueryRow(ctx, `SELECT `+quotaReleaseChargeColumns+` FROM gateway_quota_release_charges WHERE reservation_id=$1`, reservation))
	if e == nil {
		if previous.ID != in.ID || previous.ImportID != in.ImportID || previous.LineID != in.LineID {
			return nil, true, ErrConflict
		}
		out["idempotent"], out["released_charge"] = true, previous
		return out, true, nil
	}
	if !errors.Is(e, pgx.ErrNoRows) {
		return nil, true, e
	}
	if version != in.Version {
		return nil, true, ErrConflict
	}
	// The operation ID and the charge line are each used once.
	var taken bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_quota_release_charges WHERE id=$1 OR (import_id=$2 AND line_id=$3)) OR EXISTS(SELECT 1 FROM gateway_quota_charge_reconciliation WHERE id=$1 OR (import_id=$2 AND line_id=$3))`, in.ID, in.ImportID, in.LineID).Scan(&taken); e != nil {
		return nil, true, e
	}
	if taken {
		return nil, true, ErrConflict
	}
	// As for any charge: several matched charge lines for one call are
	// ambiguous, and none of them is applied.
	var chargeCount int
	if e = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_billing_lines WHERE inference_id=$1 AND match_state='matched' AND kind='charge'`, reservation).Scan(&chargeCount); e != nil {
		return nil, true, e
	}
	if chargeCount != 1 {
		return nil, true, ErrQuotaFinanceProof
	}
	var released []QuotaReleasedWindow
	if e = json.Unmarshal(windowsRaw, &released); e != nil {
		return nil, true, e
	}
	var now time.Time
	if e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		return nil, true, e
	}
	windows := []QuotaReleaseChargeWindow{}
	for _, w := range released {
		if quotaTokenDimension(w.Dimension) {
			continue
		}
		item := QuotaReleaseChargeWindow{Subject: w.Subject, SubjectID: w.SubjectID, Dimension: w.Dimension, WindowStart: w.WindowStart.UTC(), AppliedUSD: "0"}
		start, _ := quotaWindow(now, w.Dimension)
		switch {
		case amount == 0:
			item.Skipped = "zero_charge"
		case w.Dimension != "lifetime" && !start.Equal(w.WindowStart):
			item.Skipped = "window_rolled_over"
		default:
			item.Applied, item.AppliedUSD = amount, config.QuotaUSD(amount)
		}
		windows = append(windows, item)
	}
	// One counter order, as a settlement and a release take them.
	sort.SliceStable(windows, func(i, j int) bool {
		a, b := windows[i], windows[j]
		ka := quotaCounterKey(quotaCharge{Subject: a.Subject, SubjectID: a.SubjectID, Dimension: a.Dimension})
		kb := quotaCounterKey(quotaCharge{Subject: b.Subject, SubjectID: b.SubjectID, Dimension: b.Dimension})
		if ka != kb {
			return ka < kb
		}
		return a.WindowStart.Before(b.WindowStart)
	})
	for _, w := range windows {
		if w.Applied == 0 {
			continue
		}
		// The counter of an open window may have been pruned only if it
		// ended; an open one is created when the subject has none yet.
		if _, e = tx.Exec(ctx, `INSERT INTO gateway_quota_counters(subject,subject_id,dimension,window_start,used)VALUES($1,$2,$3,$4,0)ON CONFLICT DO NOTHING`, w.Subject, w.SubjectID, w.Dimension, w.WindowStart); e != nil {
			return nil, true, e
		}
		tag, e := tx.Exec(ctx, `UPDATE gateway_quota_counters SET used=used+$1 WHERE subject=$2 AND subject_id=$3 AND dimension=$4 AND window_start=$5 AND used<=9223372036854775807-$1`, w.Applied, w.Subject, w.SubjectID, w.Dimension, w.WindowStart)
		if e != nil {
			return nil, true, e
		}
		if tag.RowsAffected() != 1 {
			return nil, true, errors.New("quota counter integrity failure")
		}
	}
	raw, e := json.Marshal(windows)
	if e != nil {
		return nil, true, e
	}
	actor := auditActor(ctx)
	var appliedAt time.Time
	if e = tx.QueryRow(ctx, `INSERT INTO gateway_quota_release_charges(reservation_id,id,import_id,line_id,amount_units,organization_id,windows,actor,request_id)VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING applied_at`, reservation, in.ID, in.ImportID, in.LineID, amount, organization, raw, actor, request).Scan(&appliedAt); e != nil {
		return nil, true, e
	}
	version++
	if _, e = tx.Exec(ctx, `UPDATE gateway_quota_finance_state SET version=$1 WHERE id=1`, version); e != nil {
		return nil, true, e
	}
	var org *string
	if organization != "" {
		org = &organization
	}
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version,organization_id)VALUES('quota.reservation.release_charge_reapplied',$1,$2,$3,$4,$5)`, reservation, actor, request, version, org); e != nil {
		return nil, true, e
	}
	charge, e := scanQuotaReleaseCharge(tx.QueryRow(ctx, `SELECT `+quotaReleaseChargeColumns+` FROM gateway_quota_release_charges WHERE reservation_id=$1`, reservation))
	if e != nil {
		return nil, true, e
	}
	out["version"], out["released_charge"] = version, charge
	return out, true, nil
}
