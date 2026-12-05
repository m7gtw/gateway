package evals

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Annotation queue management: description, assignees, sessions
// as targets, and listing or removing items.

const (
	queueMaxAssignees  = 50
	sessionTurnsShown  = 20
	sessionSummaryDays = 90
)

// checkQueue validates the editable fields of a queue for its team.
func (s *module) checkQueue(ctx context.Context, c *config.Config, q *store.AnnotationQueue) error {
	if !corekit.ValidName(q.Name, 80) || len(q.ScoreNames) == 0 || len(q.ScoreNames) > 10 {
		return errors.New("name 1-80 characters and 1-10 score configs")
	}
	if utf8.RuneCountInString(q.Description) > 1000 || strings.ContainsRune(q.Description, 0) {
		return errors.New("description is limited to 1000 characters")
	}
	// Every field of the annotation form is a typed score config.
	for _, name := range q.ScoreNames {
		if _, err := s.Store().ScoreConfigByName(ctx, q.TeamID, name); err != nil {
			return errors.New("score config " + name + " not found for this team")
		}
	}
	if q.Assignees == nil {
		q.Assignees = []string{}
	}
	if len(q.Assignees) > queueMaxAssignees {
		return errors.New("at most 50 assignees")
	}
	if err := checkQueueV2(q); err != nil {
		return err
	}
	// An assignee who could never take an item is refused.
	return s.checkAssignees(ctx, c, q.TeamID, q.Assignees, s.reviewOn(ctx, c, q.TeamID))
}

func canWriteTeam(c *config.Config, session consolesession.Session, team string) bool {
	return session.Role == "admin" || corekit.ContainsString(corekit.KeyAdminTeams(c, session), team)
}

// mayAnnotate applies the assignment: an assigned queue is worked only by
// its assignees and by whoever assigns across the gateway.
func (s *module) mayAnnotate(r *http.Request, session consolesession.Session, q store.AnnotationQueue) bool {
	return s.mayAnnotateQueue(r.Context(), s.Config(r), session, q)
}

// annotatorQueue loads a queue the session may annotate, or answers.
func (s *module) annotatorQueue(w http.ResponseWriter, r *http.Request) (consolesession.Session, store.AnnotationQueue, bool) {
	session, ok := s.reviewSession(w, r, true)
	if !ok {
		return session, store.AnnotationQueue{}, false
	}
	q, ok := s.reviewQueue(w, r, session, false)
	if !ok {
		return session, q, false
	}
	if !s.mayAnnotate(r, session, q) {
		s.Problem(w, 403, "not_assigned", "This queue is assigned to other people")
		return session, q, false
	}
	return session, q, true
}

func (s *module) updateQueue(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	q, err := s.Store().GetQueue(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	var in queueInput
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	if in.TeamID != "" && in.TeamID != q.TeamID {
		s.Problem(w, 400, "invalid_request", "A queue cannot change team")
		return
	}
	next, err := s.applyQueueInput(r.Context(), s.Config(r), q, in)
	if err != nil {
		s.reviewProblem(w, r, err)
		return
	}
	if err := s.checkQueue(r.Context(), s.Config(r), &next); err != nil {
		s.Problem(w, 400, "invalid_request", err.Error())
		return
	}
	if err := s.Store().UpdateQueue(r.Context(), next, corekit.ConsoleActor(session), s.RequestID(r)); err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	out, err := s.Store().GetQueue(r.Context(), q.ID, true, nil)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	out.CanAnnotate = s.mayAnnotate(r, session, out)
	corekit.WriteManagedJSON(w, 200, out)
}

func (s *module) deleteQueue(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	q, err := s.Store().GetQueue(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	if err := s.Store().DeleteQueue(r.Context(), q.ID, corekit.ConsoleActor(session), s.RequestID(r)); err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	w.WriteHeader(204)
}

func (s *module) listQueueItems(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, false)
	if !ok {
		return
	}
	q, err := s.Store().GetQueue(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	query := r.URL.Query()
	f := store.QueueItemFilter{Status: query.Get("status"), Disagreement: query.Get("disagreement") == "true"}
	if f.Status != "" && f.Status != "pending" && f.Status != "completed" {
		s.Problem(w, 400, "invalid_request", "status is pending or completed")
		return
	}
	// mine=true: the pending items the caller has not reviewed or skipped.
	if query.Get("mine") == "true" {
		f.Reviewer = corekit.ConsoleActor(session)
	}
	f.Limit, _ = strconv.Atoi(query.Get("limit"))
	items, err := s.Store().QueueItems(r.Context(), q.ID, f)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	// Every reviewer's values are for the people who read reviews; anyone
	// else sees who reviewed and their own answers.
	all := s.readsReviews(s.Config(r), session, q.TeamID)
	for i := range items {
		items[i] = reviewItemView(items[i], corekit.ConsoleActor(session), all)
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": items})
}

func (s *module) removeQueueItem(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	q, err := s.Store().GetQueue(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	query := r.URL.Query()
	if query.Get("target_type") == "" || query.Get("target_id") == "" {
		s.Problem(w, 400, "invalid_request", "target_type and target_id are required")
		return
	}
	if err := s.Store().RemoveQueueItem(r.Context(), q.ID, query.Get("target_type"), query.Get("target_id")); err != nil {
		if errors.Is(err, store.ErrEvalState) {
			s.Problem(w, 409, "item_completed", "A completed item records its annotation and stays")
			return
		}
		s.EvalProblem(w, r, err)
		return
	}
	w.WriteHeader(204)
}

// queueTargetExists checks a target without opening its content: a session
// would otherwise decrypt every captured turn just to be queued.
func (s *module) queueTargetExists(ctx context.Context, team, targetType, targetID string) error {
	if targetType != "session" {
		_, err := s.queueTarget(ctx, team, targetType, targetID)
		return err
	}
	if !corekit.ValidEndUser(targetID) {
		return invalid("session IDs are 1-128 printable characters")
	}
	ok, err := s.Store().SessionBelongsTo(ctx, team, targetID)
	if err != nil {
		return err
	}
	if !ok {
		return invalid("session " + targetID + " not found for this team")
	}
	return nil
}

// sessionTarget shows a reviewer the summary and the captured turns of a
// session, in order.
func (s *module) sessionTarget(ctx context.Context, team, sessionID string) (map[string]any, error) {
	if err := s.queueTargetExists(ctx, team, "session", sessionID); err != nil {
		return nil, err
	}
	now := time.Now()
	summary, err := s.Store().SessionSummary(ctx, sessionID, team, now.Add(-sessionSummaryDays*24*time.Hour), now.Add(time.Minute))
	if err != nil {
		return nil, err
	}
	captures, total, err := s.Store().SessionCaptures(ctx, team, sessionID, sessionTurnsShown)
	if err != nil {
		return nil, err
	}
	turns := []map[string]any{}
	for _, c := range captures {
		content, err := s.ShownCapture(ctx, c)
		if errors.Is(err, evaltypes.ErrContentForbidden) {
			return nil, invalid("your permissions do not include this team's captured content (content_sent:read)")
		}
		if errors.Is(err, evaltypes.ErrReadNotAudited) {
			return nil, err
		}
		if err != nil {
			continue
		}
		turns = append(turns, captureView(c, content))
	}
	return map[string]any{"summary": summary, "turns": turns, "requests": total}, nil
}
