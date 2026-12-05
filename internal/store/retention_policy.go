package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"time"
)

var ErrRetentionBase = errors.New("retention YAML revision is stale, conflicting, or awaiting reconciliation")
var ErrRetentionConfirmation = errors.New("explicit irreversible metadata deletion confirmation required")
var ErrRetentionNoOverride = errors.New("retention override not found")

type RetentionView struct {
	// BaseRevision is metadata_retention.revision of the YAML in force; the
	// wire carries it as metadata_retention.revision (MarshalJSON).
	BaseRevision    int64                  `json:"-"`
	BaseFingerprint string                 `json:"base_fingerprint"`
	Base            config.RetentionPolicy `json:"base"`
	Effective       config.RetentionPolicy `json:"effective"`
	Source          string                 `json:"source"`
	Version         int64                  `json:"version"`
	BaseConflict    bool                   `json:"base_conflict"`
	NextRunAt       *time.Time             `json:"next_run_at"`
	LastRunAt       *time.Time             `json:"last_run_at"`
	LastCutoff      *time.Time             `json:"last_cutoff"`
	DeletedUsage    int64                  `json:"deleted_usage"`
	DeletedReceipts int64                  `json:"deleted_receipts"`
}

// MarshalJSON adds the metadata_retention object (see AuditRetentionView).
func (v RetentionView) MarshalJSON() ([]byte, error) {
	type plain RetentionView
	return json.Marshal(struct {
		MetadataRetention RetentionRevisionSettings `json:"metadata_retention"`
		plain
	}{RetentionRevisionSettings{v.BaseRevision}, plain(v)})
}

const retentionColumns = `base_revision,base_fingerprint,base_policy,override_policy,version,base_conflict,next_run_at,last_run_at,last_cutoff,deleted_usage,deleted_receipts`

func readRetention(row pgx.Row) (RetentionView, error) {
	var v RetentionView
	var base, override []byte
	err := row.Scan(&v.BaseRevision, &v.BaseFingerprint, &base, &override, &v.Version, &v.BaseConflict, &v.NextRunAt, &v.LastRunAt, &v.LastCutoff, &v.DeletedUsage, &v.DeletedReceipts)
	if err != nil {
		return v, err
	}
	if err = json.Unmarshal(base, &v.Base); err != nil {
		return v, err
	}
	v.Effective = v.Base
	v.Source = "yaml"
	if override != nil {
		if err = json.Unmarshal(override, &v.Effective); err != nil {
			return v, err
		}
		v.Source = "console"
	}
	return v, nil
}
func retentionBaseMatches(v RetentionView, base config.MetadataRetentionConfig) bool {
	return !v.BaseConflict && v.BaseRevision == base.Revision && v.BaseFingerprint == base.Fingerprint()
}
func (s *Store) Retention(ctx context.Context, base config.MetadataRetentionConfig) (RetentionView, error) {
	v, err := readRetention(s.pool.QueryRow(ctx, `SELECT `+retentionColumns+` FROM gateway_metadata_retention WHERE id=1`))
	if errors.Is(err, pgx.ErrNoRows) {
		return RetentionView{BaseRevision: base.Revision, BaseFingerprint: base.Fingerprint(), Base: base.Policy(), Effective: base.Policy(), Source: "yaml"}, nil
	}
	if err != nil {
		return v, err
	}
	if !retentionBaseMatches(v, base) {
		return v, ErrRetentionBase
	}
	return v, nil
}
func retentionLock(ctx context.Context, tx pgx.Tx, try bool) (bool, error) {
	if try {
		var ok bool
		err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(714662126)`).Scan(&ok)
		return ok, err
	}
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(714662126)`)
	return err == nil, err
}

// Called under the shared retention lock. A conflicting equal revision records
// a shared fence, so an older replica cannot keep deleting on its old hash.
func reconcileRetentionBase(ctx context.Context, tx pgx.Tx, base config.MetadataRetentionConfig) (RetentionView, error) {
	raw, _ := json.Marshal(base.Policy())
	_, err := tx.Exec(ctx, `INSERT INTO gateway_metadata_retention(id,base_revision,base_fingerprint,base_policy,next_run_at) VALUES(1,$1,$2,$3,clock_timestamp()+($4::bigint * interval '1 millisecond')) ON CONFLICT(id) DO NOTHING`, base.Revision, base.Fingerprint(), raw, base.Policy().Duration().Milliseconds())
	if err != nil {
		return RetentionView{}, err
	}
	v, err := readRetention(tx.QueryRow(ctx, `SELECT `+retentionColumns+` FROM gateway_metadata_retention WHERE id=1 FOR UPDATE`))
	if err != nil {
		return v, err
	}
	if base.Revision < v.BaseRevision {
		return v, ErrRetentionBase
	}
	if base.Revision == v.BaseRevision && base.Fingerprint() != v.BaseFingerprint {
		_, err = tx.Exec(ctx, `UPDATE gateway_metadata_retention SET base_conflict=true WHERE id=1`)
		if err != nil {
			return v, err
		}
		v.BaseConflict = true
		return v, ErrRetentionBase
	}
	if base.Revision > v.BaseRevision {
		_, err = tx.Exec(ctx, `UPDATE gateway_metadata_retention SET base_revision=$1,base_fingerprint=$2,base_policy=$3,base_conflict=false,version=version+1,next_run_at=clock_timestamp()+($4::bigint * interval '1 millisecond') WHERE id=1`, base.Revision, base.Fingerprint(), raw, base.Policy().Duration().Milliseconds())
		if err != nil {
			return v, err
		}
		v, err = readRetention(tx.QueryRow(ctx, `SELECT `+retentionColumns+` FROM gateway_metadata_retention WHERE id=1`))
		if err != nil {
			return v, err
		}
		if err = retentionAudit(ctx, tx, "metadata_retention.base", v.Version, "retention-base-"+base.Fingerprint()[:16]); err != nil {
			return v, err
		}
	}
	if v.BaseConflict {
		return v, ErrRetentionBase
	}
	return v, nil
}
func retentionAudit(ctx context.Context, tx pgx.Tx, action string, version int64, requestID string) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,'metadata_retention',$2,$3,$4)`, action, auditActor(ctx), requestID, version)
	return err
}

// Policy writes and worker batches serialize on the same state row. The named
// administrator is revalidated first, so downgrade cannot race a destructive opt-in.
func (s *Store) SetRetention(ctx context.Context, base config.MetadataRetentionConfig, policy *config.RetentionPolicy, expected int64, confirmed bool, userID, requestID string) (RetentionView, error) {
	if err := base.Validate(); err != nil {
		return RetentionView{}, err
	}
	if policy != nil {
		p := policy.Normalized()
		policy = &p
		if err := p.Validate(); err != nil {
			return RetentionView{}, err
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return RetentionView{}, err
	}
	defer tx.Rollback(ctx)
	role, err := authorizeScopedKey(ctx, tx, userID, "")
	if err != nil {
		return RetentionView{}, err
	}
	if role != "admin" {
		return RetentionView{}, ErrTeamForbidden
	}
	if _, err = retentionLock(ctx, tx, false); err != nil {
		return RetentionView{}, err
	}
	v, err := reconcileRetentionBase(ctx, tx, base)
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
	_, err = tx.Exec(ctx, `UPDATE gateway_metadata_retention SET override_policy=$1,version=version+1,next_run_at=clock_timestamp()+($2::bigint * interval '1 millisecond') WHERE id=1`, body, effective.Duration().Milliseconds())
	if err != nil {
		return v, err
	}
	v, err = readRetention(tx.QueryRow(ctx, `SELECT `+retentionColumns+` FROM gateway_metadata_retention WHERE id=1`))
	if err != nil {
		return v, err
	}
	action := "metadata_retention.set"
	if policy == nil {
		action = "metadata_retention.revert"
	}
	if err = retentionAudit(ctx, tx, action, v.Version, requestID); err != nil {
		return v, err
	}
	return v, tx.Commit(ctx)
}
