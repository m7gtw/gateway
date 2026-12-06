package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// One content-capture policy. With content_capture_evaluation
// on, content capture is the only store new request content is written to,
// and evaluation reads it: a judge, a review queue, a session transcript
// and a dataset import read the sent view (the request after the input
// guardrails) and the answer of a record whose policy has the evaluation
// purpose. They never read the received view: a secret a guardrail masked
// must not reach a judge prompt or a reviewer. Captures written before, by
// the evaluation capture, stay readable until they expire.

// openEvaluationRecord decrypts a content record and returns what
// evaluation reads of it.
func (s *Server) openEvaluationRecord(c *config.Config, rec store.ContentCapture) (evaltypes.CaptureContent, error) {
	// A record written before the views has no purposes bound to its
	// content: it is never an evaluation record, whatever its row says.
	if !rec.ForEvaluation() || rec.RequestView == "" || !rec.EvaluationUntil().After(time.Now()) {
		return evaltypes.CaptureContent{}, evaltypes.ErrCaptureNotForEvaluation
	}
	keys, err := config.ContentEncryptionKeys(c.Storage)
	if err != nil {
		return evaltypes.CaptureContent{}, errContentKeyMissing
	}
	plain, err := openContent(keys, rec)
	if err != nil {
		return evaltypes.CaptureContent{}, err
	}
	defer clear(plain)
	var doc contentPlain
	if err := json.Unmarshal(plain, &doc); err != nil {
		return evaltypes.CaptureContent{}, errContentUndecryptable
	}
	return sentViewOf(doc, rec.Operation)
}

// sentViewOf turns a record's document into a judge's input and
// output. Only the sent view is read; operation is the API the client
// called, the shape of a buffered answer.
func sentViewOf(doc contentPlain, operation string) (evaltypes.CaptureContent, error) {
	sent := doc.Sent
	if sent == nil || doc.Response == nil {
		return evaltypes.CaptureContent{}, evaltypes.ErrCaptureNotForEvaluation
	}
	if sent.SameAsReceived {
		// The guardrails left the request as it came: the body is the
		// received copy's, which the record keeps beside this reference.
		if doc.Request == nil {
			return evaltypes.CaptureContent{}, evaltypes.ErrCaptureNotForEvaluation
		}
		same := *doc.Request
		same.Dialect = sent.Dialect
		sent = &same
	}
	if sent.Truncated || doc.Response.Truncated {
		return evaltypes.CaptureContent{}, evaltypes.ErrCaptureTruncated
	}
	body, err := sideBytes(sent)
	if err != nil {
		return evaltypes.CaptureContent{}, evaltypes.ErrCaptureNotForEvaluation
	}
	input, ok := evaluationInput(sent.Dialect, body)
	if !ok {
		return evaltypes.CaptureContent{}, evaltypes.ErrCaptureNotForEvaluation
	}
	answer, err := sideBytes(doc.Response)
	if err != nil {
		return evaltypes.CaptureContent{}, evaltypes.ErrCaptureNotForEvaluation
	}
	output := string(answer)
	if operation == "app_span" {
		// An application span's answer is read from its sent view, masked
		// as its messages are: never the answer as received.
		var view struct {
			Answer string `json:"answer"`
		}
		if json.Unmarshal(body, &view) != nil {
			return evaltypes.CaptureContent{}, evaltypes.ErrCaptureNotForEvaluation
		}
		output = view.Answer
	} else if doc.Response.Format != "stream_text" {
		output = answerText(operation, answer)
		if strings.TrimSpace(output) == "" {
			// An answer of tool calls only is judged as those calls, one
			// per line (the tool templates judge the choice).
			output = answerToolCalls(operation, answer)
		}
	}
	if strings.TrimSpace(output) == "" {
		// An answer that is neither text nor tool calls: nothing to judge.
		return evaltypes.CaptureContent{}, evaltypes.ErrCaptureNotForEvaluation
	}
	out := evaltypes.CaptureContent{Input: input, Output: output, Media: doc.Media, Tools: requestTools(body)}
	// The reasoning part, when the record keeps one whole: half a line of
	// thought would mislead a judge or a reviewer.
	if doc.Reasoning != nil && !doc.Reasoning.Truncated {
		if text, err := sideBytes(doc.Reasoning); err == nil {
			out.Reasoning = string(text)
		}
	}
	return out, nil
}

// requestTools is a request body's tools field (every dialect names it
// tools), or nil.
func requestTools(body []byte) json.RawMessage {
	var req struct {
		Tools json.RawMessage `json:"tools"`
	}
	if json.Unmarshal(body, &req) != nil || len(req.Tools) == 0 || string(req.Tools) == "null" || string(req.Tools) == "[]" {
		return nil
	}
	return req.Tools
}

// evalReader names the person an evaluation surface is showing content to
// and what the ladder lets that person read of each team.
type evalReader struct {
	actor, requestID string
	access           func(team string) contentAccess
}

type evalReaderKey struct{}

// withEvalReader marks ctx as serving content to the session's user: the
// reads below it are checked against the ladder and audited. The grant is
// read once here; a failure to read it is an error, never "no grant".
func (s *Server) withEvalReader(ctx context.Context, c *config.Config, session consolesession.Session, requestID string) (context.Context, error) {
	grant, err := s.contentGrant(ctx, session)
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, evalReaderKey{}, evalReader{actor: corekit.ConsoleActor(session), requestID: requestID, access: func(team string) contentAccess {
		return contentAccessFor(c, session, grant, team)
	}}), nil
}

// shownCapture is the one way an evaluation surface (a capture, a review
// queue item, a session transcript, a dataset import) shows a person a
// capture: what the ladder allows of its team, audited before anything is
// decrypted. It needs the sent view's permission; media parts and
// reasoning are withheld from a reader without theirs. Without a reader in
// ctx the caller is the gateway itself (a judge, an existence check).
func (s *Server) shownCapture(ctx context.Context, c store.Capture) (evaltypes.CaptureContent, error) {
	reader, ok := ctx.Value(evalReaderKey{}).(evalReader)
	if !ok {
		return s.openCapture(c)
	}
	access := reader.access(c.TeamID)
	if !access.Sent {
		return evaltypes.CaptureContent{}, evaltypes.ErrContentForbidden
	}
	// What evaluation shows is the sent view: the received view is never
	// part of it, whatever the reader holds.
	access.Received = false
	if err := s.auditEvaluationRead(ctx, reader.actor, reader.requestID, c, access.Names()); err != nil {
		return evaltypes.CaptureContent{}, err
	}
	content, err := s.openCapture(c)
	if err != nil {
		return evaltypes.CaptureContent{}, err
	}
	return projectCapture(content, access), nil
}

// projectCapture narrows a capture's content to what the access reads.
func projectCapture(content evaltypes.CaptureContent, a contentAccess) evaltypes.CaptureContent {
	content.Input = projectMessages(content.Input, a)
	content.Level = a.Level()
	if !a.Reasoning {
		content.Reasoning = ""
	}
	if !a.Media {
		content.Media = nil
	}
	return content
}

// auditEvaluationRead records, before any content is decrypted, a person's
// read of a content record through an evaluation surface: like a reveal, no
// content leaves without its audit row committed. A capture of before has
// no such audit, as before.
func (s *Server) auditEvaluationRead(ctx context.Context, actor, requestID string, c store.Capture, view string) error {
	if c.Record == nil {
		return nil
	}
	wctx, cancel := s.adminStoreContext(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := s.store.AuditEvaluationRead(store.WithAuditActor(wctx, actor), c, requestID, view); err != nil {
		s.log.ErrorContext(ctx, "content_capture_read_not_audited", "request_id", requestID, "capture", c.CaptureID, "team", c.TeamID, "error", err)
		return evaltypes.ErrReadNotAudited
	}
	return nil
}

// --- the fold of the evaluation capture policies ---

// contentFoldState remembers that this process folded the evaluation
// capture policies since content_capture_evaluation was last seen on, so
// the capture path asks the database once.
type contentFoldState struct {
	done     atomic.Bool
	running  atomic.Bool
	mu       sync.Mutex
	failedAt time.Time
}

// ensureContentFold folds the evaluation capture policies into content
// capture policies when content_capture_evaluation is seen on: at the first
// request or admin read, and again after the flag went off and came back
// (a team is folded once, so a second pass only takes teams whose
// evaluation policy was created meanwhile). It is idempotent between
// replicas and restarts.
//
// The request path never waits for it (wait false): the fold runs on its
// own goroutine, one at a time, and requests go on with the policies as
// they are until it commits. An admin read waits, so the page it answers
// shows the result. A failure is retried after captureFailTTL and never
// fails the caller.
func (s *Server) ensureContentFold(ctx context.Context, c *config.Config, wait bool) {
	f := &s.contentFold
	if !c.Features["content_capture_evaluation"] || s.store == nil {
		if f.done.Load() {
			f.done.Store(false)
		}
		return
	}
	if f.done.Load() {
		return
	}
	if wait {
		s.foldContentPolicies(ctx, c)
		return
	}
	if !f.running.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer corekit.RecoverWorker(s.log, "contentFold")
		defer f.running.Store(false)
		s.foldContentPolicies(context.WithoutCancel(ctx), c)
	}()
}

func (s *Server) foldContentPolicies(ctx context.Context, c *config.Config) {
	f := &s.contentFold
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.done.Load() || time.Since(f.failedAt) < evaltypes.CaptureFailTTL {
		return
	}
	yaml := map[string]config.ContentCapturePolicy{}
	for _, p := range c.ContentCapture.Policies {
		yaml[p.Team] = p
	}
	fctx, cancel := s.backgroundStoreContext(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	folds, err := s.store.FoldEvalCapturePolicies(fctx, yaml)
	if err != nil {
		f.failedAt = time.Now()
		s.log.ErrorContext(ctx, "content_capture_fold_failed", "error", err)
		return
	}
	f.done.Store(true)
	for _, fold := range folds {
		s.log.InfoContext(ctx, "content_capture_policy_folded", "team", fold.TeamID, "outcome", fold.Outcome, "reason", fold.Detail.Reason,
			"content_source", fold.Detail.ContentSource, "evaluation_limited", fold.Detail.Limits != nil)
	}
	if len(folds) > 0 {
		s.contentCache.invalidate()
	}
}

// --- the evaluation capture API as a read-only alias ---

// evaluationPolicyAliases lists, in the shape of the evaluation capture
// policies, the content policies with the evaluation purpose of the teams
// in scope.
func (s *Server) evaluationPolicyAliases(ctx context.Context, c *config.Config, scope evaltypes.Scope) ([]store.CapturePolicy, error) {
	overrides, err := s.store.ContentPolicyOverrides(ctx)
	if err != nil {
		return nil, err
	}
	byTeam := map[string]store.ContentPolicyOverride{}
	for _, o := range overrides {
		byTeam[o.Policy.Team] = o
	}
	out := []store.CapturePolicy{}
	for team, v := range effectiveContentPolicies(c, byTeam) {
		if !v.Policy.HasPurpose(config.ContentPurposeEvaluation) || !scope.All && !corekit.ContainsString(scope.Teams, team) {
			continue
		}
		// What evaluation gets: the policy narrowed by its evaluation limits.
		p := store.CapturePolicy{TeamID: team, Enabled: !v.Policy.Disabled, SampleRate: v.Policy.Rate() * v.Policy.Evaluation.Rate(), Models: corekit.NonNil(v.Policy.Models), RetentionDays: v.Policy.RetentionDays, UpdatedBy: v.UpdatedBy}
		if l := v.Policy.Evaluation; len(l.Models) > 0 {
			p.Models = l.Models
		}
		if l := v.Policy.Evaluation; l.RetentionDays > 0 {
			p.RetentionDays = l.RetentionDays
		}
		if v.UpdatedAt != nil {
			p.UpdatedAt = *v.UpdatedAt
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TeamID < out[j].TeamID })
	return out, nil
}

// capturePolicyMoved answers a write to the evaluation capture policies
// once they are content capture policies.
func capturePolicyMoved(w http.ResponseWriter) {
	problem(w, 409, "capture_policy_moved", "Evaluation capture is part of the team's content capture policy: set the evaluation purpose with PUT /api/admin/content-capture/policies/{team}")
}
