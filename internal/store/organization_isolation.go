package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// RedactedCrossTeamJudgement is the comment that replaces a rule score's
// judge explanation when the judge read another team's capture.
const RedactedCrossTeamJudgement = "[redacted: this evaluation read another team's captured conversation]"

// migrateCaptureTeamKey (199) keys evaluation captures by team and
// request ID, so two teams (two organizations in multi-tenant mode) that
// send the same client-chosen X-Request-Id each keep their own capture and
// one never learns, by a missing capture, that the other used the ID.
//
//   - The table is renamed (gateway_eval_team_captures), so during a
//     rolling upgrade an older replica's capture reads and writes fail
//     instead of reading a capture by request ID alone, which could now
//     return another team's: its capture, judge, queue and erasure paths
//     stop with logged errors until it is replaced.
//
//   - Existing rows keep their team and get content_context 'request': they
//     were encrypted with the request ID alone, which is still their exact
//     context (the old key allowed one capture per request ID, written by
//     the team that owns the row), so they are only ever decrypted with it.
//     New rows bind the team too ('team'). No old row lacks its context, so
//     none is marked unreadable.
//
//   - Remediation: before this change a rule could judge another team's capture of
//     the same request ID. Such a score is identified exactly when its job
//     and that capture still exist: the capture's team differs from the
//     score's and the capture was stored before the job was queued, so the
//     capture was the only one of that request ID when the job read it. Its
//     explanation is replaced by a fixed marker, the value stays, and
//     redacted_reason says why; each redaction is audited and the total is
//     recorded. Scores whose capture or job no longer exists cannot be
//     identified and are left as they are.
func migrateCaptureTeamKey(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=199)`).Scan(&exists); e != nil || exists {
		return e
	}
	if _, e := tx.Exec(ctx, `ALTER TABLE gateway_eval_captures RENAME TO gateway_eval_team_captures;
ALTER TABLE gateway_eval_team_captures ADD COLUMN content_context TEXT NOT NULL DEFAULT 'request' CHECK(content_context IN('request','team'));
ALTER TABLE gateway_eval_team_captures ALTER COLUMN content_context SET DEFAULT 'team';
ALTER TABLE gateway_eval_team_captures DROP CONSTRAINT gateway_eval_captures_pkey;
ALTER TABLE gateway_eval_team_captures ADD PRIMARY KEY(team_id,request_id);
CREATE INDEX gateway_eval_team_captures_request_idx ON gateway_eval_team_captures(request_id);
ALTER TABLE gateway_eval_scores ADD COLUMN redacted_reason TEXT CHECK(redacted_reason IS NULL OR redacted_reason ~ '^[a-z][a-z_]{0,63}$')`); e != nil {
		return e
	}
	if _, e := redactCrossTeamJudgements(ctx, tx); e != nil {
		return e
	}
	_, e := tx.Exec(ctx, `INSERT INTO gateway_schema_migrations(version) VALUES(199)`)
	return e
}

// redactCrossTeamJudgements is migration 199's remediation; it returns how
// many scores it redacted, each audited, with the total audited too.
func redactCrossTeamJudgements(ctx context.Context, tx pgx.Tx) (int, error) {
	rows, e := tx.Query(ctx, `UPDATE gateway_eval_scores s SET comment=$1,redacted_reason='judged_another_team_capture'
WHERE s.source='eval' AND s.target_type='request' AND s.comment IS NOT NULL AND s.redacted_reason IS NULL
AND EXISTS(SELECT 1 FROM gateway_eval_jobs j JOIN gateway_eval_team_captures c ON c.request_id=j.request_id
 WHERE s.created_by='rule:'||j.rule_id AND j.request_id=s.target_id AND c.team_id<>s.team_id AND c.created_at<=j.created_at)
AND NOT EXISTS(SELECT 1 FROM gateway_eval_team_captures o WHERE o.request_id=s.target_id AND o.team_id=s.team_id)
RETURNING s.id`, RedactedCrossTeamJudgement)
	if e != nil {
		return 0, e
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if e = rows.Scan(&id); e != nil {
			rows.Close()
			return 0, e
		}
		ids = append(ids, id)
	}
	rows.Close()
	if e = rows.Err(); e != nil {
		return 0, e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) SELECT 'eval.score_redact',id,'system:migration-199','migration-199' FROM unnest($1::text[]) AS id`, ids); e != nil {
		return 0, e
	}
	_, e = tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES('eval.capture_remediation','redacted_scores:'||$1::int,'system:migration-199','migration-199')`, len(ids))
	return len(ids), e
}
