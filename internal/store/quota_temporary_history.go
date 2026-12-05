package store

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"time"
)

type QuotaTemporaryHistoryRow struct {
	ID           string                                 `json:"id"`
	PolicyID     string                                 `json:"policy_id"`
	QuotaVersion int64                                  `json:"quota_version"`
	Action       string                                 `json:"action"`
	Source       string                                 `json:"source"`
	Actor        string                                 `json:"actor"`
	RequestID    string                                 `json:"request_id"`
	TraceID      string                                 `json:"trace_id"`
	OccurredAt   time.Time                              `json:"occurred_at"`
	BeforePolicy *quotarepo.QuotaTemporaryPolicyContext `json:"before_policy"`
	AfterPolicy  *quotarepo.QuotaTemporaryPolicyContext `json:"after_policy"`
}
type QuotaTemporaryHistory struct {
	Items     []QuotaTemporaryHistoryRow `json:"items"`
	Total     int64                      `json:"total"`
	Limit     int                        `json:"limit"`
	Offset    int                        `json:"offset"`
	Truncated bool                       `json:"truncated"`
}

var quotaHistoryPolicyID = lazyregexp.New(`^[a-z][a-z0-9_-]{1,63}$`)

func ValidQuotaTemporaryHistoryPage(policyID string, limit, offset int) bool {
	return limit >= 1 && limit <= 100 && offset >= 0 && offset <= 10000 && (policyID == "" || quotaHistoryPolicyID.MatchString(policyID))
}
func (s *Store) QuotaTemporaryHistory(ctx context.Context, policyID string, limit, offset int) (QuotaTemporaryHistory, error) {
	out := QuotaTemporaryHistory{Items: []QuotaTemporaryHistoryRow{}, Limit: limit, Offset: offset}
	if !ValidQuotaTemporaryHistoryPage(policyID, limit, offset) {
		return out, fmt.Errorf("invalid temporary budget history page")
	}
	tx, e := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if e = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_temporary_history WHERE ($1='' OR policy_id=$1)`, policyID).Scan(&out.Total); e != nil {
		return out, e
	}
	rows, e := tx.Query(ctx, `SELECT id::text,policy_id,quota_version,action,source,actor,request_id,trace_id,occurred_at,before_policy,after_policy FROM gateway_quota_temporary_history WHERE ($1='' OR policy_id=$1) ORDER BY id DESC LIMIT $2 OFFSET $3`, policyID, limit, offset)
	if e != nil {
		return out, e
	}
	for rows.Next() {
		var row QuotaTemporaryHistoryRow
		var before, after []byte
		if e = rows.Scan(&row.ID, &row.PolicyID, &row.QuotaVersion, &row.Action, &row.Source, &row.Actor, &row.RequestID, &row.TraceID, &row.OccurredAt, &before, &after); e != nil {
			rows.Close()
			return out, e
		}
		if before != nil {
			if e = json.Unmarshal(before, &row.BeforePolicy); e != nil {
				rows.Close()
				return out, e
			}
		}
		if after != nil {
			if e = json.Unmarshal(after, &row.AfterPolicy); e != nil {
				rows.Close()
				return out, e
			}
		}
		out.Items = append(out.Items, row)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	out.Truncated = int64(offset)+int64(len(out.Items)) < out.Total
	return out, tx.Commit(ctx)
}
