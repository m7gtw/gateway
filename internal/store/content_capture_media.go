package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// The media store of content capture (migration 208). Images and
// audio of a captured request or answer are kept as attachments in their
// own table, never inside the record's document and never on a span: the
// document keeps a reference, the size and a hash. An attachment is sealed
// under its record's data key, so the content key rotation rewraps one key
// per record and the media follows; it is deleted with its record (the
// retention purge, a deletion, an end of the team), by the foreign key.

// ErrContentMediaNotFound: no such attachment within the reader's teams.
var ErrContentMediaNotFound = errors.New("content media not found")

// ErrContentMediaTeamFull: the team's media bound is reached.
var ErrContentMediaTeamFull = errors.New("the team's captured media bound is reached")

// ContentMedia is one stored attachment. Ciphertext is sealed by the data
// key of the record CaptureID names. The identity columns repeat the
// record's, so the table is readable and erasable by team, organization,
// key and principal without a join.
type ContentMedia struct {
	ID             string    `json:"id"`
	CaptureID      string    `json:"capture_id"`
	RequestID      string    `json:"request_id"`
	TeamID         string    `json:"team_id"`
	OrganizationID string    `json:"organization_id,omitempty"`
	KeyID          string    `json:"key_id"`
	Principal      string    `json:"principal,omitempty"`
	Source         string    `json:"source"`
	Kind           string    `json:"kind"`
	ContentType    string    `json:"content_type"`
	Bytes          int       `json:"bytes"`
	Ciphertext     []byte    `json:"-"`
	CreatedAt      time.Time `json:"created_at"`
}

// migrateContentCaptureMedia (v208): the attachments table, what a record
// keeps beside its request and answer (media count and bytes, the size of
// the reasoning part) and the evaluator's opt-in to read reasoning. Columns
// with constant defaults: no table is rewritten and no row scanned.
func migrateContentCaptureMedia(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=208)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_content_captures
 ADD COLUMN IF NOT EXISTS media_count INT NOT NULL DEFAULT 0,
 ADD COLUMN IF NOT EXISTS media_bytes BIGINT NOT NULL DEFAULT 0,
 ADD COLUMN IF NOT EXISTS reasoning_bytes INT NOT NULL DEFAULT 0,
 ADD COLUMN IF NOT EXISTS reasoning_truncated BOOLEAN NOT NULL DEFAULT false;
CREATE TABLE IF NOT EXISTS gateway_content_media(
 id TEXT PRIMARY KEY CHECK(id ~ '^cm_[0-9a-f]{32}$'),
 capture_id TEXT NOT NULL REFERENCES gateway_content_captures(id) ON DELETE CASCADE,
 request_id TEXT NOT NULL,
 team_id TEXT NOT NULL,
 organization_id TEXT NOT NULL DEFAULT '',
 key_id TEXT NOT NULL,
 principal TEXT NOT NULL DEFAULT '',
 source TEXT NOT NULL CHECK(source IN('request','response')),
 kind TEXT NOT NULL CHECK(kind IN('image','audio')),
 content_type TEXT NOT NULL CHECK(char_length(content_type) BETWEEN 1 AND 128),
 bytes INT NOT NULL CHECK(bytes>0),
 ciphertext BYTEA NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE INDEX IF NOT EXISTS gateway_content_media_capture_idx ON gateway_content_media(capture_id);
CREATE INDEX IF NOT EXISTS gateway_content_media_team_idx ON gateway_content_media(team_id);
ALTER TABLE gateway_eval_evaluators ADD COLUMN IF NOT EXISTS include_reasoning BOOLEAN NOT NULL DEFAULT false;
INSERT INTO gateway_schema_migrations(version) VALUES(208)`)
	return e
}

// InsertContentCaptureMedia stores a record with its attachments in one
// transaction, under the team's media bound: when the team's stored media
// plus these would pass teamLimit, nothing is written and the answer is
// ErrContentMediaTeamFull, so the caller stores the record without media.
// The bound is checked under a per-team advisory lock, so two requests
// cannot both take the last room.
func (s *Store) InsertContentCaptureMedia(ctx context.Context, c ContentCapture, media []ContentMedia, teamLimit int64) error {
	if len(media) == 0 {
		return s.InsertContentCapture(ctx, c)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('content_media:'||$1,0))`, c.TeamID); err != nil {
		return err
	}
	var used, adding int64
	for _, m := range media {
		adding += int64(m.Bytes)
	}
	// Expired records awaiting the purge no longer count.
	if err = tx.QueryRow(ctx, `SELECT COALESCE(sum(m.bytes),0) FROM gateway_content_media m JOIN gateway_content_captures c ON c.id=m.capture_id WHERE m.team_id=$1 AND c.expires_at>now()`, c.TeamID).Scan(&used); err != nil {
		return err
	}
	if used+adding > teamLimit {
		return ErrContentMediaTeamFull
	}
	if err = insertContentCapture(ctx, tx, c); err != nil {
		return err
	}
	for _, m := range media {
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_content_media(id,capture_id,request_id,team_id,organization_id,key_id,principal,source,kind,content_type,bytes,ciphertext) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
			m.ID, c.ID, c.RequestID, c.TeamID, m.OrganizationID, c.KeyID, m.Principal, m.Source, m.Kind, m.ContentType, m.Bytes, m.Ciphertext); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// ContentMediaUsage is what a team's retained records keep in the media
// store.
type ContentMediaUsage struct {
	TeamID string `json:"team_id"`
	Items  int64  `json:"items"`
	Bytes  int64  `json:"bytes"`
}

// ContentMediaUsageByTeam sums the media of retained records, by team.
func (s *Store) ContentMediaUsageByTeam(ctx context.Context) ([]ContentMediaUsage, error) {
	rows, err := s.pool.Query(ctx, `SELECT m.team_id,count(*),COALESCE(sum(m.bytes),0) FROM gateway_content_media m JOIN gateway_content_captures c ON c.id=m.capture_id WHERE c.expires_at>now() GROUP BY m.team_id ORDER BY m.team_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ContentMediaUsage{}
	for rows.Next() {
		var u ContentMediaUsage
		if err := rows.Scan(&u.TeamID, &u.Items, &u.Bytes); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// RevealContentMedia returns one attachment and the envelope of its record,
// within the reader's teams, and audits the read in the same transaction:
// no media leaves storage without its audit row committed first. view is
// what the audit row says of the read.
func (s *Store) RevealContentMedia(ctx context.Context, f ContentCaptureFilter, mediaID, view, requestID string) (ContentCapture, ContentMedia, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ContentCapture{}, ContentMedia{}, err
	}
	defer tx.Rollback(ctx)
	c, err := scanContent(tx.QueryRow(ctx, `SELECT `+contentColumns+`,wrapped_key,ciphertext FROM gateway_content_captures WHERE `+contentScope+` AND id=$3 FOR SHARE`, f.All, teamsArg(f.Teams), f.ID), true)
	if errors.Is(err, pgx.ErrNoRows) {
		return ContentCapture{}, ContentMedia{}, ErrContentCaptureNotFound
	}
	if err != nil {
		return ContentCapture{}, ContentMedia{}, err
	}
	var m ContentMedia
	// The attachment is read by its record and its team as stored: an ID of
	// another record, or of another team's, finds nothing.
	err = tx.QueryRow(ctx, `SELECT id,capture_id,request_id,team_id,organization_id,key_id,principal,source,kind,content_type,bytes,ciphertext,created_at FROM gateway_content_media WHERE id=$1 AND capture_id=$2 AND team_id=$3`, mediaID, c.ID, c.TeamID).
		Scan(&m.ID, &m.CaptureID, &m.RequestID, &m.TeamID, &m.OrganizationID, &m.KeyID, &m.Principal, &m.Source, &m.Kind, &m.ContentType, &m.Bytes, &m.Ciphertext, &m.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ContentCapture{}, ContentMedia{}, ErrContentMediaNotFound
	}
	if err != nil {
		return ContentCapture{}, ContentMedia{}, err
	}
	if err = contentAudit(ctx, tx, "content_capture.media.read", "capture:"+c.ID+" media:"+m.ID+" request:"+c.RequestID+" team:"+c.TeamID+" view:"+view, requestID, 0); err != nil {
		return ContentCapture{}, ContentMedia{}, err
	}
	return c, m, tx.Commit(ctx)
}

// ContentMediaOf reads the attachments of one record, with their
// ciphertext, for a judge whose evaluator reads images. It audits nothing:
// the caller is the gateway itself.
func (s *Store) ContentMediaOf(ctx context.Context, captureID, team string) ([]ContentMedia, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,capture_id,request_id,team_id,organization_id,key_id,principal,source,kind,content_type,bytes,ciphertext,created_at FROM gateway_content_media WHERE capture_id=$1 AND team_id=$2 ORDER BY id`, captureID, team)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ContentMedia{}
	for rows.Next() {
		var m ContentMedia
		if err := rows.Scan(&m.ID, &m.CaptureID, &m.RequestID, &m.TeamID, &m.OrganizationID, &m.KeyID, &m.Principal, &m.Source, &m.Kind, &m.ContentType, &m.Bytes, &m.Ciphertext, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
