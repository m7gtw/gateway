package store

import (
	"context"
	"time"
)

// QueueTraceIDs lists the traces that are items of a review queue
// (the query field review.queue): a trace or span item names its trace, a
// request item the request's trace, a session item the traces of the
// session that started in [from, to). queue "" reads every queue. Only
// queues of the reader's teams (nil: every team; for an organization
// administrator also the teams now in an organization it reads whole, and
// a named team of its organization while the team is still there) that
// are not deleted, and
// only items recorded in their team's current organization, are read; at
// most limit traces, newest items first; truncated says the queue holds
// more items or traces than that.
func (s *Store) QueueTraceIDs(ctx context.Context, queue string, teams []string, from, to time.Time, limit int) ([]string, bool, error) {
	if teams != nil && len(teams) == 0 {
		return []string{}, false, nil
	}
	rows, err := s.pool.Query(ctx, `WITH items AS (
 SELECT qi.target_type,qi.target_id,qq.team_id,qi.created_at FROM gateway_eval_queue_items qi JOIN gateway_eval_queues qq ON qq.id=qi.queue_id
 WHERE ($1='' OR qi.queue_id=$1) AND ($2::text[] IS NULL OR qq.team_id = ANY($2) OR EXISTS(SELECT 1 FROM gateway_teams t WHERE t.id=qq.team_id AND `+recordedForReader("t.id", "t.organization_id", "$2")+`)) AND qq.deleted_at IS NULL AND qi.target_type IN('trace','span','request','session') AND `+queueItemCurrent+`
 ORDER BY qi.created_at DESC LIMIT $5)
SELECT trace_id,(SELECT count(*) FROM items) FROM (
 SELECT split_part(target_id,'/',1) AS trace_id,created_at FROM items WHERE target_type IN('trace','span')
 UNION ALL SELECT ue.trace_id,i.created_at FROM items i JOIN gateway_usage_events ue ON ue.request_id=i.target_id AND ue.team=i.team_id WHERE i.target_type='request' AND coalesce(ue.trace_id,'')<>''
 UNION ALL SELECT ue.trace_id,i.created_at FROM items i JOIN gateway_usage_events ue ON ue.session_id=i.target_id AND ue.team=i.team_id WHERE i.target_type='session' AND ue.occurred_at>=$3 AND ue.occurred_at<$4 AND coalesce(ue.trace_id,'')<>''
) t WHERE trace_id<>'' GROUP BY trace_id ORDER BY max(created_at) DESC,trace_id LIMIT $5`, queue, teams, from, to, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := []string{}
	truncated := false
	for rows.Next() {
		var id string
		var items int
		if err := rows.Scan(&id, &items); err != nil {
			return nil, false, err
		}
		truncated = truncated || items > limit
		out = append(out, id)
	}
	if len(out) > limit {
		out, truncated = out[:limit], true
	}
	return out, truncated, rows.Err()
}
