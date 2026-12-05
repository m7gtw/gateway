package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// v72: what each request saved. cache_kind marks a response
// served by the gateway cache, with the tokens of the stored answer it
// avoided; cached_input_tokens are the provider's own prompt-cache reads;
// auto_route and auto_route_baseline say which routed alias was asked for
// and the most expensive candidate the key could have used.
func migrateUsageSavings(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=72)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_usage_events ADD COLUMN cache_kind TEXT CHECK(cache_kind IN('exact','semantic')),ADD COLUMN avoided_input_tokens BIGINT CHECK(avoided_input_tokens>=0),ADD COLUMN avoided_output_tokens BIGINT CHECK(avoided_output_tokens>=0),ADD COLUMN cached_input_tokens BIGINT CHECK(cached_input_tokens>=0),ADD COLUMN auto_route TEXT CHECK(char_length(auto_route) BETWEEN 1 AND 200),ADD COLUMN auto_route_baseline TEXT CHECK(char_length(auto_route_baseline) BETWEEN 1 AND 200);
CREATE INDEX gateway_usage_events_key_savings_idx ON gateway_usage_events(key_id,occurred_at) WHERE cache_kind IS NOT NULL OR cached_input_tokens>0 OR auto_route IS NOT NULL;
INSERT INTO gateway_schema_migrations(version) VALUES(72)`)
	return e
}

// migrateAutoRouteDecision (v230) records beside auto_route what the
// router decided: the route or tier it served, why, and what the turn did
// to the provider's prompt cache within its session. The CHECKs are added
// NOT VALID: existing rows hold NULL, which they accept, and the table is
// not scanned under the lock. No index: the columns are read with the key
// and time predicates the savings reports already have.
func migrateAutoRouteDecision(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=230)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_usage_events ADD COLUMN IF NOT EXISTS auto_route_choice TEXT, ADD COLUMN IF NOT EXISTS auto_route_reason TEXT, ADD COLUMN IF NOT EXISTS auto_route_transition TEXT;
ALTER TABLE gateway_usage_events ADD CONSTRAINT gateway_usage_events_auto_route_decision_check CHECK((auto_route_choice IS NULL OR char_length(auto_route_choice) BETWEEN 1 AND 200) AND (auto_route_reason IS NULL OR char_length(auto_route_reason) BETWEEN 1 AND 64) AND (auto_route_transition IS NULL OR auto_route_transition IN ('first','kept','switched','back'))) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(230)`)
	return e
}

// SavingsRow aggregates one key's saving events per UTC day and model.
type SavingsRow struct {
	// KeyID is set by GatewaySavings, which spans every key.
	KeyID               string
	Day                 time.Time
	Model               string
	CacheKind           string
	AutoRoute           string
	Baseline            string
	Requests            int64
	InputTokens         int64
	OutputTokens        int64
	CachedInputTokens   int64
	AvoidedInputTokens  int64
	AvoidedOutputTokens int64
}

// teamFilter is the reader's Team filter (teamPredicate): empty for a
// gateway-wide reader, the key's team for a reader of that team (its rows
// of its current organization), or RecordedTeamFilter for an organization
// administrator reading what the team recorded in its organization. A key
// follows its team to another organization; what it saved there is not
// this reader's.
func (s *Store) KeySavings(ctx context.Context, keyID, teamFilter string, from, to time.Time) ([]SavingsRow, error) {
	rows, err := s.pool.Query(ctx, `SELECT date_trunc('day',occurred_at AT TIME ZONE 'UTC'),model,COALESCE(cache_kind,''),COALESCE(auto_route,''),COALESCE(auto_route_baseline,''),count(*),COALESCE(sum(input_tokens),0),COALESCE(sum(output_tokens),0),COALESCE(sum(cached_input_tokens),0),COALESCE(sum(avoided_input_tokens),0),COALESCE(sum(avoided_output_tokens),0)
FROM gateway_usage_events WHERE key_id=$1 AND occurred_at>=$2 AND occurred_at<$3 AND status BETWEEN 200 AND 299 AND coalesce(error_code,'') NOT IN ('stream_interrupted','stream_aborted','client_closed_stream') AND (cache_kind IS NOT NULL OR cached_input_tokens>0 OR auto_route IS NOT NULL) AND `+teamPredicate("team", "organization_id", "$4")+`
GROUP BY 1,2,3,4,5 ORDER BY 1,2`, keyID, from, to, teamFilter)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SavingsRow{}
	for rows.Next() {
		var r SavingsRow
		if err := rows.Scan(&r.Day, &r.Model, &r.CacheKind, &r.AutoRoute, &r.Baseline, &r.Requests, &r.InputTokens, &r.OutputTokens, &r.CachedInputTokens, &r.AvoidedInputTokens, &r.AvoidedOutputTokens); err != nil {
			return nil, err
		}
		r.Day = r.Day.UTC()
		out = append(out, r)
	}
	return out, rows.Err()
}

// RoutedTurn is one auto-routed request of a key, in session order.
type RoutedTurn struct {
	At                time.Time
	SessionID         string
	AutoRoute         string
	Baseline          string
	Model             string
	InputTokens       int64
	OutputTokens      int64
	CachedInputTokens *int64
}

const routedTurnLimit = 20000

// KeyRoutedTurns returns at most 20000 auto-routed turns and whether more
// existed, so a report says when it is a sample.
func (s *Store) KeyRoutedTurns(ctx context.Context, keyID, teamFilter string, from, to time.Time) ([]RoutedTurn, bool, error) {
	rows, err := s.pool.Query(ctx, `SELECT occurred_at,COALESCE(session_id,''),auto_route,COALESCE(auto_route_baseline,''),model,COALESCE(input_tokens,0),COALESCE(output_tokens,0),cached_input_tokens
FROM gateway_usage_events WHERE key_id=$1 AND occurred_at>=$2 AND occurred_at<$3 AND status BETWEEN 200 AND 299 AND coalesce(error_code,'') NOT IN ('stream_interrupted','stream_aborted','client_closed_stream') AND auto_route IS NOT NULL AND `+teamPredicate("team", "organization_id", "$5")+`
ORDER BY occurred_at,id LIMIT $4`, keyID, from, to, routedTurnLimit+1, teamFilter)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := []RoutedTurn{}
	for rows.Next() {
		var t RoutedTurn
		if err := rows.Scan(&t.At, &t.SessionID, &t.AutoRoute, &t.Baseline, &t.Model, &t.InputTokens, &t.OutputTokens, &t.CachedInputTokens); err != nil {
			return nil, false, err
		}
		out = append(out, t)
	}
	if len(out) > routedTurnLimit {
		return out[:routedTurnLimit], true, rows.Err()
	}
	return out, false, rows.Err()
}

// GatewaySavingsReport holds the panel's two aggregations. Days
// has no key dimension, so its size depends on days and aliases, not on how
// many keys exist; Keys has no day dimension and feeds the ranking. Each is
// bounded, and Truncated says when a bound cut rows: a report is never
// silently partial.
type GatewaySavingsReport struct {
	Days      []SavingsRow
	Keys      []SavingsRow
	Truncated bool
}

// gatewaySavingsRowLimit bounds each aggregation of GatewaySavings.
var gatewaySavingsRowLimit = 20000

const gatewaySavingsFilter = `FROM gateway_usage_events WHERE ($1='' OR team=$1) AND occurred_at>=$2 AND occurred_at<$3 AND status BETWEEN 200 AND 299 AND coalesce(error_code,'') NOT IN ('stream_interrupted','stream_aborted','client_closed_stream') AND (cache_kind IS NOT NULL OR cached_input_tokens>0 OR auto_route IS NOT NULL)`
const savingsSums = `count(*),COALESCE(sum(input_tokens),0),COALESCE(sum(output_tokens),0),COALESCE(sum(cached_input_tokens),0),COALESCE(sum(avoided_input_tokens),0),COALESCE(sum(avoided_output_tokens),0)`

// GatewaySavings is KeySavings across every key, or one team's keys. It used
// to group by key and day together under a fixed LIMIT, which cut the totals
// short without saying so once keys × days × models passed the limit.
func (s *Store) GatewaySavings(ctx context.Context, team string, from, to time.Time) (GatewaySavingsReport, error) {
	out := GatewaySavingsReport{Days: []SavingsRow{}, Keys: []SavingsRow{}}
	read := func(sql string, withKey, withDay bool) ([]SavingsRow, bool, error) {
		rows, err := s.pool.Query(ctx, sql, team, from, to, gatewaySavingsRowLimit+1)
		if err != nil {
			return nil, false, err
		}
		defer rows.Close()
		items := []SavingsRow{}
		for rows.Next() {
			var r SavingsRow
			dest := []any{}
			if withKey {
				dest = append(dest, &r.KeyID)
			}
			if withDay {
				dest = append(dest, &r.Day)
			}
			dest = append(dest, &r.Model, &r.CacheKind, &r.AutoRoute, &r.Baseline, &r.Requests, &r.InputTokens, &r.OutputTokens, &r.CachedInputTokens, &r.AvoidedInputTokens, &r.AvoidedOutputTokens)
			if err := rows.Scan(dest...); err != nil {
				return nil, false, err
			}
			r.Day = r.Day.UTC()
			items = append(items, r)
		}
		if err := rows.Err(); err != nil {
			return nil, false, err
		}
		if len(items) > gatewaySavingsRowLimit {
			return items[:gatewaySavingsRowLimit], true, nil
		}
		return items, false, nil
	}
	days, cutDays, err := read(`SELECT date_trunc('day',occurred_at AT TIME ZONE 'UTC'),model,COALESCE(cache_kind,''),COALESCE(auto_route,''),COALESCE(auto_route_baseline,''),`+savingsSums+`
`+gatewaySavingsFilter+`
GROUP BY 1,2,3,4,5 ORDER BY 1,2,3,4,5 LIMIT $4`, false, true)
	if err != nil {
		return out, err
	}
	keys, cutKeys, err := read(`SELECT key_id,model,COALESCE(cache_kind,''),COALESCE(auto_route,''),COALESCE(auto_route_baseline,''),`+savingsSums+`
`+gatewaySavingsFilter+`
GROUP BY 1,2,3,4,5 ORDER BY 1,2,3,4,5 LIMIT $4`, true, false)
	if err != nil {
		return out, err
	}
	out.Days, out.Keys, out.Truncated = days, keys, cutDays || cutKeys
	return out, nil
}
