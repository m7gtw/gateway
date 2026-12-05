package store

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"time"
)

type RetentionRun struct {
	Skipped         string     `json:"skipped,omitempty"`
	PolicyVersion   int64      `json:"policy_version"`
	Cutoff          *time.Time `json:"cutoff"`
	DeletedUsage    int64      `json:"deleted_usage"`
	DeletedReceipts int64      `json:"deleted_receipts"`
}

const finalizedRetentionCandidates = `SELECT d.internal_event_id FROM gateway_durable_usage d JOIN gateway_usage_events u ON u.internal_event_id=d.internal_event_id WHERE d.finalized_at<$1 AND d.final_fingerprint IS NOT NULL AND d.state IN ('completed','indeterminate') AND u.occurred_at<$1 ORDER BY d.finalized_at,d.internal_event_id LIMIT $2`
const legacyRetentionCandidates = `SELECT u.id FROM gateway_usage_events u WHERE u.occurred_at<$1 AND NOT EXISTS(SELECT 1 FROM gateway_durable_usage d WHERE d.internal_event_id=u.internal_event_id) ORDER BY u.occurred_at,u.id LIMIT $2`

// One batch deletes at most policy.BatchSize usage events, their one-to-one
// valuations and finalized receipts. Rate snapshots and every audit row survive.
func (s *Store) RunRetentionBatch(ctx context.Context, base config.MetadataRetentionConfig, enabled bool, requestID string) (RetentionRun, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out := RetentionRun{}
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
	locked, err := retentionLock(ctx, tx, true)
	if err != nil {
		return out, err
	}
	if !locked {
		out.Skipped = "busy"
		return out, nil
	}
	// Honor a shared runtime disable even before this replica refreshes its snapshot.
	var flag bool
	if err = tx.QueryRow(ctx, `SELECT coalesce((SELECT enabled FROM gateway_feature_overrides WHERE id='metadata_retention'),$1)`, enabled).Scan(&flag); err != nil {
		return out, err
	}
	if !flag {
		out.Skipped = "disabled"
		return out, nil
	}
	v, err := reconcileRetentionBase(ctx, tx, base)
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
	// An active legal hold suspends the purge; the schedule is kept,
	// so the batch runs again on the next tick once the hold is released.
	gate, err := legalHoldGate(ctx, tx)
	if err != nil {
		return out, err
	}
	if gate != "" {
		out.Skipped = gate
		return out, tx.Commit(ctx)
	}
	cutoff := now.Add(-time.Duration(v.Effective.RetainDays) * 24 * time.Hour)
	out.Cutoff = &cutoff
	usageIDs, receiptIDs, err := lockRetentionCandidates(ctx, tx, cutoff, v.Effective.BatchSize)
	if err != nil {
		return out, err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_usage_events WHERE id=ANY($1::bigint[])`, usageIDs)
	if err != nil {
		return out, err
	}
	out.DeletedUsage = tag.RowsAffected()
	if out.DeletedUsage != int64(len(usageIDs)) {
		return out, ErrConflict
	}
	// Rollups of days the policy removed must not keep the data around.
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_usage_rollups WHERE day<($1::timestamptz AT TIME ZONE 'UTC')::date`, cutoff); err != nil {
		return out, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_usage_rollup_days WHERE day<($1::timestamptz AT TIME ZONE 'UTC')::date`, cutoff); err != nil {
		return out, err
	}
	// Nor does a removed day wait for its rollup rebuild; the hours staged
	// for it go with its queue row (ON DELETE CASCADE).
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_usage_rollup_rebuild WHERE day<($1::timestamptz AT TIME ZONE 'UTC')::date`, cutoff); err != nil {
		return out, err
	}
	// Nor is the slice width a removed day needed worth keeping.
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_usage_rollup_slices WHERE day<($1::timestamptz AT TIME ZONE 'UTC')::date`, cutoff); err != nil {
		return out, err
	}
	tag, err = tx.Exec(ctx, `DELETE FROM gateway_durable_usage WHERE internal_event_id=ANY($1::text[]) AND finalized_at<$2 AND final_fingerprint IS NOT NULL AND state IN ('completed','indeterminate')`, receiptIDs, cutoff)
	if err != nil {
		return out, err
	}
	out.DeletedReceipts = tag.RowsAffected()
	if out.DeletedReceipts != int64(len(receiptIDs)) {
		return out, ErrConflict
	}
	_, err = tx.Exec(ctx, `UPDATE gateway_metadata_retention SET last_run_at=clock_timestamp(),last_cutoff=$1,deleted_usage=$2,deleted_receipts=$3,next_run_at=clock_timestamp()+($4::bigint*interval '1 millisecond') WHERE id=1`, cutoff, out.DeletedUsage, out.DeletedReceipts, v.Effective.Duration().Milliseconds())
	if err != nil {
		return out, err
	}
	if out.DeletedUsage > 0 {
		if err = retentionAudit(ctx, tx, "metadata_retention.purge", v.Version, requestID); err != nil {
			return out, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return out, err
	}
	return out, nil
}
func lockRetentionCandidates(ctx context.Context, tx pgx.Tx, cutoff time.Time, limit int) ([]int64, []string, error) {
	receiptIDs := []string{}
	rows, err := tx.Query(ctx, finalizedRetentionCandidates+` FOR UPDATE OF d SKIP LOCKED`, cutoff, limit)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, nil, err
		}
		receiptIDs = append(receiptIDs, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, nil, err
	}
	// Receipt locks precede usage locks, matching FinalizeDurableUsage.
	usageIDs, lockedReceipts := []int64{}, []string{}
	rows, err = tx.Query(ctx, `SELECT id,internal_event_id FROM gateway_usage_events WHERE internal_event_id=ANY($1::text[]) ORDER BY id FOR UPDATE SKIP LOCKED`, receiptIDs)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var id int64
		var event string
		if err = rows.Scan(&id, &event); err != nil {
			rows.Close()
			return nil, nil, err
		}
		usageIDs = append(usageIDs, id)
		lockedReceipts = append(lockedReceipts, event)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, nil, err
	}
	rows, err = tx.Query(ctx, legacyRetentionCandidates+` FOR UPDATE OF u SKIP LOCKED`, cutoff, limit-len(usageIDs))
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, nil, err
		}
		usageIDs = append(usageIDs, id)
	}
	err = rows.Err()
	rows.Close()
	return usageIDs, lockedReceipts, err
}
