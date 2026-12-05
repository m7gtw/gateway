package store

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// Evals phase 2: opt-in capture of live traffic, evaluation rules
// that judge captured requests, annotation queues and score agreement.

type CapturePolicy struct {
	TeamID        string    `json:"team_id"`
	Enabled       bool      `json:"enabled"`
	SampleRate    float64   `json:"sample_rate"`
	Models        []string  `json:"models"`
	RetentionDays int       `json:"retention_days"`
	UpdatedBy     string    `json:"updated_by"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type Capture struct {
	RequestID string `json:"request_id"`
	// Organization is the one the request was admitted under;
	// empty records none.
	Organization string    `json:"-"`
	TeamID       string    `json:"team_id"`
	Model        string    `json:"model"`
	Content      []byte    `json:"-"`
	CreatedAt    time.Time `json:"created_at"`
	ExpiresAt    time.Time `json:"expires_at"`
	// Context names the encryption context of Content:
	// CaptureContextTeam binds the team and the request ID,
	// CaptureContextRequest is a capture written before migration 199,
	// bound to the request ID alone, when the ID had one capture.
	Context string `json:"-"`
	// Store names where the capture lives: CaptureStoreContent
	// for a content capture record with the evaluation purpose, whose ID is
	// CaptureID and whose envelope is Record; CaptureStoreEvaluation for a
	// capture of before, kept until it expires.
	Store     string          `json:"store"`
	CaptureID string          `json:"capture_id,omitempty"`
	Record    *ContentCapture `json:"-"`
}

const (
	CaptureStoreContent    = "content_capture"
	CaptureStoreEvaluation = "evaluation_capture"
)

const (
	CaptureContextTeam    = "team"
	CaptureContextRequest = "request"
)

// CaptureAAD is the encryption context of a capture's content.
func CaptureAAD(context, team, requestID string) string {
	if context == CaptureContextRequest {
		return "eval_capture:" + requestID
	}
	return "eval_capture:v2:" + team + ":" + requestID
}

type EvalRule struct {
	ID          string   `json:"id"`
	TeamID      string   `json:"team_id"`
	Name        string   `json:"name"`
	EvaluatorID string   `json:"evaluator_id"`
	SampleRate  float64  `json:"sample_rate"`
	Models      []string `json:"models"`
	// Filter narrows the rule to tagged, keyed, end-user or session traffic
	//.
	Filter EvalRuleFilter `json:"filter"`
	// FilterQuery is the rule's whole filter (models, tags, keys, end
	// users, session, query) written as one query of the query language:
	// the gateway fills it on reads, and pasting it in the
	// request log shows the traffic the rule reads.
	FilterQuery  string    `json:"filter_query,omitempty"`
	Status       string    `json:"status"`
	PausedReason string    `json:"paused_reason,omitempty"`
	CreatedBy    string    `json:"created_by"`
	CreatedAt    time.Time `json:"created_at"`
	// MigratedTo is the evaluator that took this rule's live configuration
	// when evaluators folded the rules into evaluators; a
	// migrated rule is read-only.
	MigratedTo string `json:"migrated_to,omitempty"`
	Pending    int    `json:"pending_jobs"`
	Done       int    `json:"done_jobs"`
	Failed     int    `json:"failed_jobs"`
}

type EvalRuleFilter struct {
	Tags            map[string]string `json:"tags,omitempty"`
	Keys            []string          `json:"keys,omitempty"`
	EndUsers        []string          `json:"end_users,omitempty"`
	SessionRequired bool              `json:"session_required,omitempty"`
	// Query narrows the rule with the query language's rules scope:
	// model, key, end_user, session and tag.<name>, joined to
	// the conditions above by AND.
	Query string `json:"query,omitempty"`
}

type AnnotationQueue struct {
	ID          string    `json:"id"`
	TeamID      string    `json:"team_id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	ScoreNames  []string  `json:"score_names"`
	Assignees   []string  `json:"assignees"`
	CreatedAt   time.Time `json:"created_at"`
	Pending     int       `json:"pending"`
	Completed   int       `json:"completed"`
	// CanAnnotate is computed per reader by the handler.
	CanAnnotate bool `json:"can_annotate"`
	// Review v2 (migration 250). Scope limits what the queue
	// holds (any keeps the queue of before); Instructions is what a
	// reviewer reads before the first item; AnnotatorsPerItem is how many
	// people review each item added from now on; LockTimeoutSeconds is how
	// long one reviewer keeps an opened item; RequiredNames are the fields
	// a review cannot leave empty.
	Scope              string   `json:"scope"`
	Instructions       string   `json:"instructions"`
	AnnotatorsPerItem  int      `json:"annotators_per_item"`
	LockTimeoutSeconds int      `json:"lock_timeout_seconds"`
	CommentsEnabled    bool     `json:"comments_enabled"`
	RequiredNames      []string `json:"required_names"`
	// Disagreements counts the items whose reviewers differ on a field;
	// Unresolved those among them with no final value yet.
	Disagreements int `json:"disagreements"`
	Unresolved    int `json:"unresolved"`
	// Automations counts the active automations that fill the queue.
	Automations int `json:"automations"`
}

type QueueItem struct {
	QueueID string `json:"queue_id"`
	// Organization is, when an item is added, the one the gateway records
	// for the queue's team; empty records none. Never shown.
	Organization string     `json:"-"`
	TargetType   string     `json:"target_type"`
	TargetID     string     `json:"target_id"`
	Status       string     `json:"status"`
	LockedBy     string     `json:"locked_by,omitempty"`
	LockedUntil  *time.Time `json:"locked_until,omitempty"`
	CompletedBy  string     `json:"completed_by,omitempty"`
	CompletedAt  *time.Time `json:"completed_at,omitempty"`
	CreatedAt    *time.Time `json:"created_at,omitempty"`
	// Review v2: how many reviews complete the item, where it
	// came from, who it is assigned to (empty: the queue's reviewers), each
	// reviewer's review and the final value of each field.
	AnnotatorsRequired int                   `json:"annotators_required"`
	Source             string                `json:"source"`
	AutomationID       string                `json:"automation_id,omitempty"`
	Assignees          []string              `json:"assignees"`
	Reviews            []QueueReview         `json:"reviews"`
	Finals             map[string]QueueFinal `json:"finals,omitempty"`
	Disagreement       bool                  `json:"disagreement"`
	Unresolved         bool                  `json:"unresolved"`
	// FormerOrganization: the target was recorded before the queue's team
	// moved to its current organization. The item is listed, never
	// reviewed, and its answers and finals are withheld.
	FormerOrganization bool `json:"former_organization,omitempty"`
}

// migrateQueueManagement (v71) adds the description and the
// assignees of a queue, and sessions as queue targets.
func migrateQueueManagement(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=71)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_eval_queues ADD COLUMN description TEXT NOT NULL DEFAULT '' CHECK(char_length(description)<=1000),ADD COLUMN assignees TEXT[] NOT NULL DEFAULT '{}',ADD COLUMN updated_at TIMESTAMPTZ;
ALTER TABLE gateway_eval_queue_items DROP CONSTRAINT gateway_eval_queue_items_target_type_check,ADD CONSTRAINT gateway_eval_queue_items_target_type_check CHECK(target_type IN('request','session','run_item'));
INSERT INTO gateway_schema_migrations(version) VALUES(71)`)
	return e
}

func migrateEvalsLive(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=58)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_eval_capture_policies(team_id TEXT PRIMARY KEY,enabled BOOLEAN NOT NULL,sample_rate DOUBLE PRECISION NOT NULL CHECK(sample_rate>0 AND sample_rate<=1),models TEXT[] NOT NULL DEFAULT '{}',retention_days INT NOT NULL CHECK(retention_days BETWEEN 1 AND 90),updated_by TEXT NOT NULL,updated_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE TABLE gateway_eval_captures(request_id TEXT PRIMARY KEY,team_id TEXT NOT NULL,model TEXT NOT NULL,content BYTEA NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT now(),expires_at TIMESTAMPTZ NOT NULL);
CREATE INDEX gateway_eval_captures_team_idx ON gateway_eval_captures(team_id,created_at DESC);
CREATE INDEX gateway_eval_captures_expiry_idx ON gateway_eval_captures(expires_at);
CREATE TABLE gateway_eval_rules(id TEXT PRIMARY KEY,team_id TEXT NOT NULL,name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 80),evaluator_id TEXT NOT NULL,sample_rate DOUBLE PRECISION NOT NULL CHECK(sample_rate>0 AND sample_rate<=1),models TEXT[] NOT NULL DEFAULT '{}',status TEXT NOT NULL CHECK(status IN('active','paused')),paused_reason TEXT,created_by TEXT NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT now(),deleted_at TIMESTAMPTZ);
CREATE TABLE gateway_eval_jobs(id BIGSERIAL PRIMARY KEY,rule_id TEXT NOT NULL REFERENCES gateway_eval_rules(id),request_id TEXT NOT NULL,status TEXT NOT NULL CHECK(status IN('pending','running','done','failed')),attempts INT NOT NULL DEFAULT 0,next_at TIMESTAMPTZ NOT NULL DEFAULT now(),error TEXT,created_at TIMESTAMPTZ NOT NULL DEFAULT now(),UNIQUE(rule_id,request_id));
CREATE INDEX gateway_eval_jobs_due_idx ON gateway_eval_jobs(next_at) WHERE status='pending';
CREATE TABLE gateway_eval_queues(id TEXT PRIMARY KEY,team_id TEXT NOT NULL,name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 80),score_names TEXT[] NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT now(),deleted_at TIMESTAMPTZ);
CREATE TABLE gateway_eval_queue_items(queue_id TEXT NOT NULL REFERENCES gateway_eval_queues(id) ON DELETE CASCADE,target_type TEXT NOT NULL CHECK(target_type IN('request','run_item')),target_id TEXT NOT NULL,status TEXT NOT NULL CHECK(status IN('pending','completed')),locked_by TEXT,locked_until TIMESTAMPTZ,completed_by TEXT,completed_at TIMESTAMPTZ,created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),PRIMARY KEY(queue_id,target_type,target_id));
INSERT INTO gateway_schema_migrations(version) VALUES(58)`)
	return e
}

// --- capture policies ---

func (s *Store) CapturePolicies(ctx context.Context, all bool, teams []string) ([]CapturePolicy, error) {
	rows, err := s.pool.Query(ctx, `SELECT team_id,enabled,sample_rate,models,retention_days,updated_by,updated_at FROM gateway_eval_capture_policies WHERE $1::bool IS NOT NULL AND `+evalTeams+` ORDER BY team_id`, true, all, teamsArg(teams))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CapturePolicy{}
	for rows.Next() {
		var p CapturePolicy
		if err := rows.Scan(&p.TeamID, &p.Enabled, &p.SampleRate, &p.Models, &p.RetentionDays, &p.UpdatedBy, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) PutCapturePolicy(ctx context.Context, p CapturePolicy, requestID string) (CapturePolicy, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return p, err
	}
	defer tx.Rollback(ctx)
	if p.Models == nil {
		p.Models = []string{}
	}
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_eval_capture_policies(team_id,enabled,sample_rate,models,retention_days,updated_by) VALUES($1,$2,$3,$4,$5,$6)
ON CONFLICT(team_id) DO UPDATE SET enabled=EXCLUDED.enabled,sample_rate=EXCLUDED.sample_rate,models=EXCLUDED.models,retention_days=EXCLUDED.retention_days,updated_by=EXCLUDED.updated_by,updated_at=now() RETURNING updated_at`, p.TeamID, p.Enabled, p.SampleRate, p.Models, p.RetentionDays, p.UpdatedBy).Scan(&p.UpdatedAt); err != nil {
		return p, err
	}
	if err = evalAudit(ctx, tx, "capture_policy.put", p.TeamID, p.UpdatedBy, requestID); err != nil {
		return p, err
	}
	return p, tx.Commit(ctx)
}

// --- captures ---

// StoreCapture saves an encrypted capture and queues every active rule of
// the team that matches the model and samples this request. Request IDs
// are chosen by clients, so two teams (two organizations in multi-tenant
// mode) may send the same one: each team keeps its own capture of it
// (migration 199), and a rule is only ever queued on its own
// team's capture. Content is encrypted under CaptureAAD(team).
func (s *Store) StoreCapture(ctx context.Context, c Capture, ruleIDs []string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_eval_team_captures(request_id,team_id,model,content,expires_at,content_context,organization_id) VALUES($1,$2,$3,$4,$5,'team',NULLIF($6,'')) ON CONFLICT(team_id,request_id) DO NOTHING`, c.RequestID, c.TeamID, c.Model, c.Content, c.ExpiresAt, c.Organization); err != nil {
		return err
	}
	for _, rule := range ruleIDs {
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_eval_jobs(rule_id,request_id,status,organization_id) SELECT $1,$2,'pending',NULLIF($4,'') WHERE EXISTS(SELECT 1 FROM gateway_eval_team_captures WHERE request_id=$2 AND team_id=$3) ON CONFLICT DO NOTHING`, rule, c.RequestID, c.TeamID, c.Organization); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// GetCapture reads a retained capture of requestID within the scope, of
// team when it is not empty, otherwise the newest one the scope reads.
func (s *Store) GetCapture(ctx context.Context, team, requestID string, all bool, teams []string) (Capture, error) {
	// The content store first: a request captured there for
	// evaluation is read there; the captures of before answer otherwise.
	if c, err := s.evaluationCapture(ctx, team, requestID, all, teams); !errors.Is(err, ErrIdentityNotFound) {
		return c, err
	}
	c := Capture{Store: CaptureStoreEvaluation}
	err := s.pool.QueryRow(ctx, `SELECT request_id,team_id,model,content,created_at,expires_at,content_context FROM gateway_eval_team_captures WHERE request_id=$1 AND ($2 OR `+requestRows("gateway_eval_team_captures.team_id", "gateway_eval_team_captures.request_id", "gateway_eval_team_captures.created_at", "gateway_eval_team_captures.organization_id", "$3")+`) AND ($4='' OR team_id=$4) AND expires_at>now() ORDER BY created_at DESC,team_id LIMIT 1`, requestID, all, teamsArg(teams), team).Scan(&c.RequestID, &c.TeamID, &c.Model, &c.Content, &c.CreatedAt, &c.ExpiresAt, &c.Context)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrIdentityNotFound
	}
	return c, err
}

func (s *Store) ListCaptures(ctx context.Context, all bool, teams []string, limit int) ([]Capture, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	out, err := s.listEvaluationCaptures(ctx, all, teams, limit)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT request_id,team_id,model,created_at,expires_at FROM gateway_eval_team_captures WHERE $1::bool IS NOT NULL AND ($2 OR `+requestRows("gateway_eval_team_captures.team_id", "gateway_eval_team_captures.request_id", "gateway_eval_team_captures.created_at", "gateway_eval_team_captures.organization_id", "$3")+`) AND expires_at>now() ORDER BY created_at DESC LIMIT $4`, true, all, teamsArg(teams), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		c := Capture{Store: CaptureStoreEvaluation}
		if err := rows.Scan(&c.RequestID, &c.TeamID, &c.Model, &c.CreatedAt, &c.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Newest first across both stores, one entry per team and request (the
	// content store's when both hold it), within the same limit.
	seen := map[[2]string]bool{}
	kept := out[:0]
	for _, c := range out {
		if key := [2]string{c.TeamID, c.RequestID}; !seen[key] {
			seen[key] = true
			kept = append(kept, c)
		}
	}
	out = kept
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// PurgeCaptures deletes expired captures; content never outlives retention.
func (s *Store) PurgeCaptures(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_eval_team_captures WHERE expires_at<=now()`)
	return tag.RowsAffected(), err
}

// --- rules and jobs ---

const ruleFields = `r.id,r.team_id,r.name,r.evaluator_id,r.sample_rate,r.models,r.filter,r.status,COALESCE(r.paused_reason,''),r.created_by,r.created_at,COALESCE(r.migrated_to,'')`

func scanRule(row pgx.Row) (EvalRule, error) {
	var r EvalRule
	err := row.Scan(&r.ID, &r.TeamID, &r.Name, &r.EvaluatorID, &r.SampleRate, &r.Models, &r.Filter, &r.Status, &r.PausedReason, &r.CreatedBy, &r.CreatedAt, &r.MigratedTo, &r.Pending, &r.Done, &r.Failed)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrIdentityNotFound
	}
	return r, err
}

// ReleaseJob returns a running job the worker stopped before judging it
// (shutdown, drain) to the queue, giving back its attempt: nothing was spent.
func (s *Store) ReleaseJob(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_eval_jobs SET status='pending',attempts=GREATEST(attempts-1,0),next_at=now(),lease_owner=NULL,lease_until=NULL WHERE id=$1 AND status='running'`, id)
	return err
}

// RecoverJobs returns to the queue the running jobs whose lease expired: the
// replica that claimed them stopped without finishing. Jobs of replicas
// still alive keep running. A running job without a lease was claimed by a
// replica of an older version: it gets a lease now, and is recovered only if
// nobody finishes it before that lease expires.
func (s *Store) RecoverJobs(ctx context.Context) (int64, error) {
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_eval_jobs SET lease_until=now()+make_interval(secs=>$1) WHERE status='running' AND lease_until IS NULL`, seconds(EvalJobLease)); err != nil {
		return 0, err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_eval_jobs SET status='pending',next_at=now(),lease_owner=NULL,lease_until=NULL WHERE status='running' AND lease_until<now()`)
	return tag.RowsAffected(), err
}

// --- annotation queues ---

func (s *Store) CreateQueue(ctx context.Context, q AnnotationQueue, actor, requestID string) (AnnotationQueue, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return q, err
	}
	defer tx.Rollback(ctx)
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_eval_queues(id,team_id,name,description,score_names,assignees,scope,instructions,annotators_per_item,lock_timeout_seconds,comments_enabled,required_names) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) RETURNING created_at`, q.ID, q.TeamID, q.Name, q.Description, q.ScoreNames, q.Assignees, q.Scope, q.Instructions, q.AnnotatorsPerItem, q.LockTimeoutSeconds, q.CommentsEnabled, teamsArg(q.RequiredNames)).Scan(&q.CreatedAt); err != nil {
		return q, duplicate(err)
	}
	if err = evalAudit(ctx, tx, "queue.create", q.ID, actor, requestID); err != nil {
		return q, err
	}
	return q, tx.Commit(ctx)
}

// The disagreement counters leave out items recorded under a team's former
// organization, whose flags are never shown (scanQueueItem).
var queueColumns = `q.id,q.team_id,q.name,q.description,q.score_names,q.assignees,q.created_at,(SELECT count(*) FROM gateway_eval_queue_items i WHERE i.queue_id=q.id AND i.status='pending'),(SELECT count(*) FROM gateway_eval_queue_items i WHERE i.queue_id=q.id AND i.status='completed'),q.scope,q.instructions,q.annotators_per_item,q.lock_timeout_seconds,q.comments_enabled,q.required_names,(SELECT count(*) FROM gateway_eval_queue_items qi WHERE qi.queue_id=q.id AND qi.disagreement AND ` + queueItemCurrent + `),(SELECT count(*) FROM gateway_eval_queue_items qi WHERE qi.queue_id=q.id AND qi.unresolved AND ` + queueItemCurrent + `),(SELECT count(*) FROM gateway_automations a WHERE a.destination='queue' AND a.destination_id=q.id AND a.status='active' AND a.deleted_at IS NULL)`

func scanQueue(row pgx.Row) (AnnotationQueue, error) {
	var q AnnotationQueue
	err := row.Scan(&q.ID, &q.TeamID, &q.Name, &q.Description, &q.ScoreNames, &q.Assignees, &q.CreatedAt, &q.Pending, &q.Completed, &q.Scope, &q.Instructions, &q.AnnotatorsPerItem, &q.LockTimeoutSeconds, &q.CommentsEnabled, &q.RequiredNames, &q.Disagreements, &q.Unresolved, &q.Automations)
	if errors.Is(err, pgx.ErrNoRows) {
		return q, ErrIdentityNotFound
	}
	return q, err
}

func (s *Store) ListQueues(ctx context.Context, all bool, teams []string) ([]AnnotationQueue, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+queueColumns+` FROM gateway_eval_queues q WHERE $1::bool IS NOT NULL AND ($2 OR q.team_id = ANY($3)) AND q.deleted_at IS NULL ORDER BY q.created_at DESC`, true, all, teamsArg(teams))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AnnotationQueue{}
	for rows.Next() {
		q, err := scanQueue(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

func (s *Store) GetQueue(ctx context.Context, id string, all bool, teams []string) (AnnotationQueue, error) {
	return scanQueue(s.pool.QueryRow(ctx, `SELECT `+queueColumns+` FROM gateway_eval_queues q WHERE q.id=$1 AND ($2 OR q.team_id = ANY($3)) AND q.deleted_at IS NULL`, id, all, teamsArg(teams)))
}

// UpdateQueue changes what a queue asks and who works it; the team is fixed.
func (s *Store) UpdateQueue(ctx context.Context, q AnnotationQueue, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE gateway_eval_queues SET name=$2,description=$3,score_names=$4,assignees=$5,scope=$6,instructions=$7,annotators_per_item=$8,lock_timeout_seconds=$9,comments_enabled=$10,required_names=$11,updated_at=now() WHERE id=$1 AND deleted_at IS NULL`, q.ID, q.Name, q.Description, q.ScoreNames, q.Assignees, q.Scope, q.Instructions, q.AnnotatorsPerItem, q.LockTimeoutSeconds, q.CommentsEnabled, teamsArg(q.RequiredNames))
	if err != nil {
		return duplicate(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrIdentityNotFound
	}
	if err = evalAudit(ctx, tx, "queue.update", q.ID, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DeleteQueue hides a queue; the scores it produced belong to their targets
// and stay.
func (s *Store) DeleteQueue(ctx context.Context, id, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE gateway_eval_queues SET deleted_at=now() WHERE id=$1 AND deleted_at IS NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIdentityNotFound
	}
	if err = evalAudit(ctx, tx, "queue.delete", id, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// sessionCaptureScope keeps, of a session's captures, those recorded in the
// team's current organization. Joining by request ID to the request
// log rows of the current organization is not enough: a request ID the team
// sent in its former organization and again in the session keeps the
// former organization's capture (one capture per team and request ID), and
// that capture would be served as the new request's. A capture that
// records no organization keeps the time rule: the request log row nearest
// to it must be the current organization's.
func sessionCaptureScope(team, request, at, column string) string {
	return requestInCurrentOrganization(team, request, at, column)
}

// SessionCaptures returns the captured turns of a team's session in order,
// at most limit, and how many requests the session has in all.
func (s *Store) SessionCaptures(ctx context.Context, team, session string, limit int) ([]Capture, int, error) {
	var total int
	if err := s.pool.QueryRow(ctx, `SELECT count(DISTINCT request_id) FROM gateway_usage_events WHERE team=$1 AND session_id=$2`+inCurrentOrganization("organization_id"), team, session).Scan(&total); err != nil {
		return nil, 0, err
	}
	content, err := s.sessionEvaluationCaptures(ctx, team, session, limit)
	if err != nil {
		return nil, 0, err
	}
	rows, err := s.pool.Query(ctx, `SELECT e.at,c.request_id,c.team_id,c.model,c.content,c.created_at,c.expires_at,c.content_context FROM gateway_eval_team_captures c JOIN (SELECT request_id,min(occurred_at) AS at FROM gateway_usage_events WHERE team=$1 AND session_id=$2`+inCurrentOrganization("organization_id")+` GROUP BY request_id) e ON e.request_id=c.request_id WHERE c.team_id=$1 AND `+sessionCaptureScope("c.team_id", "c.request_id", "c.created_at", "c.organization_id")+` AND c.expires_at>now() ORDER BY e.at,c.request_id LIMIT $3`, team, session, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	legacy := []sessionTurn{}
	for rows.Next() {
		t := sessionTurn{c: Capture{Store: CaptureStoreEvaluation}}
		if err := rows.Scan(&t.at, &t.c.RequestID, &t.c.TeamID, &t.c.Model, &t.c.Content, &t.c.CreatedAt, &t.c.ExpiresAt, &t.c.Context); err != nil {
			return nil, 0, err
		}
		legacy = append(legacy, t)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return mergeSessionTurns(content, legacy, limit), total, nil
}

func (s *Store) RunItem(ctx context.Context, runID, itemID string) (EvalRunItem, error) {
	items, err := s.RunItems(ctx, runID)
	if err != nil {
		return EvalRunItem{}, err
	}
	for _, it := range items {
		if it.ItemID == itemID {
			return it, nil
		}
	}
	return EvalRunItem{}, ErrIdentityNotFound
}

// ScorePairs returns pairs of two score names on the same targets of a
// team: of its current organization, or with organization named, of what
// the team recorded in that one (recordedIn).
func (s *Store) ScorePairs(ctx context.Context, team, organization, a, b string) ([][2]EvalScore, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+prefixed("x")+`,`+prefixed("y")+` FROM gateway_eval_scores x JOIN gateway_eval_scores y ON y.team_id=x.team_id AND y.target_type=x.target_type AND y.target_id=x.target_id AND y.name=$3 WHERE x.team_id=$1 AND `+recordedIn("x.organization_id", "$1", "$4")+` AND `+recordedIn("y.organization_id", "$1", "$4")+` AND x.name=$2 AND x.status='ok' AND x.valid AND y.status='ok' AND y.valid LIMIT 10000`, team, a, b, organization)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := [][2]EvalScore{}
	for rows.Next() {
		var x, y EvalScore
		var mx, my []byte
		if err := rows.Scan(&x.ID, &x.TeamID, &x.Name, &x.DataType, &x.Value, &x.StringVal, &x.Comment, &x.Source, &x.TargetType, &x.TargetID, &x.RunID, &x.ConfigID, &mx, &x.CreatedBy, &x.CreatedAt,
			&y.ID, &y.TeamID, &y.Name, &y.DataType, &y.Value, &y.StringVal, &y.Comment, &y.Source, &y.TargetType, &y.TargetID, &y.RunID, &y.ConfigID, &my, &y.CreatedBy, &y.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, [2]EvalScore{x, y})
	}
	return out, rows.Err()
}

func prefixed(alias string) string {
	cols := []string{"id", "team_id", "name", "data_type", "value", "COALESCE(string_value,'')", "COALESCE(comment,'')", "source", "target_type", "target_id", "COALESCE(run_id,'')", "COALESCE(config_id,'')", "metadata", "created_by", "created_at"}
	out := ""
	for i, c := range cols {
		if i > 0 {
			out += ","
		}
		if len(c) > 9 && c[:9] == "COALESCE(" {
			out += "COALESCE(" + alias + "." + c[9:]
		} else {
			out += alias + "." + c
		}
	}
	return out
}
