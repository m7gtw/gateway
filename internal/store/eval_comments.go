package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Comments on evaluation targets: a short note a reviewer leaves on a captured
// request, a session or an experiment item, kept apart from scores.

type EvalComment struct {
	ID string `json:"id"`
	// Organization is the one the gateway records for the team as the
	// comment is written; empty records none. Never shown.
	Organization string    `json:"-"`
	TeamID       string    `json:"team_id"`
	TargetType   string    `json:"target_type"`
	TargetID     string    `json:"target_id"`
	Content      string    `json:"content"`
	Author       string    `json:"author"`
	CreatedAt    time.Time `json:"created_at"`
	// Mentions are the console users the comment notifies.
	Mentions []string `json:"mentions,omitempty"`
}

var ErrCommentNotFound = errors.New("comment not found")

// v78.
func migrateEvalComments(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=78)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_eval_comments(id TEXT PRIMARY KEY,team_id TEXT NOT NULL,target_type TEXT NOT NULL CHECK(target_type IN('request','session','run_item')),target_id TEXT NOT NULL,content TEXT NOT NULL CHECK(char_length(content) BETWEEN 1 AND 3000),author TEXT NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),deleted_at TIMESTAMPTZ);
CREATE INDEX gateway_eval_comments_target_idx ON gateway_eval_comments(team_id,target_type,target_id,created_at) WHERE deleted_at IS NULL;
INSERT INTO gateway_schema_migrations(version) VALUES(78)`)
	return e
}

// v79: prompts are comment targets too.
func migrateEvalPromptComments(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=79)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_eval_comments DROP CONSTRAINT gateway_eval_comments_target_type_check;
ALTER TABLE gateway_eval_comments ADD CONSTRAINT gateway_eval_comments_target_type_check CHECK(target_type IN('request','session','run_item','prompt'));
INSERT INTO gateway_schema_migrations(version) VALUES(79)`)
	return e
}

// v80: who a comment mentions, and whether each person has read
// it. A removed comment takes its mentions out of every inbox.
func migrateEvalMentions(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=80)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_eval_mentions(comment_id TEXT NOT NULL REFERENCES gateway_eval_comments(id) ON DELETE CASCADE,user_id TEXT NOT NULL,team_id TEXT NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),read_at TIMESTAMPTZ,PRIMARY KEY(comment_id,user_id));
CREATE INDEX gateway_eval_mentions_user_idx ON gateway_eval_mentions(user_id,created_at DESC);
INSERT INTO gateway_schema_migrations(version) VALUES(80)`)
	return e
}

// commentOrganization is the organization a new comment records.
var commentOrganization = targetOrganizationNow("$2::text", "$3::text", "$4::text", "NULLIF($7::text,'')")

func (s *Store) AddEvalComment(ctx context.Context, c EvalComment, requestID string) (EvalComment, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return c, err
	}
	defer tx.Rollback(ctx)
	// The comment records its organization as it is written, so no
	// reader has to place it by time.
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_eval_comments(id,team_id,target_type,target_id,content,author,organization_id) VALUES($1,$2,$3,$4,$5,$6,`+commentOrganization+`) RETURNING created_at`, c.ID, c.TeamID, c.TargetType, c.TargetID, c.Content, c.Author, c.Organization).Scan(&c.CreatedAt); err != nil {
		return c, err
	}
	for _, user := range c.Mentions {
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_eval_mentions(comment_id,user_id,team_id) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, c.ID, user, c.TeamID); err != nil {
			return c, err
		}
	}
	if err = evalAudit(ctx, tx, "comment.create", c.ID, c.Author, requestID); err != nil {
		return c, err
	}
	return c, tx.Commit(ctx)
}

// EvalComments lists a target's comments, oldest first, as a thread reads:
// the comments written about the target as the team's current organization
// recorded it. A request ID or a session used again after the team moved is
// a target again, and its thread starts empty.
//
// scope is the reader's scope narrowed to the team: the team itself, or for
// an organization administrator whose organization the team left, the
// team's rows of that organization (OrganizationTeamScope): then the
// thread is what was written about the target as that organization
// recorded it.
func (s *Store) EvalComments(ctx context.Context, team, targetType, targetID string, limit int, scope []string) ([]EvalComment, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,team_id,target_type,target_id,content,author,created_at FROM gateway_eval_comments WHERE team_id=$1 AND target_type=$2 AND target_id=$3 AND deleted_at IS NULL AND `+targetRows("gateway_eval_comments.team_id", "gateway_eval_comments.target_type", "gateway_eval_comments.target_id", "gateway_eval_comments.created_at", "gateway_eval_comments.organization_id", "$5")+` ORDER BY created_at,id LIMIT $4`, team, targetType, targetID, limit, teamsArg(scope))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvalComment{}
	for rows.Next() {
		var c EvalComment
		if err := rows.Scan(&c.ID, &c.TeamID, &c.TargetType, &c.TargetID, &c.Content, &c.Author, &c.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) GetEvalComment(ctx context.Context, id string, all bool, teams []string) (EvalComment, error) {
	var c EvalComment
	err := s.pool.QueryRow(ctx, `SELECT id,team_id,target_type,target_id,content,author,created_at FROM gateway_eval_comments WHERE id=$1 AND ($2 OR `+targetRows("gateway_eval_comments.team_id", "gateway_eval_comments.target_type", "gateway_eval_comments.target_id", "gateway_eval_comments.created_at", "gateway_eval_comments.organization_id", "$3")+`) AND deleted_at IS NULL`, id, all, teamsArg(teams)).Scan(&c.ID, &c.TeamID, &c.TargetType, &c.TargetID, &c.Content, &c.Author, &c.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrCommentNotFound
	}
	return c, err
}

func (s *Store) DeleteEvalComment(ctx context.Context, id, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE gateway_eval_comments SET deleted_at=now() WHERE id=$1 AND deleted_at IS NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrCommentNotFound
	}
	if err = evalAudit(ctx, tx, "comment.delete", id, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// EvalMention is one comment that mentions the reader, with where it was left.
type EvalMention struct {
	EvalComment
	ReadAt *time.Time `json:"read_at"`
}

// EvalMentions lists the comments that mention user, newest first, in the
// teams the user may still read; unread narrows to the ones not yet read.
func (s *Store) EvalMentions(ctx context.Context, user string, all bool, teams []string, unread bool, limit int) ([]EvalMention, int, error) {
	rows, err := s.pool.Query(ctx, `SELECT c.id,c.team_id,c.target_type,c.target_id,c.content,c.author,c.created_at,m.read_at FROM gateway_eval_mentions m JOIN gateway_eval_comments c ON c.id=m.comment_id WHERE m.user_id=$1 AND c.deleted_at IS NULL AND ($2 OR `+targetRows("c.team_id", "c.target_type", "c.target_id", "c.created_at", "c.organization_id", "$3")+`) AND (NOT $4 OR m.read_at IS NULL) ORDER BY m.created_at DESC,c.id DESC LIMIT $5`, user, all, teamsArg(teams), unread, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []EvalMention{}
	for rows.Next() {
		var m EvalMention
		if err := rows.Scan(&m.ID, &m.TeamID, &m.TargetType, &m.TargetID, &m.Content, &m.Author, &m.CreatedAt, &m.ReadAt); err != nil {
			return nil, 0, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	var count int
	err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_eval_mentions m JOIN gateway_eval_comments c ON c.id=m.comment_id WHERE m.user_id=$1 AND c.deleted_at IS NULL AND ($2 OR `+targetRows("c.team_id", "c.target_type", "c.target_id", "c.created_at", "c.organization_id", "$3")+`) AND m.read_at IS NULL`, user, all, teamsArg(teams)).Scan(&count)
	return out, count, err
}

// MarkEvalMentionsRead marks the user's mentions read: the listed comments,
// or every one when ids is empty. It returns how many changed.
func (s *Store) MarkEvalMentionsRead(ctx context.Context, user string, ids []string) (int64, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_eval_mentions SET read_at=now() WHERE user_id=$1 AND read_at IS NULL AND (cardinality($2::text[])=0 OR comment_id = ANY($2))`, user, teamsArg(ids))
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
