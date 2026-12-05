package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Replay and configuration reconstruction. Two small tables in
// the transactional database: the replays an operator asked for, linked
// both ways to the request they replay, and one row per configuration
// fingerprint the gateway ran with, holding a hash per section so a later
// reader can name what changed without the configuration being copied.

// migrateTraceReconstruction (v210): both tables are new and empty. The
// origin of a stored span gains replay, as the request log's already has,
// on the live table and on the copy kept past retention;
// the wider check is added NOT VALID, so no partition is read under the
// lock (every existing row passes the narrower one it replaces).
func migrateTraceReconstruction(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=210)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_request_replays(
 replay_request_id TEXT NOT NULL CHECK(char_length(replay_request_id) BETWEEN 1 AND 256),
 team_id TEXT NOT NULL CHECK(char_length(team_id)<=256),
 organization_id TEXT NOT NULL DEFAULT '' CHECK(char_length(organization_id)<=256),
 original_request_id TEXT NOT NULL CHECK(char_length(original_request_id) BETWEEN 1 AND 256),
 original_trace_id TEXT NOT NULL DEFAULT '' CHECK(char_length(original_trace_id)<=32),
 replay_trace_id TEXT NOT NULL DEFAULT '' CHECK(char_length(replay_trace_id)<=32),
 actor TEXT NOT NULL CHECK(char_length(actor)<=256),
 status INTEGER NOT NULL DEFAULT 0,
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(team_id,replay_request_id));
CREATE INDEX gateway_request_replays_original_idx ON gateway_request_replays(team_id,original_request_id,created_at);
CREATE TABLE gateway_config_fingerprints(
 fingerprint TEXT PRIMARY KEY CHECK(fingerprint ~ '^[0-9a-f]{16}$'),
 version BIGINT NOT NULL,
 sections JSONB NOT NULL CHECK(jsonb_typeof(sections)='object' AND octet_length(sections::text)<=1048576),
 first_seen TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
ALTER TABLE gateway_spans DROP CONSTRAINT gateway_spans_origin_check;
ALTER TABLE gateway_spans ADD CONSTRAINT gateway_spans_origin_check CHECK(origin IN('app','evaluation','experiment','playground','helper','shadow','replay')) NOT VALID;
ALTER TABLE gateway_spans_retained DROP CONSTRAINT gateway_spans_retained_origin_check;
ALTER TABLE gateway_spans_retained ADD CONSTRAINT gateway_spans_retained_origin_check CHECK(origin IN('app','evaluation','experiment','playground','helper','shadow','replay')) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(210)`)
	return err
}

// RequestReplay is one replay of a stored request.
type RequestReplay struct {
	ReplayRequestID   string    `json:"replay_request_id"`
	TeamID            string    `json:"team_id"`
	OrganizationID    string    `json:"-"`
	OriginalRequestID string    `json:"original_request_id"`
	OriginalTraceID   string    `json:"original_trace_id,omitempty"`
	ReplayTraceID     string    `json:"replay_trace_id,omitempty"`
	Actor             string    `json:"actor"`
	Status            int       `json:"status"`
	CreatedAt         time.Time `json:"created_at"`
}

// InsertReplay records a replay and its audit entry in one transaction.
func (s *Store) InsertReplay(ctx context.Context, r RequestReplay, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_request_replays(replay_request_id,team_id,organization_id,original_request_id,original_trace_id,replay_trace_id,actor,status) VALUES($1,$2,$3,$4,$5,$6,$7,$8)
 ON CONFLICT(team_id,replay_request_id) DO NOTHING`, r.ReplayRequestID, r.TeamID, r.OrganizationID, r.OriginalRequestID, r.OriginalTraceID, r.ReplayTraceID, r.Actor, r.Status); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES('request.replay',$1,$2,$3)`, "request:"+r.OriginalRequestID+" team:"+r.TeamID+" replay:"+r.ReplayRequestID, r.Actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ReplayLinks lists, in the reader's teams (nil: every team), the replays
// of the given requests and the replays those requests themselves are.
func (s *Store) ReplayLinks(ctx context.Context, teams, requestIDs []string) ([]RequestReplay, error) {
	out := []RequestReplay{}
	if len(requestIDs) == 0 || teams != nil && len(teams) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT replay_request_id,team_id,original_request_id,original_trace_id,replay_trace_id,actor,status,created_at FROM gateway_request_replays
 WHERE (original_request_id=ANY($1::text[]) OR replay_request_id=ANY($1::text[])) AND `+teamScopeRows("team_id", "organization_id", "$2")+` ORDER BY created_at LIMIT 100`, requestIDs, teams)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r RequestReplay
		if err := rows.Scan(&r.ReplayRequestID, &r.TeamID, &r.OriginalRequestID, &r.OriginalTraceID, &r.ReplayTraceID, &r.Actor, &r.Status, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RequestTraceNear is the trace of the request log row of a request ID in
// a team nearest to a time: the request a captured record belongs to when
// the team used the ID more than once. Empty when the log has no such row.
func (s *Store) RequestTraceNear(ctx context.Context, requestID, team string, at time.Time) (string, error) {
	var trace string
	err := s.pool.QueryRow(ctx, `SELECT coalesce(trace_id,'') FROM gateway_usage_events WHERE request_id=$1 AND team=$2 ORDER BY abs(extract(epoch FROM occurred_at-$3::timestamptz)),occurred_at DESC LIMIT 1`, requestID, team, at).Scan(&trace)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return trace, err
}

// ContentCaptureTeams lists the teams, among the reader's, that hold a live
// captured record of a request ID: at most three, which is enough to tell
// one team from several.
func (s *Store) ContentCaptureTeams(ctx context.Context, f ContentCaptureFilter) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT team_id FROM gateway_content_captures WHERE `+contentScope+` AND request_id=$3 AND ($4='' OR team_id=$4) ORDER BY team_id LIMIT 3`, f.All, teamsArg(f.Teams), f.RequestID, f.Team)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var team string
		if err := rows.Scan(&team); err != nil {
			return nil, err
		}
		out = append(out, team)
	}
	return out, rows.Err()
}

// PutConfigFingerprint keeps the section hashes of a configuration the
// gateway ran with; the first writer of a fingerprint wins.
func (s *Store) PutConfigFingerprint(ctx context.Context, fingerprint string, version int64, sections map[string]string) error {
	body, err := json.Marshal(sections)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO gateway_config_fingerprints(fingerprint,version,sections) VALUES($1,$2,$3) ON CONFLICT(fingerprint) DO NOTHING`, fingerprint, version, body)
	return err
}

// ConfigFingerprint reads a kept fingerprint; found is false for one the
// gateway never stored.
func (s *Store) ConfigFingerprint(ctx context.Context, fingerprint string) (sections map[string]string, version int64, firstSeen time.Time, found bool, err error) {
	var body []byte
	err = s.pool.QueryRow(ctx, `SELECT version,sections,first_seen FROM gateway_config_fingerprints WHERE fingerprint=$1`, fingerprint).Scan(&version, &body, &firstSeen)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, time.Time{}, false, nil
	}
	if err != nil {
		return nil, 0, time.Time{}, false, err
	}
	if err = json.Unmarshal(body, &sections); err != nil {
		return nil, 0, time.Time{}, false, err
	}
	return sections, version, firstSeen, true, nil
}
