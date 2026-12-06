package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Human review v2 (migration 250). A queue item is reviewed by
// as many people as it asks for; each of them holds a review row, which is
// their lock while they work and their answers once they finish. The item
// is done when enough reviews are, and then carries the final value of each
// field with whether the reviewers differed. Queues gain a scope, the
// reviewers' instructions, a lock timeout and required fields; items gain
// the trace and the span as targets, their source and their own assignees.
// Automations (gateway_automations) fill a queue or a dataset from live
// traffic.

// ErrReviewSeats: every review the item asks for is held or done by
// someone else.
var ErrReviewSeats = errors.New("every review of this item is taken")

// ErrReviewNotAssigned: the item is assigned to other people.
var ErrReviewNotAssigned = errors.New("this item is assigned to other people")

// ReviewAnswer is one field of a review as the reviewer left it.
type ReviewAnswer struct {
	Name        string   `json:"name"`
	DataType    string   `json:"data_type,omitempty"`
	Value       *float64 `json:"value,omitempty"`
	StringValue string   `json:"string_value,omitempty"`
	Comment     string   `json:"comment,omitempty"`
	// ScoreID is the evaluation result the answer was written as.
	ScoreID string `json:"score_id,omitempty"`
}

// QueueReview is one reviewer's review of an item.
type QueueReview struct {
	Reviewer    string         `json:"reviewer"`
	Status      string         `json:"status"`
	LockedUntil *time.Time     `json:"locked_until,omitempty"`
	StartedAt   *time.Time     `json:"started_at,omitempty"`
	CompletedAt *time.Time     `json:"completed_at,omitempty"`
	Answers     []ReviewAnswer `json:"answers,omitempty"`
}

// QueueFinal is the final value of one field of an item. State is agreed
// (every reviewer gave it), majority (more than half did), mean (numbers
// averaged), tie (no value until someone settles it), resolved (settled by
// a person) or listed (text: nothing to aggregate).
type QueueFinal struct {
	State        string     `json:"state"`
	Value        *float64   `json:"value,omitempty"`
	StringValue  string     `json:"string_value,omitempty"`
	Disagreement bool       `json:"disagreement"`
	Annotators   int        `json:"annotators"`
	DecidedBy    string     `json:"decided_by,omitempty"`
	DecidedAt    *time.Time `json:"decided_at,omitempty"`
	ScoreID      string     `json:"score_id,omitempty"`
}

// migrateReviewV2 (v250): queue settings, trace and span
// targets, per-reviewer reviews with one review for each completion of
// before, finals, and automations.
func migrateReviewV2(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=250)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_eval_queues
 ADD COLUMN scope TEXT NOT NULL DEFAULT 'any' CHECK(scope IN('any','trace','span','session')),
 ADD COLUMN instructions TEXT NOT NULL DEFAULT '' CHECK(char_length(instructions)<=4000),
 ADD COLUMN annotators_per_item INT NOT NULL DEFAULT 1 CHECK(annotators_per_item BETWEEN 1 AND 10),
 ADD COLUMN lock_timeout_seconds INT NOT NULL DEFAULT 600 CHECK(lock_timeout_seconds BETWEEN 60 AND 86400),
 ADD COLUMN comments_enabled BOOLEAN NOT NULL DEFAULT true,
 ADD COLUMN required_names TEXT[] NOT NULL DEFAULT '{}';
ALTER TABLE gateway_eval_queue_items
 DROP CONSTRAINT gateway_eval_queue_items_target_type_check,
 ADD CONSTRAINT gateway_eval_queue_items_target_type_check CHECK(target_type IN('request','session','run_item','trace','span')),
 ADD COLUMN annotators_required INT NOT NULL DEFAULT 1 CHECK(annotators_required BETWEEN 1 AND 10),
 ADD COLUMN source TEXT NOT NULL DEFAULT 'manual' CHECK(source IN('manual','automation')),
 ADD COLUMN automation_id TEXT,
 ADD COLUMN added_by TEXT,
 ADD COLUMN assignees TEXT[] NOT NULL DEFAULT '{}',
 ADD COLUMN finals JSONB NOT NULL DEFAULT '{}' CHECK(jsonb_typeof(finals)='object'),
 ADD COLUMN disagreement BOOLEAN NOT NULL DEFAULT false,
 ADD COLUMN unresolved BOOLEAN NOT NULL DEFAULT false,
 ADD COLUMN finals_pending BOOLEAN NOT NULL DEFAULT false,
 ADD COLUMN finals_attempts INT NOT NULL DEFAULT 0;
CREATE INDEX gateway_eval_queue_items_finals_pending_idx ON gateway_eval_queue_items(completed_at) WHERE finals_pending;
CREATE TABLE gateway_eval_queue_reviews(
 queue_id TEXT NOT NULL,
 target_type TEXT NOT NULL,
 target_id TEXT NOT NULL,
 reviewer TEXT NOT NULL CHECK(char_length(reviewer) BETWEEN 1 AND 256),
 status TEXT NOT NULL CHECK(status IN('in_progress','completed','skipped')),
 locked_until TIMESTAMPTZ,
 answers JSONB NOT NULL DEFAULT '[]' CHECK(jsonb_typeof(answers)='array' AND octet_length(answers::text)<=262144),
 started_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 completed_at TIMESTAMPTZ,
 PRIMARY KEY(queue_id,target_type,target_id,reviewer),
 FOREIGN KEY(queue_id,target_type,target_id) REFERENCES gateway_eval_queue_items(queue_id,target_type,target_id) ON DELETE CASCADE);
CREATE INDEX gateway_eval_queue_reviews_reviewer_idx ON gateway_eval_queue_reviews(reviewer,status);
INSERT INTO gateway_eval_queue_reviews(queue_id,target_type,target_id,reviewer,status,started_at,completed_at)
 SELECT queue_id,target_type,target_id,completed_by,'completed',COALESCE(completed_at,created_at),COALESCE(completed_at,created_at)
 FROM gateway_eval_queue_items WHERE status='completed' AND COALESCE(completed_by,'')<>'';
CREATE TABLE gateway_automations(
 id TEXT PRIMARY KEY CHECK(id ~ '^auto_[a-f0-9]{24}$'),
 team_id TEXT NOT NULL CHECK(char_length(team_id) BETWEEN 1 AND 256),
 name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 80),
 description TEXT NOT NULL DEFAULT '' CHECK(char_length(description)<=1000),
 scope TEXT NOT NULL CHECK(scope IN('traces','spans')),
 query TEXT NOT NULL CHECK(char_length(query)<=2000),
 destination TEXT NOT NULL CHECK(destination IN('queue','dataset')),
 destination_id TEXT NOT NULL CHECK(char_length(destination_id) BETWEEN 1 AND 256),
 sample_rate DOUBLE PRECISION NOT NULL CHECK(sample_rate>0 AND sample_rate<=1),
 max_items INT NOT NULL CHECK(max_items>=1),
 daily_cap INT NOT NULL DEFAULT 0 CHECK(daily_cap>=0),
 status TEXT NOT NULL CHECK(status IN('active','paused')),
 paused_reason TEXT NOT NULL DEFAULT '',
 added BIGINT NOT NULL DEFAULT 0,
 matched BIGINT NOT NULL DEFAULT 0,
 active_from TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 cursor_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 last_run_at TIMESTAMPTZ,
 last_error TEXT NOT NULL DEFAULT '',
 leased_until TIMESTAMPTZ,
 failures INT NOT NULL DEFAULT 0,
 owner TEXT NOT NULL CHECK(char_length(owner) BETWEEN 1 AND 256),
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 deleted_at TIMESTAMPTZ);
CREATE UNIQUE INDEX gateway_automations_name_idx ON gateway_automations(team_id,lower(name)) WHERE deleted_at IS NULL;
CREATE INDEX gateway_automations_due_idx ON gateway_automations(status,last_run_at) WHERE deleted_at IS NULL;
CREATE TABLE gateway_automation_matches(
 automation_id TEXT NOT NULL REFERENCES gateway_automations(id) ON DELETE CASCADE,
 target_type TEXT NOT NULL,
 target_id TEXT NOT NULL,
 added_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 counted BOOLEAN NOT NULL DEFAULT true,
 PRIMARY KEY(automation_id,target_type,target_id));
CREATE INDEX gateway_automation_matches_day_idx ON gateway_automation_matches(automation_id,added_at) WHERE counted;
CREATE INDEX gateway_automation_matches_age_idx ON gateway_automation_matches(added_at);
INSERT INTO gateway_schema_migrations(version) VALUES(250)`)
	return err
}

var queueItemColumns = `qi.queue_id,qi.target_type,qi.target_id,qi.status,COALESCE(qi.locked_by,''),CASE WHEN qi.locked_until>now() THEN qi.locked_until END,COALESCE(qi.completed_by,''),qi.completed_at,qi.created_at,qi.annotators_required,qi.source,COALESCE(qi.automation_id,''),qi.assignees,qi.finals,qi.disagreement,qi.unresolved,(SELECT COALESCE(jsonb_agg(jsonb_build_object('reviewer',r.reviewer,'status',r.status,'locked_until',CASE WHEN r.status='in_progress' AND r.locked_until>now() THEN r.locked_until END,'started_at',r.started_at,'completed_at',r.completed_at,'answers',r.answers) ORDER BY r.started_at,r.reviewer),'[]'::jsonb) FROM gateway_eval_queue_reviews r WHERE r.queue_id=qi.queue_id AND r.target_type=qi.target_type AND r.target_id=qi.target_id AND (r.status<>'in_progress' OR r.locked_until>now())),NOT ` + queueItemCurrent

// queueItemCurrent says whether an item's target was recorded in the
// current organization of the queue's team.
var queueItemCurrent = targetInCurrentOrganization("(SELECT qq.team_id FROM gateway_eval_queues qq WHERE qq.id=qi.queue_id)", "qi.target_type", "qi.target_id", "qi.created_at", "qi.organization_id")

func scanQueueItem(row pgx.Row) (QueueItem, error) {
	var it QueueItem
	var finals, reviews []byte
	err := row.Scan(&it.QueueID, &it.TargetType, &it.TargetID, &it.Status, &it.LockedBy, &it.LockedUntil, &it.CompletedBy, &it.CompletedAt, &it.CreatedAt, &it.AnnotatorsRequired, &it.Source, &it.AutomationID, &it.Assignees, &finals, &it.Disagreement, &it.Unresolved, &reviews, &it.FormerOrganization)
	if errors.Is(err, pgx.ErrNoRows) {
		return it, ErrIdentityNotFound
	}
	if err != nil {
		return it, err
	}
	if it.Assignees == nil {
		it.Assignees = []string{}
	}
	it.Reviews = []QueueReview{}
	if err := json.Unmarshal(reviews, &it.Reviews); err != nil {
		return it, err
	}
	if len(finals) > 2 {
		if err := json.Unmarshal(finals, &it.Finals); err != nil {
			return it, err
		}
	}
	// What was reviewed under the team's former organization stays there:
	// the item is listed (it can be removed) without what people answered.
	if it.FormerOrganization {
		it.Finals, it.Disagreement, it.Unresolved = nil, false, false
		for i := range it.Reviews {
			it.Reviews[i].Answers = nil
		}
	}
	return it, nil
}

// QueueItemFilter narrows a queue's item list. Status is pending,
// completed or "" (both); Disagreement keeps the items whose reviewers
// differ; Reviewer keeps the pending items that person may still review.
type QueueItemFilter struct {
	Status       string
	Disagreement bool
	Reviewer     string
	Limit        int
}

// QueueItems lists the items of a queue, oldest first.
func (s *Store) QueueItems(ctx context.Context, queueID string, f QueueItemFilter) ([]QueueItem, error) {
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 100
	}
	rows, err := s.pool.Query(ctx, `SELECT `+queueItemColumns+` FROM gateway_eval_queue_items qi WHERE qi.queue_id=$1 AND ($2='' OR qi.status=$2) AND (NOT $3 OR (qi.disagreement AND `+queueItemCurrent+`)) AND ($4='' OR (qi.status='pending' AND NOT EXISTS(SELECT 1 FROM gateway_eval_queue_reviews r WHERE r.queue_id=qi.queue_id AND r.target_type=qi.target_type AND r.target_id=qi.target_id AND r.reviewer=$4 AND r.status IN('completed','skipped')))) ORDER BY qi.created_at,qi.target_type,qi.target_id LIMIT $5`, queueID, f.Status, f.Disagreement, f.Reviewer, f.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []QueueItem{}
	for rows.Next() {
		it, err := scanQueueItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// QueueItem reads one item with its reviews.
func (s *Store) QueueItem(ctx context.Context, queueID, targetType, targetID string) (QueueItem, error) {
	return scanQueueItem(s.pool.QueryRow(ctx, `SELECT `+queueItemColumns+` FROM gateway_eval_queue_items qi WHERE qi.queue_id=$1 AND qi.target_type=$2 AND qi.target_id=$3`, queueID, targetType, targetID))
}

// RemoveQueueItem drops a pending item nobody has reviewed. A completed
// item, and a pending one that holds a finished review, record who
// annotated and stay.
func (s *Store) RemoveQueueItem(ctx context.Context, queueID, targetType, targetID string) error {
	var status string
	err := s.pool.QueryRow(ctx, `WITH d AS (DELETE FROM gateway_eval_queue_items qi WHERE qi.queue_id=$1 AND qi.target_type=$2 AND qi.target_id=$3 AND qi.status='pending' AND NOT EXISTS(SELECT 1 FROM gateway_eval_queue_reviews r WHERE r.queue_id=qi.queue_id AND r.target_type=qi.target_type AND r.target_id=qi.target_id AND r.status='completed') RETURNING status) SELECT COALESCE((SELECT 'removed' FROM d),(SELECT status FROM gateway_eval_queue_items WHERE queue_id=$1 AND target_type=$2 AND target_id=$3),'')`, queueID, targetType, targetID).Scan(&status)
	switch {
	case err != nil:
		return err
	case status == "":
		return ErrIdentityNotFound
	case status != "removed":
		return ErrEvalState
	}
	return nil
}

// A review queue item records its organization as it is added: its
// queue's team's, by the rule of targetOrganizationNow.
var (
	manualItemOrganization     = targetOrganizationNow("(SELECT qq.team_id FROM gateway_eval_queues qq WHERE qq.id=$1::text)", "$2::text", "$3::text", "NULLIF($6::text,'')")
	automationItemOrganization = targetOrganizationNow("q.team_id", "$2::text", "$3::text", "NULLIF($6::text,'')")
)

// AddQueueItems adds pending items, each asking for required reviews; an
// item the queue already holds is skipped. It returns how many were added.
func (s *Store) AddQueueItems(ctx context.Context, queueID string, items []QueueItem, required int, addedBy string) (int, error) {
	if required < 1 {
		required = 1
	}
	added := 0
	for _, it := range items {
		tag, err := s.pool.Exec(ctx, `INSERT INTO gateway_eval_queue_items(queue_id,target_type,target_id,status,annotators_required,source,added_by,organization_id) VALUES($1,$2,$3,'pending',$4,'manual',$5,`+manualItemOrganization+`) ON CONFLICT DO NOTHING`, queueID, it.TargetType, it.TargetID, required, addedBy, it.Organization)
		if err != nil {
			return added, err
		}
		added += int(tag.RowsAffected())
	}
	return added, nil
}

// AssignQueueItems names who reviews the listed pending items; an empty
// list gives them back to the queue's reviewers. It returns how many items
// changed hands.
func (s *Store) AssignQueueItems(ctx context.Context, queueID string, items []QueueItem, assignees []string, actor, requestID string) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	changed := 0
	for _, it := range items {
		// Nobody, or at least as many people as the item asks reviews.
		tag, err := tx.Exec(ctx, `UPDATE gateway_eval_queue_items SET assignees=$4 WHERE queue_id=$1 AND target_type=$2 AND target_id=$3 AND status='pending' AND (cardinality($4::text[])=0 OR cardinality($4::text[])>=annotators_required)`, queueID, it.TargetType, it.TargetID, teamsArg(assignees))
		if err != nil {
			return 0, err
		}
		changed += int(tag.RowsAffected())
	}
	if err := evalAudit(ctx, tx, "queue.assign", queueID, actor, requestID); err != nil {
		return 0, err
	}
	return changed, tx.Commit(ctx)
}

// ReviewClaim says who claims a review and under which rules. Multi off
// means one review completes any item, as before review_multi_annotator;
// AnyItem lets the reviewer take an item assigned to other people.
type ReviewClaim struct {
	Queue    AnnotationQueue
	Reviewer string
	Multi    bool
	AnyItem  bool
}

func (c ReviewClaim) required(item int) int {
	if !c.Multi || item < 1 {
		return 1
	}
	return item
}

// claim gives the reviewer a seat on one item, or renews the one they
// hold, inside tx. It locks the item row first and reads the reviews in a
// statement of their own, so two reviewers racing for the last seat are
// decided one after the other on committed rows.
func (c ReviewClaim) claim(ctx context.Context, tx pgx.Tx, targetType, targetID string) ([]ReviewAnswer, error) {
	var status string
	var required int
	var assignees []string
	var current bool
	err := tx.QueryRow(ctx, `SELECT qi.status,qi.annotators_required,qi.assignees,`+queueItemCurrent+` FROM gateway_eval_queue_items qi WHERE qi.queue_id=$1 AND qi.target_type=$2 AND qi.target_id=$3 FOR UPDATE OF qi`, c.Queue.ID, targetType, targetID).Scan(&status, &required, &assignees, &current)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrIdentityNotFound
	}
	if err != nil {
		return nil, err
	}
	// A target the team recorded under its former organization is not
	// reviewed by the new one.
	if !current {
		return nil, ErrIdentityNotFound
	}
	if status != "pending" {
		return nil, ErrEvalState
	}
	if len(assignees) > 0 && !c.AnyItem && !contains(assignees, c.Reviewer) {
		return nil, ErrReviewNotAssigned
	}
	var mine string
	var others int
	if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT status FROM gateway_eval_queue_reviews WHERE queue_id=$1 AND target_type=$2 AND target_id=$3 AND reviewer=$4),''),(SELECT count(*) FROM gateway_eval_queue_reviews WHERE queue_id=$1 AND target_type=$2 AND target_id=$3 AND reviewer<>$4 AND (($5 AND status='completed') OR (status='in_progress' AND locked_until>now())))`, c.Queue.ID, targetType, targetID, c.Reviewer, c.Multi).Scan(&mine, &others); err != nil {
		return nil, err
	}
	// A finished review stands, and a skip is the reviewer's last word on
	// the item.
	if mine == "completed" || mine == "skipped" {
		return nil, ErrEvalState
	}
	if others >= c.required(required) {
		return nil, ErrReviewSeats
	}
	var raw []byte
	if err := tx.QueryRow(ctx, `INSERT INTO gateway_eval_queue_reviews(queue_id,target_type,target_id,reviewer,status,locked_until) VALUES($1,$2,$3,$4,'in_progress',now()+($5::int*interval '1 second'))
ON CONFLICT(queue_id,target_type,target_id,reviewer) DO UPDATE SET status='in_progress',locked_until=EXCLUDED.locked_until RETURNING answers`, c.Queue.ID, targetType, targetID, c.Reviewer, c.Queue.LockTimeoutSeconds).Scan(&raw); err != nil {
		return nil, err
	}
	// The fields of before the review rows: the latest reviewer at work.
	if _, err := tx.Exec(ctx, `UPDATE gateway_eval_queue_items SET locked_by=$4,locked_until=now()+($5::int*interval '1 second') WHERE queue_id=$1 AND target_type=$2 AND target_id=$3`, c.Queue.ID, targetType, targetID, c.Reviewer, c.Queue.LockTimeoutSeconds); err != nil {
		return nil, err
	}
	draft := []ReviewAnswer{}
	if err := json.Unmarshal(raw, &draft); err != nil {
		return nil, err
	}
	return draft, nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// ClaimQueueItem gives the reviewer a seat on the named item and returns
// it with the answers they had drafted.
func (s *Store) ClaimQueueItem(ctx context.Context, c ReviewClaim, targetType, targetID string) (QueueItem, []ReviewAnswer, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return QueueItem{}, nil, err
	}
	defer tx.Rollback(ctx)
	draft, err := c.claim(ctx, tx, targetType, targetID)
	if err != nil {
		return QueueItem{}, nil, err
	}
	it, err := scanQueueItem(tx.QueryRow(ctx, `SELECT `+queueItemColumns+` FROM gateway_eval_queue_items qi WHERE qi.queue_id=$1 AND qi.target_type=$2 AND qi.target_id=$3`, c.Queue.ID, targetType, targetID))
	if err != nil {
		return it, nil, err
	}
	return it, draft, tx.Commit(ctx)
}

// NextQueueItem gives the reviewer the item they already hold, else the
// oldest pending item that still has a seat for them: one they have not
// reviewed or skipped, that is theirs to take, and whose other reviewers
// (at work or done) are fewer than it asks for. An item whose target the
// queue's team recorded under a former organization is passed over: the
// reviewer could not open it, and it would block the queue. It stays listed
// and can be removed.
func (s *Store) NextQueueItem(ctx context.Context, c ReviewClaim) (QueueItem, []ReviewAnswer, error) {
	for attempt := 0; attempt < 3; attempt++ {
		rows, err := s.pool.Query(ctx, `SELECT qi.target_type,qi.target_id FROM gateway_eval_queue_items qi WHERE qi.queue_id=$1 AND qi.status='pending'
 AND NOT EXISTS(SELECT 1 FROM gateway_eval_queue_reviews r WHERE r.queue_id=qi.queue_id AND r.target_type=qi.target_type AND r.target_id=qi.target_id AND r.reviewer=$2 AND r.status IN('completed','skipped'))
 AND ($3 OR qi.assignees='{}' OR $2=ANY(qi.assignees))
 AND (SELECT count(*) FROM gateway_eval_queue_reviews r WHERE r.queue_id=qi.queue_id AND r.target_type=qi.target_type AND r.target_id=qi.target_id AND r.reviewer<>$2 AND (($4 AND r.status='completed') OR (r.status='in_progress' AND r.locked_until>now())))<(CASE WHEN $4 THEN qi.annotators_required ELSE 1 END)
 AND `+queueItemCurrent+`
 ORDER BY EXISTS(SELECT 1 FROM gateway_eval_queue_reviews r WHERE r.queue_id=qi.queue_id AND r.target_type=qi.target_type AND r.target_id=qi.target_id AND r.reviewer=$2 AND r.status='in_progress' AND r.locked_until>now()) DESC,qi.created_at,qi.target_type,qi.target_id LIMIT 8`, c.Queue.ID, c.Reviewer, c.AnyItem, c.Multi)
		if err != nil {
			return QueueItem{}, nil, err
		}
		candidates := [][2]string{}
		for rows.Next() {
			var k [2]string
			if err := rows.Scan(&k[0], &k[1]); err != nil {
				rows.Close()
				return QueueItem{}, nil, err
			}
			candidates = append(candidates, k)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return QueueItem{}, nil, err
		}
		if len(candidates) == 0 {
			return QueueItem{}, nil, ErrIdentityNotFound
		}
		for _, k := range candidates {
			it, draft, err := s.ClaimQueueItem(ctx, c, k[0], k[1])
			switch {
			case err == nil:
				return it, draft, nil
			case errors.Is(err, ErrReviewSeats), errors.Is(err, ErrEvalState), errors.Is(err, ErrIdentityNotFound), errors.Is(err, ErrReviewNotAssigned):
				// Someone else was faster on this one.
				continue
			default:
				return QueueItem{}, nil, err
			}
		}
	}
	return QueueItem{}, nil, ErrIdentityNotFound
}

// SaveReviewDraft keeps what a reviewer has filled in so far on the item
// they hold, and renews their lock.
func (s *Store) SaveReviewDraft(ctx context.Context, c ReviewClaim, targetType, targetID string, answers []ReviewAnswer) error {
	if answers == nil {
		answers = []ReviewAnswer{}
	}
	raw, err := json.Marshal(answers)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_eval_queue_reviews SET answers=$5,locked_until=now()+($6::int*interval '1 second') WHERE queue_id=$1 AND target_type=$2 AND target_id=$3 AND reviewer=$4 AND status='in_progress' AND locked_until>now()`, c.Queue.ID, targetType, targetID, c.Reviewer, raw, c.Queue.LockTimeoutSeconds)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrEvalState
	}
	return nil
}

// SkipQueueItem records that the reviewer passes on an item: their seat is
// free again and the queue does not offer them the item a second time.
func (s *Store) SkipQueueItem(ctx context.Context, c ReviewClaim, targetType, targetID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var status string
	var assignees []string
	err = tx.QueryRow(ctx, `SELECT status,assignees FROM gateway_eval_queue_items WHERE queue_id=$1 AND target_type=$2 AND target_id=$3 FOR UPDATE`, c.Queue.ID, targetType, targetID).Scan(&status, &assignees)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrIdentityNotFound
	}
	if err != nil {
		return err
	}
	if status != "pending" {
		return ErrEvalState
	}
	if len(assignees) > 0 && !c.AnyItem && !contains(assignees, c.Reviewer) {
		return ErrReviewNotAssigned
	}
	tag, err := tx.Exec(ctx, `INSERT INTO gateway_eval_queue_reviews(queue_id,target_type,target_id,reviewer,status) VALUES($1,$2,$3,$4,'skipped')
ON CONFLICT(queue_id,target_type,target_id,reviewer) DO UPDATE SET status='skipped',locked_until=NULL WHERE gateway_eval_queue_reviews.status<>'completed'`, c.Queue.ID, targetType, targetID, c.Reviewer)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrEvalState
	}
	if _, err := tx.Exec(ctx, `UPDATE gateway_eval_queue_items SET locked_by=NULL,locked_until=NULL WHERE queue_id=$1 AND target_type=$2 AND target_id=$3 AND locked_by=$4`, c.Queue.ID, targetType, targetID, c.Reviewer); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// CompleteReview finishes the reviewer's review with its answers. The item
// is done once as many reviews are finished as it asks for; the returned
// item says so and lists every review. finals, when not nil, computes the
// final value of each field of an item that just completed: they are stored
// in the same transaction, so a completed item always carries its finals.
func (s *Store) CompleteReview(ctx context.Context, c ReviewClaim, targetType, targetID string, answers []ReviewAnswer, finals func(QueueItem) map[string]QueueFinal) (QueueItem, error) {
	if answers == nil {
		answers = []ReviewAnswer{}
	}
	raw, err := json.Marshal(answers)
	if err != nil {
		return QueueItem{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return QueueItem{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := c.claim(ctx, tx, targetType, targetID); err != nil {
		return QueueItem{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE gateway_eval_queue_reviews SET status='completed',answers=$5,locked_until=NULL,completed_at=now() WHERE queue_id=$1 AND target_type=$2 AND target_id=$3 AND reviewer=$4`, c.Queue.ID, targetType, targetID, c.Reviewer, raw); err != nil {
		return QueueItem{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE gateway_eval_queue_items qi SET locked_by=NULL,locked_until=NULL,
 status=CASE WHEN done.n>=(CASE WHEN $5 THEN qi.annotators_required ELSE 1 END) THEN 'completed' ELSE qi.status END,
 completed_by=CASE WHEN done.n>=(CASE WHEN $5 THEN qi.annotators_required ELSE 1 END) THEN $4 ELSE qi.completed_by END,
 completed_at=CASE WHEN done.n>=(CASE WHEN $5 THEN qi.annotators_required ELSE 1 END) THEN now() ELSE qi.completed_at END
 FROM (SELECT count(*) AS n FROM gateway_eval_queue_reviews WHERE queue_id=$1 AND target_type=$2 AND target_id=$3 AND status='completed') done
 WHERE qi.queue_id=$1 AND qi.target_type=$2 AND qi.target_id=$3`, c.Queue.ID, targetType, targetID, c.Reviewer, c.Multi); err != nil {
		return QueueItem{}, err
	}
	it, err := scanQueueItem(tx.QueryRow(ctx, `SELECT `+queueItemColumns+` FROM gateway_eval_queue_items qi WHERE qi.queue_id=$1 AND qi.target_type=$2 AND qi.target_id=$3`, c.Queue.ID, targetType, targetID))
	if err != nil {
		return it, err
	}
	if it.Status == "completed" && finals != nil {
		it.Finals = finals(it)
		it.Disagreement, it.Unresolved = finalFlags(it.Finals)
		raw, err := json.Marshal(it.Finals)
		if err != nil {
			return it, err
		}
		// finals_pending: a decided final still has no result written.
		pending := false
		for _, f := range it.Finals {
			pending = pending || (f.ScoreID == "" && (f.State == "agreed" || f.State == "majority" || f.State == "mean"))
		}
		if _, err := tx.Exec(ctx, `UPDATE gateway_eval_queue_items SET finals=$4,disagreement=$5,unresolved=$6,finals_pending=$7 WHERE queue_id=$1 AND target_type=$2 AND target_id=$3`, c.Queue.ID, targetType, targetID, raw, it.Disagreement, it.Unresolved, pending); err != nil {
			return it, err
		}
	}
	return it, tx.Commit(ctx)
}

func finalFlags(finals map[string]QueueFinal) (disagreement, unresolved bool) {
	for _, f := range finals {
		disagreement = disagreement || f.Disagreement
		unresolved = unresolved || f.State == "tie"
	}
	return disagreement, unresolved
}

// LockQueueItemFinal holds, until release is called, the lock under which
// the final value of one field of one item is written: its result first
// (which may live in the analytics store), then the item's record. The
// settle path and the computed path both take it, so a computed value
// written after the item was read can never replace a value a person
// settled meanwhile. It is a transaction-scoped advisory lock: a replica
// that dies releases it.
func (s *Store) LockQueueItemFinal(ctx context.Context, queueID, targetType, targetID, name string) (func(), error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "review_final|"+queueID+"|"+targetType+"|"+targetID+"|"+name); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, err
	}
	return func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }, nil
}

// SetQueueItemFinal records the final value of one field of an item in one
// statement, so two people settling different fields never lose one, and
// returns the item. computed marks a value the gateway worked out: it never
// replaces one a person settled (ErrEvalState).
func (s *Store) SetQueueItemFinal(ctx context.Context, queueID, targetType, targetID, name string, final QueueFinal, computed bool, actor, requestID string) (QueueItem, error) {
	raw, err := json.Marshal(final)
	if err != nil {
		return QueueItem{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return QueueItem{}, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE gateway_eval_queue_items SET finals=jsonb_set(finals,ARRAY[$4::text],$5::jsonb),
 disagreement=EXISTS(SELECT 1 FROM jsonb_each(jsonb_set(finals,ARRAY[$4::text],$5::jsonb)) e WHERE (e.value->>'disagreement')::boolean),
 unresolved=EXISTS(SELECT 1 FROM jsonb_each(jsonb_set(finals,ARRAY[$4::text],$5::jsonb)) e WHERE e.value->>'state'='tie'),
 finals_pending=EXISTS(SELECT 1 FROM jsonb_each(jsonb_set(finals,ARRAY[$4::text],$5::jsonb)) e WHERE e.value->>'state' IN('agreed','majority','mean') AND COALESCE(e.value->>'score_id','')='')
 WHERE queue_id=$1 AND target_type=$2 AND target_id=$3 AND (NOT $6 OR COALESCE(finals->$4->>'state','')<>'resolved')`, queueID, targetType, targetID, name, raw, computed)
	if err != nil {
		return QueueItem{}, err
	}
	if tag.RowsAffected() == 0 {
		if computed {
			return QueueItem{}, ErrEvalState
		}
		return QueueItem{}, ErrIdentityNotFound
	}
	if actor != "" {
		if err := evalAudit(ctx, tx, "queue.final", queueID, actor, requestID); err != nil {
			return QueueItem{}, err
		}
	}
	it, err := scanQueueItem(tx.QueryRow(ctx, `SELECT `+queueItemColumns+` FROM gateway_eval_queue_items qi WHERE qi.queue_id=$1 AND qi.target_type=$2 AND qi.target_id=$3`, queueID, targetType, targetID))
	if err != nil {
		return it, err
	}
	return it, tx.Commit(ctx)
}

// UnwrittenFinalAttempts is how many times the worker tries to write the
// result of a final value before it gives up on the item (its label was
// archived, results were turned off): the item keeps its finals.
const UnwrittenFinalAttempts = 10

// UnwrittenFinals lists completed items whose decided final value of a
// field has no result yet (the write after the completion failed), for the
// worker that writes them again; at most limit, each counted as tried.
func (s *Store) UnwrittenFinals(ctx context.Context, limit int) ([]QueueItem, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+queueItemColumns+` FROM gateway_eval_queue_items qi JOIN gateway_eval_queues q ON q.id=qi.queue_id WHERE qi.finals_pending AND q.deleted_at IS NULL AND `+queueItemCurrent+` ORDER BY qi.completed_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	out := []QueueItem{}
	for rows.Next() {
		it, err := scanQueueItem(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, it := range out {
		if _, err := s.pool.Exec(ctx, `UPDATE gateway_eval_queue_items SET finals_attempts=finals_attempts+1,finals_pending=finals_pending AND finals_attempts+1<$4 WHERE queue_id=$1 AND target_type=$2 AND target_id=$3`, it.QueueID, it.TargetType, it.TargetID, UnwrittenFinalAttempts); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ReviewWork is what one queue still holds for a reviewer.
type ReviewWork struct {
	QueueID  string      `json:"queue_id"`
	Name     string      `json:"name"`
	TeamID   string      `json:"team_id"`
	Pending  int         `json:"pending"`
	Assigned int         `json:"assigned"`
	Items    []QueueItem `json:"items"`
}

// ReviewWorkFor lists, queue by queue, the pending items a person is named
// on (the item's own assignees, else the queue's) and has not reviewed or
// skipped. A scoped reader is limited to its teams; an item whose target
// its team recorded under a former organization is left out.
//
// An item counts only while it still has a seat for the reviewer, by the
// rule NextQueueItem applies: the other reviewers' finished reviews and
// live locks are fewer than the people it asks for.
func (s *Store) ReviewWorkFor(ctx context.Context, reviewer string, all bool, teams []string, perQueue int) ([]ReviewWork, error) {
	if perQueue <= 0 || perQueue > 50 {
		perQueue = 10
	}
	rows, err := s.pool.Query(ctx, `SELECT q.id,q.name,q.team_id,qi.target_type,qi.target_id,qi.created_at,qi.annotators_required,qi.source,qi.assignees<>'{}' FROM gateway_eval_queue_items qi JOIN gateway_eval_queues q ON q.id=qi.queue_id
 WHERE q.deleted_at IS NULL AND qi.status='pending' AND ($2 OR q.team_id=ANY($3))
 AND ($1=ANY(qi.assignees) OR (qi.assignees='{}' AND $1=ANY(q.assignees)))
 AND NOT EXISTS(SELECT 1 FROM gateway_eval_queue_reviews r WHERE r.queue_id=qi.queue_id AND r.target_type=qi.target_type AND r.target_id=qi.target_id AND r.reviewer=$1 AND r.status IN('completed','skipped'))
 AND (SELECT count(*) FROM gateway_eval_queue_reviews r WHERE r.queue_id=qi.queue_id AND r.target_type=qi.target_type AND r.target_id=qi.target_id AND r.reviewer<>$1 AND (r.status='completed' OR (r.status='in_progress' AND r.locked_until>now())))<qi.annotators_required
 AND `+targetInCurrentOrganization("q.team_id", "qi.target_type", "qi.target_id", "qi.created_at", "qi.organization_id")+`
 ORDER BY q.created_at,q.id,qi.created_at,qi.target_type,qi.target_id LIMIT 2000`, reviewer, all, teamsArg(teams))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ReviewWork{}
	for rows.Next() {
		var w ReviewWork
		var it QueueItem
		var own bool
		if err := rows.Scan(&w.QueueID, &w.Name, &w.TeamID, &it.TargetType, &it.TargetID, &it.CreatedAt, &it.AnnotatorsRequired, &it.Source, &own); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].QueueID != w.QueueID {
			w.Items = []QueueItem{}
			out = append(out, w)
		}
		last := &out[len(out)-1]
		last.Pending++
		if own {
			last.Assigned++
		}
		if len(last.Items) < perQueue {
			it.QueueID, it.Status, it.Assignees, it.Reviews = w.QueueID, "pending", []string{}, []QueueReview{}
			last.Items = append(last.Items, it)
		}
	}
	return out, rows.Err()
}

// QueueProgress is one reviewer's place in a queue: how many items they
// finished, how many they skipped and how many are still theirs to take.
type QueueProgress struct {
	Reviewed  int `json:"reviewed"`
	Skipped   int `json:"skipped"`
	Remaining int `json:"remaining"`
}

// QueueProgressFor counts a reviewer's finished, skipped and remaining
// items in a queue, by the rule NextQueueItem applies.
func (s *Store) QueueProgressFor(ctx context.Context, c ReviewClaim) (QueueProgress, error) {
	var p QueueProgress
	err := s.pool.QueryRow(ctx, `SELECT
 (SELECT count(*) FROM gateway_eval_queue_reviews r WHERE r.queue_id=$1 AND r.reviewer=$2 AND r.status='completed'),
 (SELECT count(*) FROM gateway_eval_queue_reviews r JOIN gateway_eval_queue_items i ON i.queue_id=r.queue_id AND i.target_type=r.target_type AND i.target_id=r.target_id WHERE r.queue_id=$1 AND r.reviewer=$2 AND r.status='skipped' AND i.status='pending'),
 (SELECT count(*) FROM gateway_eval_queue_items qi WHERE qi.queue_id=$1 AND qi.status='pending'
  AND NOT EXISTS(SELECT 1 FROM gateway_eval_queue_reviews r WHERE r.queue_id=qi.queue_id AND r.target_type=qi.target_type AND r.target_id=qi.target_id AND r.reviewer=$2 AND r.status IN('completed','skipped'))
  AND ($3 OR qi.assignees='{}' OR $2=ANY(qi.assignees))
  AND (SELECT count(*) FROM gateway_eval_queue_reviews r WHERE r.queue_id=qi.queue_id AND r.target_type=qi.target_type AND r.target_id=qi.target_id AND r.reviewer<>$2 AND (($4 AND r.status='completed') OR (r.status='in_progress' AND r.locked_until>now())))<(CASE WHEN $4 THEN qi.annotators_required ELSE 1 END)
  AND `+queueItemCurrent+`)`, c.Queue.ID, c.Reviewer, c.AnyItem, c.Multi).Scan(&p.Reviewed, &p.Skipped, &p.Remaining)
	return p, err
}

// QueuesUsingScoreName lists the live queues of a team whose form holds
// the named field.
func (s *Store) QueuesUsingScoreName(ctx context.Context, team, name string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT name FROM gateway_eval_queues WHERE team_id=$1 AND deleted_at IS NULL AND $2=ANY(score_names) ORDER BY name`, team, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Automation (gateway_automations) fills a review queue or a dataset from
// live traffic: every sweep it lists what its query matches since the last
// one, samples the matches and adds them up to its caps. It only looks
// forward: nothing recorded before ActiveFrom is ever added.
type Automation struct {
	ID            string     `json:"id"`
	TeamID        string     `json:"team_id"`
	Name          string     `json:"name"`
	Description   string     `json:"description"`
	Scope         string     `json:"scope"`
	Query         string     `json:"query"`
	Destination   string     `json:"destination"`
	DestinationID string     `json:"destination_id"`
	SampleRate    float64    `json:"sample_rate"`
	MaxItems      int        `json:"max_items"`
	DailyCap      int        `json:"daily_cap"`
	Status        string     `json:"status"`
	PausedReason  string     `json:"paused_reason,omitempty"`
	Added         int64      `json:"added"`
	Matched       int64      `json:"matched"`
	AddedToday    int64      `json:"added_today"`
	ActiveFrom    time.Time  `json:"active_from"`
	CursorAt      time.Time  `json:"cursor_at"`
	LastRunAt     *time.Time `json:"last_run_at,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
	Failures      int        `json:"failures,omitempty"`
	Owner         string     `json:"owner"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

const automationColumns = `a.id,a.team_id,a.name,a.description,a.scope,a.query,a.destination,a.destination_id,a.sample_rate,a.max_items,a.daily_cap,a.status,a.paused_reason,a.added,a.matched,(SELECT count(*) FROM gateway_automation_matches m WHERE m.automation_id=a.id AND m.counted AND m.added_at>=` + utcToday + `),a.active_from,a.cursor_at,a.last_run_at,a.last_error,a.failures,a.owner,a.created_at,a.updated_at`

// automationNow is where an automation starts looking forward, on the
// gateway's clock: the one that stamps the traces and spans it matches and
// moves its cursor (RecordAutomationSweep). The database's clock can run
// ahead of it (a container's or another host's drifts), and a boundary
// taken there would pass over what was recorded right after a resume.
func automationNow() time.Time { return time.Now().UTC() }

// utcToday is the start of the current UTC day.
const utcToday = `(date_trunc('day',now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC')`

func scanAutomation(row pgx.Row) (Automation, error) {
	var a Automation
	err := row.Scan(&a.ID, &a.TeamID, &a.Name, &a.Description, &a.Scope, &a.Query, &a.Destination, &a.DestinationID, &a.SampleRate, &a.MaxItems, &a.DailyCap, &a.Status, &a.PausedReason, &a.Added, &a.Matched, &a.AddedToday, &a.ActiveFrom, &a.CursorAt, &a.LastRunAt, &a.LastError, &a.Failures, &a.Owner, &a.CreatedAt, &a.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrIdentityNotFound
	}
	return a, err
}

// CreateAutomation stores an automation within the team's bound. It looks
// forward from now on the gateway's clock (automationNow).
func (s *Store) CreateAutomation(ctx context.Context, a Automation, perTeam int, requestID string) (Automation, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return a, err
	}
	defer tx.Rollback(ctx)
	// One team's creations are decided one after the other, so the bound
	// holds under concurrent requests.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('gateway_automations:'||$1))`, a.TeamID); err != nil {
		return a, err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM gateway_automations WHERE team_id=$1 AND deleted_at IS NULL`, a.TeamID).Scan(&n); err != nil {
		return a, err
	}
	if n >= perTeam {
		return a, ErrEvalFull
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_automations(id,team_id,name,description,scope,query,destination,destination_id,sample_rate,max_items,daily_cap,status,owner,active_from,cursor_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$14)`, a.ID, a.TeamID, a.Name, a.Description, a.Scope, a.Query, a.Destination, a.DestinationID, a.SampleRate, a.MaxItems, a.DailyCap, a.Status, a.Owner, automationNow()); err != nil {
		return a, duplicate(err)
	}
	if err := evalAudit(ctx, tx, "automation.create", a.ID, a.Owner, requestID); err != nil {
		return a, err
	}
	out, err := scanAutomation(tx.QueryRow(ctx, `SELECT `+automationColumns+` FROM gateway_automations a WHERE a.id=$1`, a.ID))
	if err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

// ListAutomations lists the automations of the reader's teams.
func (s *Store) ListAutomations(ctx context.Context, all bool, teams []string) ([]Automation, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+automationColumns+` FROM gateway_automations a WHERE ($1 OR a.team_id=ANY($2)) AND a.deleted_at IS NULL ORDER BY a.created_at DESC,a.id`, all, teamsArg(teams))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Automation{}
	for rows.Next() {
		a, err := scanAutomation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// GetAutomation reads one automation of the reader's teams.
func (s *Store) GetAutomation(ctx context.Context, id string, all bool, teams []string) (Automation, error) {
	return scanAutomation(s.pool.QueryRow(ctx, `SELECT `+automationColumns+` FROM gateway_automations a WHERE a.id=$1 AND ($2 OR a.team_id=ANY($3)) AND a.deleted_at IS NULL`, id, all, teamsArg(teams)))
}

// UpdateAutomation replaces what an automation matches and where it sends
// it. The editor becomes its owner. Changing the query, the scope or the
// destination, and resuming it, start it looking forward from now: what was
// recorded while it was paused or matched something else is never added.
// Now is the gateway's clock (automationNow).
func (s *Store) UpdateAutomation(ctx context.Context, a Automation, restart bool, requestID string) (Automation, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return a, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE gateway_automations SET name=$2,description=$3,scope=$4,query=$5,destination=$6,destination_id=$7,sample_rate=$8,max_items=$9,daily_cap=$10,status=$11,paused_reason=$12,owner=$13,updated_at=clock_timestamp(),last_error='',failures=0,
 active_from=CASE WHEN $14 THEN $15 ELSE active_from END,cursor_at=CASE WHEN $14 THEN $15 ELSE cursor_at END WHERE id=$1 AND deleted_at IS NULL`, a.ID, a.Name, a.Description, a.Scope, a.Query, a.Destination, a.DestinationID, a.SampleRate, a.MaxItems, a.DailyCap, a.Status, a.PausedReason, a.Owner, restart, automationNow())
	if err != nil {
		return a, duplicate(err)
	}
	if tag.RowsAffected() == 0 {
		return a, ErrIdentityNotFound
	}
	if err := evalAudit(ctx, tx, "automation.update", a.ID, a.Owner, requestID); err != nil {
		return a, err
	}
	out, err := scanAutomation(tx.QueryRow(ctx, `SELECT `+automationColumns+` FROM gateway_automations a WHERE a.id=$1`, a.ID))
	if err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

// DeleteAutomation hides an automation; what it added stays where it is.
func (s *Store) DeleteAutomation(ctx context.Context, id, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE gateway_automations SET deleted_at=clock_timestamp(),status='paused',paused_reason='deleted' WHERE id=$1 AND deleted_at IS NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIdentityNotFound
	}
	if err := evalAudit(ctx, tx, "automation.delete", id, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// LeaseAutomation hands this replica one active automation whose last
// sweep is older than every, for lease; another replica skips it until the
// lease ends or the sweep is recorded. done lists the ones this pass
// already swept. It answers ErrIdentityNotFound when none is due.
func (s *Store) LeaseAutomation(ctx context.Context, every, lease time.Duration, done []string) (Automation, error) {
	return scanAutomation(s.pool.QueryRow(ctx, `WITH due AS (SELECT id FROM gateway_automations WHERE deleted_at IS NULL AND status='active' AND NOT (id=ANY($3)) AND (last_run_at IS NULL OR last_run_at<=now()-($1::bigint*interval '1 millisecond')) AND (leased_until IS NULL OR leased_until<now()) ORDER BY last_run_at NULLS FIRST,id FOR UPDATE SKIP LOCKED LIMIT 1),
 taken AS (UPDATE gateway_automations u SET leased_until=now()+($2::bigint*interval '1 millisecond') FROM due WHERE u.id=due.id RETURNING u.id)
 SELECT `+automationColumns+` FROM gateway_automations a JOIN taken ON taken.id=a.id`, every.Milliseconds(), lease.Milliseconds(), teamsArg(done)))
}

// LeaseAutomationByID leases one active automation for a sweep an
// administrator asked for now, whatever its last sweep's age. It answers
// ErrIdentityNotFound when the automation is not active or another sweep
// holds it.
func (s *Store) LeaseAutomationByID(ctx context.Context, id string, lease time.Duration) (Automation, error) {
	return scanAutomation(s.pool.QueryRow(ctx, `WITH taken AS (UPDATE gateway_automations u SET leased_until=now()+($2::bigint*interval '1 millisecond') WHERE u.id=$1 AND u.deleted_at IS NULL AND u.status='active' AND (u.leased_until IS NULL OR u.leased_until<now()) RETURNING u.id)
 SELECT `+automationColumns+` FROM gateway_automations a JOIN taken ON taken.id=a.id`, id, lease.Milliseconds()))
}

// AuditRunNow records that the audit actor of ctx (WithAuditActor) asked
// for a background pass now (an automation's sweep, a migration batch, a
// worker tick): action names the pass and target what it ran on.
func (s *Store) AuditRunNow(ctx context.Context, action, target, requestID string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES($1,$2,$3,$4)`, action, target, auditActor(ctx), requestID)
	return err
}

// AutomationSweep is the outcome of one sweep. Failed says the sweep could
// not read or write: the cursor stays and the failure is counted. Restart
// makes the automation look forward from the sweep's time only (its day's
// share is in, or its feature was off): nothing recorded before is added
// later.
type AutomationSweep struct {
	CursorAt     time.Time
	Matched      int64
	PausedReason string
	Error        string
	Failed       bool
	Restart      bool
}

// AutomationMaxFailures is how many sweeps in a row may fail before the
// automation pauses with the reason sweep_failing.
const AutomationMaxFailures = 20

// RecordAutomationSweep closes a sweep: the cursor moves forward unless
// the sweep failed, the lease ends, and a reason pauses the automation.
func (s *Store) RecordAutomationSweep(ctx context.Context, id string, r AutomationSweep) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_automations SET
 cursor_at=CASE WHEN $6 THEN cursor_at ELSE GREATEST(cursor_at,$2) END,
 active_from=CASE WHEN $7 AND NOT $6 THEN GREATEST(active_from,$2) ELSE active_from END,
 matched=matched+$3,last_run_at=clock_timestamp(),leased_until=NULL,last_error=$5,
 failures=CASE WHEN $6 THEN failures+1 ELSE 0 END,
 status=CASE WHEN $4<>'' OR ($6 AND failures+1>=$8) THEN 'paused' ELSE status END,
 paused_reason=CASE WHEN $4<>'' THEN $4 WHEN $6 AND failures+1>=$8 THEN 'sweep_failing' ELSE paused_reason END WHERE id=$1`, id, r.CursorAt, r.Matched, r.PausedReason, r.Error, r.Failed, r.Restart, AutomationMaxFailures)
	return err
}

// ErrAutomationCapped: the automation has added what it may, in all or
// today.
var ErrAutomationCapped = errors.New("the automation reached its cap")

// reserve remembers a matched target and counts it against the caps, in
// tx: the count and both caps are decided on the automation's row, so two
// replicas never add more than max_items in all or daily_cap in a UTC day.
// fresh is false when the automation already saw the target.
func reserveAutomationMatch(ctx context.Context, tx pgx.Tx, id, targetType, targetID string) (fresh bool, err error) {
	var max, daily int
	var added, today int64
	if err := tx.QueryRow(ctx, `SELECT max_items,daily_cap,added FROM gateway_automations WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, id).Scan(&max, &daily, &added); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, ErrIdentityNotFound
		}
		return false, err
	}
	// Counted in a statement of its own, after the row lock: it sees what
	// the holder of the lock before this one committed.
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM gateway_automation_matches m WHERE m.automation_id=$1 AND m.counted AND m.added_at>=`+utcToday, id).Scan(&today); err != nil {
		return false, err
	}
	if added >= int64(max) || (daily > 0 && today >= int64(daily)) {
		return false, ErrAutomationCapped
	}
	tag, err := tx.Exec(ctx, `INSERT INTO gateway_automation_matches(automation_id,target_type,target_id) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, id, targetType, targetID)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	_, err = tx.Exec(ctx, `UPDATE gateway_automations SET added=added+1 WHERE id=$1`, id)
	return true, err
}

// uncount keeps a match remembered without counting it against the caps:
// its target was not added (already in the queue, or nothing to copy).
func uncountAutomationMatch(ctx context.Context, tx pgx.Tx, id, targetType, targetID string) error {
	if _, err := tx.Exec(ctx, `UPDATE gateway_automation_matches SET counted=false WHERE automation_id=$1 AND target_type=$2 AND target_id=$3`, id, targetType, targetID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE gateway_automations SET added=added-1 WHERE id=$1`, id)
	return err
}

// AutomationQueueItem adds one matched target to the automation's queue,
// within its caps (ErrAutomationCapped past them). A target the automation
// already added, and one the queue already holds, are not added again; it
// reports whether this call added the item, and whether the automation saw
// the target for the first time.
func (s *Store) AutomationQueueItem(ctx context.Context, a Automation, targetType, targetID string, required int, organization string) (added, fresh bool, err error) {
	if required < 1 {
		required = 1
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, false, err
	}
	defer tx.Rollback(ctx)
	if fresh, err = reserveAutomationMatch(ctx, tx, a.ID, targetType, targetID); err != nil || !fresh {
		return false, false, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO gateway_eval_queue_items(queue_id,target_type,target_id,status,annotators_required,source,automation_id,added_by,organization_id) SELECT q.id,$2,$3,'pending',$4,'automation',$5,$5,`+automationItemOrganization+` FROM gateway_eval_queues q WHERE q.id=$1 AND q.deleted_at IS NULL ON CONFLICT DO NOTHING`, a.DestinationID, targetType, targetID, required, a.ID, organization)
	if err != nil {
		return false, false, err
	}
	if tag.RowsAffected() == 0 {
		// Already in the queue (added by hand): remembered, so the next
		// sweep does not try it again, and not counted.
		if err := uncountAutomationMatch(ctx, tx, a.ID, targetType, targetID); err != nil {
			return false, false, err
		}
		return false, true, tx.Commit(ctx)
	}
	return true, true, tx.Commit(ctx)
}

// RememberAutomationMatch records a target the automation matched and
// could not add (nothing to copy), so later sweeps pass it over; it does
// not count against the caps.
func (s *Store) RememberAutomationMatch(ctx context.Context, id, targetType, targetID string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_automation_matches(automation_id,target_type,target_id,counted) VALUES($1,$2,$3,false) ON CONFLICT DO NOTHING`, id, targetType, targetID)
	return err
}

// AutomationMatched reports whether the automation already saw a target.
func (s *Store) AutomationMatched(ctx context.Context, id, targetType, targetID string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_automation_matches WHERE automation_id=$1 AND target_type=$2 AND target_id=$3)`, id, targetType, targetID).Scan(&ok)
	return ok, err
}

// ReserveAutomationMatch counts a matched target against the automation's
// caps before its dataset item is written (ErrAutomationCapped past them);
// fresh is false when the automation already saw the target.
func (s *Store) ReserveAutomationMatch(ctx context.Context, id, targetType, targetID string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	fresh, err := reserveAutomationMatch(ctx, tx, id, targetType, targetID)
	if err != nil || !fresh {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// ReleaseAutomationMatch gives back the count of a reserved target that
// was not added. forget also drops the memory of it, so a later sweep
// tries it again (a write failed); otherwise it stays remembered (there
// was nothing to copy).
func (s *Store) ReleaseAutomationMatch(ctx context.Context, id, targetType, targetID string, forget bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := uncountAutomationMatch(ctx, tx, id, targetType, targetID); err != nil {
		return err
	}
	if forget {
		if _, err := tx.Exec(ctx, `DELETE FROM gateway_automation_matches WHERE automation_id=$1 AND target_type=$2 AND target_id=$3`, id, targetType, targetID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// PurgeAutomationMatches drops the remembered matches an automation can
// no longer meet again: older than keep, which is longer than any
// lookback, and every match of a deleted automation.
func (s *Store) PurgeAutomationMatches(ctx context.Context, keep time.Duration) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_automation_matches m USING gateway_automations a WHERE a.id=m.automation_id AND (a.deleted_at IS NOT NULL OR m.added_at<now()-($1::bigint*interval '1 millisecond'))`, keep.Milliseconds())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
