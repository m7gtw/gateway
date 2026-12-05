package store

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

// One content-capture policy. The
// content store (gateway_content_captures) becomes the only place new
// request content is written: a record says which copies of the request it
// keeps and who may use it, and the evaluation capture policies of before
// (gateway_eval_capture_policies) are folded into content capture policies
// once, when features.content_capture_evaluation is first on. The captures
// of before (gateway_eval_team_captures) are not moved or re-encrypted:
// they stay readable, under the provider key, until they expire.

// migrateContentCaptureViews (v206) adds the view, the purposes, the size
// of the sent copy and the end of the evaluation purpose to a record, and the table that remembers which
// teams' evaluation capture policies were folded. The columns default to
// "written before": the table is not rewritten and no index is built. The
// CHECKs are added NOT VALID, so the existing rows are not scanned under
// the lock either; they hold for every row written from here on, and the
// defaults satisfy them for the rows of before.
func migrateContentCaptureViews(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=206)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_content_captures
 ADD COLUMN IF NOT EXISTS request_view TEXT NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS purposes TEXT[] NOT NULL DEFAULT '{}',
 ADD COLUMN IF NOT EXISTS sent_bytes INT NOT NULL DEFAULT 0,
 ADD COLUMN IF NOT EXISTS sent_truncated BOOLEAN NOT NULL DEFAULT false,
 ADD COLUMN IF NOT EXISTS evaluation_expires_at TIMESTAMPTZ;
ALTER TABLE gateway_content_captures ADD CONSTRAINT gateway_content_captures_views_check CHECK(request_view IN('','none','received','sent','both') AND purposes <@ ARRAY['audit','evaluation'] AND sent_bytes>=0) NOT VALID;
CREATE TABLE IF NOT EXISTS gateway_content_capture_folds(
 team_id TEXT PRIMARY KEY,
 outcome TEXT NOT NULL CHECK(outcome IN('created','merged','kept_audit','skipped')),
 detail JSONB NOT NULL,
 folded_at TIMESTAMPTZ NOT NULL DEFAULT now());
INSERT INTO gateway_schema_migrations(version) VALUES(206)`)
	return e
}

// Outcomes of folding one team's evaluation capture policy.
const (
	// ContentFoldCreated: the team had no active content policy; a console
	// policy for evaluation alone was written from the evaluation one.
	ContentFoldCreated = "created"
	// ContentFoldMerged: the team's content policy was kept and gained the
	// evaluation purpose and the sent view.
	ContentFoldMerged = "merged"
	// ContentFoldKeptAudit: the team's content policy was left as it was
	// and evaluation was not added (the reason is in the detail).
	ContentFoldKeptAudit = "kept_audit"
	// ContentFoldSkipped: nothing could be written (the reason is in the
	// detail); the evaluation policy stays as a read-only row.
	ContentFoldSkipped = "skipped"
)

// contentFoldMaxBytes is the per-side bound a policy created from an
// evaluation one gets: what the evaluation capture kept of an answer.
const contentFoldMaxBytes = 512 << 10

// ContentFold is the record of one team's fold.
type ContentFold struct {
	TeamID   string          `json:"team_id"`
	Outcome  string          `json:"outcome"`
	Detail   ContentFoldNote `json:"detail"`
	FoldedAt time.Time       `json:"folded_at"`
}

// ContentFoldNote says what the fold did, for the upgrade report.
type ContentFoldNote struct {
	// Reason explains kept_audit and skipped.
	Reason string `json:"reason,omitempty"`
	// From is the evaluation policy as it was.
	EvalEnabled       bool     `json:"eval_enabled"`
	EvalSampleRate    float64  `json:"eval_sample_rate"`
	EvalRetentionDays int      `json:"eval_retention_days"`
	EvalModels        []string `json:"eval_models"`
	// ContentSource is where the team's content policy came from: none,
	// yaml or console.
	ContentSource string `json:"content_source"`
	// Replaced is the disabled console policy a created policy took the
	// place of, so nothing an operator wrote is lost without a trace.
	Replaced *config.ContentCapturePolicy `json:"replaced_policy,omitempty"`
	// Limits are the evaluation limits a merged policy got, so evaluation
	// reads exactly what the evaluation capture kept.
	Limits *config.ContentEvaluationLimits `json:"evaluation_limits,omitempty"`
}

// ContentFolds lists the folds, by team.
func (s *Store) ContentFolds(ctx context.Context) ([]ContentFold, error) {
	rows, err := s.pool.Query(ctx, `SELECT team_id,outcome,detail,folded_at FROM gateway_content_capture_folds ORDER BY team_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ContentFold{}
	for rows.Next() {
		var f ContentFold
		var raw []byte
		if err := rows.Scan(&f.TeamID, &f.Outcome, &raw, &f.FoldedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(raw, &f.Detail)
		out = append(out, f)
	}
	return out, rows.Err()
}

// contentFoldLock serializes the fold between replicas (an advisory
// transaction lock; the number only has to be the fold's own).
const contentFoldLock = 0x7186005

// FoldEvalCapturePolicies turns every evaluation capture policy not folded
// yet into a content capture policy, in one transaction, and returns what
// it did. yaml holds the teams' YAML content policies (a console policy
// wins over it, as everywhere). The rule is that no capture becomes broader
// than either policy allowed:
//
//   - no active content policy: a console policy for evaluation alone, of
//     the chat operation (the only one the evaluation capture covered),
//     with the evaluation policy's sampling, models and retention (disabled
//     when the evaluation policy was);
//   - an active content policy that captures both sides: it is kept, with
//     its own sampling, models, keys, bound and retention, and gains the
//     evaluation purpose (and, unless it already keeps only the sent view,
//     the sent view beside the received one) under evaluation limits that
//     are the evaluation policy's own: its sampling, its models, its
//     retention and the chat operation. Audit goes on as it was; judges and
//     evaluation reviewers read what the evaluation capture let them read,
//     and no rule changes;
//   - an active content policy that captures one side, or a disabled
//     evaluation policy beside an active content policy: nothing changes
//     and the team's requests are no longer judged until an operator adds
//     the purpose.
//
// It is idempotent: a team is folded once, whatever happens to its
// policies afterwards.
func (s *Store) FoldEvalCapturePolicies(ctx context.Context, yaml map[string]config.ContentCapturePolicy) ([]ContentFold, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(contentFoldLock)); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT p.team_id,p.enabled,p.sample_rate,p.models,p.retention_days FROM gateway_eval_capture_policies p WHERE NOT EXISTS(SELECT 1 FROM gateway_content_capture_folds f WHERE f.team_id=p.team_id) ORDER BY p.team_id`)
	if err != nil {
		return nil, err
	}
	var pending []CapturePolicy
	for rows.Next() {
		var p CapturePolicy
		if err = rows.Scan(&p.TeamID, &p.Enabled, &p.SampleRate, &p.Models, &p.RetentionDays); err != nil {
			rows.Close()
			return nil, err
		}
		pending = append(pending, p)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}
	out := []ContentFold{}
	for _, eval := range pending {
		fold, err := foldTeam(ctx, tx, eval, yaml)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(fold.Detail)
		if err != nil {
			return nil, err
		}
		if err = tx.QueryRow(ctx, `INSERT INTO gateway_content_capture_folds(team_id,outcome,detail) VALUES($1,$2,$3) RETURNING folded_at`, fold.TeamID, fold.Outcome, raw).Scan(&fold.FoldedAt); err != nil {
			return nil, err
		}
		if err = contentAudit(WithAuditActor(ctx, "upgrade"), tx, "content_capture.policy.fold", fold.TeamID+" "+fold.Outcome, "", 0); err != nil {
			return nil, err
		}
		out = append(out, fold)
	}
	return out, tx.Commit(ctx)
}

func foldTeam(ctx context.Context, tx pgx.Tx, eval CapturePolicy, yaml map[string]config.ContentCapturePolicy) (ContentFold, error) {
	fold := ContentFold{TeamID: eval.TeamID, Detail: ContentFoldNote{EvalEnabled: eval.Enabled, EvalSampleRate: eval.SampleRate, EvalRetentionDays: eval.RetentionDays, EvalModels: append([]string{}, eval.Models...), ContentSource: "none"}}
	var current config.ContentCapturePolicy
	var raw []byte
	// The team's policy row is locked for the rest of the fold, whether or
	// not it exists yet: a console write of the same team waits and then
	// finds the folded policy, instead of being overwritten by it.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('content_capture_policy:'||$1,0))`, eval.TeamID); err != nil {
		return fold, err
	}
	err := tx.QueryRow(ctx, `SELECT policy FROM gateway_content_capture_policies WHERE team_id=$1 FOR UPDATE`, eval.TeamID).Scan(&raw)
	switch {
	case err == nil:
		if err = json.Unmarshal(raw, &current); err != nil {
			fold.Outcome, fold.Detail.Reason = ContentFoldSkipped, "the team's console content policy cannot be read"
			return fold, nil
		}
		fold.Detail.ContentSource = "console"
	case errors.Is(err, pgx.ErrNoRows):
		if p, ok := yaml[eval.TeamID]; ok {
			current, fold.Detail.ContentSource = p, "yaml"
		}
	default:
		return fold, err
	}
	put := func(p config.ContentCapturePolicy) error {
		p = p.Normalized()
		if err := p.Validate(); err != nil {
			fold.Outcome, fold.Detail.Reason = ContentFoldSkipped, err.Error()
			return nil
		}
		raw, err := json.Marshal(p)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO gateway_content_capture_policies(team_id,policy,updated_by) VALUES($1,$2,'upgrade') ON CONFLICT(team_id) DO UPDATE SET policy=EXCLUDED.policy,updated_by=EXCLUDED.updated_by,updated_at=now()`, p.Team, raw)
		return err
	}
	current = current.Normalized()
	active := fold.Detail.ContentSource != "none" && !current.Disabled && current.HasPurpose(config.ContentPurposeAudit)
	switch {
	case fold.Detail.ContentSource != "none" && current.HasPurpose(config.ContentPurposeEvaluation):
		fold.Outcome, fold.Detail.Reason = ContentFoldKeptAudit, "the content policy already has the evaluation purpose"
		return fold, nil
	case !active:
		// Evaluation alone: the audit side stays as it was, off, and only
		// the operation the evaluation capture covered is captured.
		rate := eval.SampleRate
		fold.Outcome = ContentFoldCreated
		if fold.Detail.ContentSource == "console" {
			replaced := current
			fold.Detail.Replaced = &replaced
		}
		return fold, put(config.ContentCapturePolicy{Team: eval.TeamID, Capture: "both", SampleRate: &rate, RetentionDays: eval.RetentionDays, MaxBytes: contentFoldMaxBytes,
			Models: eval.Models, Disabled: !eval.Enabled, RequestView: config.ContentViewSent, Purposes: []string{config.ContentPurposeEvaluation}, Operations: []string{"chat"},
			// The new policy replaces the team's entry; what that entry
			// said about its identifiers stays said.
			Identifiers: current.Identifiers})
	case !eval.Enabled:
		fold.Outcome, fold.Detail.Reason = ContentFoldKeptAudit, "the evaluation capture policy was disabled"
		return fold, nil
	case current.Capture != "both":
		fold.Outcome, fold.Detail.Reason = ContentFoldKeptAudit, "the content policy captures only the "+current.Capture+"; evaluation needs both sides and the fold never widens a policy"
		return fold, nil
	}
	// The evaluation purpose gets the evaluation policy's own limits, so the
	// merged policy keeps exactly what each policy allowed: audit under the
	// audit policy, evaluation never beyond the evaluation policy.
	if !current.Covers("chat") {
		fold.Outcome, fold.Detail.Reason = ContentFoldKeptAudit, "the content policy does not capture chat, the only operation the evaluation capture covered"
		return fold, nil
	}
	limits := config.ContentEvaluationLimits{Operations: []string{"chat"}}
	if eval.SampleRate < 1 {
		rate := eval.SampleRate
		limits.SampleRate = &rate
	}
	if eval.RetentionDays < current.RetentionDays {
		limits.RetentionDays = eval.RetentionDays
	}
	if len(eval.Models) > 0 {
		for _, m := range eval.Models {
			if len(current.Models) == 0 || containsText(current.Models, m) {
				limits.Models = append(limits.Models, m)
			}
		}
		if len(limits.Models) == 0 {
			fold.Outcome, fold.Detail.Reason = ContentFoldKeptAudit, "the two policies share no model"
			return fold, nil
		}
	}
	merged := current
	merged.Team, merged.Purposes, merged.Evaluation = eval.TeamID, []string{config.ContentPurposeAudit, config.ContentPurposeEvaluation}, limits
	// A policy written to keep only the sent view keeps only it.
	if merged.RequestView != config.ContentViewSent {
		merged.RequestView = config.ContentViewBoth
	}
	fold.Outcome, fold.Detail.Limits = ContentFoldMerged, &limits
	return fold, put(merged)
}

// --- what evaluation reads of the content store ---

// evaluationCapture reads the newest retained record of requestID that
// carries the evaluation purpose, within the scope, with its envelope.
func (s *Store) evaluationCapture(ctx context.Context, team, requestID string, all bool, teams []string) (Capture, error) {
	rec, err := scanContent(s.pool.QueryRow(ctx, `SELECT `+contentColumns+`,wrapped_key,ciphertext FROM gateway_content_captures WHERE request_id=$1 AND ($2 OR `+requestRows("gateway_content_captures.team_id", "gateway_content_captures.request_id", "gateway_content_captures.occurred_at", "gateway_content_captures.organization_id", "$3")+`) AND ($4='' OR team_id=$4) AND 'evaluation'=ANY(purposes) AND COALESCE(evaluation_expires_at,expires_at)>now() ORDER BY occurred_at DESC,id DESC LIMIT 1`, requestID, all, teamsArg(teams), team), true)
	if errors.Is(err, pgx.ErrNoRows) {
		return Capture{}, ErrIdentityNotFound
	}
	if err != nil {
		return Capture{}, err
	}
	return captureOfRecord(rec), nil
}

func captureOfRecord(rec ContentCapture) Capture {
	return Capture{RequestID: rec.RequestID, TeamID: rec.TeamID, Model: rec.Model, CreatedAt: rec.CreatedAt, ExpiresAt: rec.EvaluationUntil(), Store: CaptureStoreContent, CaptureID: rec.ID, Record: &rec}
}

// ContentCaptureKept reports whether the team holds a retained content
// record of the request, whatever its purposes: a rule that finds one
// without the evaluation purpose says so instead of "expired".
func (s *Store) ContentCaptureKept(ctx context.Context, team, requestID string) (bool, error) {
	var kept bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_content_captures WHERE request_id=$1 AND team_id=$2 AND `+sessionCaptureScope("gateway_content_captures.team_id", "gateway_content_captures.request_id", "gateway_content_captures.occurred_at", "gateway_content_captures.organization_id")+` AND expires_at>now())`, requestID, team).Scan(&kept)
	return kept, err
}

// AuditEvaluationRead records that a person read the sent view and the
// answer of a content record through an evaluation surface (a capture, a
// review queue item, a session, a dataset import).
//
// It is written and committed before the content is decrypted, like the
// audit of a reveal: the caller refuses the read when it fails.
func (s *Store) AuditEvaluationRead(ctx context.Context, c Capture, requestID, view string) error {
	if c.Record == nil {
		return nil
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,$2,$3,$4,0)`, "content_capture.read", "capture:"+c.CaptureID+" request:"+c.RequestID+" team:"+c.TeamID+" view:"+view, auditActor(ctx), requestID)
	return err
}

// AuditCaptureOfBeforeRead records a person's read of a capture of before
// (gateway_eval_team_captures, no content record) by a surface that audits
// every read, whichever store holds it: the Playground's request variables.
// Written and committed before the content is decrypted.
func (s *Store) AuditCaptureOfBeforeRead(ctx context.Context, c Capture, requestID, view string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES('content_capture.read',$1,$2,$3,0)`, "eval_capture request:"+c.RequestID+" team:"+c.TeamID+" view:"+view, auditActor(ctx), requestID)
	return err
}

// AuditReasoningRead records that a person was shown the judges'
// explanations of a team's evaluation results: text a judge wrote from the
// sent view of what it judged. It is committed before any of them is
// decrypted; the caller shows none when it fails.
func (s *Store) AuditReasoningRead(ctx context.Context, team string, results int, requestID string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES('evaluation.reasoning.read',$1,$2,$3,$4)`, "team:"+team+" view:sent", auditActor(ctx), requestID, results)
	return err
}

// listEvaluationCaptures is the content store's part of ListCaptures:
// metadata only.
func (s *Store) listEvaluationCaptures(ctx context.Context, all bool, teams []string, limit int) ([]Capture, error) {
	// One entry per team and request: a client may reuse a request ID, and
	// evaluation reads the newest record of it.
	rows, err := s.pool.Query(ctx, `SELECT id,request_id,team_id,model,created_at,expires_at FROM (SELECT DISTINCT ON (team_id,request_id) id,request_id,team_id,model,created_at,COALESCE(evaluation_expires_at,expires_at) AS expires_at,occurred_at FROM gateway_content_captures WHERE ($1 OR `+requestRows("gateway_content_captures.team_id", "gateway_content_captures.request_id", "gateway_content_captures.occurred_at", "gateway_content_captures.organization_id", "$2")+`) AND 'evaluation'=ANY(purposes) AND COALESCE(evaluation_expires_at,expires_at)>now() ORDER BY team_id,request_id,occurred_at DESC,id DESC) c ORDER BY created_at DESC,id DESC LIMIT $3`, all, teamsArg(teams), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Capture{}
	for rows.Next() {
		c := Capture{Store: CaptureStoreContent}
		if err := rows.Scan(&c.CaptureID, &c.RequestID, &c.TeamID, &c.Model, &c.CreatedAt, &c.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// sessionTurn is one captured turn of a session with the time its request
// happened, so the two stores' turns merge in order.
type sessionTurn struct {
	at time.Time
	c  Capture
}

// sessionEvaluationCaptures is the content store's part of SessionCaptures.
func (s *Store) sessionEvaluationCaptures(ctx context.Context, team, session string, limit int) ([]sessionTurn, error) {
	rows, err := s.pool.Query(ctx, `SELECT e.at,`+contentColumns+`,wrapped_key,ciphertext FROM gateway_content_captures JOIN (SELECT request_id AS rid,min(occurred_at) AS at FROM gateway_usage_events WHERE team=$1 AND session_id=$2`+inCurrentOrganization("organization_id")+` GROUP BY request_id) e ON e.rid=request_id WHERE team_id=$1 AND `+sessionCaptureScope("gateway_content_captures.team_id", "gateway_content_captures.request_id", "gateway_content_captures.occurred_at", "gateway_content_captures.organization_id")+` AND 'evaluation'=ANY(purposes) AND COALESCE(evaluation_expires_at,expires_at)>now() ORDER BY e.at,request_id,occurred_at DESC LIMIT $3`, team, session, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []sessionTurn{}
	for rows.Next() {
		var at time.Time
		var c ContentCapture
		if err := rows.Scan(&at, &c.ID, &c.RequestID, &c.TeamID, &c.KeyID, &c.Model, &c.Operation, &c.Status, &c.Captured, &c.Stream, &c.RequestBytes, &c.ResponseBytes, &c.RequestTruncated, &c.ResponseTruncated, &c.OutputBlocked, &c.KeyRef, &c.OccurredAt, &c.CreatedAt, &c.ExpiresAt, &c.RequestView, &c.Purposes, &c.SentBytes, &c.SentTruncated, &c.EvaluationExpiresAt, &c.MediaCount, &c.MediaBytes, &c.ReasoningBytes, &c.ReasoningTruncated, &c.WrappedKey, &c.Ciphertext); err != nil {
			return nil, err
		}
		out = append(out, sessionTurn{at: at, c: captureOfRecord(c)})
	}
	return out, rows.Err()
}

// mergeSessionTurns orders the turns of both stores by request time and
// keeps one per request: the content store's when both hold it.
func mergeSessionTurns(content, legacy []sessionTurn, limit int) []Capture {
	seen := map[string]bool{}
	all := make([]sessionTurn, 0, len(content)+len(legacy))
	for _, t := range content {
		if !seen[t.c.RequestID] {
			seen[t.c.RequestID] = true
			all = append(all, t)
		}
	}
	for _, t := range legacy {
		if !seen[t.c.RequestID] {
			seen[t.c.RequestID] = true
			all = append(all, t)
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		if !all[i].at.Equal(all[j].at) {
			return all[i].at.Before(all[j].at)
		}
		return all[i].c.RequestID < all[j].c.RequestID
	})
	if len(all) > limit {
		all = all[:limit]
	}
	out := make([]Capture, 0, len(all))
	for _, t := range all {
		out = append(out, t.c)
	}
	return out
}
