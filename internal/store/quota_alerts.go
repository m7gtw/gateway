package store

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"time"
)

type QuotaAlert = quotarepo.QuotaAlert

func quotaAlertsTx(ctx context.Context, tx pgx.Tx, policies []quotaCapturedPolicy, charges []quotaCharge, basis, request, trace string) error {
	for _, p := range policies {
		if p.BudgetUSD == "" || len(p.AlertThresholds) == 0 {
			continue
		}
		limit, e := capturedQuotaBudget(p)
		if e != nil {
			return e
		}
		for _, c := range charges {
			if !quotarepo.AlertApplies(p.QuotaPolicy, c) {
				continue
			}
			var used int64
			if e = tx.QueryRow(ctx, `SELECT used FROM gateway_quota_counters WHERE subject=$1 AND subject_id=$2 AND dimension=$3 AND window_start=$4`, c.Subject, c.SubjectID, c.Dimension, c.Window).Scan(&used); e != nil {
				return e
			}
			for _, threshold := range p.AlertThresholds { // division avoids overflow, ceil preserves thresholds at fractional units.
				target := limit/100*int64(threshold) + (limit%100*int64(threshold)+99)/100
				if used < target {
					continue
				}
				var id string
				e = tx.QueryRow(ctx, `INSERT INTO gateway_quota_alerts(policy_id,subject,subject_id,dimension,window_start,threshold,committed_units,budget_units,basis,request_id,trace_id)VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)ON CONFLICT(policy_id,subject,subject_id,dimension,window_start,threshold)DO NOTHING RETURNING id`, p.ID, c.Subject, c.SubjectID, c.Dimension, c.Window, threshold, used, limit, basis, request, trace).Scan(&id)
				if errors.Is(e, pgx.ErrNoRows) {
					continue // already alerted in this window
				}
				if e != nil {
					return e
				}
				if config.CustomerQuotaSubject(c.Subject) {
					if e = customerBudgetCrossedTx(ctx, tx, id, p.QuotaPolicy, c, threshold, used, limit, basis, request, trace); e != nil {
						return e
					}
				}
			}
		}
	}
	return nil
}
func (s *Store) QuotaAlerts(ctx context.Context, limit, offset int) ([]QuotaAlert, error) {
	if limit < 1 || limit > 100 || offset < 0 || offset > 10000 {
		return nil, ErrQuotaGovernanceInvalid
	}
	rows, e := s.pool.Query(ctx, `SELECT id,policy_id,subject,subject_id,dimension,window_start,threshold,committed_units,budget_units,basis,request_id,trace_id,created_at,acknowledged_at,acknowledged_by FROM gateway_quota_alerts ORDER BY created_at DESC,id DESC LIMIT $1 OFFSET $2`, limit, offset)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []QuotaAlert{}
	for rows.Next() {
		var v QuotaAlert
		var committed, budget int64
		if e = rows.Scan(&v.ID, &v.PolicyID, &v.Subject, &v.SubjectID, &v.Dimension, &v.WindowStart, &v.Threshold, &committed, &budget, &v.Basis, &v.RequestID, &v.TraceID, &v.CreatedAt, &v.AcknowledgedAt, &v.AcknowledgedBy); e != nil {
			return nil, e
		}
		v.CommittedUSD = config.QuotaUSD(committed)
		v.BudgetUSD = config.QuotaUSD(budget)
		out = append(out, v)
	}
	return out, rows.Err()
}
func (s *Store) AcknowledgeQuotaAlert(ctx context.Context, id, request string) error {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = quotaAdminTx(ctx, tx); e != nil {
		return e
	}
	var acknowledged *time.Time
	if e = tx.QueryRow(ctx, `SELECT acknowledged_at FROM gateway_quota_alerts WHERE id=$1 FOR UPDATE`, id).Scan(&acknowledged); errors.Is(e, pgx.ErrNoRows) {
		return ErrIdentityNotFound
	}
	if e != nil {
		return e
	}
	if acknowledged != nil {
		return tx.Commit(ctx)
	}
	if _, e = tx.Exec(ctx, `UPDATE gateway_quota_alerts SET acknowledged_at=clock_timestamp(),acknowledged_by=$2 WHERE id=$1`, id, auditActor(ctx)); e != nil {
		return e
	}
	if e = quotaGovernanceAudit(ctx, tx, "quota.alert.ack", id, request, 1); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
