package evals

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// The public review API: a key of a team
// lists the team's review queues, adds items, takes a seat on an item,
// annotates it and comments, with the scopes reviews:read and
// reviews:write, under features.public_trace_api and evals.
//
// A key reviews as one more annotator, key:<id>, with exactly the queue
// semantics of the console: one seat per reviewer, the queue's
// lock timeout, annotators_per_item, the final values and disagreement.
// It has the rights of a console credential session: never a named
// assignee, so it reviews only queues and items assigned to nobody, and
// it never takes an item held by somebody else. It never reads target
// content here: a trace or span target is read through GET /v1/traces
// under traces:read, as any other key read. Console identities are never
// shown to a key: another reviewer is listed by status only.

// maxCommentRunes bounds a comment, as the console's threads do
// (ee/evalcomments).
const maxCommentRunes = 3000

func (s *module) registerPublicReviewRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/review-queues", s.publicListReviewQueues)
	mux.HandleFunc("GET /v1/review-queues/{id}", s.publicGetReviewQueue)
	mux.HandleFunc("GET /v1/review-queues/{id}/items", s.publicListReviewItems)
	mux.HandleFunc("POST /v1/review-queues/{id}/items", s.publicAddReviewItems)
	mux.HandleFunc("POST /v1/review-queues/{id}/next", s.publicNextReviewItem)
	mux.HandleFunc("POST /v1/review-queues/{id}/annotations", s.publicAnnotateReviewItem)
	mux.HandleFunc("GET /v1/comments", s.publicListComments)
	mux.HandleFunc("POST /v1/comments", s.publicCreateComment)
}

// reviewKey admits a key of the public review API.
func (s *module) reviewKey(w http.ResponseWriter, r *http.Request, write bool) (*config.Key, *config.Config, bool) {
	scopes := []string{"reviews:read", "reviews:write"}
	if write {
		scopes = []string{"reviews:write"}
	}
	// A review of a request, a session or a run item reads no span: the
	// API needs public_trace_api and evals, not span_store.
	k, c, ok := s.PublicKeyFor(w, r, false, scopes...)
	if !ok {
		return nil, nil, false
	}
	if !c.Features["evals"] {
		s.Problem(w, 404, "feature_disabled", "Evals are disabled")
		return nil, nil, false
	}
	return k, c, true
}

// keyReviewer is the reviewer a key reviews as.
func keyReviewer(k *config.Key) string { return "key:" + k.ID }

// publicReviewQueue loads a queue of the key's team.
func (s *module) publicReviewQueue(w http.ResponseWriter, r *http.Request, k *config.Key) (store.AnnotationQueue, bool) {
	q, err := s.Store().GetQueue(r.Context(), r.PathValue("id"), false, []string{k.Team})
	if errors.Is(err, store.ErrIdentityNotFound) || err == nil && q.TeamID != k.Team {
		s.Problem(w, 404, "not_found", "Review queue not found")
		return q, false
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return q, false
	}
	return q, true
}

type publicQueue struct {
	ID                 string    `json:"id"`
	Name               string    `json:"name"`
	Description        string    `json:"description,omitempty"`
	Scope              string    `json:"scope"`
	Instructions       string    `json:"instructions,omitempty"`
	ScoreNames         []string  `json:"score_names"`
	RequiredNames      []string  `json:"required_names"`
	AnnotatorsPerItem  int       `json:"annotators_per_item"`
	LockTimeoutSeconds int       `json:"lock_timeout_seconds"`
	Pending            int       `json:"pending"`
	Completed          int       `json:"completed"`
	Assigned           bool      `json:"assigned"`
	CanAnnotate        bool      `json:"can_annotate"`
	CreatedAt          time.Time `json:"created_at"`
}

func publicQueueOf(q store.AnnotationQueue) publicQueue {
	return publicQueue{ID: q.ID, Name: q.Name, Description: q.Description, Scope: q.Scope, Instructions: q.Instructions, ScoreNames: corekit.NonNil(q.ScoreNames),
		RequiredNames: corekit.NonNil(q.RequiredNames), AnnotatorsPerItem: q.AnnotatorsPerItem, LockTimeoutSeconds: q.LockTimeoutSeconds, Pending: q.Pending,
		Completed: q.Completed, Assigned: len(q.Assignees) > 0, CanAnnotate: len(q.Assignees) == 0, CreatedAt: q.CreatedAt}
}

type publicReview struct {
	Mine        bool                 `json:"mine"`
	Status      string               `json:"status"`
	LockedUntil *time.Time           `json:"locked_until,omitempty"`
	CompletedAt *time.Time           `json:"completed_at,omitempty"`
	Answers     []store.ReviewAnswer `json:"answers,omitempty"`
}

type publicReviewItem struct {
	TargetType         string         `json:"target_type"`
	TargetID           string         `json:"target_id"`
	Status             string         `json:"status"`
	AnnotatorsRequired int            `json:"annotators_required"`
	Source             string         `json:"source"`
	Assigned           bool           `json:"assigned"`
	Disagreement       bool           `json:"disagreement"`
	CreatedAt          *time.Time     `json:"created_at,omitempty"`
	CompletedAt        *time.Time     `json:"completed_at,omitempty"`
	Reviews            []publicReview `json:"reviews"`
}

// publicItemOf is an item as a key sees it: its own review whole, the
// others by status, never a console identity, never the finals.
func publicItemOf(it store.QueueItem, me string) publicReviewItem {
	out := publicReviewItem{TargetType: it.TargetType, TargetID: it.TargetID, Status: it.Status, AnnotatorsRequired: it.AnnotatorsRequired, Source: it.Source,
		Assigned: len(it.Assignees) > 0, Disagreement: it.Disagreement, CreatedAt: it.CreatedAt, CompletedAt: it.CompletedAt, Reviews: []publicReview{}}
	for _, rv := range it.Reviews {
		pv := publicReview{Mine: rv.Reviewer == me, Status: rv.Status, CompletedAt: rv.CompletedAt}
		if pv.Mine {
			pv.LockedUntil, pv.Answers = rv.LockedUntil, rv.Answers
		}
		out.Reviews = append(out.Reviews, pv)
	}
	return out
}

func (s *module) publicListReviewQueues(w http.ResponseWriter, r *http.Request) {
	k, _, ok := s.reviewKey(w, r, false)
	if !ok {
		return
	}
	items, err := s.Store().ListQueues(r.Context(), false, []string{k.Team})
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	out := make([]publicQueue, 0, len(items))
	for _, q := range items {
		if q.TeamID == k.Team {
			out = append(out, publicQueueOf(q))
		}
	}
	corekit.WriteJSON(w, 200, map[string]any{"data": out})
}

func (s *module) publicGetReviewQueue(w http.ResponseWriter, r *http.Request) {
	k, _, ok := s.reviewKey(w, r, false)
	if !ok {
		return
	}
	q, ok := s.publicReviewQueue(w, r, k)
	if !ok {
		return
	}
	corekit.WriteJSON(w, 200, publicQueueOf(q))
}

func (s *module) publicListReviewItems(w http.ResponseWriter, r *http.Request) {
	k, _, ok := s.reviewKey(w, r, false)
	if !ok {
		return
	}
	q, ok := s.publicReviewQueue(w, r, k)
	if !ok {
		return
	}
	query := r.URL.Query()
	f := store.QueueItemFilter{Status: query.Get("status")}
	if f.Status != "" && f.Status != "pending" && f.Status != "completed" {
		s.Problem(w, 400, "invalid_request", "status is pending or completed")
		return
	}
	if query.Get("mine") == "true" {
		f.Reviewer = keyReviewer(k)
	}
	f.Limit, _ = strconv.Atoi(query.Get("limit"))
	items, err := s.Store().QueueItems(r.Context(), q.ID, f)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	out := make([]publicReviewItem, 0, len(items))
	for _, it := range items {
		if !it.FormerOrganization {
			out = append(out, publicItemOf(it, keyReviewer(k)))
		}
	}
	corekit.WriteJSON(w, 200, map[string]any{"data": out})
}

// keyTargetExists checks a target of the key's team without reading its
// content: a key adds what the team has, and reads it elsewhere under its
// own scopes.
func (s *module) keyTargetExists(r *http.Request, team, targetType, targetID string) error {
	switch targetType {
	case "trace", "span":
		if !s.reviewOn(r.Context(), s.Config(r), team) {
			return invalid("trace and span targets need the review_multi_annotator feature")
		}
		if on, err := s.teamResultsOn(r.Context(), team); err != nil {
			return err
		} else if !on {
			return invalid("trace and span targets need the evaluation_results feature")
		}
		_, err := s.traceTarget(r.Context(), team, targetType, targetID)
		return err
	case "request":
		if _, err := s.checkTarget(r.Context(), team, targetType, targetID); err != nil {
			return err
		}
		if _, err := s.Store().GetCapture(r.Context(), team, targetID, false, []string{team}); err != nil {
			return invalid("request " + targetID + " has no capture for this team")
		}
		return nil
	case "session", "run_item":
		_, err := s.checkTarget(r.Context(), team, targetType, targetID)
		return err
	}
	return invalid("target type must be request, session, run_item, trace or span")
}

func (s *module) publicAddReviewItems(w http.ResponseWriter, r *http.Request) {
	k, _, ok := s.reviewKey(w, r, true)
	if !ok {
		return
	}
	q, ok := s.publicReviewQueue(w, r, k)
	if !ok {
		return
	}
	var in struct {
		Targets []struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		} `json:"targets"`
	}
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	if len(in.Targets) == 0 || len(in.Targets) > 500 {
		s.Problem(w, 400, "invalid_request", "1-500 targets")
		return
	}
	organization, err := s.RecordedOrganization(r.Context(), q.TeamID)
	if err != nil {
		// gateway:problem-logged s.fail logs the cause.
		s.Fail(w, r, 503, "storage_unavailable", "Team organization unavailable", err)
		return
	}
	items := []store.QueueItem{}
	for _, t := range in.Targets {
		if !queueScopeAllows(q.Scope, t.Type) {
			s.Problem(w, 400, "invalid_target", "This queue holds "+q.Scope+" items; "+t.Type+" "+t.ID+" is not one")
			return
		}
		if err := s.keyTargetExists(r, q.TeamID, t.Type, t.ID); err != nil {
			s.InputProblem(w, r, err, 400, "invalid_target")
			return
		}
		items = append(items, store.QueueItem{TargetType: t.Type, TargetID: t.ID, Organization: organization})
	}
	added, err := s.Store().AddQueueItems(r.Context(), q.ID, items, q.AnnotatorsPerItem, keyReviewer(k))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"added": added, "duplicates": len(items) - added})
}

// keyClaim is a key's seat request on a queue: the console's claim for a
// reviewer who takes no item assigned to somebody else.
func (s *module) keyClaim(w http.ResponseWriter, r *http.Request, c *config.Config, k *config.Key, q store.AnnotationQueue) (store.ReviewClaim, bool) {
	if len(q.Assignees) > 0 {
		s.Problem(w, 403, "not_assigned", "This queue is assigned to named people; a key reviews only queues assigned to nobody")
		return store.ReviewClaim{}, false
	}
	return store.ReviewClaim{Queue: q, Reviewer: keyReviewer(k), Multi: s.reviewOn(r.Context(), c, q.TeamID)}, true
}

func (s *module) publicNextReviewItem(w http.ResponseWriter, r *http.Request) {
	k, c, ok := s.reviewKey(w, r, true)
	if !ok {
		return
	}
	q, ok := s.publicReviewQueue(w, r, k)
	if !ok {
		return
	}
	claim, ok := s.keyClaim(w, r, c, k, q)
	if !ok {
		return
	}
	item, _, err := s.Store().NextQueueItem(r.Context(), claim)
	if errors.Is(err, store.ErrIdentityNotFound) {
		corekit.WriteJSON(w, 200, map[string]any{"item": nil})
		return
	}
	if err != nil {
		s.reviewProblem(w, r, err)
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"item": publicItemOf(item, keyReviewer(k))})
}

func (s *module) publicAnnotateReviewItem(w http.ResponseWriter, r *http.Request) {
	k, c, ok := s.reviewKey(w, r, true)
	if !ok {
		return
	}
	q, ok := s.publicReviewQueue(w, r, k)
	if !ok {
		return
	}
	claim, ok := s.keyClaim(w, r, c, k, q)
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
	s.storeReview(w, r, q, claim, in.TargetType, in.TargetID, in.Scores)
}

type publicComment struct {
	ID         string    `json:"id"`
	TargetType string    `json:"target_type"`
	TargetID   string    `json:"target_id"`
	Content    string    `json:"content"`
	Author     string    `json:"author"`
	CreatedAt  time.Time `json:"created_at"`
}

// publicCommentOf names a key author by its key and any person as
// "person": a console identity is never shown to a key.
func publicCommentOf(c store.EvalComment) publicComment {
	author := "person"
	if strings.HasPrefix(c.Author, "key:") {
		author = c.Author
	}
	return publicComment{ID: c.ID, TargetType: c.TargetType, TargetID: c.TargetID, Content: c.Content, Author: author, CreatedAt: c.CreatedAt}
}

// commentTargetOfKey checks a comment target a key names: a request, a
// session or a run item of its team (a prompt's thread is the console's).
func (s *module) commentTargetOfKey(r *http.Request, team, targetType, targetID string) error {
	if targetType != "request" && targetType != "session" && targetType != "run_item" {
		return invalid("target_type must be request, session or run_item")
	}
	_, err := s.checkTarget(r.Context(), team, targetType, targetID)
	return err
}

func (s *module) publicListComments(w http.ResponseWriter, r *http.Request) {
	k, _, ok := s.reviewKey(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	if err := s.commentTargetOfKey(r, k.Team, q.Get("target_type"), q.Get("target_id")); err != nil {
		s.InputProblem(w, r, err, 404, "not_found")
		return
	}
	items, err := s.Store().EvalComments(r.Context(), k.Team, q.Get("target_type"), q.Get("target_id"), 200, []string{k.Team})
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	out := make([]publicComment, 0, len(items))
	for _, c := range items {
		out = append(out, publicCommentOf(c))
	}
	corekit.WriteJSON(w, 200, map[string]any{"data": out})
}

func (s *module) publicCreateComment(w http.ResponseWriter, r *http.Request) {
	k, _, ok := s.reviewKey(w, r, true)
	if !ok {
		return
	}
	var in struct {
		TargetType string `json:"target_type"`
		TargetID   string `json:"target_id"`
		Content    string `json:"content"`
	}
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	in.Content = strings.TrimSpace(in.Content)
	if in.Content == "" || utf8.RuneCountInString(in.Content) > maxCommentRunes {
		s.Problem(w, 400, "invalid_comment", "content is 1-3000 characters")
		return
	}
	if err := s.commentTargetOfKey(r, k.Team, in.TargetType, in.TargetID); err != nil {
		s.InputProblem(w, r, err, 400, "invalid_comment")
		return
	}
	organization, err := s.RecordedOrganization(r.Context(), k.Team)
	if err != nil {
		// gateway:problem-logged s.fail logs the cause.
		s.Fail(w, r, 503, "storage_unavailable", "Team organization unavailable", err)
		return
	}
	// A key mentions nobody: mentions notify console users, whom a key
	// does not know.
	c := store.EvalComment{ID: evaltypes.EvalID("cm"), TeamID: k.Team, TargetType: in.TargetType, TargetID: in.TargetID, Content: in.Content, Author: keyReviewer(k), Organization: organization}
	out, err := s.Store().AddEvalComment(r.Context(), c, s.RequestID(r))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteJSON(w, 201, publicCommentOf(out))
}
