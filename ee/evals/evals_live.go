package evals

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// Evals phase 2: live traffic. A team opts in to capturing a
// sample of its chat requests (after guardrail masking, encrypted, with a
// retention limit); rules judge captured requests in a durable job queue;
// annotation queues let people score them; agreement measures how often a
// judge and a person (or two judges) agree.

func (s *module) evalLiveRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/evals/capture-policies", s.listCapturePolicies)
	mux.HandleFunc("PUT /api/admin/evals/capture-policies/{team}", s.putCapturePolicy)
	mux.HandleFunc("GET /api/admin/evals/captures", s.listCaptures)
	mux.HandleFunc("GET /api/admin/evals/captures/{request}", s.getCapture)
	mux.HandleFunc("GET /api/admin/evals/queues", s.listQueues)
	mux.HandleFunc("POST /api/admin/evals/queues", s.createQueue)
	mux.HandleFunc("PUT /api/admin/evals/queues/{id}", s.updateQueue)
	mux.HandleFunc("DELETE /api/admin/evals/queues/{id}", s.deleteQueue)
	mux.HandleFunc("GET /api/admin/evals/queues/{id}/items", s.listQueueItems)
	mux.HandleFunc("POST /api/admin/evals/queues/{id}/items", s.addQueueItems)
	mux.HandleFunc("DELETE /api/admin/evals/queues/{id}/items", s.removeQueueItem)
	mux.HandleFunc("POST /api/admin/evals/queues/{id}/next", s.nextQueueItem)
	mux.HandleFunc("POST /api/admin/evals/queues/{id}/complete", s.completeQueueItem)
	mux.HandleFunc("GET /api/admin/evals/agreement", s.scoreAgreement)
}

func (s *module) liveReady(w http.ResponseWriter, r *http.Request, write bool) (consolesession.Session, evaltypes.Scope, bool) {
	if !s.Config(r).Features["eval_capture"] {
		s.Problem(w, 404, "feature_disabled", "Live evaluation is disabled")
		return consolesession.Session{}, evaltypes.Scope{}, false
	}
	return s.EvalSession(w, r, write)
}

// --- capture ---

// capturePolicyCache holds every team's capture policy: a team missing
// from entries has none, so the cache answers "no capture" without a query
// as well. One refresh runs at a time, outside the lock; meanwhile callers
// use the previous entries. A failed refresh is not retried for
// captureFailTTL, so a database outage costs one query per period instead
// of one per chat request.
type capturePolicyCache struct {
	mu       sync.Mutex
	at       time.Time
	failedAt time.Time
	entries  map[string]store.CapturePolicy
	loading  chan struct{} // closed when the refresh in flight ends
	gen      uint64        // bumped by invalidate: a refresh begun before is stale
	// load reads all policies; nil means the store (tests replace it).
	load func(context.Context) ([]store.CapturePolicy, error)
}

const capturePolicyTTL = 30 * time.Second

// invalidate drops the cache after a policy write on this replica.
func (c *capturePolicyCache) invalidate() {
	c.mu.Lock()
	c.entries, c.at, c.failedAt = nil, time.Time{}, time.Time{}
	c.gen++
	c.mu.Unlock()
}

// lookup answers from entries; the caller holds mu.
func (c *capturePolicyCache) lookup(team string) (store.CapturePolicy, bool) {
	p, ok := c.entries[team]
	return p, ok && p.Enabled
}

// capturePolicy reads a team policy from the cache: the chat path must not
// query the database on every request, nor wait behind other requests.
func (s *module) capturePolicy(ctx context.Context, team string) (store.CapturePolicy, bool) {
	c := &s.st().captureCache
	c.mu.Lock()
	fresh := c.entries != nil && time.Since(c.at) < capturePolicyTTL
	if fresh || time.Since(c.failedAt) < evaltypes.CaptureFailTTL {
		defer c.mu.Unlock()
		return c.lookup(team)
	}
	if c.loading != nil {
		wait := c.loading
		if c.entries != nil {
			// Stale while revalidating: never block on the refresh.
			defer c.mu.Unlock()
			return c.lookup(team)
		}
		c.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return store.CapturePolicy{}, false
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.lookup(team)
	}
	done := make(chan struct{})
	c.loading = done
	gen := c.gen
	load := c.load
	c.mu.Unlock()
	if load == nil {
		load = func(ctx context.Context) ([]store.CapturePolicy, error) {
			return s.Store().CapturePolicies(ctx, true, nil)
		}
	}
	lctx, cancel := s.AdmissionStepContext(ctx, "capture_policy", evaltypes.CapturePolicyTimeout)
	items, err := load(lctx)
	cancel()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loading = nil
	close(done)
	switch {
	case err == nil && gen == c.gen:
		c.entries = make(map[string]store.CapturePolicy, len(items))
		for _, p := range items {
			c.entries[p.TeamID] = p
		}
		c.at, c.failedAt = time.Now(), time.Time{}
	case err != nil && ctx.Err() == nil:
		// The caller's own cancellation is not an outage.
		s.Log().WarnContext(ctx, "capture_policy_unavailable", "error", err)
		c.failedAt = time.Now()
	}
	return c.lookup(team)
}

// captureTarget decides before the call whether this request is captured,
// so the response is buffered only when needed.
func (s *module) captureTarget(r *http.Request, k *config.Key, alias string) (store.CapturePolicy, bool) {
	if !s.Config(r).Features["eval_capture"] || s.Store() == nil || k == nil || k.Team == "" || s.ShadowCall(r) {
		return store.CapturePolicy{}, false
	}
	// With content_capture_evaluation the content store captures for
	// evaluation and this second capture writes nothing more.
	if s.Config(r).Features["content_capture_evaluation"] {
		return store.CapturePolicy{}, false
	}
	// Judge and experiment traffic is never captured: no eval of evals.
	// Nor are Topics' own model calls.
	if strings.HasPrefix(k.ID, "eval:") || strings.HasPrefix(k.ID, "evaltest:") || corekit.TopicsHelperKey(k.ID) {
		return store.CapturePolicy{}, false
	}
	p, ok := s.capturePolicy(r.Context(), k.Team)
	if !ok || (len(p.Models) > 0 && !corekit.ContainsString(p.Models, alias)) {
		return p, false
	}
	return p, evaltypes.Sampled(s.RequestID(r), "capture:"+k.Team, p.SampleRate)
}

// anyTagValue in a rule filter matches a tag present with any value.
const anyTagValue = "*"

// parseRuleQuery reads a rule's query: the rules scope, where every field
// is a fact the gateway holds when it captures the request.
func parseRuleQuery(q string) (*querylang.Expr, error) {
	return querylang.Parse(q, querylang.Options{Scope: querylang.ScopeRules, Vis: querylang.Visibility{Tags: true, Session: true, EndUser: true, Topics: true}})
}

// ruleFilterQuery writes a rule's form (models, keys, end users, tags,
// session) as the one query that matches the same requests, so the form
// and the language are two spellings of one filter.
func ruleFilterQuery(rule store.EvalRule) string {
	list := func(field string, values []string) *querylang.Expr {
		args := make([]*querylang.Expr, 0, len(values))
		for _, v := range values {
			args = append(args, querylang.TermExpr(querylang.Term{Field: field, Op: querylang.TermEq, Value: v}))
		}
		return querylang.Or(args...)
	}
	parts := []*querylang.Expr{list("model", rule.Models), list("key", rule.Filter.Keys), list("end_user", rule.Filter.EndUsers)}
	names := make([]string, 0, len(rule.Filter.Tags))
	for name := range rule.Filter.Tags {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		t := querylang.Term{Field: "tag", Key: name, Op: querylang.TermEq, Value: rule.Filter.Tags[name]}
		if t.Value == anyTagValue {
			t.Op, t.Value = querylang.TermExists, ""
		}
		parts = append(parts, querylang.TermExpr(t))
	}
	if rule.Filter.SessionRequired {
		parts = append(parts, querylang.TermExpr(querylang.Term{Field: "session", Op: querylang.TermExists}))
	}
	out := querylang.And(parts...).String()
	if rule.Filter.Query == "" {
		return out
	}
	if e, err := parseRuleQuery(rule.Filter.Query); err == nil && e != nil {
		if out == "" {
			return e.String()
		}
		if e.Kind == querylang.KindOr {
			return out + " (" + e.String() + ")"
		}
		return out + " " + e.String()
	}
	return out
}

// saveCapture stores the masked request messages and the answer, encrypted,
// and queues the team's matching rules. It runs off the request path.
func (s *module) saveCapture(team, organization, alias, requestID string, policy store.CapturePolicy, facts evaltypes.CaptureFacts, messages json.RawMessage, response []byte) {
	if requestID == "" || len(response) == 0 || len(response) > evaltypes.CaptureMaxBytes {
		return
	}
	content, _, _ := evaltypes.ChatContent(response)
	if content == "" {
		return
	}
	plain, _ := json.Marshal(map[string]any{"input": json.RawMessage(messages), "output": content})
	ciphertext, err := s.EncryptProviderSecret(s.Base(), store.CaptureAAD(store.CaptureContextTeam, team, requestID), string(plain))
	if err != nil {
		s.Log().Warn("capture_encryption_unavailable", "request_id", requestID, "error", err)
		return
	}
	ctx, cancel := s.BackgroundStoreContext(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Store().StoreCapture(ctx, store.Capture{RequestID: requestID, TeamID: team, Organization: organization, Model: alias, Content: ciphertext, ExpiresAt: time.Now().Add(time.Duration(policy.RetentionDays) * 24 * time.Hour)}, nil); err != nil {
		s.Log().Warn("capture_store_failed", "request_id", requestID, "error", err)
	}
}

func (s *module) openCapture(c store.Capture) (evaltypes.CaptureContent, error) {
	// A record of the content store: the sent view and the
	// answer, under the content key.
	if c.Record != nil {
		return s.OpenEvaluationRecord(s.Running(), *c.Record)
	}
	// Each capture is decrypted only with the context it was written
	// with: its team and request ID, or, before migration 199, the request
	// ID alone.
	plain, err := s.DecryptProviderSecret(s.Base(), store.CaptureAAD(c.Context, c.TeamID, c.RequestID), c.Content)
	if err != nil {
		return evaltypes.CaptureContent{}, err
	}
	var out evaltypes.CaptureContent
	err = json.Unmarshal([]byte(plain), &out)
	return out, err
}

// captureView is a capture as a reviewer sees it: the reasoning and the
// attachments appear only when the reader was shown them.
func captureView(c store.Capture, content evaltypes.CaptureContent) map[string]any {
	out := map[string]any{"model": c.Model, "input": content.Input, "output": content.Output}
	if c.RequestID != "" {
		out["request_id"] = c.RequestID
	}
	if content.Level != "" {
		out["level"] = content.Level
	}
	if content.Reasoning != "" {
		out["reasoning"] = content.Reasoning
	}
	if len(content.Media) > 0 {
		out["media"], out["capture_id"] = content.Media, c.CaptureID
	}
	return out
}

// --- policies and captures API ---

func (s *module) listCapturePolicies(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := s.liveReady(w, r, false)
	if !ok {
		return
	}
	// With content_capture_evaluation this is a read-only view of the
	// content capture policies that carry the evaluation purpose.
	if c := s.Config(r); c.Features["content_capture_evaluation"] {
		s.EnsureContentFold(r.Context(), c, true)
		items, err := s.EvaluationPolicyAliases(r.Context(), c, scope)
		if err != nil {
			s.EvalProblem(w, r, err)
			return
		}
		w.Header().Set("Deprecation", "true")
		corekit.WriteManagedJSON(w, 200, map[string]any{"data": items, "moved_to": "content_capture"})
		return
	}
	items, err := s.Store().CapturePolicies(r.Context(), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": items})
}

func (s *module) putCapturePolicy(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.liveReady(w, r, true)
	if !ok {
		return
	}
	if s.Config(r).Features["content_capture_evaluation"] {
		s.CapturePolicyMoved(w)
		return
	}
	team := r.PathValue("team")
	if !s.ScopeWritableTeam(scope, w, team) {
		return
	}
	var in store.CapturePolicy
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	if !(in.SampleRate > 0 && in.SampleRate <= 1) || in.RetentionDays < 1 || in.RetentionDays > 90 || len(in.Models) > 50 {
		s.Problem(w, 400, "invalid_request", "sample_rate must be in (0, 1], retention_days 1-90 and at most 50 models")
		return
	}
	in.TeamID, in.UpdatedBy = team, corekit.ConsoleActor(session)
	out, err := s.Store().PutCapturePolicy(r.Context(), in, s.RequestID(r))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	s.st().captureCache.invalidate()
	corekit.WriteManagedJSON(w, 200, out)
}

func (s *module) listCaptures(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.liveReady(w, r, false)
	if !ok {
		return
	}
	if scope, ok = s.ScopeNarrowed(scope, w, r, session); !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := s.Store().ListCaptures(r.Context(), scope.All, scope.Teams, limit)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": items})
}

// getCapture returns content: its route needs evals:manage (not just read),
// and team administrators see only the teams they administer. It is a read,
// so no CSRF token is involved.
func (s *module) getCapture(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.liveReady(w, r, false)
	if !ok {
		return
	}
	if !scope.All || session.Role == "viewer" {
		// Capture text is for administrators: the teams the session
		// administers and, for an organization administrator, what was
		// recorded in its organization.
		scope = evaltypes.Scope{Teams: s.WithOrganizationScope(session, corekit.KeyAdminTeams(s.Config(r), session)), Store: s.Store()}
	}
	team := r.URL.Query().Get("team")
	if len(r.URL.Query()["team"]) > 1 || team != "" && !corekit.SafeIdentityID.MatchString(team) {
		s.Problem(w, 400, "invalid_request", "team must be one team ID")
		return
	}
	c, err := s.Store().GetCapture(r.Context(), team, r.PathValue("request"), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	// The ladder decides what of the capture's team this person reads, and
	// the audit row is committed before anything is decrypted.
	rctx, err := s.WithEvalReader(r.Context(), s.Config(r), session, s.RequestID(r))
	if err != nil {
		s.Fail(w, r, 503, "storage_unavailable", "Content reader grants unavailable", err)
		return
	}
	content, err := s.ShownCapture(rctx, c)
	if errors.Is(err, evaltypes.ErrContentForbidden) {
		s.Problem(w, 403, "content_read_forbidden", "Reading this team's captured content requires content_sent:read")
		return
	}
	if errors.Is(err, evaltypes.ErrReadNotAudited) {
		s.Fail(w, r, 503, "storage_unavailable", "The read could not be recorded in the audit log", err)
		return
	}
	if errors.Is(err, evaltypes.ErrCaptureTruncated) || errors.Is(err, evaltypes.ErrCaptureNotForEvaluation) {
		s.Problem(w, 409, "capture_unreadable", "This capture cannot be read for evaluation: "+err.Error())
		return
	}
	if err != nil {
		s.Fail(w, r, 503, "encryption_unavailable", "Capture cannot be decrypted", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	corekit.WriteManagedJSON(w, 200, map[string]any{"capture": c, "content": content})
}

// --- worker ---

const (
	// jobMaxAttempts bounds the judge attempts of a live-evaluation job.
	jobMaxAttempts = 3
)

// startWorkers runs the module's background loops until ctx ends: the
// evaluators (the queue of the runs the span writer matched, the loop that
// runs them, the refresh of the live definitions), the origin and
// evaluation backfills and the review automations. run starts one loop
// under the gateway's worker group.
func (s *module) startWorkers(ctx context.Context, run func(name string, loop func(context.Context))) {
	// Evaluators the configuration file declares, once.
	s.applyDeclaredEvaluators(ctx)
	// Evaluators: the queue of the runs the span writer
	// matched, and the loop that runs them.
	run("evaluatorQueueLoop", s.evaluatorQueueLoop)
	run("evaluatorJobLoop", s.evaluatorJobLoop)
	run("evaluatorRefreshLoop", s.evaluatorRefreshLoop)
	run("originBackfillLoop", s.originBackfillLoop)
	run("evaluationBackfillLoop", s.evaluationBackfillLoop)
	run("reviewAutomationLoop", s.reviewAutomationLoop)
}

// recoverJobs returns to the queue the evaluator jobs of replicas that
// stopped.
func (s *module) recoverJobs(ctx context.Context) {
	if n, err := s.Store().RecoverJobs(ctx); err != nil && ctx.Err() == nil {
		s.Log().ErrorContext(ctx, "eval_jobs_recover_failed", "error", err)
	} else if n > 0 {
		s.Log().InfoContext(ctx, "eval_jobs_recovered", "count", n)
	}
}

// --- annotation queues ---

func (s *module) listQueues(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, false)
	if !ok {
		return
	}
	items, err := s.Store().ListQueues(r.Context(), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	for i := range items {
		items[i].CanAnnotate = s.mayAnnotate(r, session, items[i])
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": items})
}

func (s *module) createQueue(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	var in queueInput
	if !s.DecodeIdentity(w, r, &in) || !s.ScopeWritableTeam(scope, w, in.TeamID) {
		return
	}
	c := s.Config(r)
	q, err := s.applyQueueInput(r.Context(), c, s.newQueueDefaults(r.Context(), c, in.TeamID), in)
	if err != nil {
		s.reviewProblem(w, r, err)
		return
	}
	if err := s.checkQueue(r.Context(), c, &q); err != nil {
		s.Problem(w, 400, "invalid_request", err.Error())
		return
	}
	q.ID = evaltypes.EvalID("queue")
	out, err := s.Store().CreateQueue(r.Context(), q, corekit.ConsoleActor(session), s.RequestID(r))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	out.CanAnnotate = s.mayAnnotate(r, session, out)
	corekit.WriteManagedJSON(w, 201, out)
}

// queueTarget checks that a target exists for the queue's team and returns
// what a reviewer needs to see.
func (s *module) queueTarget(ctx context.Context, team, targetType, targetID string) (map[string]any, error) {
	switch targetType {
	case "request":
		// A capture records no organization; its request log row does. A
		// team that moved does not queue what it captured under its
		// former organization.
		if owned, err := s.Store().RequestBelongsTo(ctx, team, targetID); err != nil {
			return nil, err
		} else if !owned {
			return nil, invalid("request " + targetID + " has no capture for this team")
		}
		c, err := s.Store().GetCapture(ctx, team, targetID, false, []string{team})
		if err != nil {
			return nil, invalid("request " + targetID + " has no capture for this team")
		}
		content, err := s.ShownCapture(ctx, c)
		if errors.Is(err, evaltypes.ErrCaptureTruncated) || errors.Is(err, evaltypes.ErrCaptureNotForEvaluation) {
			return nil, invalid("request " + targetID + " cannot be read for evaluation: " + err.Error())
		}
		if errors.Is(err, evaltypes.ErrContentForbidden) {
			return nil, invalid("your permissions do not include this team's captured content (content_sent:read)")
		}
		if err != nil {
			return nil, err
		}
		return captureView(c, content), nil
	case "run_item":
		run, item, ok := strings.Cut(targetID, "/")
		if !ok {
			return nil, invalid("run_item targets are <run>/<item>")
		}
		if owned, err := s.Store().RunItemBelongsTo(ctx, team, run, item); err != nil {
			return nil, err
		} else if !owned {
			return nil, invalid("run item " + targetID + " not found for this team")
		}
		it, err := s.Store().RunItem(ctx, run, item)
		if err != nil {
			return nil, err
		}
		return map[string]any{"input": it.Input, "expected_output": it.Expected, "output": it.Output}, nil
	case "session":
		return s.sessionTarget(ctx, team, targetID)
	case "trace", "span":
		// The trace view shows the item (review_multi_annotator): the
		// reviewer reads its spans and their content through the trace
		// reads, under the same permissions.
		if !s.reviewOn(ctx, s.Running(), team) {
			return nil, invalid("trace and span targets need the review_multi_annotator feature")
		}
		// A review of a trace or a span is an evaluation result on it.
		if on, err := s.teamResultsOn(ctx, team); err != nil {
			return nil, err
		} else if !on {
			return nil, invalid("trace and span targets need the evaluation_results feature")
		}
		return s.traceTarget(ctx, team, targetType, targetID)
	}
	return nil, invalid("target type must be request, session, run_item, trace or span")
}

func (s *module) addQueueItems(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	q, err := s.Store().GetQueue(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	var in struct {
		Targets []struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		} `json:"targets"`
	}
	if !s.DecodeIdentity(w, r, &in) || len(in.Targets) == 0 || len(in.Targets) > 500 {
		if len(in.Targets) == 0 || len(in.Targets) > 500 {
			s.Problem(w, 400, "invalid_request", "1-500 targets")
		}
		return
	}
	// Each item records the organization the team is in as it is added;
	// without it the item cannot be placed, so nothing is added.
	organization, err := s.RecordedOrganization(r.Context(), q.TeamID)
	if err != nil {
		s.Fail(w, r, 503, "storage_unavailable", "Team organization unavailable", err)
		return
	}
	items := []store.QueueItem{}
	for _, t := range in.Targets {
		if !queueScopeAllows(q.Scope, t.Type) {
			s.Problem(w, 400, "invalid_target", "This queue holds "+q.Scope+" items; "+t.Type+" "+t.ID+" is not one")
			return
		}
		// A missing or foreign target is refused, not queued.
		if err := s.queueTargetExists(r.Context(), q.TeamID, t.Type, t.ID); err != nil {
			s.InputProblem(w, r, err, 400, "invalid_target")
			return
		}
		items = append(items, store.QueueItem{TargetType: t.Type, TargetID: t.ID, Organization: organization})
	}
	added, err := s.Store().AddQueueItems(r.Context(), q.ID, items, q.AnnotatorsPerItem, corekit.ConsoleActor(session))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"added": added, "duplicates": len(items) - added})
}

func (s *module) nextQueueItem(w http.ResponseWriter, r *http.Request) {
	session, q, ok := s.annotatorQueue(w, r)
	if !ok {
		return
	}
	item, draft, err := s.Store().NextQueueItem(r.Context(), s.claimOf(r, session, q))
	if errors.Is(err, store.ErrIdentityNotFound) {
		out := map[string]any{"item": nil, "queue": q}
		if s.reviewOn(r.Context(), s.Config(r), q.TeamID) {
			if progress, err := s.Store().QueueProgressFor(r.Context(), s.claimOf(r, session, q)); err == nil {
				out["progress"] = progress
			}
		}
		corekit.WriteManagedJSON(w, 200, out)
		return
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	s.writeReviewItem(w, r, session, q, item, draft)
}

func (s *module) completeQueueItem(w http.ResponseWriter, r *http.Request) {
	session, q, ok := s.annotatorQueue(w, r)
	if !ok {
		return
	}
	var in struct {
		TargetType string       `json:"target_type"`
		TargetID   string       `json:"target_id"`
		Scores     []scoreInput `json:"scores"`
	}
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	s.storeReview(w, r, q, s.claimOf(r, session, q), in.TargetType, in.TargetID, in.Scores)
}

// storeReview stores one reviewer's form on a queue item and completes
// their review: the console's reviewers and keys alike, with
// the same seats, lock timeout, annotators_per_item and finals.
func (s *module) storeReview(w http.ResponseWriter, r *http.Request, q store.AnnotationQueue, claim store.ReviewClaim, targetType, targetID string, scores []scoreInput) {
	actor := claim.Reviewer
	in := struct {
		TargetType string
		TargetID   string
		Scores     []scoreInput
	}{targetType, targetID, scores}
	// The reviewer's seat first: a form is never stored for an item that
	// is done or held by other people.
	item, _, err := s.Store().ClaimQueueItem(r.Context(), claim, in.TargetType, in.TargetID)
	if err != nil {
		s.reviewProblem(w, r, err)
		return
	}
	// On an item several people review, each result says it is one
	// reviewer's value; the final one is written when the item is done.
	role := ""
	if claim.Multi && item.AnnotatorsRequired > 1 {
		role = "annotator"
	}
	// Validate every score before storing any, so a form is all or nothing.
	checked := []store.EvalScore{}
	given := map[string]bool{}
	for i := range in.Scores {
		in.Scores[i].Target.Type, in.Scores[i].Target.ID = in.TargetType, in.TargetID
		if !corekit.ContainsString(q.ScoreNames, in.Scores[i].Name) {
			s.Problem(w, 400, "invalid_score", in.Scores[i].Name+" is not a field of this queue")
			return
		}
		in.Scores[i].ID = reviewScoreID("ann_", q.ID, in.TargetType, in.TargetID, in.Scores[i].Name, actor)
		if claim.Multi {
			in.Scores[i].Metadata = reviewMetadata(q.ID, role, "")
		}
		sc, err := s.checkReviewScore(r.Context(), q.TeamID, &in.Scores[i])
		if err != nil {
			s.InputProblem(w, r, err, 400, "invalid_score")
			return
		}
		sc.Source, sc.CreatedBy = "annotation", actor
		checked = append(checked, sc)
		given[sc.Name] = true
	}
	for _, name := range q.RequiredNames {
		if !given[name] {
			s.Problem(w, 400, "required_field", name+" is required in this queue")
			return
		}
	}
	for _, sc := range checked {
		if _, err := s.writeHumanResult(r.Context(), sc); err != nil {
			s.EvalProblem(w, r, err)
			return
		}
	}
	// The finals are stored with the completion, in one transaction; the
	// result of each decided final is written right after, and by the
	// worker again if that write fails.
	var finals func(store.QueueItem) map[string]store.QueueFinal
	if claim.Multi {
		finals = func(it store.QueueItem) map[string]store.QueueFinal { return itemFinals(q, it) }
	}
	item, err = s.Store().CompleteReview(r.Context(), claim, in.TargetType, in.TargetID, reviewAnswersOf(checked), finals)
	if err != nil {
		s.reviewProblem(w, r, err)
		return
	}
	out := map[string]any{"stored": len(checked), "item_status": item.Status}
	if item.Status == "completed" && claim.Multi {
		s.writeFinalResults(r.Context(), q, item, actor)
		out["disagreement"], out["unresolved"] = item.Disagreement, item.Unresolved
	}
	corekit.WriteManagedJSON(w, 200, out)
}

// --- agreement ---

// scoreAgreement compares two score names on the same targets: correlation
// and mean absolute error for numbers, accuracy and Cohen's kappa for labels.
func (s *module) scoreAgreement(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	team, a, b := q.Get("team_id"), q.Get("a"), q.Get("b")
	organization, admitted := s.ScopeRecordedIn(scope, session, team)
	if !admitted {
		s.Problem(w, 404, "not_found", "Not found")
		return
	}
	if a == "" || b == "" || a == b {
		s.Problem(w, 400, "invalid_request", "a and b are two different score names")
		return
	}
	var pairs [][2]store.EvalScore
	var err error
	if evaltypes.ResultsOn(s.Config(r)) && s.Base().Spans.AnalyticsStoreEngine() {
		pairs, err = s.engineScorePairs(r.Context(), team, organization, a, b)
	} else {
		pairs, err = s.Store().ScorePairs(r.Context(), team, organization, a, b)
	}
	if err != nil {
		s.resultProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, agreementOf(pairs))
}

// heatmapBins is the side of the agreement heatmap (10x10).
const heatmapBins = 10

type heatmapAxis struct {
	Lower float64 `json:"lower"`
	Upper float64 `json:"upper"`
}

// agreementHeatmap counts the numeric pairs in a grid of equal-width bins,
// each axis over its own range (A down the rows, B across the columns); an
// axis whose values are all equal has one bin.
func agreementHeatmap(xs, ys []float64) map[string]any {
	axis := func(vs []float64) ([]heatmapAxis, func(float64) int) {
		lo, hi := vs[0], vs[0]
		for _, v := range vs {
			lo, hi = math.Min(lo, v), math.Max(hi, v)
		}
		if lo == hi {
			return []heatmapAxis{{lo, hi}}, func(float64) int { return 0 }
		}
		width := (hi - lo) / heatmapBins
		bins := make([]heatmapAxis, heatmapBins)
		for i := range bins {
			bins[i] = heatmapAxis{lo + float64(i)*width, lo + float64(i+1)*width}
		}
		// The last bin ends exactly at the maximum, which it includes.
		bins[heatmapBins-1].Upper = hi
		return bins, func(v float64) int { return min(int((v-lo)/width), heatmapBins-1) }
	}
	rows, rowOf := axis(xs)
	cols, colOf := axis(ys)
	counts := make([][]int, len(rows))
	for i := range counts {
		counts[i] = make([]int, len(cols))
	}
	for i := range xs {
		counts[rowOf(xs[i])][colOf(ys[i])]++
	}
	return map[string]any{"a_bins": rows, "b_bins": cols, "counts": counts}
}

func agreementOf(pairs [][2]store.EvalScore) map[string]any {
	out := map[string]any{"pairs": len(pairs)}
	// One order whatever read the pairs (a join, either engine, the
	// calibration): sums of floats then give the same figure to the last
	// digit for the same pair set.
	pairs = append([][2]store.EvalScore(nil), pairs...)
	sort.SliceStable(pairs, func(i, j int) bool {
		a, b := pairs[i], pairs[j]
		switch {
		case a[0].TargetType != b[0].TargetType:
			return a[0].TargetType < b[0].TargetType
		case a[0].TargetID != b[0].TargetID:
			return a[0].TargetID < b[0].TargetID
		case a[0].ID != b[0].ID:
			return a[0].ID < b[0].ID
		}
		return a[1].ID < b[1].ID
	})
	xs, ys := []float64{}, []float64{}
	labelsA, labelsB := []string{}, []string{}
	for _, p := range pairs {
		switch {
		case p[0].Value != nil && p[1].Value != nil:
			xs, ys = append(xs, *p[0].Value), append(ys, *p[1].Value)
			labelsA, labelsB = append(labelsA, strconv.FormatFloat(*p[0].Value, 'g', -1, 64)), append(labelsB, strconv.FormatFloat(*p[1].Value, 'g', -1, 64))
		case p[0].StringVal != "" && p[1].StringVal != "":
			labelsA, labelsB = append(labelsA, p[0].StringVal), append(labelsB, p[1].StringVal)
		}
	}
	if len(xs) >= 2 {
		out["pearson"] = pearson(xs, ys)
		out["spearman"] = pearson(ranks(xs), ranks(ys))
		mae, sq := 0.0, 0.0
		for i := range xs {
			mae += math.Abs(xs[i] - ys[i])
			sq += (xs[i] - ys[i]) * (xs[i] - ys[i])
		}
		out["mae"] = mae / float64(len(xs))
		out["rmse"] = math.Sqrt(sq / float64(len(xs)))
		out["heatmap"] = agreementHeatmap(xs, ys)
	}
	if len(labelsA) > 0 {
		agree := 0
		matrix := map[string]map[string]int{}
		countA, countB := map[string]int{}, map[string]int{}
		for i := range labelsA {
			if labelsA[i] == labelsB[i] {
				agree++
			}
			if matrix[labelsA[i]] == nil {
				matrix[labelsA[i]] = map[string]int{}
			}
			matrix[labelsA[i]][labelsB[i]]++
			countA[labelsA[i]]++
			countB[labelsB[i]]++
		}
		n := float64(len(labelsA))
		po := float64(agree) / n
		pe := 0.0
		for label, c := range countA {
			pe += float64(c) / n * float64(countB[label]) / n
		}
		out["accuracy"] = po
		if pe < 1 {
			out["cohen_kappa"] = (po - pe) / (1 - pe)
		}
		out["confusion"] = matrix
		// Macro F1 with score A as the reference (the human, when calibrating a
		// judge): every label either score used weighs the same.
		labels := map[string]bool{}
		for l := range countA {
			labels[l] = true
		}
		for l := range countB {
			labels[l] = true
		}
		f1 := 0.0
		for l := range labels {
			tp := float64(matrix[l][l])
			if tp > 0 {
				precision, recall := tp/float64(countB[l]), tp/float64(countA[l])
				f1 += 2 * precision * recall / (precision + recall)
			}
		}
		out["macro_f1"] = f1 / float64(len(labels))
	}
	return out
}

func pearson(x, y []float64) any {
	n := float64(len(x))
	var sx, sy float64
	for i := range x {
		sx += x[i]
		sy += y[i]
	}
	mx, my := sx/n, sy/n
	var cov, vx, vy float64
	for i := range x {
		cov += (x[i] - mx) * (y[i] - my)
		vx += (x[i] - mx) * (x[i] - mx)
		vy += (y[i] - my) * (y[i] - my)
	}
	if vx == 0 || vy == 0 {
		return nil
	}
	return cov / math.Sqrt(vx*vy)
}

func ranks(v []float64) []float64 {
	idx := make([]int, len(v))
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(a, b int) bool { return v[idx[a]] < v[idx[b]] })
	out := make([]float64, len(v))
	for i := 0; i < len(idx); {
		j := i
		for j+1 < len(idx) && v[idx[j+1]] == v[idx[i]] {
			j++
		}
		avg := float64(i+j)/2 + 1
		for k := i; k <= j; k++ {
			out[idx[k]] = avg
		}
		i = j + 1
	}
	return out
}
