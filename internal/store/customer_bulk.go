package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

// Bulk customer import/export, auto-registration of unknown members and
// per-member erasure.

// CustomerExportFormat names the document ExportCustomerOrganization
// writes and ImportCustomerOrganization reads.
const CustomerExportFormat = "customer-portal/v1"

// v164: per-member erasure through the end-user deletion jobs. A job's
// subject is an end user or a customer member ("<org>/<member>", so the
// stored value may reach 129 characters), and its counts add the deleted
// customer records and the redacted alert events. The expression index
// keeps each erasure batch off a full scan of the usage events.
func migrateCustomerErasure(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=164)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_end_user_deletions ADD COLUMN subject_kind TEXT NOT NULL DEFAULT 'end_user' CHECK(subject_kind IN('end_user','customer_member')), ADD COLUMN customer_org TEXT CHECK(customer_org IS NULL OR customer_org ~ '^[A-Za-z0-9][A-Za-z0-9._@:-]{0,63}$'), ADD COLUMN customer_records BIGINT NOT NULL DEFAULT 0, ADD COLUMN alert_events BIGINT NOT NULL DEFAULT 0;
ALTER TABLE gateway_end_user_deletions DROP CONSTRAINT gateway_end_user_deletions_end_user_check;
ALTER TABLE gateway_end_user_deletions ADD CONSTRAINT gateway_end_user_deletions_end_user_check CHECK(end_user IS NULL OR char_length(end_user) BETWEEN 1 AND 160);
ALTER TABLE gateway_end_user_deletions ADD CONSTRAINT gateway_end_user_deletions_customer_check CHECK((subject_kind='customer_member')=(customer_org IS NOT NULL));
CREATE INDEX gateway_usage_events_customer_member_idx ON gateway_usage_events(team,(customer_org||'/'||customer_member)) WHERE customer_member IS NOT NULL;
CREATE INDEX gateway_durable_usage_customer_member_idx ON gateway_durable_usage(team,(customer_org||'/'||customer_member)) WHERE customer_member IS NOT NULL;
INSERT INTO gateway_schema_migrations(version) VALUES(164)`)
	return err
}

// customerMemberSubject is the erasure value of one member.
func customerMemberSubject(org, member string) string { return org + "/" + member }

// customerErasureDigest never collides with an end user's digest, whose
// value may itself contain "/".
func customerErasureDigest(team, org, member string) string {
	sum := sha256.Sum256([]byte(team + "\x00customer_member\x00" + customerMemberSubject(org, member)))
	return hex.EncodeToString(sum[:])
}

// CountCustomerMemberData is the dry run of a member erasure: what it would
// change now, and the financial evidence it keeps (counters and budget
// alerts keyed by the member).
func (s *Store) CountCustomerMemberData(ctx context.Context, team, org, member string) (EndUserDeletionCounts, error) {
	if !config.ValidTeamID(team) || !config.ValidCustomerID(org) || !config.ValidCustomerID(member) {
		return EndUserDeletionCounts{}, ErrCustomerInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	sub := endUserSubjectOf("customer_member")
	value := customerMemberSubject(org, member)
	var c EndUserDeletionCounts
	err := s.pool.QueryRow(ctx, `WITH ev AS (SELECT request_id,trace_id,key_id FROM gateway_usage_events WHERE team=$1 AND `+sub.match+`=$2)
	SELECT (SELECT count(*) FROM ev),
	 (SELECT count(*) FROM gateway_durable_usage WHERE team=$1 AND `+sub.match+`=$2),
	 (SELECT count(*) FROM gateway_content_captures c WHERE c.team_id=$1 AND (c.request_id,c.key_id) IN (SELECT request_id,key_id FROM ev) AND `+sub.captureGuard+`),
	 (SELECT count(*) FROM gateway_eval_team_captures c WHERE c.team_id=$1 AND c.request_id IN (SELECT request_id FROM ev) AND `+sub.captureGuard+`),
	 (SELECT count(*) FROM gateway_eval_scores c WHERE c.team_id=$1 AND c.target_type='request' AND c.target_id IN (SELECT request_id FROM ev) AND `+sub.annotationGuard+`)+(SELECT count(*) FROM gateway_eval_comments c WHERE c.team_id=$1 AND c.target_type='request' AND c.target_id IN (SELECT request_id FROM ev) AND `+sub.annotationGuard+`),
	 (SELECT count(*) FROM gateway_request_client_sources c WHERE c.team=$1 AND (c.request_id,c.trace_id,c.key_id) IN (SELECT request_id,trace_id,key_id FROM ev)),
	 (SELECT count(*) FROM gateway_customer_records WHERE team_id=$1 AND org_id=$3 AND kind='member' AND id=$4)+(SELECT count(*) FROM gateway_customer_override_requests WHERE team_id=$1 AND org_id=$3 AND member=$4),
	 (SELECT count(*) FROM gateway_alert_events WHERE subject=$3 AND detail->>'team'=$1 AND (detail->>'member'=$4 OR (detail->>'customer_id'=$4 AND detail->>'level'='member'))),
	 (SELECT count(*) FROM gateway_quota_counters WHERE (subject='customer_member' AND subject_id=$1||'/'||$2) OR (subject='customer_model' AND starts_with(subject_id,$1||'/'||$2||'#member#'))),
	 (SELECT count(*) FROM gateway_quota_alerts WHERE subject='customer_member' AND subject_id=$1||'/'||$2)`, team, value, org, member).Scan(&c.UsageEvents, &c.DurableReceipts, &c.ContentCaptures, &c.EvalCaptures, &c.EvalAnnotations, &c.ClientSources, &c.CustomerRecords, &c.AlertEvents, &c.RetainedQuotaCounters, &c.RetainedBudgetAlerts)
	return c, err
}

// RequestCustomerMemberErasure creates (or returns the open) erasure job
// of one member, deleting the member record and its override requests in
// the same transaction so no new request can charge it. Global
// administrators only; an active legal hold refuses it. The job then runs
// on the end-user deletion worker.
func (s *Store) RequestCustomerMemberErasure(ctx context.Context, userID, team, org, member, requestID string) (EndUserDeletionJob, bool, error) {
	if !config.ValidTeamID(team) || !config.ValidCustomerID(org) || !config.ValidCustomerID(member) {
		return EndUserDeletionJob{}, false, ErrCustomerInvalid
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return EndUserDeletionJob{}, false, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return EndUserDeletionJob{}, false, err
	}
	defer tx.Rollback(ctx)
	if err = requireGlobalAdmin(ctx, tx, userID); err != nil {
		return EndUserDeletionJob{}, false, err
	}
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared($1)`, legalHoldLockKey); err != nil {
		return EndUserDeletionJob{}, false, err
	}
	var held bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_legal_holds WHERE released_at IS NULL)`).Scan(&held); err != nil {
		return EndUserDeletionJob{}, false, err
	}
	if held {
		return EndUserDeletionJob{}, false, ErrLegalHoldActive
	}
	digest := customerErasureDigest(team, org, member)
	j, err := scanEndUserJob(tx.QueryRow(ctx, `INSERT INTO gateway_end_user_deletions(id,team,end_user,subject_digest,cutoff,requested_by,request_id,subject_kind,customer_org) VALUES($1,$2,$3,$4,clock_timestamp(),$5,$6,'customer_member',$7) ON CONFLICT(subject_digest) WHERE state<>'completed' DO NOTHING RETURNING `+endUserJobColumns, "eud_"+hex.EncodeToString(raw[:]), team, customerMemberSubject(org, member), digest, auditActor(ctx), requestID, org))
	if errors.Is(err, pgx.ErrNoRows) {
		j, err = scanEndUserJob(tx.QueryRow(ctx, `SELECT `+endUserJobColumns+` FROM gateway_end_user_deletions WHERE subject_digest=$1 AND state<>'completed'`, digest))
		if err != nil {
			return j, false, err
		}
		return j, false, tx.Commit(ctx)
	}
	if err != nil {
		return j, false, err
	}
	// The organization row first, as every customer write locks it; an
	// organization deleted meanwhile leaves only the usage rows to clear.
	var records int64
	if lockErr := lockCustomerOrg(ctx, tx, team, org); lockErr == nil {
		tag, e := tx.Exec(ctx, `DELETE FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind='member' AND id=$3`, team, org, member)
		if e != nil {
			return j, false, e
		}
		records = tag.RowsAffected()
	} else if !errors.Is(lockErr, ErrCustomerNotFound) {
		return j, false, lockErr
	}
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_customer_override_requests WHERE team_id=$1 AND org_id=$2 AND member=$3`, team, org, member)
	if err != nil {
		return j, false, err
	}
	records += tag.RowsAffected()
	// The member's view links die with it, and jobs stop naming it.
	if tag, err = tx.Exec(ctx, `DELETE FROM gateway_customer_view_tokens WHERE team_id=$1 AND org_id=$2 AND member=$3`, team, org, member); err != nil {
		return j, false, err
	}
	records += tag.RowsAffected()
	for _, table := range []string{"gateway_batches", "gateway_eval_runs"} {
		if tag, err = tx.Exec(ctx, `UPDATE `+table+` SET customer_member=NULL WHERE team_id=$1 AND customer_org=$2 AND customer_member=$3`, team, org, member); err != nil {
			return j, false, err
		}
		records += tag.RowsAffected()
	}
	if j, err = scanEndUserJob(tx.QueryRow(ctx, `UPDATE gateway_end_user_deletions SET customer_records=$2 WHERE id=$1 RETURNING `+endUserJobColumns, j.ID, records)); err != nil {
		return j, false, err
	}
	if err = contentAudit(ctx, tx, "customer.member.erase.request", j.ID, requestID, records); err != nil {
		return j, false, err
	}
	return j, true, tx.Commit(ctx)
}

// redactCustomerMemberEvents replaces the member in the details of the
// customer alert events of team that name it.
func redactCustomerMemberEvents(ctx context.Context, tx pgx.Tx, team, subject string) (int64, error) {
	org, member := "", ""
	for i := 0; i < len(subject); i++ {
		if subject[i] == '/' {
			org, member = subject[:i], subject[i+1:]
			break
		}
	}
	if org == "" || member == "" {
		return 0, nil
	}
	tag, err := tx.Exec(ctx, `UPDATE gateway_alert_events SET detail=detail||(CASE WHEN detail->>'member'=$3 THEN '{"member":"erased"}'::jsonb ELSE '{}'::jsonb END)||(CASE WHEN detail->>'customer_id'=$3 AND detail->>'level'='member' THEN '{"customer_id":"erased"}'::jsonb ELSE '{}'::jsonb END) WHERE subject=$2 AND detail->>'team'=$1 AND (detail->>'member'=$3 OR (detail->>'customer_id'=$3 AND detail->>'level'='member'))`, team, org, member)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// CustomerExport is a portable organization: its records without
// versions, timestamps, status or overrides (overrides follow their own
// approval flow and are never imported).
type CustomerExport struct {
	Format       string           `json:"format"`
	Team         string           `json:"team"`
	Organization CustomerRecord   `json:"organization"`
	Profiles     []CustomerRecord `json:"profiles"`
	Teams        []CustomerRecord `json:"teams"`
	Members      []CustomerRecord `json:"members"`
	ExportedAt   time.Time        `json:"exported_at"`
}

func portableCustomer(v CustomerRecord) CustomerRecord {
	return CustomerRecord{Kind: v.Kind, ID: v.ID, OrgID: v.OrgID, TeamID: v.TeamID, Name: v.Name, CustomerTeam: v.CustomerTeam, ProfileID: v.ProfileID, CustomerBudget: v.CustomerBudget, TPM: v.TPM, TPD: v.TPD, ModelAllowances: v.ModelAllowances, Disabled: v.Disabled}
}

// ExportCustomerOrganization reads one organization as a portable document.
func (s *Store) ExportCustomerOrganization(ctx context.Context, team, org string) (*CustomerExport, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+customerColumns+` FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 ORDER BY kind='org' DESC,kind,id LIMIT $3`, team, org, MaxCustomerRecords+1)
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
	out := &CustomerExport{Format: CustomerExportFormat, Team: team, Organization: portableCustomer(all[0]), Profiles: []CustomerRecord{}, Teams: []CustomerRecord{}, Members: []CustomerRecord{}, ExportedAt: time.Now().UTC()}
	for _, v := range all[1:] {
		switch v.Kind {
		case CustomerKindProfile:
			out.Profiles = append(out.Profiles, portableCustomer(v))
		case CustomerKindTeam:
			out.Teams = append(out.Teams, portableCustomer(v))
		case CustomerKindMember:
			out.Members = append(out.Members, portableCustomer(v))
		}
	}
	return out, nil
}

// CustomerImportResult counts what an import created and replaced.
type CustomerImportResult struct {
	Team     string `json:"team"`
	Org      string `json:"org"`
	Mode     string `json:"mode"`
	Created  int    `json:"created"`
	Replaced int    `json:"replaced"`
}

// ImportCustomerOrganization writes a portable document into team in one
// transaction: the organization, then profiles, customer teams and
// members. mode "create" refuses any existing record; "merge" creates the
// missing ones and replaces the existing ones at their current version.
// The whole document is validated before anything is written and is
// all-or-nothing.
func (s *Store) ImportCustomerOrganization(ctx context.Context, team string, doc CustomerExport, mode, request string) (CustomerImportResult, error) {
	res := CustomerImportResult{Team: team, Org: doc.Organization.ID, Mode: mode}
	if doc.Format != CustomerExportFormat || mode != "create" && mode != "merge" || !config.ValidTeamID(team) {
		return res, ErrCustomerInvalid
	}
	org := doc.Organization.ID
	if len(doc.Profiles)+len(doc.Teams)+len(doc.Members) > MaxCustomerRecords {
		return res, ErrCustomerInvalid
	}
	normalized := []CustomerRecord{}
	seen := map[string]bool{}
	for _, group := range []struct {
		kind    string
		records []CustomerRecord
	}{{CustomerKindOrg, []CustomerRecord{doc.Organization}}, {CustomerKindProfile, doc.Profiles}, {CustomerKindTeam, doc.Teams}, {CustomerKindMember, doc.Members}} {
		for _, v := range group.records {
			// The destination team is the caller's, never the document's.
			v.TeamID, v.OrgID, v.Kind, v.Override, v.Effective = team, org, group.kind, nil, nil
			if group.kind == CustomerKindOrg {
				v.ID = org
			}
			n, err := normalizeCustomerRecord(v)
			if err != nil || seen[n.Kind+"/"+n.ID] {
				return res, ErrCustomerInvalid
			}
			seen[n.Kind+"/"+n.ID] = true
			normalized = append(normalized, n)
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return res, err
	}
	defer tx.Rollback(ctx)
	if err = customerAdminTx(ctx, tx, team, true); err != nil {
		return res, err
	}
	// The organization's default profile is set once its profiles exist.
	orgProfile := normalized[0].ProfileID
	normalized[0].ProfileID = ""
	var count int
	for i := range normalized {
		v := &normalized[i]
		var exists bool
		if exists, err = customerRecordExistsTx(ctx, tx, team, org, v.Kind, v.ID); err != nil {
			return res, err
		}
		if exists && mode == "create" {
			return res, ErrCustomerExists
		}
		if i == 0 {
			if _, err = putCustomerRecordTx(ctx, tx, v, nil, true, false); err != nil {
				return res, err
			}
			// Bound the organization once, under its lock.
			if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind<>'org'`, team, org).Scan(&count); err != nil {
				return res, err
			}
		} else {
			if !exists {
				if count >= MaxCustomerRecords {
					return res, ErrCustomerInvalid
				}
				count++
			}
			if _, err = putCustomerRecordTx(ctx, tx, v, nil, true, false); err != nil {
				return res, err
			}
		}
		if exists {
			res.Replaced++
		} else {
			res.Created++
		}
	}
	if orgProfile != "" {
		normalized[0].ProfileID = orgProfile
		if _, err = putCustomerRecordTx(ctx, tx, &normalized[0], nil, true, false); err != nil {
			return res, err
		}
	}
	if err = quotaGovernanceAudit(ctx, tx, "customer.import."+mode, team+"/"+org, request, int64(res.Created+res.Replaced)); err != nil {
		return res, err
	}
	return res, tx.Commit(ctx)
}

// AutoRegisterCustomerMember registers an unknown member of an existing,
// enabled organization from its default profile (the customer team's, then
// the organization's). Without a default profile nothing is registered.
// Concurrent first requests of one member register it once.
func (s *Store) AutoRegisterCustomerMember(ctx context.Context, team, org, customerTeam, member, request string) (bool, error) {
	if !config.ValidTeamID(team) || !config.ValidCustomerID(org) || !config.ValidCustomerID(member) || customerTeam != "" && !config.ValidCustomerID(customerTeam) {
		return false, ErrCustomerUnknown
	}
	ctx = WithAuditActor(ctx, "system:customer-auto-register")
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if err = lockCustomerOrg(ctx, tx, team, org); err != nil {
		return false, ErrCustomerUnknown
	}
	var disabled bool
	var profile *string
	if err = tx.QueryRow(ctx, `SELECT disabled,profile_id FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind='org' AND id=$2`, team, org).Scan(&disabled, &profile); err != nil {
		return false, err
	}
	if disabled {
		return false, ErrCustomerDisabled
	}
	if customerTeam != "" {
		var teamProfile *string
		var teamDisabled bool
		if err = tx.QueryRow(ctx, `SELECT disabled,profile_id FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind='team' AND id=$3`, team, org, customerTeam).Scan(&teamDisabled, &teamProfile); errors.Is(err, pgx.ErrNoRows) {
			return false, ErrCustomerUnknown
		} else if err != nil {
			return false, err
		}
		if teamDisabled {
			return false, ErrCustomerDisabled
		}
		if teamProfile != nil {
			profile = teamProfile
		}
	}
	if profile == nil {
		return false, ErrCustomerUnknown
	}
	var count int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_customer_records WHERE team_id=$1 AND org_id=$2 AND kind<>'org'`, team, org).Scan(&count); err != nil {
		return false, err
	}
	if count >= MaxCustomerRecords {
		return false, ErrCustomerUnknown
	}
	tag, err := tx.Exec(ctx, `INSERT INTO gateway_customer_records(team_id,org_id,kind,id,customer_team,profile_id,alert_thresholds) VALUES($1,$2,'member',$3,NULLIF($4,''),$5,$6) ON CONFLICT DO NOTHING`, team, org, member, customerTeam, *profile, DefaultCustomerAlertThresholds)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if err = customerAudit(ctx, tx, "customer.member.auto_register", CustomerRecord{TeamID: team, OrgID: org, Kind: CustomerKindMember, ID: member}, request, 1); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}
