package store

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"time"
)

type RetentionPreview struct {
	PolicyVersion          int64      `json:"policy_version"`
	BaseFingerprint        string     `json:"base_fingerprint"`
	RetainDays             int        `json:"retain_days"`
	Cutoff                 *time.Time `json:"cutoff"`
	SampleLimit            int        `json:"sample_limit"`
	EligibleUsageSample    int        `json:"eligible_usage_sample"`
	EligibleReceiptsSample int        `json:"eligible_receipts_sample"`
	Truncated              bool       `json:"truncated"`
	Preserving             bool       `json:"preserving"`
}

func (s *Store) PreviewRetention(ctx context.Context, base config.MetadataRetentionConfig) (RetentionPreview, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out := RetentionPreview{SampleLimit: 1000}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SET LOCAL statement_timeout='5s'`); err != nil {
		return out, err
	}
	v, err := readRetention(tx.QueryRow(ctx, `SELECT `+retentionColumns+` FROM gateway_metadata_retention WHERE id=1`))
	if errors.Is(err, pgx.ErrNoRows) {
		v = RetentionView{BaseRevision: base.Revision, BaseFingerprint: base.Fingerprint(), Effective: base.Policy()}
	} else if err != nil {
		return out, err
	}
	if !retentionBaseMatches(v, base) {
		return out, ErrRetentionBase
	}
	out.PolicyVersion = v.Version
	out.BaseFingerprint = v.BaseFingerprint
	out.RetainDays = v.Effective.RetainDays
	if out.RetainDays == 0 {
		out.Preserving = true
		return out, tx.Commit(ctx)
	}
	var now time.Time
	if err = tx.QueryRow(ctx, `SELECT CURRENT_TIMESTAMP`).Scan(&now); err != nil {
		return out, err
	}
	cutoff := now.Add(-time.Duration(out.RetainDays) * 24 * time.Hour)
	out.Cutoff = &cutoff
	var receipts, legacy int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM (`+finalizedRetentionCandidates+`) sample`, cutoff, out.SampleLimit+1).Scan(&receipts); err != nil {
		return out, err
	}
	if receipts <= out.SampleLimit {
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM (`+legacyRetentionCandidates+`) sample`, cutoff, out.SampleLimit+1-receipts).Scan(&legacy); err != nil {
			return out, err
		}
	}
	out.Truncated = receipts+legacy > out.SampleLimit
	out.EligibleReceiptsSample = min(receipts, out.SampleLimit)
	out.EligibleUsageSample = min(receipts+legacy, out.SampleLimit)
	return out, tx.Commit(ctx)
}
