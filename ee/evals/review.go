package evals

import (
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

func (s *module) reviewRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/admin/evals/queues/{id}/open", s.openQueueItem)
	mux.HandleFunc("POST /api/admin/evals/queues/{id}/skip", s.skipQueueItem)
	mux.HandleFunc("POST /api/admin/evals/queues/{id}/draft", s.draftQueueItem)
	mux.HandleFunc("POST /api/admin/evals/queues/{id}/assign", s.assignQueueItems)
	mux.HandleFunc("POST /api/admin/evals/queues/{id}/final", s.resolveQueueFinal)
	mux.HandleFunc("GET /api/admin/evals/queues/{id}/export", s.exportQueue)
	mux.HandleFunc("GET /api/admin/evals/review/my-items", s.reviewMyItems)
	mux.HandleFunc("GET /api/admin/evals/review/settings", s.reviewSettings)
	// The review modules linked into this binary: calibration.
	for _, route := range eehooks.ReviewRoutes {
		mux.HandleFunc(route.Pattern, route.Handler(s))
	}
	mux.HandleFunc("GET /api/admin/automations", s.listAutomations)
	mux.HandleFunc("POST /api/admin/automations", s.createAutomation)
	mux.HandleFunc("GET /api/admin/automations/{id}", s.getAutomation)
	mux.HandleFunc("PUT /api/admin/automations/{id}", s.updateAutomation)
	mux.HandleFunc("DELETE /api/admin/automations/{id}", s.deleteAutomation)
	mux.HandleFunc("POST /api/admin/automations/{id}/pause", s.pauseAutomation)
	mux.HandleFunc("POST /api/admin/automations/{id}/resume", s.resumeAutomation)
	mux.HandleFunc("POST /api/admin/automations/{id}/run", s.runAutomation)
}

// reviewOn reports whether review v2 is on for a team: the flag, the
// license and, with feature plans, the team's plan.
func (s *module) reviewOn(ctx context.Context, c *config.Config, team string) bool {
	return s.teamFeatureOn(ctx, c, evaltypes.ReviewMultiFlag, team)
}

// teamFeatureOn is the tenant flag rule for one team outside a console
// read: the flag, its license class and the team's plan. A plan that
// cannot be read is off.
func (s *module) teamFeatureOn(ctx context.Context, c *config.Config, flag, team string) bool {
	on, err := s.teamFeature(ctx, c, flag, team)
	if err != nil {
		s.Log().WarnContext(ctx, "review_plan_lookup_failed", "team", team, "feature", flag, "error", err)
	}
	return on
}

// teamFeature is teamFeatureOn that tells "off" from "the plan could not
// be read".
func (s *module) teamFeature(ctx context.Context, c *config.Config, flag, team string) (bool, error) {
	if c == nil || !c.Features[flag] || !c.Features["evals"] || !s.LicenseAvailable(c, flag) {
		return false, nil
	}
	if !c.Features["feature_plan_entitlements"] {
		return true, nil
	}
	reader, ok := s.IdentityRepository().(corekit.ScopedFeatureReader)
	if !ok {
		return false, errors.New("feature entitlement storage unavailable")
	}
	rights, err := reader.TeamFeatureAccess(ctx, c.EntitlementPolicy(), []string{team})
	if err != nil {
		return false, err
	}
	return corekit.ContainsString(rights[team], flag), nil
}

// sessionOfConsoleUser is the session a stored console user would hold
// now, for the checks made about someone who is not the caller (an
// assignee, the owner of an automation): the role as a sign-in reads it
// (an organization admin is a team administrator of its organization's
// teams), and ok false when that role cannot sign in at all.
func (s *module) sessionOfConsoleUser(c *config.Config, u *store.ConsoleUser) (consolesession.Session, bool) {
	session := consolesession.Session{Role: u.Role, UserID: u.ID, TeamIDs: u.TeamIDs, AdminTeamIDs: u.AdminTeamIDs, CustomRoleID: u.CustomRoleID, CustomPermissions: u.CustomPermissions}
	if !corekit.CustomRoleUserAllowed(c, u) || !s.ConsoleRoleEnabled(c, u.Role) {
		return session, false
	}
	switch {
	case u.Role == "org_admin":
		if !corekit.OrganizationAdminsEnabled(c) || !c.Features["team_scoped_console"] || !c.Features["team_admin_console"] || u.OrganizationID == "" {
			return session, false
		}
		session.Role, session.OrganizationID = "team_admin", u.OrganizationID
		session.AdminTeamIDs = append([]string{}, u.TeamIDs...)
	case corekit.ScopedConsoleRole(u.Role) && (!c.Features["team_scoped_console"] || len(u.TeamIDs) == 0 || (u.Role == "team_admin" && !c.Features["team_admin_console"])):
		return session, false
	}
	return session, true
}

// reviewTeams is where a session acts in reviews: every team for a
// gateway-wide role, else the teams it administers (administer true) or
// belongs to.
func reviewTeams(c *config.Config, session consolesession.Session, administer bool) (bool, []string) {
	if corekit.ConsoleRoleGlobal(session.Role) {
		return true, nil
	}
	if administer {
		return false, corekit.KeyAdminTeams(c, session)
	}
	return false, append([]string{}, session.TeamIDs...)
}

func reviewCovers(c *config.Config, session consolesession.Session, team string, administer bool) bool {
	all, teams := reviewTeams(c, session, administer)
	return all || corekit.ContainsString(teams, team)
}

// mayAnnotateQueue is the one rule for taking a queue's items. The session
// holds reviews:annotate and the queue's team is one of its own; an open
// queue is worked by the people who administer the team, an assigned queue
// by its assignees, whatever their role, and by whoever may assign across
// the gateway. With review v2 off for the team an assignee must also
// administer it, as before.
func (s *module) mayAnnotateQueue(ctx context.Context, c *config.Config, session consolesession.Session, q store.AnnotationQueue) bool {
	perms := s.EffectivePermissions(session)
	if !perms[evaltypes.PermReviewAnnotate] || !reviewCovers(c, session, q.TeamID, false) {
		return false
	}
	administers := reviewCovers(c, session, q.TeamID, true)
	if len(q.Assignees) == 0 {
		return administers
	}
	if perms[evaltypes.PermReviewAssign] && corekit.ConsoleRoleGlobal(session.Role) {
		return true
	}
	// Assignees are named people; a credential session (whose reviews
	// would be keyed by the credential, consoleActor) is never one.
	if !corekit.ContainsString(q.Assignees, session.UserID) || session.UserID == "" || session.CredentialID != "" {
		return false
	}
	return administers || s.reviewOn(ctx, c, q.TeamID)
}

// mayTakeAnyItem: reviews:assign over the queue's team also takes an item
// assigned to somebody else.
func (s *module) mayTakeAnyItem(c *config.Config, session consolesession.Session, team string) bool {
	return s.EffectivePermissions(session)[evaltypes.PermReviewAssign] && reviewCovers(c, session, team, true)
}

// readsReviews: who sees every reviewer's values (not only their own):
// the people who calibrate or manage the queues of the team. The
// gateway-wide read-only role holds reviews:calibrate, reads them like any
// other evaluation result and writes nothing.
func (s *module) readsReviews(c *config.Config, session consolesession.Session, team string) bool {
	perms := s.EffectivePermissions(session)
	return (perms[evaltypes.PermReviewCalibrate] || perms[evaltypes.PermReviewQueuesManage]) && reviewCovers(c, session, team, true)
}

// writesReviews reports whether a session that holds a review permission
// may write with it for the team: the administrator, and the people who
// administer the team. A read-only role never does.
func writesReviews(c *config.Config, session consolesession.Session, team string) bool {
	return canWriteTeam(c, session, team)
}

// reviewSession reads the session of a review route; the route's
// permission was checked before the handler ran.
func (s *module) reviewSession(w http.ResponseWriter, r *http.Request, write bool) (consolesession.Session, bool) {
	if !s.Config(r).Features["evals"] {
		s.Problem(w, 404, "feature_disabled", "Evals are disabled")
		return consolesession.Session{}, false
	}
	if s.Store() == nil {
		s.Fail(w, r, 503, "storage_unavailable", "Evals storage unavailable", evaltypes.ErrNoStorage)
		return consolesession.Session{}, false
	}
	if !s.RequireSession(w, r, write) {
		return consolesession.Session{}, false
	}
	session, _ := s.ReadSession(r)
	return session, true
}

// reviewQueue loads a queue of the session's teams (administer: of the
// teams it administers) or answers 404.
func (s *module) reviewQueue(w http.ResponseWriter, r *http.Request, session consolesession.Session, administer bool) (store.AnnotationQueue, bool) {
	all, teams := reviewTeams(s.Config(r), session, administer)
	q, err := s.Store().GetQueue(r.Context(), r.PathValue("id"), all, teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return q, false
	}
	return q, true
}

func (s *module) claimOf(r *http.Request, session consolesession.Session, q store.AnnotationQueue) store.ReviewClaim {
	c := s.Config(r)
	return store.ReviewClaim{Queue: q, Reviewer: corekit.ConsoleActor(session), Multi: s.reviewOn(r.Context(), c, q.TeamID), AnyItem: s.mayTakeAnyItem(c, session, q.TeamID)}
}

// queueInput is what a queue write may set; an omitted setting keeps the
// queue's value (or takes the default on a new queue).
type queueInput struct {
	TeamID             string    `json:"team_id"`
	Name               string    `json:"name"`
	Description        string    `json:"description"`
	ScoreNames         []string  `json:"score_names"`
	Assignees          []string  `json:"assignees"`
	Scope              *string   `json:"scope"`
	Instructions       *string   `json:"instructions"`
	AnnotatorsPerItem  *int      `json:"annotators_per_item"`
	LockTimeoutSeconds *int      `json:"lock_timeout_seconds"`
	CommentsEnabled    *bool     `json:"comments_enabled"`
	RequiredNames      *[]string `json:"required_names"`
}

// applyQueueInput lays the input over base (the stored queue, or the
// defaults of a new one) and refuses a v2 setting while review v2 is off
// for the team.
func (s *module) applyQueueInput(ctx context.Context, c *config.Config, base store.AnnotationQueue, in queueInput) (store.AnnotationQueue, error) {
	q := base
	q.Name, q.Description, q.ScoreNames, q.Assignees = in.Name, in.Description, in.ScoreNames, in.Assignees
	v2 := s.reviewOn(ctx, c, q.TeamID)
	changed := func(name string) error {
		if v2 {
			return nil
		}
		return featureOff(name + " needs the review_multi_annotator feature")
	}
	if in.Scope != nil && *in.Scope != base.Scope {
		if err := changed("scope"); err != nil {
			return q, err
		}
		q.Scope = *in.Scope
	}
	if in.Instructions != nil && *in.Instructions != base.Instructions {
		if err := changed("instructions"); err != nil {
			return q, err
		}
		q.Instructions = *in.Instructions
	}
	if in.AnnotatorsPerItem != nil && *in.AnnotatorsPerItem != base.AnnotatorsPerItem {
		if err := changed("annotators_per_item"); err != nil {
			return q, err
		}
		q.AnnotatorsPerItem = *in.AnnotatorsPerItem
	}
	if in.LockTimeoutSeconds != nil && *in.LockTimeoutSeconds != base.LockTimeoutSeconds {
		if err := changed("lock_timeout_seconds"); err != nil {
			return q, err
		}
		q.LockTimeoutSeconds = *in.LockTimeoutSeconds
	}
	if in.CommentsEnabled != nil && *in.CommentsEnabled != base.CommentsEnabled {
		if err := changed("comments_enabled"); err != nil {
			return q, err
		}
		q.CommentsEnabled = *in.CommentsEnabled
	}
	if in.RequiredNames != nil && !sameStrings(*in.RequiredNames, base.RequiredNames) {
		if err := changed("required_names"); err != nil {
			return q, err
		}
		q.RequiredNames = *in.RequiredNames
	}
	return q, nil
}

type featureOffError struct{ msg string }

func (e featureOffError) Error() string { return e.msg }
func featureOff(msg string) error       { return featureOffError{msg} }

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// newQueueDefaults are the settings of a queue that names none: the review
// block's defaults with review v2 on, else the queue of before.
func (s *module) newQueueDefaults(ctx context.Context, c *config.Config, team string) store.AnnotationQueue {
	q := store.AnnotationQueue{TeamID: team, Scope: "any", AnnotatorsPerItem: 1, LockTimeoutSeconds: config.ReviewDefaultLockTimeoutSeconds, CommentsEnabled: true, RequiredNames: []string{}}
	if s.reviewOn(ctx, c, team) {
		q.AnnotatorsPerItem, q.LockTimeoutSeconds = c.Review.DefaultAnnotators(), c.Review.DefaultLockTimeout()
	}
	return q
}

// checkQueueV2 validates the review v2 settings of a queue.
func checkQueueV2(q *store.AnnotationQueue) error {
	switch q.Scope {
	case "any", "trace", "span", "session":
	default:
		return errors.New("scope is any, trace, span or session")
	}
	if utf8.RuneCountInString(q.Instructions) > 4000 || strings.ContainsRune(q.Instructions, 0) {
		return errors.New("instructions are limited to 4000 characters")
	}
	if q.AnnotatorsPerItem < 1 || q.AnnotatorsPerItem > config.ReviewMaxAnnotatorsPerItem {
		return errors.New("annotators_per_item is 1 to " + strconv.Itoa(config.ReviewMaxAnnotatorsPerItem))
	}
	if q.LockTimeoutSeconds < config.ReviewMinLockTimeoutSeconds || q.LockTimeoutSeconds > config.ReviewMaxLockTimeoutSeconds {
		return errors.New("lock_timeout_seconds is " + strconv.Itoa(config.ReviewMinLockTimeoutSeconds) + " to " + strconv.Itoa(config.ReviewMaxLockTimeoutSeconds))
	}
	if q.RequiredNames == nil {
		q.RequiredNames = []string{}
	}
	if n := len(q.Assignees); n > 0 && n < q.AnnotatorsPerItem {
		return errors.New("a queue that asks for " + strconv.Itoa(q.AnnotatorsPerItem) + " reviewers per item needs at least that many assignees, or none")
	}
	seen := map[string]bool{}
	for _, name := range q.RequiredNames {
		if !corekit.ContainsString(q.ScoreNames, name) || seen[name] {
			return errors.New("required_names lists fields of the queue, each once")
		}
		seen[name] = true
	}
	return nil
}

// queueScopeAllows says whether a queue of this scope holds the target.
func queueScopeAllows(scope, targetType string) bool {
	switch scope {
	case "trace":
		return targetType == "trace" || targetType == "request"
	case "span":
		return targetType == "span" || targetType == "request"
	case "session":
		return targetType == "session"
	}
	return true
}

// traceTarget checks a trace or a span target of a team and returns what
// the reviewer's screen opens: the trace and, for a span, the span.
func (s *module) traceTarget(ctx context.Context, team, targetType, targetID string) (map[string]any, error) {
	trace, span := targetID, ""
	if targetType == "span" {
		var ok bool
		if trace, span, ok = strings.Cut(targetID, "/"); !ok || !hexSpanID.MatchString(span) {
			return nil, invalid("span targets are <trace_id>/<span_id>: 32 and 16 lowercase hex characters")
		}
	}
	if !hexTraceID.MatchString(trace) {
		return nil, invalid("a trace target is 32 lowercase hex characters")
	}
	if span != "" {
		if _, err := s.ReadStoredSpan(ctx, trace, span, []string{team}); isNoRows(err) {
			return nil, invalid("span " + targetID + " not found for this team")
		} else if err != nil {
			return nil, err
		}
		return map[string]any{"trace_id": trace, "span_id": span}, nil
	}
	if _, err := s.Store().TraceRequestOf(ctx, team, trace); err == nil {
		return map[string]any{"trace_id": trace}, nil
	} else if !errors.Is(err, store.ErrIdentityNotFound) {
		return nil, err
	}
	// A trace the request log does not hold (uploaded spans) is the
	// team's when the span store lists it for the team.
	read, _, err := s.ReadStoredTrace(ctx, trace, []string{team})
	if err != nil && !isNoRows(err) {
		return nil, err
	}
	if len(read.Spans) == 0 {
		return nil, invalid("trace " + targetID + " not found for this team")
	}
	return map[string]any{"trace_id": trace}, nil
}

// reviewItemView is one item as a reader may see it: every finished review
// for someone who reads reviews, else the reader's own, and never an answer
// of another reviewer. A review still in progress holds its reviewer's
// draft, which is theirs alone: nobody else, not even a reader of reviews
// or an export, sees it before it is finished.
func reviewItemView(it store.QueueItem, reader string, all bool) store.QueueItem {
	reviews := make([]store.QueueReview, 0, len(it.Reviews))
	for _, rv := range it.Reviews {
		if rv.Reviewer != reader && (!all || rv.Status != "completed") {
			rv.Answers = nil
		}
		reviews = append(reviews, rv)
	}
	it.Reviews = reviews
	if !all {
		it.Finals = nil
	}
	return it
}

// openQueueItem gives the caller a seat on a named item and its content:
// what "next" does for the item the queue chooses.
func (s *module) openQueueItem(w http.ResponseWriter, r *http.Request) {
	session, q, ok := s.annotatorQueue(w, r)
	if !ok {
		return
	}
	var in struct {
		TargetType string `json:"target_type"`
		TargetID   string `json:"target_id"`
	}
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	item, draft, err := s.Store().ClaimQueueItem(r.Context(), s.claimOf(r, session, q), in.TargetType, in.TargetID)
	if err != nil {
		s.reviewProblem(w, r, err)
		return
	}
	s.writeReviewItem(w, r, session, q, item, draft)
}

func (s *module) reviewProblem(w http.ResponseWriter, r *http.Request, err error) {
	var off featureOffError
	switch {
	case errors.Is(err, store.ErrReviewSeats):
		s.Problem(w, 409, "item_locked", "Every review of this item is held or done by other reviewers")
	case errors.Is(err, store.ErrReviewNotAssigned):
		s.Problem(w, 403, "not_assigned", "This item is assigned to other people")
	case errors.Is(err, store.ErrEvalState):
		s.Problem(w, 409, "invalid_state", "The item is completed, or you already reviewed it")
	case errors.As(err, &off):
		s.Problem(w, 404, "feature_disabled", off.msg)
	default:
		s.EvalProblem(w, r, err)
	}
}

// writeReviewItem answers an item a reviewer holds: its content as the
// content permissions show it to them, the form, their draft and their
// place in the queue.
func (s *module) writeReviewItem(w http.ResponseWriter, r *http.Request, session consolesession.Session, q store.AnnotationQueue, item store.QueueItem, draft []store.ReviewAnswer) {
	c := s.Config(r)
	rctx, rerr := s.WithEvalReader(r.Context(), c, session, s.RequestID(r))
	if rerr != nil {
		s.Fail(w, r, 503, "storage_unavailable", "Content reader grants unavailable", rerr)
		return
	}
	content, err := s.queueTarget(rctx, q.TeamID, item.TargetType, item.TargetID)
	var bad eehooks.EvalInvalidInput
	switch {
	case errors.As(err, &bad):
		content = map[string]any{"error": bad.Msg}
	case err != nil:
		// The reviewer still gets the item; the cause stays in the log.
		s.Log().ErrorContext(r.Context(), "eval_queue_target_unavailable", "queue", q.ID, "target_type", item.TargetType, "error", err)
		content = map[string]any{"error": "The target content is unavailable"}
	}
	configs := []store.EvalScoreConfig{}
	for _, name := range q.ScoreNames {
		if cfg, err := s.Store().ScoreConfigByName(r.Context(), q.TeamID, name); err == nil {
			configs = append(configs, cfg)
		}
	}
	out := map[string]any{"item": reviewItemView(item, corekit.ConsoleActor(session), false), "content": content, "score_configs": configs, "queue": q}
	if s.reviewOn(r.Context(), c, q.TeamID) {
		out["draft"] = draft
		if progress, err := s.Store().QueueProgressFor(r.Context(), s.claimOf(r, session, q)); err == nil {
			out["progress"] = progress
		}
		// The trace the item is read on: its own for a trace or a span,
		// the request's for a request.
		if trace := s.reviewTraceOf(r.Context(), q.TeamID, item, content); trace != nil {
			out["trace"] = trace
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	corekit.WriteManagedJSON(w, 200, out)
}

// reviewTraceOf names the trace (and span) a reviewer opens for an item,
// nil when it has none or the trace view is off.
func (s *module) reviewTraceOf(ctx context.Context, team string, item store.QueueItem, content map[string]any) map[string]any {
	switch item.TargetType {
	case "trace", "span":
		if id, _ := content["trace_id"].(string); id != "" {
			out := map[string]any{"trace_id": id}
			if span, _ := content["span_id"].(string); span != "" {
				out["span_id"] = span
			}
			return out
		}
	case "request":
		facts, err := s.Store().RequestFactsOf(ctx, team, item.TargetID)
		if err == nil && facts.TraceID != "" {
			return map[string]any{"trace_id": facts.TraceID, "request_id": item.TargetID}
		}
	}
	return nil
}

func (s *module) skipQueueItem(w http.ResponseWriter, r *http.Request) {
	session, q, ok := s.annotatorQueue(w, r)
	if !ok {
		return
	}
	var in struct {
		TargetType string `json:"target_type"`
		TargetID   string `json:"target_id"`
	}
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	if !s.reviewOn(r.Context(), s.Config(r), q.TeamID) {
		s.Problem(w, 404, "feature_disabled", "Skipping an item needs the review_multi_annotator feature")
		return
	}
	if err := s.Store().SkipQueueItem(r.Context(), s.claimOf(r, session, q), in.TargetType, in.TargetID); err != nil {
		s.reviewProblem(w, r, err)
		return
	}
	w.WriteHeader(204)
}

func (s *module) draftQueueItem(w http.ResponseWriter, r *http.Request) {
	session, q, ok := s.annotatorQueue(w, r)
	if !ok {
		return
	}
	var in struct {
		TargetType string               `json:"target_type"`
		TargetID   string               `json:"target_id"`
		Answers    []store.ReviewAnswer `json:"answers"`
	}
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	if !s.reviewOn(r.Context(), s.Config(r), q.TeamID) {
		s.Problem(w, 404, "feature_disabled", "Drafts need the review_multi_annotator feature")
		return
	}
	if len(in.Answers) > len(q.ScoreNames) {
		s.Problem(w, 400, "invalid_request", "A draft holds at most one answer per field of the queue")
		return
	}
	draft := make([]store.ReviewAnswer, 0, len(in.Answers))
	for _, a := range in.Answers {
		if !corekit.ContainsString(q.ScoreNames, a.Name) || utf8.RuneCountInString(a.StringValue) > 2000 || utf8.RuneCountInString(a.Comment) > 2000 {
			s.Problem(w, 400, "invalid_request", "A draft answer names a field of the queue; text and comments are limited to 2000 characters")
			return
		}
		draft = append(draft, store.ReviewAnswer{Name: a.Name, Value: a.Value, StringValue: a.StringValue, Comment: a.Comment})
	}
	if err := s.Store().SaveReviewDraft(r.Context(), s.claimOf(r, session, q), in.TargetType, in.TargetID, draft); err != nil {
		if errors.Is(err, store.ErrEvalState) {
			s.Problem(w, 409, "lock_expired", "Your lock on this item ended; open it again")
			return
		}
		s.EvalProblem(w, r, err)
		return
	}
	w.WriteHeader(204)
}

// assignQueueItems names who reviews items (reviews:assign).
func (s *module) assignQueueItems(w http.ResponseWriter, r *http.Request) {
	session, ok := s.reviewSession(w, r, true)
	if !ok {
		return
	}
	q, ok := s.reviewQueue(w, r, session, true)
	if !ok {
		return
	}
	c := s.Config(r)
	if !s.reviewOn(r.Context(), c, q.TeamID) {
		s.Problem(w, 404, "feature_disabled", "Assigning items needs the review_multi_annotator feature")
		return
	}
	var in struct {
		Targets []struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		} `json:"targets"`
		Assignees []string `json:"assignees"`
	}
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	if len(in.Targets) == 0 || len(in.Targets) > 500 || len(in.Assignees) > queueMaxAssignees {
		s.Problem(w, 400, "invalid_request", "1-500 targets and at most 50 assignees")
		return
	}
	if !writesReviews(c, session, q.TeamID) {
		s.Problem(w, 403, "team_forbidden", "This team is outside the session administration")
		return
	}
	if err := s.checkAssignees(r.Context(), c, q.TeamID, in.Assignees, true); err != nil {
		s.Problem(w, 400, "invalid_request", err.Error())
		return
	}
	// An item's reviewers are some of the queue's: someone who could not
	// take the queue's items would find the item in their list and be
	// refused. And they must be enough for the reviews it asks for.
	for _, id := range in.Assignees {
		u, err := s.Store().GetActiveConsoleUser(s.CustomRoleContext(r.Context()), id)
		if err != nil {
			s.Problem(w, 400, "invalid_request", "assignee "+id+" is not an active console user")
			return
		}
		if other, ok := s.sessionOfConsoleUser(c, u); !ok || !s.mayAnnotateQueue(r.Context(), c, other, q) {
			s.Problem(w, 400, "invalid_request", "assignee "+id+" is not one of this queue's reviewers")
			return
		}
	}
	if n := len(in.Assignees); n > 0 && n < q.AnnotatorsPerItem {
		s.Problem(w, 400, "invalid_request", "this queue asks for "+strconv.Itoa(q.AnnotatorsPerItem)+" reviewers per item: assign at least that many people, or nobody")
		return
	}
	items := make([]store.QueueItem, 0, len(in.Targets))
	for _, t := range in.Targets {
		items = append(items, store.QueueItem{TargetType: t.Type, TargetID: t.ID})
	}
	changed, err := s.Store().AssignQueueItems(r.Context(), q.ID, items, in.Assignees, corekit.ConsoleActor(session), s.RequestID(r))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"assigned": changed})
}

// checkAssignees validates the people named on a queue or an item: active
// console users who hold reviews:annotate and whose teams include the
// queue's. With review v2 off they must administer the team, as before.
func (s *module) checkAssignees(ctx context.Context, c *config.Config, team string, assignees []string, v2 bool) error {
	seen := map[string]bool{}
	for _, id := range assignees {
		if seen[id] {
			return errors.New("assignee " + id + " is listed twice")
		}
		seen[id] = true
		u, err := s.Store().GetActiveConsoleUser(s.CustomRoleContext(ctx), id)
		if err != nil {
			return errors.New("assignee " + id + " is not an active console user")
		}
		session, ok := s.sessionOfConsoleUser(c, u)
		if !ok || !s.EffectivePermissions(session)[evaltypes.PermReviewAnnotate] || !reviewCovers(c, session, team, !v2) {
			return errors.New("assignee " + id + " cannot annotate for this team")
		}
	}
	return nil
}

// reviewAnswersOf turns checked scores into the answers a review keeps.
func reviewAnswersOf(scores []store.EvalScore) []store.ReviewAnswer {
	out := make([]store.ReviewAnswer, 0, len(scores))
	for _, sc := range scores {
		out = append(out, store.ReviewAnswer{Name: sc.Name, DataType: sc.DataType, Value: sc.Value, StringValue: sc.StringVal, Comment: sc.Comment, ScoreID: sc.ID})
	}
	return out
}

func reviewScoreID(prefix, queue, targetType, targetID, name, actor string) string {
	sum := sha256.Sum256([]byte(queue + "\x00" + targetType + "\x00" + targetID + "\x00" + name + "\x00" + actor))
	return prefix + hex.EncodeToString(sum[:12])
}

// reviewFinals computes the final value of each field from the finished
// reviews of an item:
//
//   - a boolean or a category every reviewer gave is agreed; one more than
//     half of them gave is the majority; otherwise it is a tie, with no
//     value until a person settles it;
//   - numbers are agreed when equal, else their mean;
//   - text is listed, never aggregated.
//
// A field a person already settled keeps that value.
func reviewFinals(names []string, reviews []store.QueueReview, prior map[string]store.QueueFinal) map[string]store.QueueFinal {
	out := map[string]store.QueueFinal{}
	for _, name := range names {
		if p, ok := prior[name]; ok && p.State == "resolved" {
			out[name] = p
			continue
		}
		var answers []store.ReviewAnswer
		for _, rv := range reviews {
			if rv.Status != "completed" {
				continue
			}
			for _, a := range rv.Answers {
				if a.Name == name {
					answers = append(answers, a)
				}
			}
		}
		if len(answers) == 0 {
			continue
		}
		f := store.QueueFinal{Annotators: len(answers)}
		switch answers[0].DataType {
		case "numeric":
			sum, n, same := 0.0, 0, true
			var first *float64
			for _, a := range answers {
				if a.Value == nil {
					continue
				}
				if first == nil {
					first = a.Value
				}
				sum += *a.Value
				n++
				same = same && *a.Value == *first
			}
			if n == 0 {
				continue
			}
			mean := sum / float64(n)
			f.Annotators = n
			f.Value, f.State, f.Disagreement = &mean, "agreed", !same
			if !same {
				f.State = "mean"
			}
		case "boolean", "categorical":
			counts, order := map[string]int{}, []string{}
			values := map[string]store.ReviewAnswer{}
			for _, a := range answers {
				key := a.StringValue
				if a.Value != nil {
					key = strconv.FormatFloat(*a.Value, 'g', -1, 64) + "\x00" + key
				}
				if counts[key] == 0 {
					order = append(order, key)
				}
				counts[key]++
				values[key] = a
			}
			sort.SliceStable(order, func(i, j int) bool { return counts[order[i]] > counts[order[j]] })
			top := order[0]
			switch {
			case len(order) == 1:
				f.State = "agreed"
			case counts[top]*2 > len(answers):
				f.State, f.Disagreement = "majority", true
			default:
				f.State, f.Disagreement = "tie", true
			}
			if f.State != "tie" {
				f.Value, f.StringValue = values[top].Value, values[top].StringValue
			}
		default:
			// Text is listed with its authors, never aggregated.
			f.State = "listed"
		}
		out[name] = f
	}
	return out
}

// reviewMetadata marks a human result with the queue it was written in
// and, on an item several people review, with whether it is one
// reviewer's value or the item's final one.
func reviewMetadata(queue, role, method string) json.RawMessage {
	m := map[string]any{"queue_id": queue}
	if role != "" {
		m["role"] = role
	}
	if method != "" {
		m["method"] = method
	}
	raw, _ := json.Marshal(map[string]any{"review": m})
	return raw
}

// itemFinals is the final value of each field of an item whose reviews
// are all in. On an item one person reviewed, their own result is the final
// one.
func itemFinals(q store.AnnotationQueue, item store.QueueItem) map[string]store.QueueFinal {
	finals := reviewFinals(q.ScoreNames, item.Reviews, item.Finals)
	done := 0
	for _, rv := range item.Reviews {
		if rv.Status == "completed" {
			done++
		}
	}
	if done > 1 {
		return finals
	}
	for name, f := range finals {
		for _, rv := range item.Reviews {
			for _, a := range rv.Answers {
				if a.Name == name && rv.Status == "completed" {
					f.ScoreID = a.ScoreID
				}
			}
		}
		if f.State == "listed" {
			f.State = "agreed"
		}
		finals[name] = f
	}
	return finals
}

// writeFinalResults writes each decided final value of a completed item
// several people reviewed as one more human result of its target, and
// records the result on the item. A failure is logged and left for the
// worker (repairReviewFinals): the item already carries its finals.
func (s *module) writeFinalResults(ctx context.Context, q store.AnnotationQueue, item store.QueueItem, actor string) {
	now := time.Now().UTC()
	for _, name := range q.ScoreNames {
		f, ok := item.Finals[name]
		if !ok || f.ScoreID != "" || (f.State != "agreed" && f.State != "majority" && f.State != "mean") {
			continue
		}
		in := scoreInput{ID: reviewScoreID("fin_", q.ID, item.TargetType, item.TargetID, name, ""), Name: name, Value: f.Value, StringValue: f.StringValue, Metadata: reviewMetadata(q.ID, "final", f.State)}
		in.Target.Type, in.Target.ID = item.TargetType, item.TargetID
		err := s.writeComputedFinal(ctx, q, item, name, f, in, actor, now)
		if errors.Is(err, store.ErrEvalState) {
			continue
		}
		if err != nil {
			s.Log().WarnContext(ctx, "review_final_result_pending", "queue", q.ID, "target_type", item.TargetType, "field", name, "error", err)
		}
	}
}

// writeComputedFinal writes one decided final value under the item's final
// lock (LockQueueItemFinal). A person may have settled the field since the
// item was read: under the lock their value is seen and stands
// (store.ErrEvalState), so the computed value never replaces it.
func (s *module) writeComputedFinal(ctx context.Context, q store.AnnotationQueue, item store.QueueItem, name string, f store.QueueFinal, in scoreInput, actor string, now time.Time) error {
	release, err := s.Store().LockQueueItemFinal(ctx, q.ID, item.TargetType, item.TargetID, name)
	if err != nil {
		return err
	}
	defer release()
	cur, err := s.Store().QueueItem(ctx, q.ID, item.TargetType, item.TargetID)
	if err != nil {
		return err
	}
	if cur.Finals[name].State == "resolved" || cur.Finals[name].ScoreID != "" {
		return store.ErrEvalState
	}
	sc, err := s.checkReviewScore(ctx, q.TeamID, &in)
	if err != nil {
		return err
	}
	sc.Source, sc.CreatedBy = "annotation", actor
	if _, err := s.writeHumanResult(ctx, sc); err != nil {
		return err
	}
	f.ScoreID, f.DecidedBy, f.DecidedAt = sc.ID, actor, &now
	_, err = s.Store().SetQueueItemFinal(ctx, q.ID, item.TargetType, item.TargetID, name, f, true, "", "")
	return err
}

// repairReviewFinals writes the final results a completion could not
// write (the result store was unavailable right then).
func (s *module) repairReviewFinals(ctx context.Context) {
	items, err := s.Store().UnwrittenFinals(ctx, 50)
	if err != nil {
		if ctx.Err() == nil {
			s.Log().WarnContext(ctx, "review_final_repair_failed", "error", err)
		}
		return
	}
	for _, it := range items {
		q, err := s.Store().GetQueue(ctx, it.QueueID, true, nil)
		if err != nil {
			continue
		}
		s.writeFinalResults(ctx, q, it, it.CompletedBy)
	}
}

// checkReviewScore is checkScore for a queue item's target: a trace or a
// span was checked against the team when it was queued.
func (s *module) checkReviewScore(ctx context.Context, team string, in *scoreInput) (store.EvalScore, error) {
	if in.Target.Type == "trace" || in.Target.Type == "span" {
		if _, err := s.traceTarget(ctx, team, in.Target.Type, in.Target.ID); err != nil {
			return store.EvalScore{}, err
		}
		in.targetChecked = true
	}
	sc, err := s.checkScore(ctx, team, in)
	if err != nil {
		return sc, err
	}
	if in.Target.Type == "span" {
		sc.TraceID, sc.SpanID, _ = strings.Cut(in.Target.ID, "/")
	}
	return sc, nil
}

// resolveQueueFinal settles the final value of one field of an item
// several people reviewed (reviews:calibrate, for someone who administers
// the queue's team: the read-only role holds the permission to read the
// calibration and settles nothing).
func (s *module) resolveQueueFinal(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	q, err := s.Store().GetQueue(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	if !s.reviewOn(r.Context(), s.Config(r), q.TeamID) {
		s.Problem(w, 404, "feature_disabled", "Final values need the review_multi_annotator feature")
		return
	}
	var in struct {
		TargetType  string   `json:"target_type"`
		TargetID    string   `json:"target_id"`
		Name        string   `json:"name"`
		Value       *float64 `json:"value"`
		StringValue string   `json:"string_value"`
		Comment     string   `json:"comment"`
	}
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	if !corekit.ContainsString(q.ScoreNames, in.Name) {
		s.Problem(w, 400, "invalid_score", in.Name+" is not a field of this queue")
		return
	}
	item, err := s.Store().QueueItem(r.Context(), q.ID, in.TargetType, in.TargetID)
	if err == nil && item.FormerOrganization {
		err = store.ErrIdentityNotFound
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	if item.Status != "completed" {
		s.Problem(w, 409, "invalid_state", "A final value is settled once every review of the item is in")
		return
	}
	done := 0
	for _, rv := range item.Reviews {
		if rv.Status == "completed" {
			done++
		}
	}
	prior, answered := item.Finals[in.Name]
	if done < 2 || !answered || prior.State == "listed" {
		s.Problem(w, 409, "nothing_to_settle", "A final value is settled on a field several people answered; one reviewer's answer is its own final value, and text is listed")
		return
	}
	score := scoreInput{ID: reviewScoreID("fin_", q.ID, item.TargetType, item.TargetID, in.Name, ""), Name: in.Name, Value: in.Value, StringValue: in.StringValue, Comment: in.Comment, Metadata: reviewMetadata(q.ID, "final", "resolved")}
	score.Target.Type, score.Target.ID = item.TargetType, item.TargetID
	sc, err := s.checkReviewScore(r.Context(), q.TeamID, &score)
	if err != nil {
		s.InputProblem(w, r, err, 400, "invalid_score")
		return
	}
	sc.Source, sc.CreatedBy = "annotation", corekit.ConsoleActor(session)
	// Under the item's final lock, so a computed value being written right
	// now (completion or repair) cannot land after this one.
	release, err := s.Store().LockQueueItemFinal(r.Context(), q.ID, item.TargetType, item.TargetID, in.Name)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	defer release()
	if _, err := s.writeHumanResult(r.Context(), sc); err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	now := time.Now().UTC()
	final := store.QueueFinal{State: "resolved", Value: sc.Value, StringValue: sc.StringVal, Disagreement: prior.Disagreement, Annotators: prior.Annotators, DecidedBy: corekit.ConsoleActor(session), DecidedAt: &now, ScoreID: sc.ID}
	item, err = s.Store().SetQueueItemFinal(r.Context(), q.ID, item.TargetType, item.TargetID, in.Name, final, false, corekit.ConsoleActor(session), s.RequestID(r))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, item)
}

// reviewMyItems lists what the queues still hold for the caller by name.
func (s *module) reviewMyItems(w http.ResponseWriter, r *http.Request) {
	session, ok := s.reviewSession(w, r, false)
	if !ok {
		return
	}
	if session.UserID == "" || session.CredentialID != "" {
		corekit.WriteManagedJSON(w, 200, map[string]any{"data": []store.ReviewWork{}, "pending": 0})
		return
	}
	all, teams := reviewTeams(s.Config(r), session, false)
	work, err := s.Store().ReviewWorkFor(r.Context(), session.UserID, all, teams, 10)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	pending := 0
	for _, q := range work {
		pending += q.Pending
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": work, "pending": pending})
}

// reviewSettings answers the effective review block and its bounds.
func (s *module) reviewSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.reviewSession(w, r, false); !ok {
		return
	}
	c := s.Config(r)
	a := c.Review.Automations
	bound := func(value any, min, max any, def any) map[string]any {
		return map[string]any{"value": value, "min": min, "max": max, "default": def}
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{
		"features": map[string]bool{evaltypes.ReviewMultiFlag: c.Features[evaltypes.ReviewMultiFlag], evaltypes.ReviewAutomationsFlag: c.Features[evaltypes.ReviewAutomationsFlag]},
		"source":   "yaml",
		"apply":    "restart",
		"review": map[string]any{
			"annotators_per_item":  bound(c.Review.DefaultAnnotators(), 1, config.ReviewMaxAnnotatorsPerItem, config.ReviewDefaultAnnotatorsPerItem),
			"lock_timeout_seconds": bound(c.Review.DefaultLockTimeout(), config.ReviewMinLockTimeoutSeconds, config.ReviewMaxLockTimeoutSeconds, config.ReviewDefaultLockTimeoutSeconds),
			"automations": map[string]any{
				"interval_seconds":      bound(a.Interval(), config.ReviewMinAutomationInterval, config.ReviewMaxAutomationInterval, config.ReviewDefaultAutomationInterval),
				"lookback_seconds":      bound(a.Lookback(), config.ReviewMinAutomationLookback, config.ReviewMaxAutomationLookback, config.ReviewDefaultAutomationLookback),
				"sample_rate":           bound(a.DefaultSampleRate(), 0, 1, config.ReviewDefaultAutomationSampleRate),
				"max_items":             bound(a.DefaultMaxItems(), 1, config.ReviewMaxAutomationMaxItems, config.ReviewDefaultAutomationMaxItems),
				"daily_cap":             bound(a.DefaultDailyCap(), 0, config.ReviewMaxAutomationMaxItems, config.ReviewDefaultAutomationDailyCap),
				"per_team":              bound(a.TeamLimit(), 1, config.ReviewMaxAutomationsPerTeam, config.ReviewDefaultAutomationsPerTeam),
				"max_matches_per_sweep": bound(a.SweepMatches(), 1, config.ReviewMaxAutomationSweepMatches, config.ReviewDefaultAutomationSweepMatches),
			},
		},
	})
}

// exportQueue downloads a queue's items with every reviewer's values and
// the final value of each field, as JSON or CSV (reviews:calibrate).
func (s *module) exportQueue(w http.ResponseWriter, r *http.Request) {
	session, ok := s.reviewSession(w, r, false)
	if !ok {
		return
	}
	q, ok := s.reviewQueue(w, r, session, true)
	if !ok {
		return
	}
	if !s.reviewOn(r.Context(), s.Config(r), q.TeamID) {
		s.Problem(w, 404, "feature_disabled", "Exporting a queue needs the review_multi_annotator feature")
		return
	}
	format := r.URL.Query().Get("format")
	if format == "" {
		format = "json"
	}
	if format != "json" && format != "csv" {
		s.Problem(w, 400, "invalid_request", "format is json or csv")
		return
	}
	items, err := s.Store().QueueItems(r.Context(), q.ID, store.QueueItemFilter{Limit: 500})
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	// Finished reviews only: a draft stays its reviewer's.
	for i := range items {
		items[i] = reviewItemView(items[i], "", true)
	}
	w.Header().Set("Cache-Control", "no-store")
	if format == "json" {
		corekit.WriteManagedJSON(w, 200, map[string]any{"queue": q, "items": items, "truncated": len(items) == 500})
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="review-queue-`+q.ID+`.csv"`)
	out := csv.NewWriter(w)
	_ = out.Write([]string{"queue_id", "target_type", "target_id", "item_status", "source", "row", "reviewer", "review_status", "completed_at", "field", "value", "comment", "final_state", "disagreement"})
	text := func(v *float64, sv string) string {
		if v != nil && sv == "" {
			return strconv.FormatFloat(*v, 'g', -1, 64)
		}
		return sv
	}
	when := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return t.UTC().Format(time.RFC3339)
	}
	for _, it := range items {
		base := []string{q.ID, it.TargetType, it.TargetID, it.Status, it.Source}
		for _, rv := range it.Reviews {
			if len(rv.Answers) == 0 {
				_ = out.Write(append(append([]string{}, base...), "review", corekit.CsvSafe(rv.Reviewer), rv.Status, when(rv.CompletedAt), "", "", "", "", ""))
			}
			for _, a := range rv.Answers {
				_ = out.Write(append(append([]string{}, base...), "review", corekit.CsvSafe(rv.Reviewer), rv.Status, when(rv.CompletedAt), corekit.CsvSafe(a.Name), corekit.CsvSafe(text(a.Value, a.StringValue)), corekit.CsvSafe(a.Comment), "", ""))
			}
		}
		names := make([]string, 0, len(it.Finals))
		for name := range it.Finals {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			f := it.Finals[name]
			_ = out.Write(append(append([]string{}, base...), "final", corekit.CsvSafe(f.DecidedBy), "", when(f.DecidedAt), corekit.CsvSafe(name), corekit.CsvSafe(text(f.Value, f.StringValue)), "", f.State, strconv.FormatBool(f.Disagreement)))
		}
	}
	out.Flush()
}
