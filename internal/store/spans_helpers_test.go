package store

import "context"

// TraceSummaryOf reads one team's summary of a trace (tests).
func (s *Store) TraceSummaryOf(ctx context.Context, team, traceID string) (TraceSummary, error) {
	return readTraceSummary(ctx, s.pool, team, traceID, false)
}

// SessionSummaryOf reads one team's summary of a session (tests).
func (s *Store) SessionSummaryOf(ctx context.Context, team, sessionID string) (SpanSessionSummary, error) {
	var v SpanSessionSummary
	err := s.pool.QueryRow(ctx, `SELECT session_id,first_at,last_at,traces,requests,cost_state,cost_usd::text,tokens,coalesce(end_user,''),coalesce(parent_session_id,''),coalesce(first_trace_id,''),agents FROM gateway_session_org_summaries WHERE team_id=$1 AND session_id=$2`, team, sessionID).
		Scan(&v.SessionID, &v.FirstAt, &v.LastAt, &v.Traces, &v.Requests, &v.CostState, &v.CostUSD, &v.Tokens, &v.EndUser, &v.ParentSessionID, &v.FirstTraceID, &v.Agents)
	return v, err
}
