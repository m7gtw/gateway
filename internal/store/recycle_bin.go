package store

import (
	"context"
	"time"
)

// DeletedItem is a tombstone of a soft-deleted identity (disabled console
// users included). It is read-only:
// restoring would silently re-grant access, so the bin offers no restore.
type DeletedItem struct {
	Kind      string    `json:"kind"`
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	TeamID    string    `json:"team_id,omitempty"`
	DeletedAt time.Time `json:"deleted_at"`
	DeletedBy string    `json:"deleted_by,omitempty"`
	RequestID string    `json:"request_id,omitempty"`
	// RestorableUntil is the end of the restore window, set only with
	// trash_restore for kinds that can be restored.
	RestorableUntil *time.Time `json:"restorable_until,omitempty"`
}

// ListDeleted pages tombstones of keys, teams and workloads newest first, with
// the actor and request of the matching identity audit row.
func (s *Store) ListDeleted(ctx context.Context, kind string, limit, offset int) ([]DeletedItem, error) {
	if limit < 1 || limit > 101 || offset < 0 || offset > 10000 || (kind != "" && kind != "key" && kind != "team" && kind != "workload" && kind != "user") {
		return nil, ErrInventoryFilter
	}
	rows, err := s.pool.Query(ctx, `WITH bin AS (
		SELECT 'key' AS kind,k.id,k.alias AS name,k.team_id,k.deleted_at,t.organization_id AS org FROM gateway_managed_keys k JOIN gateway_teams t ON t.id=k.team_id WHERE k.deleted_at IS NOT NULL
		UNION ALL SELECT 'team',id,name,'',deleted_at,organization_id FROM gateway_teams WHERE deleted_at IS NOT NULL
		UNION ALL SELECT 'workload',w.id,w.name,w.team_id,w.deleted_at,t.organization_id FROM gateway_workloads w JOIN gateway_teams t ON t.id=w.team_id WHERE w.deleted_at IS NOT NULL
		UNION ALL SELECT 'user',id,name,'',disabled_at,COALESCE(organization_id,'') FROM gateway_console_users WHERE disabled_at IS NOT NULL)
	SELECT b.kind,b.id,b.name,b.team_id,b.deleted_at,COALESCE(a.actor,''),COALESCE(a.request_id,'')
	FROM bin b LEFT JOIN LATERAL (SELECT actor,request_id FROM gateway_identity_audit WHERE action=CASE b.kind WHEN 'user' THEN 'console_user.disable' ELSE b.kind||'.delete' END AND target_id=b.id ORDER BY occurred_at DESC,id DESC LIMIT 1) a ON true
	WHERE ($1='' OR b.kind=$1) AND ($4='' OR b.org=$4)
	ORDER BY b.deleted_at DESC,b.kind,b.id LIMIT $2 OFFSET $3`, kind, limit, offset, organizationScope(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DeletedItem{}
	for rows.Next() {
		var v DeletedItem
		if err := rows.Scan(&v.Kind, &v.ID, &v.Name, &v.TeamID, &v.DeletedAt, &v.DeletedBy, &v.RequestID); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
