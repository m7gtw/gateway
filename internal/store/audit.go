package store

import (
	"context"
	"database/sql"
	"github.com/m7gtw/gateway/internal/usagemodel"
	"time"
)

type AuditEvent = usagemodel.AuditEvent

type AuditFilter struct {
	From, To  time.Time
	RequestID string
	Actor     string
	Action    string
	TargetID  string
	// OrganizationID limits the page to the identity events of one
	// organization's teams, users and keys, and
	// to the control-plane events recorded for it: policy writes on its
	// subjects, its tenant ceilings and its model aliases (migration 177).
	OrganizationID string
	Limit          int
	Offset         int
}

type AuditPage struct {
	Items      []AuditEvent `json:"items"`
	HasMore    bool         `json:"has_more"`
	NextOffset int          `json:"next_offset"`
}

// ListAudit unifies committed identity and control-plane mutations. It never
// queries request payloads, credentials or the usage event table.
func (s *Store) ListAudit(ctx context.Context, f AuditFilter) (AuditPage, error) {
	page := AuditPage{Items: []AuditEvent{}}
	const where = `occurred_at >= $1 AND occurred_at < $2 AND ($3 = '' OR request_id = $3) AND ($4 = '' OR actor = $4) AND ($5 = '' OR action = $5) AND ($6 = '' OR target_id = $6)`
	rows, err := s.pool.Query(ctx, `SELECT occurred_at,source,action,target_id,actor,request_id,version,key_ownership FROM (
		SELECT id,occurred_at,'identity'::text AS source,action,target_id,actor,request_id,NULL::bigint AS version,key_ownership FROM gateway_identity_audit WHERE `+where+organizationAuditWhere+`
		UNION ALL
		SELECT id,occurred_at,'control'::text AS source,action,target_id,actor,request_id,version,NULL::jsonb FROM gateway_control_audit WHERE `+where+` AND ($9 = '' OR organization_id=$9)
	) events ORDER BY occurred_at DESC,source DESC,id DESC LIMIT $7 OFFSET $8`, f.From, f.To, f.RequestID, f.Actor, f.Action, f.TargetID, f.Limit+1, f.Offset, f.OrganizationID)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var event AuditEvent
		var version sql.NullInt64
		if err := rows.Scan(&event.At, &event.Source, &event.Action, &event.TargetID, &event.Actor, &event.RequestID, &version, &event.KeyOwnership); err != nil {
			return page, err
		}
		if version.Valid {
			event.Version = &version.Int64
		}
		if len(page.Items) == f.Limit {
			page.HasMore = true
			break
		}
		page.Items = append(page.Items, event)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	page.NextOffset = f.Offset + len(page.Items)
	return page, nil
}
