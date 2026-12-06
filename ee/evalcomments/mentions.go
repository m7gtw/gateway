package evalcomments

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// Mentions in evaluation comments: a comment names
// a console user as @[Name](user:usr_…), the console autocompletes the token,
// and the person finds the comment in an inbox with an unread count. Only a
// user who can read the thread's team may be mentioned, so a mention never
// shows a comment to someone who could not open it.

const maxMentions = 20

var mentionToken = lazyregexp.New(`@\[[^\]\n]{1,80}\]\(user:(usr_[0-9a-f]{32})\)`)

// mentionIDs returns the distinct users a comment mentions, in order.
func mentionIDs(content string) []string {
	ids, seen := []string{}, map[string]bool{}
	for _, m := range mentionToken.FindAllStringSubmatch(content, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			ids = append(ids, m[1])
		}
	}
	return ids
}

// canReadThread reports whether u may read the comments of team on a target
// of targetType, by the same rules a session of that user would meet.
func (m *module) canReadThread(c *config.Config, u store.ConsoleUser, team, targetType string) bool {
	if u.DisabledAt != nil || !m.h.ConsoleRoleHolds(c, u.Role, "evals:read") {
		return false
	}
	if targetType == "prompt" && u.Role != "admin" && !c.Features["prompt_scoped_read"] {
		return false
	}
	return u.Role == "admin" || u.Role == "viewer" || slices.Contains(u.TeamIDs, team)
}

// threadReaders lists the console users who can read a team's thread.
func (m *module) threadReaders(ctx context.Context, c *config.Config, team, targetType string) ([]store.ConsoleUser, error) {
	if !c.Features["console_users"] {
		return []store.ConsoleUser{}, nil
	}
	ctx, cancel := m.h.AdminStoreContext(ctx, 3*time.Second)
	defer cancel()
	users, err := m.h.Store().ListConsoleUsers(ctx)
	if err != nil {
		return nil, err
	}
	out := []store.ConsoleUser{}
	for _, u := range users {
		if m.canReadThread(c, u, team, targetType) {
			out = append(out, u)
		}
	}
	return out, nil
}

var (
	errBadMention      = errors.New("a mentioned user cannot read this team's comments")
	errTooManyMentions = errors.New("a comment mentions at most 20 people")
)

// checkMentions validates the mentions of a new comment and returns the
// people to notify: everyone mentioned except the author.
func (m *module) checkMentions(r *http.Request, team, targetType, content, author string) ([]string, error) {
	ids := mentionIDs(content)
	if len(ids) == 0 {
		return nil, nil
	}
	if len(ids) > maxMentions {
		return nil, errTooManyMentions
	}
	readers, err := m.threadReaders(r.Context(), m.h.Config(r), team, targetType)
	if err != nil {
		return nil, err
	}
	allowed := map[string]bool{}
	for _, u := range readers {
		allowed[u.ID] = true
	}
	notify := []string{}
	for _, id := range ids {
		if !allowed[id] {
			return nil, errBadMention
		}
		if id != author {
			notify = append(notify, id)
		}
	}
	return notify, nil
}

// listMentionable answers the composer's autocomplete: who can be mentioned
// on a team's thread.
func (m *module) listMentionable(w http.ResponseWriter, r *http.Request) {
	scope, ok := m.h.EvalReady(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	team, targetType := q.Get("team_id"), q.Get("target_type")
	if team == "" || !scope.All && (!m.h.ValidIdentityID(team) || !slices.Contains(scope.Teams, team)) {
		m.h.Problem(w, 404, "not_found", "Team not found")
		return
	}
	readers, err := m.threadReaders(r.Context(), m.h.Config(r), team, targetType)
	if err != nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Console users unavailable", err)
		return
	}
	type person struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	out := make([]person, 0, len(readers))
	for _, u := range readers {
		out = append(out, person{u.ID, u.Name})
	}
	m.h.JSON(w, 200, map[string]any{"data": out})
}

// listEvalMentions is the session user's inbox. The bootstrap administrator
// is not a console user, so nobody can mention it.
func (m *module) listEvalMentions(w http.ResponseWriter, r *http.Request) {
	scope, ok := m.h.EvalReady(w, r, false)
	if !ok {
		return
	}
	userID, _, _ := m.h.Session(r)
	if userID == "" {
		m.h.JSON(w, 200, map[string]any{"data": []store.EvalMention{}, "unread": 0})
		return
	}
	items, unread, err := m.h.Store().EvalMentions(r.Context(), userID, scope.All, scope.Teams, r.URL.Query().Get("unread") == "true", 200)
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	m.h.JSON(w, 200, map[string]any{"data": items, "unread": unread})
}

// readEvalMentions marks the listed comments read, or the whole inbox.
func (m *module) readEvalMentions(w http.ResponseWriter, r *http.Request) {
	if _, ok := m.h.EvalReady(w, r, true); !ok {
		return
	}
	userID, _, _ := m.h.Session(r)
	var in struct {
		CommentIDs []string `json:"comment_ids"`
	}
	if !m.h.DecodeJSON(w, r, &in) {
		return
	}
	if len(in.CommentIDs) > 200 {
		m.h.Problem(w, 400, "invalid_request", "Mark at most 200 comments at once")
		return
	}
	var n int64
	if userID != "" {
		var err error
		if n, err = m.h.Store().MarkEvalMentionsRead(r.Context(), userID, in.CommentIDs); err != nil {
			m.h.EvalProblem(w, r, err)
			return
		}
	}
	m.h.JSON(w, 200, map[string]any{"updated": n})
}
