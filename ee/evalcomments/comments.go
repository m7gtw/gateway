// Package evalcomments is the Enterprise comment threads of the evals
// (evals), under the m7gtw Enterprise License: comments on a
// captured request, a session, an experiment item or a prompt, and the
// mentions that reach a console user's inbox.
package evalcomments

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

// Comments on evaluation targets: reviewers leave
// notes on a captured request, a session or an experiment item, and on a
// prompt, where the thread belongs to the prompt's team. Reading
// needs evals:read on the team; writing needs evals:manage; only the author
// or a global administrator removes a comment.

const maxCommentRunes = 3000

type module struct{ h eehooks.EvalCommentsHost }

func init() {
	route := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.EvalCommentsRoute {
		return eehooks.EvalCommentsRoute{Pattern: pattern, Handler: func(h eehooks.EvalCommentsHost) http.HandlerFunc { return handler(&module{h: h}) }}
	}
	eehooks.EvalCommentsRoutes = append(eehooks.EvalCommentsRoutes,
		route("GET /api/admin/evals/comments", func(m *module) http.HandlerFunc { return m.listEvalComments }),
		route("POST /api/admin/evals/comments", func(m *module) http.HandlerFunc { return m.createEvalComment }),
		route("DELETE /api/admin/evals/comments/{id}", func(m *module) http.HandlerFunc { return m.deleteEvalComment }),
		route("GET /api/admin/evals/mentionable", func(m *module) http.HandlerFunc { return m.listMentionable }),
		route("GET /api/admin/evals/mentions", func(m *module) http.HandlerFunc { return m.listEvalMentions }),
		route("POST /api/admin/evals/mentions/read", func(m *module) http.HandlerFunc { return m.readEvalMentions }),
	)
}

func invalid(msg string) error { return eehooks.EvalInvalidInput{Msg: msg} }

// checkCommentTarget accepts the score targets and, for a prompt, only one
// the session can see in the prompt registry, of the thread's team.
func (m *module) checkCommentTarget(r *http.Request, team, targetType, targetID string) error {
	if targetType == "run" {
		// Runs take scores, not comment threads.
		return invalid("target_type must be request, session, run_item or prompt")
	}
	if targetType != "prompt" {
		return m.h.CheckEvalTarget(r.Context(), team, targetType, targetID)
	}
	c := m.h.Config(r)
	_, role, _ := m.h.Session(r)
	if !c.Features["prompt_registry"] || role != "admin" && !c.Features["prompt_scoped_read"] {
		return invalid("the prompt registry is disabled")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	promptTeam, err := m.h.PromptTeam(ctx, r, targetID)
	if err != nil || promptTeam != "" && promptTeam != team {
		return invalid("target prompt not found for this team")
	}
	return nil
}

func (m *module) listEvalComments(w http.ResponseWriter, r *http.Request) {
	scope, ok := m.h.EvalReady(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	team, targetType, targetID := q.Get("team_id"), q.Get("target_type"), q.Get("target_id")
	// The team itself, or for an organization administrator whose
	// organization the team left, the team's rows of that organization.
	named, admitted := m.h.EvalNamedScope(r, scope, team)
	if team == "" || !admitted {
		m.h.Problem(w, 404, "not_found", "Target not found")
		return
	}
	// A reader of the team checks the target as the team has it now. A
	// reader through the organization has no such target to check: the
	// read itself returns only comments on targets recorded there.
	if scope.All || slices.Contains(scope.Teams, team) {
		if err := m.checkCommentTarget(r, team, targetType, targetID); err != nil {
			m.h.InputProblem(w, r, err, 404, "not_found")
			return
		}
	}
	items, err := m.h.Store().EvalComments(r.Context(), team, targetType, targetID, 200, named)
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	m.h.JSON(w, 200, map[string]any{"data": items})
}

func (m *module) createEvalComment(w http.ResponseWriter, r *http.Request) {
	scope, ok := m.h.EvalReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		TeamID     string `json:"team_id"`
		TargetType string `json:"target_type"`
		TargetID   string `json:"target_id"`
		Content    string `json:"content"`
	}
	if !m.h.DecodeJSON(w, r, &in) || !m.h.EvalWritableTeam(w, scope, in.TeamID) {
		return
	}
	in.Content = strings.TrimSpace(in.Content)
	if in.Content == "" || utf8.RuneCountInString(in.Content) > maxCommentRunes {
		m.h.Problem(w, 400, "invalid_comment", "content is 1-3000 characters")
		return
	}
	if err := m.checkCommentTarget(r, in.TeamID, in.TargetType, in.TargetID); err != nil {
		m.h.InputProblem(w, r, err, 400, "invalid_comment")
		return
	}
	author := m.h.ConsoleActor(r)
	notify, err := m.checkMentions(r, in.TeamID, in.TargetType, in.Content, author)
	if errors.Is(err, errBadMention) || errors.Is(err, errTooManyMentions) {
		m.h.Problem(w, 400, "invalid_mention", err.Error())
		return
	}
	if err != nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Console users unavailable", err)
		return
	}
	// The comment records the organization the team is in as it is
	// written; without it the comment cannot be placed.
	organization, err := m.h.RecordedOrganization(r.Context(), in.TeamID)
	if err != nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Team organization unavailable", err)
		return
	}
	c := store.EvalComment{ID: m.h.NewEvalID("cm"), TeamID: in.TeamID, TargetType: in.TargetType, TargetID: in.TargetID, Content: in.Content, Author: author, Mentions: notify, Organization: organization}
	out, err := m.h.Store().AddEvalComment(r.Context(), c, m.h.RequestID(r))
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	m.h.JSON(w, 201, out)
}

func (m *module) deleteEvalComment(w http.ResponseWriter, r *http.Request) {
	scope, ok := m.h.EvalReady(w, r, true)
	if !ok {
		return
	}
	c, err := m.h.Store().GetEvalComment(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if errors.Is(err, store.ErrCommentNotFound) {
		m.h.Problem(w, 404, "not_found", "Comment not found")
		return
	}
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	actor := m.h.ConsoleActor(r)
	if c.Author != actor && !scope.All {
		m.h.Problem(w, 403, "not_author", "Only the author or a global administrator removes a comment")
		return
	}
	if err := m.h.Store().DeleteEvalComment(r.Context(), c.ID, actor, m.h.RequestID(r)); err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	w.WriteHeader(204)
}
