package store

import (
	"context"
	"time"
)

// SessionSummary aggregates the persisted requests of one client-declared
// session. Team scoping happens in SQL before aggregation.
type SessionSummary struct {
	SessionID    string     `json:"session_id"`
	Requests     int64      `json:"requests"`
	Errors       int64      `json:"errors"`
	FirstAt      *time.Time `json:"first_at,omitempty"`
	LastAt       *time.Time `json:"last_at,omitempty"`
	DurationMS   int64      `json:"duration_ms"`
	InputTokens  int64      `json:"input_tokens"`
	OutputTokens int64      `json:"output_tokens"`
	Models       []string   `json:"models"`
	Providers    []string   `json:"providers"`
	Keys         int64      `json:"keys"`
	EndUsers     []string   `json:"end_users"`
}

// sessionTeamScope: every team's requests for a reader who names no team,
// else the team's requests recorded in its current organization.
var sessionTeamScope = `($2='' OR (team=$2 AND ` + inOrganizationOf("organization_id", "$2") + `))`

func (s *Store) SessionSummary(ctx context.Context, sessionID, team string, from, to time.Time) (SessionSummary, error) {
	v := SessionSummary{SessionID: sessionID, Models: []string{}, Providers: []string{}, EndUsers: []string{}}
	err := s.pool.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE `+failedRow+`),min(occurred_at),max(occurred_at),COALESCE(sum(duration_ms),0),COALESCE(sum(input_tokens),0),COALESCE(sum(output_tokens),0),
		COALESCE((SELECT array_agg(DISTINCT m ORDER BY m) FROM (SELECT model AS m FROM gateway_usage_events WHERE session_id=$1 AND `+sessionTeamScope+` AND occurred_at>=$3 AND occurred_at<$4 AND model<>'' LIMIT 1000) mm),'{}'),
		COALESCE((SELECT array_agg(DISTINCT pv ORDER BY pv) FROM (SELECT provider AS pv FROM gateway_usage_events WHERE session_id=$1 AND `+sessionTeamScope+` AND occurred_at>=$3 AND occurred_at<$4 AND provider<>'' LIMIT 1000) pp),'{}'),
		count(DISTINCT key_id),
		COALESCE((SELECT array_agg(u ORDER BY u) FROM (SELECT DISTINCT end_user AS u FROM gateway_usage_events WHERE session_id=$1 AND `+sessionTeamScope+` AND occurred_at>=$3 AND occurred_at<$4 AND end_user IS NOT NULL ORDER BY 1 LIMIT 20) uu),'{}')
		FROM gateway_usage_events WHERE session_id=$1 AND `+sessionTeamScope+` AND occurred_at>=$3 AND occurred_at<$4`, sessionID, team, from, to).Scan(&v.Requests, &v.Errors, &v.FirstAt, &v.LastAt, &v.DurationMS, &v.InputTokens, &v.OutputTokens, &v.Models, &v.Providers, &v.Keys, &v.EndUsers)
	return v, err
}
