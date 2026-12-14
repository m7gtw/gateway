package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Per-end-user deletion. One durable job per (team, end user) erases
// what the gateway stored about a client-declared X-Gateway-End-User value
// inside one team, in bounded batches, without touching financial evidence:
//
//   - request-log rows (usage events) and finalized durable receipts keep
//     their tokens, status, cost proof and fingerprints; only end_user is
//     cleared, so totals, valuations, rollups and the ledger stay intact;
//   - captured content, evaluation captures and persisted client addresses
//     of those requests are deleted;
//   - budget counters keyed "team/end user" are financial evidence and stay
//     until their own windows age out; the dry run reports how many.
//
// The value is held only while the job runs and is cleared, together with
// its digest, when the job completes. Audit rows name the job, never the
// value. Active legal holds refuse new jobs and pause running ones.

// endUserQuietPeriod is how long a finalized receipt waits before its
// end user is cleared: a retried finalization must still find it.
const endUserQuietPeriod = "15 minutes"

// EndUserMinSettle is the shortest settling period. A request already in
// flight at the cutoff writes its usage row when it ends, so a job that
// erased everything it found stays "settling" until cutoff + settle (the
// caller passes the longest request it allows, at least this) and sweeps
// once more.
const EndUserMinSettle = 15 * time.Minute

// endUserAbandonedReceipt: a receipt never finalized (pending or
// reconciled as indeterminate) whose lease and last update are this old is
// treated as abandoned; no finalization can plausibly still arrive.
const endUserAbandonedReceipt = "24 hours"

var (
	ErrEndUserDeletionNotFound = errors.New("end-user deletion job not found")
)

func migrateEndUserDeletions(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=133)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_end_user_deletions(
		id TEXT PRIMARY KEY CHECK(id ~ '^eud_[a-f0-9]{32}$'),
		team TEXT NOT NULL CHECK(char_length(team) BETWEEN 1 AND 128),
		end_user TEXT CHECK(end_user IS NULL OR char_length(end_user) BETWEEN 1 AND 128),
		subject_digest TEXT CHECK(subject_digest IS NULL OR subject_digest ~ '^[a-f0-9]{64}$'),
		state TEXT NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','held','waiting_receipts','settling','completed')),
		cutoff TIMESTAMPTZ NOT NULL,
		requested_by TEXT NOT NULL,
		request_id TEXT NOT NULL,
		created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
		updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
		completed_at TIMESTAMPTZ,
		usage_events BIGINT NOT NULL DEFAULT 0,
		durable_receipts BIGINT NOT NULL DEFAULT 0,
		content_captures BIGINT NOT NULL DEFAULT 0,
		eval_captures BIGINT NOT NULL DEFAULT 0,
		eval_annotations BIGINT NOT NULL DEFAULT 0,
		client_sources BIGINT NOT NULL DEFAULT 0,
		deferred_receipts BIGINT NOT NULL DEFAULT 0,
		attempts INTEGER NOT NULL DEFAULT 0,
		last_error TEXT NOT NULL DEFAULT '',
		CHECK((state='completed') = (end_user IS NULL AND subject_digest IS NULL AND completed_at IS NOT NULL)));
	CREATE UNIQUE INDEX gateway_end_user_deletions_open_idx ON gateway_end_user_deletions(subject_digest) WHERE state<>'completed';
	CREATE INDEX gateway_end_user_deletions_queue_idx ON gateway_end_user_deletions(updated_at,id) WHERE state<>'completed';
	CREATE INDEX gateway_end_user_deletions_recent_idx ON gateway_end_user_deletions(created_at DESC,id);
	CREATE INDEX gateway_durable_usage_end_user_idx ON gateway_durable_usage(team,end_user) WHERE end_user IS NOT NULL;
	INSERT INTO gateway_schema_migrations(version) VALUES(133)`)
	return e
}

func endUserDigest(team, endUser string) string {
	sum := sha256.Sum256([]byte(team + "\x00" + endUser))
	return hex.EncodeToString(sum[:])
}

// EndUserDeletionCounts are rows affected (job) or matching (dry run).
type EndUserDeletionCounts struct {
	UsageEvents     int64 `json:"usage_events"`
	DurableReceipts int64 `json:"durable_receipts"`
	ContentCaptures int64 `json:"content_captures"`
	EvalCaptures    int64 `json:"eval_captures"`
	// EvalAnnotations are scores and review comments attached to those
	// requests (judge rationales and reviewer notes can quote content).
	EvalAnnotations int64 `json:"eval_annotations"`
	ClientSources   int64 `json:"client_sources"`
	// A customer member erasure also deletes the member record
	// and its override requests, and redacts the member from alert events.
	CustomerRecords int64 `json:"customer_records,omitempty"`
	AlertEvents     int64 `json:"alert_events,omitempty"`
	// Reported by the dry run only: budget counters and budget alerts keyed
	// "team/end user" are financial evidence and stay.
	RetainedQuotaCounters int64 `json:"retained_quota_counters"`
	RetainedBudgetAlerts  int64 `json:"retained_budget_alerts"`
}

// EndUserDeletionJob never carries the end-user value.
type EndUserDeletionJob struct {
	ID   string `json:"id"`
	Team string `json:"team"`
	// Subject is end_user or customer_member; CustomerOrg names
	// the customer organization of a member erasure.
	Subject          string                `json:"subject"`
	CustomerOrg      string                `json:"customer_org,omitempty"`
	State            string                `json:"state"`
	RequestedBy      string                `json:"requested_by"`
	RequestID        string                `json:"request_id"`
	Cutoff           time.Time             `json:"cutoff"`
	CreatedAt        time.Time             `json:"created_at"`
	UpdatedAt        time.Time             `json:"updated_at"`
	CompletedAt      *time.Time            `json:"completed_at"`
	Counts           EndUserDeletionCounts `json:"counts"`
	DeferredReceipts int64                 `json:"deferred_receipts"`
	Attempts         int                   `json:"attempts"`
	LastError        string                `json:"last_error,omitempty"`
}

const endUserJobColumns = `id,team,state,requested_by,request_id,cutoff,created_at,updated_at,completed_at,usage_events,durable_receipts,content_captures,eval_captures,eval_annotations,client_sources,deferred_receipts,attempts,last_error,subject_kind,coalesce(customer_org,''),customer_records,alert_events`

func endUserJobTargets(j *EndUserDeletionJob) []any {
	return []any{&j.ID, &j.Team, &j.State, &j.RequestedBy, &j.RequestID, &j.Cutoff, &j.CreatedAt, &j.UpdatedAt, &j.CompletedAt, &j.Counts.UsageEvents, &j.Counts.DurableReceipts, &j.Counts.ContentCaptures, &j.Counts.EvalCaptures, &j.Counts.EvalAnnotations, &j.Counts.ClientSources, &j.DeferredReceipts, &j.Attempts, &j.LastError, &j.Subject, &j.CustomerOrg, &j.Counts.CustomerRecords, &j.Counts.AlertEvents}
}

func scanEndUserJob(row pgx.Row) (EndUserDeletionJob, error) {
	var j EndUserDeletionJob
	err := row.Scan(endUserJobTargets(&j)...)
	return j, err
}

// endUserSubject is how a job matches its rows. An end user is the
// end_user column; a customer member is "<org>/<member>" over
// the captured customer columns (customer IDs never contain "/"), so every
// statement keeps the same parameters.
type endUserSubject struct {
	match, clear, captureGuard, annotationGuard string
}

func endUserSubjectOf(kind string) endUserSubject {
	if kind == "customer_member" {
		return endUserSubject{
			match:           `(customer_org||'/'||customer_member)`,
			clear:           `customer_member=NULL`,
			captureGuard:    `NOT EXISTS(SELECT 1 FROM gateway_usage_events o WHERE o.team=$1 AND o.request_id=c.request_id AND o.customer_member IS NOT NULL AND (o.customer_org||'/'||o.customer_member)<>$2)`,
			annotationGuard: `NOT EXISTS(SELECT 1 FROM gateway_usage_events o WHERE o.team=$1 AND o.request_id=c.target_id AND o.customer_member IS NOT NULL AND (o.customer_org||'/'||o.customer_member)<>$2)`,
		}
	}
	return endUserSubject{match: `end_user`, clear: `end_user=NULL`, captureGuard: endUserCaptureGuard, annotationGuard: endUserAnnotationGuard}
}

// Request IDs can be client-supplied and reused. A capture is only deleted
// when no other declared end user of the same team and key used its request
// ID; anonymous or already-cleared rows do not block.
const endUserCaptureGuard = `NOT EXISTS(SELECT 1 FROM gateway_usage_events o WHERE o.team=$1 AND o.request_id=c.request_id AND o.end_user IS NOT NULL AND o.end_user<>$2)`
const endUserAnnotationGuard = `NOT EXISTS(SELECT 1 FROM gateway_usage_events o WHERE o.team=$1 AND o.request_id=c.target_id AND o.end_user IS NOT NULL AND o.end_user<>$2)`

// CountEndUserData is the dry run: what a deletion would touch now.
func (s *Store) CountEndUserData(ctx context.Context, team, endUser string) (EndUserDeletionCounts, error) {
	ctx, cancel := callerBound(ctx)
	defer cancel()
	var c EndUserDeletionCounts
	err := s.pool.QueryRow(ctx, `WITH ev AS (SELECT request_id,trace_id,key_id FROM gateway_usage_events WHERE team=$1 AND end_user=$2)
	SELECT (SELECT count(*) FROM ev),
	 (SELECT count(*) FROM gateway_durable_usage WHERE team=$1 AND end_user=$2),
	 (SELECT count(*) FROM gateway_content_captures c WHERE c.team_id=$1 AND (c.request_id,c.key_id) IN (SELECT request_id,key_id FROM ev) AND `+endUserCaptureGuard+`),
	 (SELECT count(*) FROM gateway_eval_team_captures c WHERE c.team_id=$1 AND c.request_id IN (SELECT request_id FROM ev) AND `+endUserCaptureGuard+`),
	 (SELECT count(*) FROM gateway_eval_scores c WHERE c.team_id=$1 AND c.target_type='request' AND c.target_id IN (SELECT request_id FROM ev) AND `+endUserAnnotationGuard+`)+(SELECT count(*) FROM gateway_eval_comments c WHERE c.team_id=$1 AND c.target_type='request' AND c.target_id IN (SELECT request_id FROM ev) AND `+endUserAnnotationGuard+`),
	 (SELECT count(*) FROM gateway_request_client_sources c WHERE c.team=$1 AND (c.request_id,c.trace_id,c.key_id) IN (SELECT request_id,trace_id,key_id FROM ev)),
	 (SELECT count(*) FROM gateway_quota_counters WHERE subject='end_user' AND subject_id=$1||'/'||$2),
	 (SELECT count(*) FROM gateway_quota_alerts WHERE subject='end_user' AND subject_id=$1||'/'||$2)`, team, endUser).Scan(&c.UsageEvents, &c.DurableReceipts, &c.ContentCaptures, &c.EvalCaptures, &c.EvalAnnotations, &c.ClientSources, &c.RetainedQuotaCounters, &c.RetainedBudgetAlerts)
	return c, err
}

// RequestEndUserDeletion creates the durable job, or returns the open one
// for the same (team, end user): repeating a request is idempotent.
func (s *Store) RequestEndUserDeletion(ctx context.Context, userID, team, endUser, requestID string) (EndUserDeletionJob, bool, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return EndUserDeletionJob{}, false, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return EndUserDeletionJob{}, false, err
	}
	defer tx.Rollback(ctx)
	if err = requireGlobalAdmin(ctx, tx, userID); err != nil {
		return EndUserDeletionJob{}, false, err
	}
	// Waiting (not try) is fine here: placing a hold is short.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared($1)`, legalHoldLockKey); err != nil {
		return EndUserDeletionJob{}, false, err
	}
	var held bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_legal_holds WHERE released_at IS NULL)`).Scan(&held); err != nil {
		return EndUserDeletionJob{}, false, err
	}
	if held {
		return EndUserDeletionJob{}, false, ErrLegalHoldActive
	}
	digest := endUserDigest(team, endUser)
	j, err := scanEndUserJob(tx.QueryRow(ctx, `INSERT INTO gateway_end_user_deletions(id,team,end_user,subject_digest,cutoff,requested_by,request_id) VALUES($1,$2,$3,$4,clock_timestamp(),$5,$6) ON CONFLICT(subject_digest) WHERE state<>'completed' DO NOTHING RETURNING `+endUserJobColumns, "eud_"+hex.EncodeToString(raw[:]), team, endUser, digest, auditActor(ctx), requestID))
	if errors.Is(err, pgx.ErrNoRows) {
		j, err = scanEndUserJob(tx.QueryRow(ctx, `SELECT `+endUserJobColumns+` FROM gateway_end_user_deletions WHERE subject_digest=$1 AND state<>'completed'`, digest))
		if err != nil {
			return j, false, err
		}
		return j, false, tx.Commit(ctx)
	}
	if err != nil {
		return j, false, err
	}
	if err = contentAudit(ctx, tx, "end_user.delete.request", j.ID, requestID, 0); err != nil {
		return j, false, err
	}
	return j, true, tx.Commit(ctx)
}

// AuditEndUserDryRun records that a dry run looked up one team's end user
// (count only), so lookups of a value leave a trail without repeating it.
func (s *Store) AuditEndUserDryRun(ctx context.Context, team, requestID string, matched int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = contentAudit(ctx, tx, "end_user.delete.dry_run", "team:"+team, requestID, matched); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// EndUserDeletions lists recent jobs, newest first.
func (s *Store) EndUserDeletions(ctx context.Context, limit int) ([]EndUserDeletionJob, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+endUserJobColumns+` FROM gateway_end_user_deletions ORDER BY created_at DESC,id LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EndUserDeletionJob{}
	for rows.Next() {
		j, err := scanEndUserJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// EndUserDeletion reads one job.
func (s *Store) EndUserDeletion(ctx context.Context, id string) (EndUserDeletionJob, error) {
	j, err := scanEndUserJob(s.pool.QueryRow(ctx, `SELECT `+endUserJobColumns+` FROM gateway_end_user_deletions WHERE id=$1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return j, ErrEndUserDeletionNotFound
	}
	return j, err
}

// ProcessEndUserDeletion runs one bounded batch of one open job (the named
// one, or the least recently touched). It returns the job after the batch
// and whether more work may remain. A batch is one transaction: a failure
// rolls the whole batch back and the job is retried from where it stood.
func (s *Store) ProcessEndUserDeletion(ctx context.Context, id string, batch int, settle time.Duration) (EndUserDeletionJob, bool, error) {
	if batch < 1 || batch > 5000 {
		return EndUserDeletionJob{}, false, errors.New("end-user deletion batch must be 1..5000")
	}
	if settle < EndUserMinSettle {
		settle = EndUserMinSettle
	}
	outer := ctx
	ctx, cancel := callerBound(ctx)
	defer cancel()
	j, more, err := s.processEndUserBatch(ctx, id, batch, settle)
	// A batch that ran out of its bound is recorded too, so the job moves
	// to the back of the queue; only a cancelled caller skips the record.
	if err != nil && j.ID != "" && !errors.Is(outer.Err(), context.Canceled) {
		// Recorded outside the rolled-back batch; the error class only.
		_, _ = s.pool.Exec(context.WithoutCancel(ctx), `UPDATE gateway_end_user_deletions SET attempts=attempts+1,last_error='batch_failed',updated_at=clock_timestamp() WHERE id=$1 AND state<>'completed'`, j.ID)
	}
	return j, more, err
}

func (s *Store) processEndUserBatch(ctx context.Context, id string, batch int, settle time.Duration) (EndUserDeletionJob, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return EndUserDeletionJob{}, false, err
	}
	defer tx.Rollback(ctx)
	if err = setLocalStepBounds(ctx, tx, backgroundLockWait); err != nil {
		return EndUserDeletionJob{}, false, err
	}
	var endUser string
	row := tx.QueryRow(ctx, `SELECT `+endUserJobColumns+`,end_user FROM gateway_end_user_deletions WHERE state<>'completed' AND ($1='' OR id=$1) ORDER BY updated_at,id LIMIT 1 FOR UPDATE SKIP LOCKED`, id)
	var j EndUserDeletionJob
	err = row.Scan(append(endUserJobTargets(&j), &endUser)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return EndUserDeletionJob{}, false, nil
	}
	if err != nil {
		return EndUserDeletionJob{}, false, err
	}
	gate, err := legalHoldGate(ctx, tx)
	if err != nil {
		return j, false, err
	}
	switch gate {
	case "busy":
		return j, false, nil
	case "legal_hold":
		if j.State != "held" {
			if j, err = scanEndUserJob(tx.QueryRow(ctx, `UPDATE gateway_end_user_deletions SET state='held',updated_at=clock_timestamp() WHERE id=$1 RETURNING `+endUserJobColumns, j.ID)); err != nil {
				return j, false, err
			}
		}
		return j, false, tx.Commit(ctx)
	}
	team := j.Team
	sub := endUserSubjectOf(j.Subject)
	type ref struct{ requestID, traceID, keyID string }
	ids, refs := []int64{}, []ref{}
	rows, err := tx.Query(ctx, `SELECT id,request_id,trace_id,key_id FROM gateway_usage_events WHERE team=$1 AND `+sub.match+`=$2 AND occurred_at<=$3 ORDER BY id LIMIT $4 FOR UPDATE SKIP LOCKED`, team, endUser, j.Cutoff, batch)
	if err != nil {
		return j, false, err
	}
	for rows.Next() {
		var r ref
		var eventID int64
		if err = rows.Scan(&eventID, &r.requestID, &r.traceID, &r.keyID); err != nil {
			rows.Close()
			return j, false, err
		}
		ids, refs = append(ids, eventID), append(refs, r)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return j, false, err
	}
	var n EndUserDeletionCounts
	if len(ids) > 0 {
		requests, traces, keys := make([]string, len(refs)), make([]string, len(refs)), make([]string, len(refs))
		for i, r := range refs {
			requests[i], traces[i], keys[i] = r.requestID, r.traceID, r.keyID
		}
		// Dependent rows first, while the guard can still see this end user.
		tag, err := tx.Exec(ctx, `DELETE FROM gateway_content_captures c USING unnest($3::text[],$4::text[]) AS k(request_id,key_id) WHERE c.team_id=$1 AND c.request_id=k.request_id AND c.key_id=k.key_id AND `+sub.captureGuard, team, endUser, requests, keys)
		if err != nil {
			return j, false, err
		}
		n.ContentCaptures = tag.RowsAffected()
		// The task text of an agent run is content of its first request:
		// erased with that request's capture, the hash stays.
		if _, err = tx.Exec(ctx, `UPDATE gateway_agent_runs r SET task_key_ref=NULL,task_wrapped_key=NULL,task_ciphertext=NULL,task_chars=0
 FROM unnest($2::text[],$3::text[]) AS k(request_id,key_id) WHERE r.team_id=$1 AND r.first_request_id=k.request_id AND r.key_id=k.key_id AND r.task_ciphertext IS NOT NULL`, team, requests, keys); err != nil {
			return j, false, err
		}
		// What Topics derived from the erased requests: the
		// summaries, assignments and units of their traces and sessions.
		var topicUnits []string
		if err = tx.QueryRow(ctx, `SELECT coalesce(array_agg(DISTINCT u),'{}') FROM gateway_usage_events e, unnest(ARRAY[e.trace_id,e.session_id]) AS u WHERE e.team=$1 AND e.request_id=ANY($2::text[]) AND u IS NOT NULL AND u<>''`, team, requests).Scan(&topicUnits); err != nil {
			return j, false, err
		}
		if err = deleteTopicUnitsOf(ctx, tx, team, topicUnits); err != nil {
			return j, false, err
		}
		if tag, err = tx.Exec(ctx, `DELETE FROM gateway_eval_team_captures c WHERE c.team_id=$1 AND c.request_id=ANY($3::text[]) AND `+sub.captureGuard, team, endUser, requests); err != nil {
			return j, false, err
		}
		n.EvalCaptures = tag.RowsAffected()
		// Encrypted judge reasoning of those requests' results,
		// whichever engine holds the result rows.
		if _, err = tx.Exec(ctx, `DELETE FROM gateway_eval_reasoning c WHERE c.team_id=$1 AND c.request_id=ANY($3::text[]) AND `+strings.ReplaceAll(sub.annotationGuard, "c.target_id", "c.request_id"), team, endUser, requests); err != nil {
			return j, false, err
		}
		// Results on those requests' spans and traces, which name
		// the request in request_id rather than target_id.
		if tag, err = tx.Exec(ctx, `DELETE FROM gateway_eval_scores c WHERE c.team_id=$1 AND c.target_type<>'request' AND c.request_id=ANY($3::text[]) AND `+strings.ReplaceAll(sub.annotationGuard, "c.target_id", "c.request_id"), team, endUser, requests); err != nil {
			return j, false, err
		}
		n.EvalAnnotations += tag.RowsAffected()
		for _, table := range []string{"gateway_eval_scores", "gateway_eval_comments"} {
			if tag, err = tx.Exec(ctx, `DELETE FROM `+table+` c WHERE c.team_id=$1 AND c.target_type='request' AND c.target_id=ANY($3::text[]) AND `+sub.annotationGuard, team, endUser, requests); err != nil {
				return j, false, err
			}
			n.EvalAnnotations += tag.RowsAffected()
		}
		// Replay keys naming an erased request, as replayed or as the
		// replay (replay_claims.go).
		if _, err = tx.Exec(ctx, `DELETE FROM gateway_request_replay_claims WHERE team_id=$1 AND (original_request_id=ANY($2::text[]) OR replay_request_id=ANY($2::text[]))`, team, requests); err != nil {
			return j, false, err
		}
		if tag, err = tx.Exec(ctx, `DELETE FROM gateway_request_client_sources c USING unnest($1::text[],$2::text[],$3::text[]) AS k(request_id,trace_id,key_id) WHERE c.team=$4 AND c.request_id=k.request_id AND c.trace_id=k.trace_id AND c.key_id=k.key_id`, requests, traces, keys, team); err != nil {
			return j, false, err
		}
		n.ClientSources = tag.RowsAffected()
		if tag, err = tx.Exec(ctx, `UPDATE gateway_usage_events SET `+sub.clear+` WHERE id=ANY($1::bigint[])`, ids); err != nil {
			return j, false, err
		}
		n.UsageEvents = tag.RowsAffected()
		// Their spans carry the same label, denormalised.
		if err = eraseSpanSubject(ctx, tx, sub, team, endUser, requests); err != nil {
			return j, false, err
		}
	}
	// Finalized receipts only, and only after a quiet period: a replayed
	// finalization compares the end user and must still find it.
	// Receipts never finalized are left alone until abandoned (lease and
	// last update older than endUserAbandonedReceipt).
	tag, err := tx.Exec(ctx, `UPDATE gateway_durable_usage SET `+sub.clear+` WHERE internal_event_id IN (SELECT internal_event_id FROM gateway_durable_usage WHERE team=$1 AND `+sub.match+`=$2 AND accepted_at<=$3 AND (
		(final_fingerprint IS NOT NULL AND finalized_at<clock_timestamp()-interval '`+endUserQuietPeriod+`')
		OR (final_fingerprint IS NULL AND state IN ('pending','indeterminate') AND GREATEST(updated_at,lease_until)<clock_timestamp()-interval '`+endUserAbandonedReceipt+`'))
		ORDER BY internal_event_id LIMIT $4 FOR UPDATE SKIP LOCKED)`, team, endUser, j.Cutoff, batch)
	if err != nil {
		return j, false, err
	}
	n.DurableReceipts = tag.RowsAffected()
	progressed := n.UsageEvents+n.DurableReceipts > 0
	state := "pending"
	var deferred int64
	if !progressed {
		var remainingEvents int64
		var settled bool
		if err = tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_usage_events WHERE team=$1 AND `+sub.match+`=$2 AND occurred_at<=$3),(SELECT count(*) FROM gateway_durable_usage WHERE team=$1 AND `+sub.match+`=$2 AND accepted_at<=$3),clock_timestamp()>=$3::timestamptz+($4::bigint*interval '1 millisecond')`, team, endUser, j.Cutoff, settle.Milliseconds()).Scan(&remainingEvents, &deferred, &settled); err != nil {
			return j, false, err
		}
		switch {
		case remainingEvents > 0:
			// Locked by an in-flight write; retry later.
		case deferred > 0:
			state = "waiting_receipts"
		case !settled:
			// Requests in flight at the cutoff record their usage when they
			// end; one more sweep after the settling period catches them.
			state = "settling"
		default:
			state = "completed"
		}
	}
	if j.Subject == "customer_member" {
		// The member is named in alert event details: redact it on every
		// batch, so events raised while the job settles are caught too.
		// It is idempotent and never counts as progress.
		if n.AlertEvents, err = redactCustomerMemberEvents(ctx, tx, team, endUser); err != nil {
			return j, false, err
		}
	}
	q := `UPDATE gateway_end_user_deletions SET alert_events=alert_events+$10,state=$2,updated_at=clock_timestamp(),attempts=attempts+1,last_error='',usage_events=usage_events+$3,durable_receipts=durable_receipts+$4,content_captures=content_captures+$5,eval_captures=eval_captures+$6,client_sources=client_sources+$7,deferred_receipts=$8,eval_annotations=eval_annotations+$9`
	if state == "completed" {
		q += `,end_user=NULL,subject_digest=NULL,completed_at=clock_timestamp()`
		// Spans keep the label denormalised: every remaining one,
		// the summaries and the analytics store copy.
		if err = finishSpanErasure(ctx, tx, sub, team, endUser, s.spanEngineAnalytics.Load()); err != nil {
			return j, false, err
		}
	}
	j, err = scanEndUserJob(tx.QueryRow(ctx, q+` WHERE id=$1 RETURNING `+endUserJobColumns, j.ID, state, n.UsageEvents, n.DurableReceipts, n.ContentCaptures, n.EvalCaptures, n.ClientSources, deferred, n.EvalAnnotations, n.AlertEvents))
	if err != nil {
		return j, false, err
	}
	if state == "completed" {
		c := j.Counts
		if err = contentAudit(ctx, tx, "end_user.delete.complete", j.ID, j.RequestID, c.UsageEvents+c.DurableReceipts+c.ContentCaptures+c.EvalCaptures+c.EvalAnnotations+c.ClientSources+c.CustomerRecords+c.AlertEvents); err != nil {
			return j, false, err
		}
	}
	return j, progressed, tx.Commit(ctx)
}
