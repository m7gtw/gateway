package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

// Contractual audit retention and legal holds.
//
// Legal-hold lock 714662127: SHARED for purges, deletion batches and new
// deletion requests, EXCLUSIVE only for placing or releasing a hold. A hold
// therefore waits for in-flight batches and every later batch sees it; no
// batch deletes after a hold has committed. Batches take it with a try-lock
// after their own state lock (audit 714662128, metadata 714662126, end-user
// job row); a deletion request takes it before inserting its job row. The
// exclusive holder touches only gateway_legal_holds and the audit table (and
// the acting user's row, locked before the hold lock), so no cycle exists.
// Keep it that way: never lock a job or retention row while holding the
// exclusive hold lock.

const (
	auditRetentionLockKey = 714662128
	legalHoldLockKey      = 714662127
	MaxActiveLegalHolds   = 100
)

var (
	ErrAuditRetentionContract = errors.New("audit retention override loosens the YAML contract")
	ErrLegalHoldActive        = errors.New("an active legal hold blocks destructive deletion")
	ErrLegalHoldNotFound      = errors.New("active legal hold not found")
	ErrLegalHoldLimit         = errors.New("too many active legal holds")
)

func migrateAuditRetention(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=132)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_audit_retention(
		id SMALLINT PRIMARY KEY CHECK(id=1),
		base_revision BIGINT NOT NULL CHECK(base_revision>=0),
		base_fingerprint TEXT NOT NULL,
		base_policy JSONB NOT NULL CHECK(jsonb_typeof(base_policy)='object'),
		override_policy JSONB CHECK(override_policy IS NULL OR jsonb_typeof(override_policy)='object'),
		version BIGINT NOT NULL DEFAULT 0 CHECK(version>=0),
		base_conflict BOOLEAN NOT NULL DEFAULT false,
		next_run_at TIMESTAMPTZ NOT NULL,
		last_run_at TIMESTAMPTZ,
		last_cutoff TIMESTAMPTZ,
		last_skip TEXT NOT NULL DEFAULT '',
		deleted_identity BIGINT NOT NULL DEFAULT 0,
		deleted_control BIGINT NOT NULL DEFAULT 0,
		total_deleted BIGINT NOT NULL DEFAULT 0 CHECK(total_deleted>=0),
		purged_through TIMESTAMPTZ);
	CREATE TABLE gateway_legal_holds(
		id TEXT PRIMARY KEY CHECK(id ~ '^lh_[a-f0-9]{32}$'),
		reason TEXT NOT NULL CHECK(char_length(reason) BETWEEN 1 AND 500),
		reference TEXT NOT NULL DEFAULT '' CHECK(char_length(reference) <= 128),
		placed_by TEXT NOT NULL,
		placed_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
		released_at TIMESTAMPTZ,
		released_by TEXT,
		release_reason TEXT CHECK(release_reason IS NULL OR char_length(release_reason) BETWEEN 1 AND 500),
		CHECK((released_at IS NULL) = (released_by IS NULL)));
	CREATE INDEX gateway_legal_holds_active_idx ON gateway_legal_holds(placed_at) WHERE released_at IS NULL;
	CREATE INDEX gateway_identity_audit_age_idx ON gateway_identity_audit(occurred_at,id);
	CREATE INDEX gateway_control_audit_age_idx ON gateway_control_audit(occurred_at,id);
	INSERT INTO gateway_schema_migrations(version) VALUES(132)`)
	return e
}

// legalHoldGate takes the shared legal-hold lock without waiting and reports
// "" (clear), "legal_hold" (an active hold) or "busy" (a hold is being placed
// or released right now; retry later).
func legalHoldGate(ctx context.Context, tx pgx.Tx) (string, error) {
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock_shared($1)`, legalHoldLockKey).Scan(&ok); err != nil {
		return "", err
	}
	if !ok {
		return "busy", nil
	}
	var held bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_legal_holds WHERE released_at IS NULL)`).Scan(&held); err != nil {
		return "", err
	}
	if held {
		return "legal_hold", nil
	}
	return "", nil
}

// LegalHold is one hold. Released holds stay as history.
type LegalHold struct {
	ID            string     `json:"id"`
	Reason        string     `json:"reason"`
	Reference     string     `json:"reference"`
	PlacedBy      string     `json:"placed_by"`
	PlacedAt      time.Time  `json:"placed_at"`
	ReleasedAt    *time.Time `json:"released_at"`
	ReleasedBy    string     `json:"released_by,omitempty"`
	ReleaseReason string     `json:"release_reason,omitempty"`
	Active        bool       `json:"active"`
}

// LegalHolds lists active holds first, then the most recent releases.
func (s *Store) LegalHolds(ctx context.Context, limit int) ([]LegalHold, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,reason,reference,placed_by,placed_at,released_at,coalesce(released_by,''),coalesce(release_reason,'') FROM gateway_legal_holds ORDER BY (released_at IS NULL) DESC, coalesce(released_at,placed_at) DESC, id LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LegalHold{}
	for rows.Next() {
		var h LegalHold
		if err = rows.Scan(&h.ID, &h.Reason, &h.Reference, &h.PlacedBy, &h.PlacedAt, &h.ReleasedAt, &h.ReleasedBy, &h.ReleaseReason); err != nil {
			return nil, err
		}
		h.Active = h.ReleasedAt == nil
		out = append(out, h)
	}
	return out, rows.Err()
}

// ActiveLegalHolds counts the holds in force.
func (s *Store) ActiveLegalHolds(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_legal_holds WHERE released_at IS NULL`).Scan(&n)
	return n, err
}

func requireGlobalAdmin(ctx context.Context, tx pgx.Tx, userID string) error {
	role, err := authorizeScopedKey(ctx, tx, userID, "")
	if err != nil {
		return err
	}
	if role != "admin" {
		return ErrTeamForbidden
	}
	return nil
}

// PlaceLegalHold waits for in-flight purges (exclusive lock) and records the
// hold with its audit row in one transaction.
func (s *Store) PlaceLegalHold(ctx context.Context, userID, reason, reference, requestID string) (LegalHold, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return LegalHold{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return LegalHold{}, err
	}
	defer tx.Rollback(ctx)
	if err = requireGlobalAdmin(ctx, tx, userID); err != nil {
		return LegalHold{}, err
	}
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, legalHoldLockKey); err != nil {
		return LegalHold{}, err
	}
	var active int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_legal_holds WHERE released_at IS NULL`).Scan(&active); err != nil {
		return LegalHold{}, err
	}
	if active >= MaxActiveLegalHolds {
		return LegalHold{}, ErrLegalHoldLimit
	}
	h := LegalHold{ID: "lh_" + hex.EncodeToString(raw[:]), Reason: reason, Reference: reference, PlacedBy: auditActor(ctx), Active: true}
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_legal_holds(id,reason,reference,placed_by) VALUES($1,$2,$3,$4) RETURNING placed_at`, h.ID, reason, reference, h.PlacedBy).Scan(&h.PlacedAt); err != nil {
		return LegalHold{}, err
	}
	if err = contentAudit(ctx, tx, "legal_hold.place", h.ID, requestID, int64(active+1)); err != nil {
		return LegalHold{}, err
	}
	return h, tx.Commit(ctx)
}

// ReleaseLegalHold ends one active hold. Purges resume at their next run.
func (s *Store) ReleaseLegalHold(ctx context.Context, userID, id, reason, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = requireGlobalAdmin(ctx, tx, userID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, legalHoldLockKey); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE gateway_legal_holds SET released_at=clock_timestamp(),released_by=$2,release_reason=$3 WHERE id=$1 AND released_at IS NULL`, id, auditActor(ctx), reason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLegalHoldNotFound
	}
	var active int64
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_legal_holds WHERE released_at IS NULL`).Scan(&active); err != nil {
		return err
	}
	if err = contentAudit(ctx, tx, "legal_hold.release", id, requestID, active); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AuditRetentionView is the policy in effect and the last purge.
type AuditRetentionView struct {
	// BaseRevision is audit_retention.revision of the YAML in force; the
	// wire carries it as audit_retention.revision (MarshalJSON), the YAML's
	// own path, not as a flat base_revision.
	BaseRevision    int64                       `json:"-"`
	BaseFingerprint string                      `json:"base_fingerprint"`
	Base            config.AuditRetentionPolicy `json:"base"`
	Effective       config.AuditRetentionPolicy `json:"effective"`
	Source          string                      `json:"source"`
	Version         int64                       `json:"version"`
	BaseConflict    bool                        `json:"base_conflict"`
	NextRunAt       *time.Time                  `json:"next_run_at"`
	LastRunAt       *time.Time                  `json:"last_run_at"`
	LastCutoff      *time.Time                  `json:"last_cutoff"`
	LastSkip        string                      `json:"last_skip"`
	DeletedIdentity int64                       `json:"deleted_identity"`
	DeletedControl  int64                       `json:"deleted_control"`
	TotalDeleted    int64                       `json:"total_deleted"`
	PurgedThrough   *time.Time                  `json:"purged_through"`
	ActiveHolds     int                         `json:"active_legal_holds"`
}

// RetentionRevisionSettings is the revision a retention view echoes under the
// name of its YAML block: audit_retention.revision and
// metadata_retention.revision, one name from the YAML to the console.
type RetentionRevisionSettings struct {
	Revision int64 `json:"revision"`
}

// MarshalJSON adds the audit_retention object; the plain struct fields stay
// the rest of the view.
func (v AuditRetentionView) MarshalJSON() ([]byte, error) {
	type plain AuditRetentionView
	return json.Marshal(struct {
		AuditRetention RetentionRevisionSettings `json:"audit_retention"`
		plain
	}{RetentionRevisionSettings{v.BaseRevision}, plain(v)})
}

const auditRetentionColumns = `base_revision,base_fingerprint,base_policy,override_policy,version,base_conflict,next_run_at,last_run_at,last_cutoff,last_skip,deleted_identity,deleted_control,total_deleted,purged_through`

func readAuditRetention(row pgx.Row) (AuditRetentionView, error) {
	var v AuditRetentionView
	var base, override []byte
	err := row.Scan(&v.BaseRevision, &v.BaseFingerprint, &base, &override, &v.Version, &v.BaseConflict, &v.NextRunAt, &v.LastRunAt, &v.LastCutoff, &v.LastSkip, &v.DeletedIdentity, &v.DeletedControl, &v.TotalDeleted, &v.PurgedThrough)
	if err != nil {
		return v, err
	}
	if err = json.Unmarshal(base, &v.Base); err != nil {
		return v, err
	}
	v.Effective, v.Source = v.Base, "yaml"
	if override != nil {
		if err = json.Unmarshal(override, &v.Effective); err != nil {
			return v, err
		}
		v.Source = "console"
	}
	return v, nil
}

func (s *Store) AuditRetention(ctx context.Context, base config.AuditRetentionConfig) (AuditRetentionView, error) {
	v, err := readAuditRetention(s.pool.QueryRow(ctx, `SELECT `+auditRetentionColumns+` FROM gateway_audit_retention WHERE id=1`))
	if errors.Is(err, pgx.ErrNoRows) {
		v = AuditRetentionView{BaseRevision: base.Revision, BaseFingerprint: base.Fingerprint(), Base: base.Policy(), Effective: base.Policy(), Source: "yaml"}
	} else if err != nil {
		return v, err
	} else if v.BaseConflict || v.BaseRevision != base.Revision || v.BaseFingerprint != base.Fingerprint() {
		return v, ErrRetentionBase
	}
	v.ActiveHolds, err = s.ActiveLegalHolds(ctx)
	return v, err
}

func auditRetentionLog(ctx context.Context, tx pgx.Tx, action string, version int64, requestID string) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,'audit_retention',$2,$3,$4)`, action, auditActor(ctx), requestID, version)
	return err
}

// reconcileAuditRetentionBase follows metadata retention: a higher YAML
// revision replaces the base; an equal revision with another fingerprint
// fences every replica. A console override that the new base no longer
// allows (it would loosen the contract) is dropped and audited.
func reconcileAuditRetentionBase(ctx context.Context, tx pgx.Tx, base config.AuditRetentionConfig) (AuditRetentionView, error) {
	raw, _ := json.Marshal(base.Policy())
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_audit_retention(id,base_revision,base_fingerprint,base_policy,next_run_at) VALUES(1,$1,$2,$3,clock_timestamp()+($4::bigint*interval '1 millisecond')) ON CONFLICT(id) DO NOTHING`, base.Revision, base.Fingerprint(), raw, base.Policy().Duration().Milliseconds()); err != nil {
		return AuditRetentionView{}, err
	}
	v, err := readAuditRetention(tx.QueryRow(ctx, `SELECT `+auditRetentionColumns+` FROM gateway_audit_retention WHERE id=1 FOR UPDATE`))
	if err != nil {
		return v, err
	}
	if base.Revision < v.BaseRevision {
		return v, ErrRetentionBase
	}
	if base.Revision == v.BaseRevision && base.Fingerprint() != v.BaseFingerprint {
		if _, err = tx.Exec(ctx, `UPDATE gateway_audit_retention SET base_conflict=true WHERE id=1`); err != nil {
			return v, err
		}
		v.BaseConflict = true
		return v, ErrRetentionBase
	}
	if base.Revision > v.BaseRevision {
		dropped := v.Source == "console" && v.Effective.Within(base.Policy()) != nil
		if _, err = tx.Exec(ctx, `UPDATE gateway_audit_retention SET base_revision=$1,base_fingerprint=$2,base_policy=$3,base_conflict=false,override_policy=CASE WHEN $5 THEN NULL ELSE override_policy END,version=version+1,next_run_at=clock_timestamp()+($4::bigint*interval '1 millisecond') WHERE id=1`, base.Revision, base.Fingerprint(), raw, base.Policy().Duration().Milliseconds(), dropped); err != nil {
			return v, err
		}
		if v, err = readAuditRetention(tx.QueryRow(ctx, `SELECT `+auditRetentionColumns+` FROM gateway_audit_retention WHERE id=1`)); err != nil {
			return v, err
		}
		if err = auditRetentionLog(ctx, tx, "audit_retention.base", v.Version, "audit-retention-base-"+base.Fingerprint()[:16]); err != nil {
			return v, err
		}
		if dropped {
			if err = auditRetentionLog(ctx, tx, "audit_retention.override_dropped", v.Version, "audit-retention-base-"+base.Fingerprint()[:16]); err != nil {
				return v, err
			}
		}
	}
	if v.BaseConflict {
		return v, ErrRetentionBase
	}
	return v, nil
}

// SetAuditRetention stores (policy) or removes (nil) the console override
// under version CAS. The override may only tighten the YAML contract, and a
// positive period needs the explicit deletion confirmation.
func (s *Store) SetAuditRetention(ctx context.Context, base config.AuditRetentionConfig, policy *config.AuditRetentionPolicy, expected int64, confirmed bool, userID, requestID string) (AuditRetentionView, error) {
	if err := base.Validate(); err != nil {
		return AuditRetentionView{}, err
	}
	if policy != nil {
		p := policy.Normalized()
		if err := p.Validate(); err != nil {
			return AuditRetentionView{}, err
		}
		if err := p.Within(base.Policy()); err != nil {
			return AuditRetentionView{}, errors.Join(ErrAuditRetentionContract, err)
		}
		policy = &p
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return AuditRetentionView{}, err
	}
	defer tx.Rollback(ctx)
	if err = requireGlobalAdmin(ctx, tx, userID); err != nil {
		return AuditRetentionView{}, err
	}
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, auditRetentionLockKey); err != nil {
		return AuditRetentionView{}, err
	}
	v, err := reconcileAuditRetentionBase(ctx, tx, base)
	if errors.Is(err, ErrRetentionBase) {
		if commit := tx.Commit(ctx); commit != nil {
			return v, commit
		}
		return v, err
	}
	if err != nil {
		return v, err
	}
	if v.Version != expected {
		return v, ErrConflict
	}
	if policy == nil && v.Source != "console" {
		return v, ErrRetentionNoOverride
	}
	effective := v.Base
	if policy != nil {
		effective = *policy
	}
	if effective.RetainDays > 0 && !confirmed {
		return v, ErrRetentionConfirmation
	}
	var body any
	if policy != nil {
		raw, e := json.Marshal(policy)
		if e != nil {
			return v, e
		}
		body = raw
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_audit_retention SET override_policy=$1,version=version+1,next_run_at=clock_timestamp()+($2::bigint*interval '1 millisecond') WHERE id=1`, body, effective.Duration().Milliseconds()); err != nil {
		return v, err
	}
	if v, err = readAuditRetention(tx.QueryRow(ctx, `SELECT `+auditRetentionColumns+` FROM gateway_audit_retention WHERE id=1`)); err != nil {
		return v, err
	}
	action := "audit_retention.set"
	if policy == nil {
		action = "audit_retention.revert"
	}
	if err = auditRetentionLog(ctx, tx, action, v.Version, requestID); err != nil {
		return v, err
	}
	return v, tx.Commit(ctx)
}

// AuditRetentionRun is the outcome of one batch.
type AuditRetentionRun struct {
	Skipped         string     `json:"skipped,omitempty"`
	NewlyHeld       bool       `json:"newly_held,omitempty"`
	PolicyVersion   int64      `json:"policy_version"`
	Cutoff          *time.Time `json:"cutoff"`
	DeletedIdentity int64      `json:"deleted_identity"`
	DeletedControl  int64      `json:"deleted_control"`
	// Checkpoint is the chain anchor this batch recorded, when it purged
	// sealed rows.
	Checkpoint *AuditChainCheckpoint `json:"checkpoint,omitempty"`
}

const auditPurgeSQL = `WITH d AS (DELETE FROM %s WHERE id IN (SELECT id FROM %s WHERE occurred_at<$1 AND chain_seq IS NULL ORDER BY occurred_at,id LIMIT $2 FOR UPDATE SKIP LOCKED) RETURNING occurred_at) SELECT count(*),max(occurred_at) FROM d`

// RunAuditRetentionBatch deletes at most batch_size rows from each audit
// table whose database-clock age exceeds retain_days, and records the purge
// as a new audit row in the same transaction. A full batch schedules the
// next one at once (the worker tick), so a backlog drains without waiting a
// whole interval; an active legal hold skips the batch.
func (s *Store) RunAuditRetentionBatch(ctx context.Context, base config.AuditRetentionConfig, enabled bool, requestID string) (AuditRetentionRun, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out := AuditRetentionRun{}
	if !enabled {
		out.Skipped = "disabled"
		return out, nil
	}
	if err := base.Validate(); err != nil {
		return out, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SET LOCAL statement_timeout='5s'; SET LOCAL lock_timeout='200ms'`); err != nil {
		return out, err
	}
	var locked bool
	if err = tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, auditRetentionLockKey).Scan(&locked); err != nil {
		return out, err
	}
	if !locked {
		out.Skipped = "busy"
		return out, nil
	}
	var flag bool
	if err = tx.QueryRow(ctx, `SELECT coalesce((SELECT enabled FROM gateway_feature_overrides WHERE id='audit_retention'),$1)`, enabled).Scan(&flag); err != nil {
		return out, err
	}
	if !flag {
		out.Skipped = "disabled"
		return out, nil
	}
	v, err := reconcileAuditRetentionBase(ctx, tx, base)
	if errors.Is(err, ErrRetentionBase) {
		if commit := tx.Commit(ctx); commit != nil {
			return out, commit
		}
		return out, err
	}
	if err != nil {
		return out, err
	}
	out.PolicyVersion = v.Version
	var now time.Time
	if err = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return out, err
	}
	if v.Effective.RetainDays == 0 {
		out.Skipped = "preserve"
		return out, tx.Commit(ctx)
	}
	if v.NextRunAt != nil && now.Before(*v.NextRunAt) {
		out.Skipped = "not_due"
		return out, tx.Commit(ctx)
	}
	interval := v.Effective.Duration().Milliseconds()
	gate, err := legalHoldGate(ctx, tx)
	if err != nil {
		return out, err
	}
	if gate != "" {
		out.Skipped = gate
		if gate == "legal_hold" {
			// The schedule stays due: the purge resumes on the first tick
			// after the last hold is released, as metadata retention does.
			out.NewlyHeld = v.LastSkip != "legal_hold"
			if _, err = tx.Exec(ctx, `UPDATE gateway_audit_retention SET last_skip='legal_hold' WHERE id=1 AND last_skip<>'legal_hold'`); err != nil {
				return out, err
			}
			return out, tx.Commit(ctx)
		}
		return out, nil
	}
	// The contract is re-checked on the stored effective policy: a period
	// under the floor or over the ceiling never runs, even if it got here.
	if err = v.Effective.Validate(); err != nil {
		return out, err
	}
	if err = v.Effective.Within(base.Policy()); err != nil {
		return out, errors.Join(ErrAuditRetentionContract, err)
	}
	cutoff := now.Add(-time.Duration(v.Effective.RetainDays) * 24 * time.Hour)
	out.Cutoff = &cutoff
	// Tamper evidence: sealed rows leave only as a verified prefix of
	// the chain, with a checkpoint; the sealer cannot run meanwhile. This
	// applies whenever a chain exists, also with its flag off.
	if err = tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, auditChainLockKey).Scan(&locked); err != nil {
		return out, err
	}
	if !locked {
		out.Skipped = "busy"
		return out, nil
	}
	sealedIdentity, sealedControl, sealedThrough, checkpoint, err := purgeSealedAuditPrefix(ctx, tx, cutoff, v.Effective.BatchSize, requestID)
	if errors.Is(err, ErrAuditChainBroken) {
		// The rows that fail verification are the evidence: keep them, and
		// keep the schedule due so the purge resumes once it is resolved.
		out.Skipped = "chain_broken"
		out.NewlyHeld = v.LastSkip != "chain_broken"
		if _, err = tx.Exec(ctx, `UPDATE gateway_audit_retention SET last_skip='chain_broken' WHERE id=1 AND last_skip<>'chain_broken'`); err != nil {
			return out, err
		}
		return out, tx.Commit(ctx)
	}
	if err != nil {
		return out, err
	}
	out.Checkpoint = checkpoint
	// Sealed rows count against the batch: no table loses more than
	// batch_size rows in one batch.
	remaining := int64(v.Effective.BatchSize) - sealedIdentity - sealedControl
	var newestIdentity, newestControl *time.Time
	if err = tx.QueryRow(ctx, sprintfTables(auditPurgeSQL, "gateway_identity_audit"), cutoff, remaining).Scan(&out.DeletedIdentity, &newestIdentity); err != nil {
		return out, err
	}
	if err = tx.QueryRow(ctx, sprintfTables(auditPurgeSQL, "gateway_control_audit"), cutoff, remaining).Scan(&out.DeletedControl, &newestControl); err != nil {
		return out, err
	}
	next := interval
	if remaining == 0 || out.DeletedIdentity == remaining || out.DeletedControl == remaining {
		next = 0
	}
	out.DeletedIdentity += sealedIdentity
	out.DeletedControl += sealedControl
	through := newestIdentity
	for _, t := range []*time.Time{newestControl, sealedThrough} {
		if through == nil || t != nil && t.After(*through) {
			through = t
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_audit_retention SET last_run_at=clock_timestamp(),last_cutoff=$1,last_skip='',deleted_identity=$2,deleted_control=$3,total_deleted=total_deleted+$2+$3,purged_through=GREATEST(purged_through,$4),next_run_at=clock_timestamp()+($5::bigint*interval '1 millisecond') WHERE id=1`, cutoff, out.DeletedIdentity, out.DeletedControl, through, next); err != nil {
		return out, err
	}
	if n := out.DeletedIdentity + out.DeletedControl; n > 0 {
		if err = auditRetentionLog(ctx, tx, "audit_retention.purge", n, requestID); err != nil {
			return out, err
		}
	}
	return out, tx.Commit(ctx)
}

func sprintfTables(q, table string) string {
	// Only two fixed table names reach here; never caller input.
	switch table {
	case "gateway_identity_audit", "gateway_control_audit":
	default:
		panic("unexpected audit table")
	}
	return strings.ReplaceAll(q, "%s", table)
}

// AuditRetentionPreview counts, without deleting, what the current policy
// would purge (bounded sample) and whether a hold blocks it.
type AuditRetentionPreview struct {
	PolicyVersion    int64      `json:"policy_version"`
	RetainDays       int        `json:"retain_days"`
	Cutoff           *time.Time `json:"cutoff"`
	SampleLimit      int        `json:"sample_limit"`
	EligibleIdentity int        `json:"eligible_identity_sample"`
	EligibleControl  int        `json:"eligible_control_sample"`
	Oldest           *time.Time `json:"oldest"`
	Truncated        bool       `json:"truncated"`
	Preserving       bool       `json:"preserving"`
	ActiveHolds      int        `json:"active_legal_holds"`
	Blocked          bool       `json:"blocked"`
}

func (s *Store) PreviewAuditRetention(ctx context.Context, base config.AuditRetentionConfig) (AuditRetentionPreview, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out := AuditRetentionPreview{SampleLimit: 10000}
	v, err := s.AuditRetention(ctx, base)
	if err != nil {
		return out, err
	}
	out.PolicyVersion, out.RetainDays, out.ActiveHolds = v.Version, v.Effective.RetainDays, v.ActiveHolds
	out.Blocked = out.ActiveHolds > 0
	if out.RetainDays == 0 {
		out.Preserving = true
		return out, nil
	}
	var now time.Time
	if err = s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return out, err
	}
	cutoff := now.Add(-time.Duration(out.RetainDays) * 24 * time.Hour)
	out.Cutoff = &cutoff
	err = s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM (SELECT 1 FROM gateway_identity_audit WHERE occurred_at<$1 LIMIT $2) a),(SELECT count(*) FROM (SELECT 1 FROM gateway_control_audit WHERE occurred_at<$1 LIMIT $2) b),LEAST((SELECT min(occurred_at) FROM gateway_identity_audit),(SELECT min(occurred_at) FROM gateway_control_audit))`, cutoff, out.SampleLimit+1).Scan(&out.EligibleIdentity, &out.EligibleControl, &out.Oldest)
	if err != nil {
		return out, err
	}
	out.Truncated = out.EligibleIdentity > out.SampleLimit || out.EligibleControl > out.SampleLimit
	out.EligibleIdentity, out.EligibleControl = min(out.EligibleIdentity, out.SampleLimit), min(out.EligibleControl, out.SampleLimit)
	return out, nil
}
