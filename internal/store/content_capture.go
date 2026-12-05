package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Content capture: request and response bodies a team's policy asked
// to keep for audit. Rows hold only the encrypted envelope and metadata; the
// plaintext never reaches this package. Each read and each deletion writes a
// control audit row in the same transaction.

var (
	ErrContentCaptureNotFound = errors.New("content capture not found")
	ErrContentReaderNotFound  = errors.New("content reader grant not found")
	ErrContentPolicyNotFound  = errors.New("content capture policy override not found")
)

// ContentCapture is one stored record. WrappedKey and Ciphertext are the
// envelope: a per-record data key wrapped by the content key named by KeyRef,
// and the content sealed by that data key.
type ContentCapture struct {
	ID string `json:"id"`
	// Organization is the one the request was admitted under,
	// written with the capture and never shown; empty records none.
	Organization      string    `json:"-"`
	RequestID         string    `json:"request_id"`
	TeamID            string    `json:"team_id"`
	KeyID             string    `json:"key_id"`
	Model             string    `json:"model"`
	Operation         string    `json:"operation"`
	Status            int       `json:"status"`
	Captured          string    `json:"captured"`
	Stream            bool      `json:"stream"`
	RequestBytes      int       `json:"request_bytes"`
	ResponseBytes     int       `json:"response_bytes"`
	RequestTruncated  bool      `json:"request_truncated"`
	ResponseTruncated bool      `json:"response_truncated"`
	OutputBlocked     bool      `json:"output_blocked"`
	KeyRef            string    `json:"key_ref"`
	WrappedKey        []byte    `json:"-"`
	Ciphertext        []byte    `json:"-"`
	OccurredAt        time.Time `json:"occurred_at"`
	CreatedAt         time.Time `json:"created_at"`
	ExpiresAt         time.Time `json:"expires_at"`
	// RequestView and Purposes (migration 206) say which copies
	// of the request the record keeps (received, sent, both or none) and who may
	// use it (audit, evaluation). Both are empty on a record written
	// before, or with content_capture_evaluation off: the request as
	// received, for audit. SentBytes and SentTruncated describe the sent
	// copy, as RequestBytes and RequestTruncated describe the received one.
	RequestView   string   `json:"request_view"`
	Purposes      []string `json:"purposes"`
	SentBytes     int      `json:"sent_bytes"`
	SentTruncated bool     `json:"sent_truncated"`
	// EvaluationExpiresAt ends the evaluation purpose of the record before
	// the record itself expires (the policy's evaluation.retention_days);
	// nil is the record's own expiry.
	EvaluationExpiresAt *time.Time `json:"evaluation_expires_at,omitempty"`
	// MediaCount and MediaBytes (migration 208) say what the
	// record keeps in the media store; ReasoningBytes and
	// ReasoningTruncated describe the reasoning part. They are counters for
	// lists and filters: the encrypted document says what the record holds.
	MediaCount         int   `json:"media_count"`
	MediaBytes         int64 `json:"media_bytes"`
	ReasoningBytes     int   `json:"reasoning_bytes"`
	ReasoningTruncated bool  `json:"reasoning_truncated"`
}

// EvaluationUntil is when evaluation stops reading the record.
func (c ContentCapture) EvaluationUntil() time.Time {
	if c.EvaluationExpiresAt != nil {
		return *c.EvaluationExpiresAt
	}
	return c.ExpiresAt
}

// ForEvaluation reports whether judges and reviewers may read the record.
func (c ContentCapture) ForEvaluation() bool {
	for _, p := range c.Purposes {
		if p == config.ContentPurposeEvaluation {
			return true
		}
	}
	return false
}

// ContentPolicyOverride is a console-managed team policy.
type ContentPolicyOverride struct {
	Policy    config.ContentCapturePolicy
	UpdatedBy string
	UpdatedAt time.Time
}

// ContentReader is an explicit grant to read captured content of some teams
// (AllTeams for every team).
type ContentReader struct {
	UserID    string    `json:"user_id"`
	AllTeams  bool      `json:"all_teams"`
	Teams     []string  `json:"teams"`
	GrantedBy string    `json:"granted_by"`
	GrantedAt time.Time `json:"granted_at"`
}

// ContentCaptureFilter scopes reads and deletions. All or Teams bounds the
// rows a reader may see; an empty Teams with All false matches nothing.
type ContentCaptureFilter struct {
	ID        string
	RequestID string
	Team      string
	Before    time.Time
	All       bool
	Teams     []string
	Limit     int
}

// v112: encrypted content captures, console policy overrides and
// explicit reader grants. A grant goes with its user: deleting the console
// user removes it.
func migrateContentCapture(ctx context.Context, tx pgx.Tx) error {
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_content_captures(
id TEXT PRIMARY KEY CHECK(id ~ '^cc_[0-9a-f]{32}$'),
request_id TEXT NOT NULL CHECK(char_length(request_id) BETWEEN 1 AND 128),
team_id TEXT NOT NULL,
key_id TEXT NOT NULL,
model TEXT NOT NULL,
operation TEXT NOT NULL,
status INT NOT NULL,
captured TEXT NOT NULL CHECK(captured IN ('request','response','both')),
stream BOOLEAN NOT NULL,
request_bytes INT NOT NULL CHECK(request_bytes>=0),
response_bytes INT NOT NULL CHECK(response_bytes>=0),
request_truncated BOOLEAN NOT NULL,
response_truncated BOOLEAN NOT NULL,
output_blocked BOOLEAN NOT NULL,
key_ref TEXT NOT NULL CHECK(key_ref ~ '^[0-9a-f]{16}$'),
wrapped_key BYTEA NOT NULL,
ciphertext BYTEA NOT NULL,
occurred_at TIMESTAMPTZ NOT NULL,
created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
expires_at TIMESTAMPTZ NOT NULL);
CREATE INDEX gateway_content_captures_request_idx ON gateway_content_captures(request_id);
CREATE INDEX gateway_content_captures_team_idx ON gateway_content_captures(team_id,occurred_at DESC);
CREATE INDEX gateway_content_captures_expiry_idx ON gateway_content_captures(expires_at);
CREATE TABLE gateway_content_capture_policies(team_id TEXT PRIMARY KEY,policy JSONB NOT NULL,updated_by TEXT NOT NULL,updated_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE TABLE gateway_content_capture_readers(user_id TEXT PRIMARY KEY REFERENCES gateway_console_users(id) ON DELETE CASCADE,all_teams BOOLEAN NOT NULL,teams TEXT[] NOT NULL DEFAULT '{}',granted_by TEXT NOT NULL,granted_at TIMESTAMPTZ NOT NULL DEFAULT now(),CHECK(all_teams OR cardinality(teams)>0));
INSERT INTO gateway_schema_migrations(version) VALUES(112)`)
	return e
}

func contentAudit(ctx context.Context, tx pgx.Tx, action, target, requestID string, n int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,$2,$3,$4,$5)`, action, target, auditActor(ctx), requestID, n)
	return err
}

// InsertContentCapture stores one encrypted record.
// InsertContentCapture writes a record, or completes the request side a
// request wrote before its send: the same ID, request and team.
func (s *Store) InsertContentCapture(ctx context.Context, c ContentCapture) error {
	return insertContentCapture(ctx, s.pool, c)
}

// contentExec is the pool or a transaction.
type contentExec interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func insertContentCapture(ctx context.Context, db contentExec, c ContentCapture) error {
	purposes := c.Purposes
	if purposes == nil {
		purposes = []string{}
	}
	_, err := db.Exec(ctx, `INSERT INTO gateway_content_captures(id,request_id,team_id,key_id,model,operation,status,captured,stream,request_bytes,response_bytes,request_truncated,response_truncated,output_blocked,key_ref,wrapped_key,ciphertext,occurred_at,expires_at,request_view,purposes,sent_bytes,sent_truncated,evaluation_expires_at,media_count,media_bytes,reasoning_bytes,reasoning_truncated,organization_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,NULLIF($29,''))
 ON CONFLICT(id) DO UPDATE SET key_id=EXCLUDED.key_id,model=EXCLUDED.model,operation=EXCLUDED.operation,status=EXCLUDED.status,captured=EXCLUDED.captured,stream=EXCLUDED.stream,request_bytes=EXCLUDED.request_bytes,response_bytes=EXCLUDED.response_bytes,request_truncated=EXCLUDED.request_truncated,response_truncated=EXCLUDED.response_truncated,output_blocked=EXCLUDED.output_blocked,key_ref=EXCLUDED.key_ref,wrapped_key=EXCLUDED.wrapped_key,ciphertext=EXCLUDED.ciphertext,occurred_at=EXCLUDED.occurred_at,expires_at=EXCLUDED.expires_at,request_view=EXCLUDED.request_view,purposes=EXCLUDED.purposes,sent_bytes=EXCLUDED.sent_bytes,sent_truncated=EXCLUDED.sent_truncated,evaluation_expires_at=EXCLUDED.evaluation_expires_at,media_count=EXCLUDED.media_count,media_bytes=EXCLUDED.media_bytes,reasoning_bytes=EXCLUDED.reasoning_bytes,reasoning_truncated=EXCLUDED.reasoning_truncated
 WHERE gateway_content_captures.request_id=EXCLUDED.request_id AND gateway_content_captures.team_id=EXCLUDED.team_id`,
		c.ID, c.RequestID, c.TeamID, c.KeyID, c.Model, c.Operation, c.Status, c.Captured, c.Stream, c.RequestBytes, c.ResponseBytes, c.RequestTruncated, c.ResponseTruncated, c.OutputBlocked, c.KeyRef, c.WrappedKey, c.Ciphertext, c.OccurredAt, c.ExpiresAt,
		c.RequestView, purposes, c.SentBytes, c.SentTruncated, c.EvaluationExpiresAt, c.MediaCount, c.MediaBytes, c.ReasoningBytes, c.ReasoningTruncated, c.Organization)
	return err
}

// contentColumns ends with the five columns of migration 206 and the four
// of migration 208; a reader that adds the envelope appends it after them.
const contentColumns = `id,request_id,team_id,key_id,model,operation,status,captured,stream,request_bytes,response_bytes,request_truncated,response_truncated,output_blocked,key_ref,occurred_at,created_at,expires_at,request_view,purposes,sent_bytes,sent_truncated,evaluation_expires_at,media_count,media_bytes,reasoning_bytes,reasoning_truncated`

// A capture records no organization: a scoped reader's captures are those
// whose request ran in the team's current organization, by the request log.
var contentScope = `($1 OR ` + requestRows("gateway_content_captures.team_id", "gateway_content_captures.request_id", "gateway_content_captures.occurred_at", "gateway_content_captures.organization_id", "$2") + `) AND expires_at > now()`

func scanContent(row pgx.Row, envelope bool) (ContentCapture, error) {
	var c ContentCapture
	dest := []any{&c.ID, &c.RequestID, &c.TeamID, &c.KeyID, &c.Model, &c.Operation, &c.Status, &c.Captured, &c.Stream, &c.RequestBytes, &c.ResponseBytes, &c.RequestTruncated, &c.ResponseTruncated, &c.OutputBlocked, &c.KeyRef, &c.OccurredAt, &c.CreatedAt, &c.ExpiresAt, &c.RequestView, &c.Purposes, &c.SentBytes, &c.SentTruncated, &c.EvaluationExpiresAt, &c.MediaCount, &c.MediaBytes, &c.ReasoningBytes, &c.ReasoningTruncated}
	if envelope {
		dest = append(dest, &c.WrappedKey, &c.Ciphertext)
	}
	err := row.Scan(dest...)
	return c, err
}

// ListContentCaptures returns metadata only, newest first, within the
// reader's teams. Expired rows awaiting the purge are already invisible.
func (s *Store) ListContentCaptures(ctx context.Context, f ContentCaptureFilter) ([]ContentCapture, error) {
	if f.Limit < 1 || f.Limit > 200 {
		f.Limit = 50
	}
	rows, err := s.pool.Query(ctx, `SELECT `+contentColumns+` FROM gateway_content_captures WHERE `+contentScope+` AND ($3='' OR request_id=$3) AND ($4='' OR team_id=$4) ORDER BY occurred_at DESC,id DESC LIMIT $5`, f.All, teamsArg(f.Teams), f.RequestID, f.Team, f.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ContentCapture{}
	for rows.Next() {
		c, err := scanContent(rows, false)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// RevealContentCapture returns the envelope of one record within the
// reader's teams and, in the same transaction, audits the read: no content
// leaves storage without its audit row committed first.
//
// view says what the reader is shown of the record's team (the ladder's
// answer for the team as stored, asked once the row is read); an empty
// answer refuses the read: nothing is returned and no row is written.
func (s *Store) RevealContentCapture(ctx context.Context, f ContentCaptureFilter, requestID string, view func(team string) string) (ContentCapture, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ContentCapture{}, err
	}
	defer tx.Rollback(ctx)
	c, err := scanContent(tx.QueryRow(ctx, `SELECT `+contentColumns+`,wrapped_key,ciphertext FROM gateway_content_captures WHERE `+contentScope+` AND id=$3 FOR SHARE`, f.All, teamsArg(f.Teams), f.ID), true)
	if errors.Is(err, pgx.ErrNoRows) {
		return ContentCapture{}, ErrContentCaptureNotFound
	}
	if err != nil {
		return ContentCapture{}, err
	}
	// The request ID may come from the client and repeat across records and
	// teams: the audit target names the record, its request and its team.
	shown := view(c.TeamID)
	if shown == "" {
		return ContentCapture{}, ErrContentCaptureNotFound
	}
	if err = contentAudit(ctx, tx, "content_capture.read", "capture:"+c.ID+" request:"+c.RequestID+" team:"+c.TeamID+" view:"+shown, requestID, 0); err != nil {
		return ContentCapture{}, err
	}
	return c, tx.Commit(ctx)
}

// SearchContentCaptures returns the envelopes of the newest records of a
// time range within the reader's teams, at most f.Limit, for a text search.
// The read is audited in the same transaction, once for the
// search: which teams, how many records. The phrase is never stored.
func (s *Store) SearchContentCaptures(ctx context.Context, f ContentCaptureFilter, from, to time.Time, requestID string) ([]ContentCapture, error) {
	if f.Limit < 1 {
		return []ContentCapture{}, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT `+contentColumns+`,wrapped_key,ciphertext FROM gateway_content_captures WHERE `+contentScope+` AND occurred_at >= $3 AND occurred_at < $4 ORDER BY occurred_at DESC,id DESC LIMIT $5`, f.All, teamsArg(f.Teams), from, to, f.Limit)
	if err != nil {
		return nil, err
	}
	out := []ContentCapture{}
	for rows.Next() {
		c, err := scanContent(rows, true)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}
	scope := "teams:all"
	if !f.All {
		scope = "teams:" + strings.Join(f.Teams, ",")
		if len(scope) > 400 {
			scope = fmt.Sprintf("teams:%d", len(f.Teams))
		}
	}
	if err = contentAudit(ctx, tx, "content_capture.search", scope+" view:sent", requestID, int64(len(out))); err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}

// DeleteContentCaptures removes one record (ID) or the records of a team,
// optionally of one request and older than Before, and audits the count.
func (s *Store) DeleteContentCaptures(ctx context.Context, f ContentCaptureFilter, requestID string) (int64, error) {
	if f.ID == "" && f.Team == "" {
		return 0, errors.New("a deletion names a record or a team")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	before := f.Before
	if before.IsZero() {
		before = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_content_captures WHERE ($1='' OR id=$1) AND ($2='' OR team_id=$2) AND ($3='' OR request_id=$3) AND occurred_at < $4`, f.ID, f.Team, f.RequestID, before)
	if err != nil {
		return 0, err
	}
	n := tag.RowsAffected()
	if f.ID != "" && n == 0 {
		return 0, ErrContentCaptureNotFound
	}
	target := "capture:" + f.ID
	if f.ID == "" {
		target = "team:" + f.Team
		if f.RequestID != "" {
			target += " request:" + f.RequestID
		}
		if !f.Before.IsZero() {
			target += " before:" + f.Before.UTC().Format(time.RFC3339)
		}
	}
	if err = contentAudit(ctx, tx, "content_capture.delete", target, requestID, n); err != nil {
		return 0, err
	}
	return n, tx.Commit(ctx)
}

// contentPurgeBatch bounds one purge statement; a purge pass runs at most
// contentPurgeBatches of them, so a large backlog drains over several passes
// without one long lock.
const (
	contentPurgeBatch   = 1000
	contentPurgeBatches = 20
)

// PurgeContentCaptures deletes records past their retention, in batches,
// each with its audit row, and returns how many it removed and whether
// expired records remain for the next pass.
func (s *Store) PurgeContentCaptures(ctx context.Context) (int64, bool, error) {
	var total int64
	for i := 0; i < contentPurgeBatches; i++ {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return total, false, err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM gateway_content_captures WHERE id IN (SELECT id FROM gateway_content_captures WHERE expires_at<=now() ORDER BY expires_at LIMIT `+strconv.Itoa(contentPurgeBatch)+` FOR UPDATE SKIP LOCKED)`)
		if err != nil {
			tx.Rollback(ctx)
			return total, false, err
		}
		n := tag.RowsAffected()
		if n > 0 {
			if err = contentAudit(WithAuditActor(ctx, "retention"), tx, "content_capture.purge", "expired", "", n); err != nil {
				tx.Rollback(ctx)
				return total, false, err
			}
		}
		if err = tx.Commit(ctx); err != nil {
			return total, false, err
		}
		total += n
		if n < contentPurgeBatch {
			return total, false, nil
		}
	}
	return total, true, nil
}

// ContentPolicyOverrides lists the console-managed team policies.
func (s *Store) ContentPolicyOverrides(ctx context.Context) ([]ContentPolicyOverride, error) {
	rows, err := s.pool.Query(ctx, `SELECT policy,updated_by,updated_at FROM gateway_content_capture_policies ORDER BY team_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ContentPolicyOverride{}
	for rows.Next() {
		var raw []byte
		var o ContentPolicyOverride
		if err := rows.Scan(&raw, &o.UpdatedBy, &o.UpdatedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &o.Policy); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// PutContentPolicyOverride stores a validated team policy and audits it.
func (s *Store) PutContentPolicyOverride(ctx context.Context, p config.ContentCapturePolicy, requestID string) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Serialized with the fold of the evaluation capture policies,
	// which takes the same lock for the team.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('content_capture_policy:'||$1,0))`, p.Team); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_content_capture_policies(team_id,policy,updated_by) VALUES($1,$2,$3) ON CONFLICT(team_id) DO UPDATE SET policy=EXCLUDED.policy,updated_by=EXCLUDED.updated_by,updated_at=now()`, p.Team, raw, auditActor(ctx)); err != nil {
		return err
	}
	if err = contentAudit(ctx, tx, "content_capture.policy.set", p.Team, requestID, 0); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DeleteContentPolicyOverride removes a team's console policy, returning it
// to its YAML entry or to none.
func (s *Store) DeleteContentPolicyOverride(ctx context.Context, team, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_content_capture_policies WHERE team_id=$1`, team)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrContentPolicyNotFound
	}
	if err = contentAudit(ctx, tx, "content_capture.policy.delete", team, requestID, 0); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ContentReaders lists every grant.
func (s *Store) ContentReaders(ctx context.Context) ([]ContentReader, error) {
	rows, err := s.pool.Query(ctx, `SELECT user_id,all_teams,teams,granted_by,granted_at FROM gateway_content_capture_readers ORDER BY user_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ContentReader{}
	for rows.Next() {
		var g ContentReader
		if err := rows.Scan(&g.UserID, &g.AllTeams, &g.Teams, &g.GrantedBy, &g.GrantedAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// ContentReaderGrant reads the grant of one active console user. A disabled
// user has none, whatever the table says.
func (s *Store) ContentReaderGrant(ctx context.Context, userID string) (ContentReader, error) {
	var g ContentReader
	err := s.pool.QueryRow(ctx, `SELECT r.user_id,r.all_teams,r.teams,r.granted_by,r.granted_at FROM gateway_content_capture_readers r JOIN gateway_console_users u ON u.id=r.user_id WHERE r.user_id=$1 AND u.disabled_at IS NULL`, userID).Scan(&g.UserID, &g.AllTeams, &g.Teams, &g.GrantedBy, &g.GrantedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ContentReader{}, ErrContentReaderNotFound
	}
	return g, err
}

// PutContentReader grants (or replaces) a user's read scope and audits it.
// The user must exist and be active.
func (s *Store) PutContentReader(ctx context.Context, g ContentReader, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var active bool
	if err = tx.QueryRow(ctx, `SELECT disabled_at IS NULL FROM gateway_console_users WHERE id=$1 FOR SHARE`, g.UserID).Scan(&active); errors.Is(err, pgx.ErrNoRows) || err == nil && !active {
		return ErrConsoleUserNotFound
	} else if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_content_capture_readers(user_id,all_teams,teams,granted_by) VALUES($1,$2,$3,$4) ON CONFLICT(user_id) DO UPDATE SET all_teams=EXCLUDED.all_teams,teams=EXCLUDED.teams,granted_by=EXCLUDED.granted_by,granted_at=now()`, g.UserID, g.AllTeams, teamsArg(g.Teams), auditActor(ctx)); err != nil {
		return err
	}
	if err = contentAudit(ctx, tx, "content_capture.reader.grant", g.UserID, requestID, 0); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DeleteContentReader revokes a grant and audits it.
func (s *Store) DeleteContentReader(ctx context.Context, userID, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_content_capture_readers WHERE user_id=$1`, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrContentReaderNotFound
	}
	if err = contentAudit(ctx, tx, "content_capture.reader.revoke", userID, requestID, 0); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
