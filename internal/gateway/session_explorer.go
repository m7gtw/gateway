package gateway

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// The session and end user pages. Sessions (session_explorer)
// list the stored session summaries of a time range over the query
// language's sessions scope, with the session's own results and the results
// of its traces rolled up; a session opens as a header, its child sessions,
// its results and a transcript of one turn per trace. End users
// (end_user_pages) are summed from the trace summaries of the range, per
// team: an end user is what the client declared (X-Gateway-End-User), never
// an authenticated identity. Every read goes through the explorer's gate
// (span_store, trace_explorer, logs:read, live team membership in SQL), and
// the session or end user field must itself be visible (session_tracking,
// end_user_tracking), as on a trace row. Captured content reaches a
// transcript only through contentAccessFor, one audited read per turn.

const (
	sessionExplorerFlag = "session_explorer"
)

func (s *Server) sessionExplorerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/sessions", s.listSessions)
	mux.HandleFunc("GET /api/admin/sessions/{id}/overview", s.sessionOverview)
	mux.HandleFunc("GET /api/admin/sessions/{id}/transcript", s.sessionTranscript)
	mux.HandleFunc("GET /api/admin/end-users", s.listEndUsers)
	mux.HandleFunc("GET /api/admin/end-users/{end_user}", s.endUserPage)
}

// sessionExplorerReady gates the sessions routes.
func (s *Server) sessionExplorerReady(w http.ResponseWriter, r *http.Request) (adminSession, []string, bool) {
	session, teams, ok := s.explorerReady(w, r)
	if !ok {
		return session, nil, false
	}
	c := s.current(r)
	if !c.Features[sessionExplorerFlag] || !c.Features["session_tracking"] {
		problem(w, 404, "feature_disabled", "Sessions are disabled")
		return session, nil, false
	}
	return session, teams, true
}

// endUsersReady gates the end user routes.
func (s *Server) endUsersReady(w http.ResponseWriter, r *http.Request) (adminSession, []string, bool) {
	session, teams, ok := s.explorerReady(w, r)
	if !ok {
		return session, nil, false
	}
	c := s.current(r)
	if !c.Features[corekit.EndUserPagesFlag] || !c.Features["end_user_tracking"] {
		problem(w, 404, "feature_disabled", "End user pages are disabled")
		return session, nil, false
	}
	return session, teams, true
}

// sessionListItem is a row of the sessions list.
type sessionListItem struct {
	store.SessionRow
	DurationUS  int64           `json:"duration_us"`
	Evaluations *rowEvaluations `json:"evaluations,omitempty"`
	// Scores are the session's own results by evaluator, for the list's
	// per-evaluator columns: the mean of the numeric values and the
	// counts.
	Scores  []sessionScore `json:"scores,omitempty"`
	Content *rowContent    `json:"content,omitempty"`
}

// sessionScore is one evaluator's session-scope results on a row.
type sessionScore struct {
	Name   string   `json:"name"`
	Count  int      `json:"count"`
	Failed int      `json:"failed"`
	Mean   *float64 `json:"mean,omitempty"`
}

// endUserListItem is a row of the end user list.
type endUserListItem struct {
	store.EndUserRow
	// Declared marks the value as the client's own claim (it is never
	// authenticated).
	Declared    bool            `json:"declared"`
	Evaluations *rowEvaluations `json:"evaluations,omitempty"`
}

// redactSessionRow hides what the reader may not see on a session row.
func redactSessionRow(row *store.SessionRow, endUser, valuation bool) {
	if !endUser {
		row.EndUser = ""
	}
	if !valuation {
		row.CostUSD, row.CostState = nil, ""
	}
}

func (s *Server) explorerSessions(ctx context.Context, q store.TraceQuery) ([]store.SessionRow, error) {
	if !s.base.Spans.AnalyticsStoreEngine() {
		return s.store.ListSessions(ctx, q)
	}
	ch, err := s.engineSpansFor(ctx, q.Teams)
	if err != nil {
		return nil, err
	}
	rows, err := ch.ListSessions(ctx, q)
	if err != nil && !errors.Is(err, store.ErrTraceQuery) {
		return nil, &copyReadError{Err: err}
	}
	return rows, err
}

func (s *Server) explorerSessionTotals(ctx context.Context, q store.TraceQuery) (store.ListTotals, error) {
	if !s.base.Spans.AnalyticsStoreEngine() {
		return s.store.SessionTotals(ctx, q)
	}
	ch, err := s.engineSpansFor(ctx, q.Teams)
	if err != nil {
		return store.ListTotals{}, err
	}
	out, err := ch.SessionTotals(ctx, q)
	if err != nil && !errors.Is(err, store.ErrTraceQuery) {
		return out, &copyReadError{Err: err}
	}
	return out, err
}

func (s *Server) sessionsByID(ctx context.Context, teams []string, id string, children bool) ([]store.SessionRow, error) {
	if !s.base.Spans.AnalyticsStoreEngine() {
		return s.store.SessionsByID(ctx, teams, id, children)
	}
	ch, err := s.engineSpansFor(ctx, teams)
	if err != nil {
		return nil, err
	}
	rows, err := ch.SessionsByID(ctx, teams, id, children)
	if err != nil {
		return nil, &copyReadError{Err: err}
	}
	return rows, nil
}

func (s *Server) explorerEndUsers(ctx context.Context, q store.TraceQuery) ([]store.EndUserRow, error) {
	if !s.base.Spans.AnalyticsStoreEngine() {
		return s.store.ListEndUsers(ctx, q)
	}
	ch, err := s.engineSpansFor(ctx, q.Teams)
	if err != nil {
		return nil, err
	}
	rows, err := ch.ListEndUsers(ctx, q)
	if err != nil && !errors.Is(err, store.ErrTraceQuery) {
		return nil, &copyReadError{Err: err}
	}
	return rows, err
}

func (s *Server) explorerEndUserTotals(ctx context.Context, q store.TraceQuery) (store.ListTotals, error) {
	if !s.base.Spans.AnalyticsStoreEngine() {
		return s.store.EndUserTotals(ctx, q)
	}
	ch, err := s.engineSpansFor(ctx, q.Teams)
	if err != nil {
		return store.ListTotals{}, err
	}
	out, err := ch.EndUserTotals(ctx, q)
	if err != nil && !errors.Is(err, store.ErrTraceQuery) {
		return out, &copyReadError{Err: err}
	}
	return out, err
}

// listResultsOf reads the results of a page's sessions or end users from
// both engines, for a reader who may see results, at most pageResultLimit.
func (s *Server) listResultsOf(r *http.Request, session adminSession, teams []string, f store.EvaluationFilter) ([]store.EvalScore, error) {
	teams, ok := s.resultReaderTeams(r, session, teams)
	if !ok {
		return nil, nil
	}
	f.All, f.Teams, f.Limit = teams == nil, teams, pageResultLimit
	rows, err := s.listResults(r.Context(), f)
	if err != nil {
		return nil, err
	}
	hide := s.judgeFieldHider(r, session)
	for i := range rows {
		hide(&rows[i])
	}
	// Oldest first, so a popover reads in the order they were made.
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].CreatedAt.Before(rows[j].CreatedAt) })
	return rows, nil
}

// sessionScores folds a session's own results by evaluator.
func sessionScores(results []store.EvalScore) []sessionScore {
	by := map[string]*sessionScore{}
	sums := map[string]float64{}
	nums := map[string]int{}
	names := []string{}
	for _, res := range results {
		if res.Scope != "session" || res.Status != "ok" {
			continue
		}
		sc := by[res.Name]
		if sc == nil {
			sc = &sessionScore{Name: res.Name}
			by[res.Name] = sc
			names = append(names, res.Name)
		}
		sc.Count++
		if res.Assessment == "fail" {
			sc.Failed++
		}
		if res.Value != nil {
			sums[res.Name] += *res.Value
			nums[res.Name]++
		}
	}
	sort.Strings(names)
	out := make([]sessionScore, 0, len(names))
	for _, name := range names {
		sc := *by[name]
		if n := nums[name]; n > 0 {
			mean := sums[name] / float64(n)
			sc.Mean = &mean
		}
		out = append(out, sc)
	}
	return out
}

// totalsShown keeps what the reader may see of the totals.
func totalsShown(t store.ListTotals, valuation bool) store.ListTotals {
	if !valuation {
		t.CostUSD, t.CostState = nil, ""
	}
	return t
}

// listSessions answers GET /api/admin/sessions.
func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.sessionExplorerReady(w, r)
	if !ok {
		return
	}
	eq, ok := s.explorerRequestIn(w, r, session, teams, store.TraceScopeSessions)
	if !ok {
		return
	}
	v := r.URL.Query()
	withContent := v.Get("content") == "true"
	q := eq.query
	if withContent && q.Limit > 50 {
		// Each first input is an audited read of a record.
		q.Limit = 50
	}
	limit := q.Limit
	q.Limit = limit + 1
	ctx, cancel := s.adminStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	rows, err := s.explorerSessions(ctx, q)
	if err != nil {
		s.explorerFailure(w, r, err)
		return
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	_, _, endUser, valuation := s.spanVisibility(r, session)
	engine := spanSourceDatabase
	if s.base.Spans.AnalyticsStoreEngine() {
		engine = spanSourceAnalyticsStore
	}
	body := map[string]any{"scope": store.TraceScopeSessions, "from": q.From, "to": q.To, "query": eq.raw, "engine": engine, "valuation_shown": valuation, "evaluation_filter_truncated": eq.truncated, "has_more": more}
	items := make([]sessionListItem, len(rows))
	ids := make([]string, 0, len(rows))
	for i := range rows {
		redactSessionRow(&rows[i], endUser, valuation)
		items[i] = sessionListItem{SessionRow: rows[i], DurationUS: max(0, rows[i].LastAt.Sub(rows[i].FirstAt).Microseconds())}
		ids = append(ids, rows[i].SessionID)
	}
	if more {
		last := rows[len(rows)-1]
		body["next_cursor"] = store.EncodeTraceCursor(store.TraceCursor{At: last.LastAt, ID: store.SessionCursorID(last.SessionID, last.OrganizationID), Team: last.TeamID})
	}
	var results []store.EvalScore
	if len(ids) > 0 {
		results, err = s.listResultsOf(r, session, teams, store.EvaluationFilter{SessionIDs: uniqueStrings(ids)})
		if err != nil {
			s.log.WarnContext(r.Context(), "session_explorer_evaluations_unavailable", "request_id", requestIDOf(r), "error", err)
			body["evaluations_unavailable"] = true
		}
	}
	body["evaluations_shown"] = results != nil || err == nil && eq.vis.Results
	body["evaluations_truncated"] = len(results) >= pageResultLimit
	names := map[string]bool{}
	for i := range items {
		var mine []store.EvalScore
		for _, res := range results {
			if res.SessionID == items[i].SessionID && res.TeamID == items[i].TeamID {
				mine = append(mine, res)
				if items[i].Evaluations == nil {
					items[i].Evaluations = &rowEvaluations{Results: []rowEvaluation{}}
				}
				items[i].Evaluations.add(res)
			}
		}
		items[i].Scores = sessionScores(mine)
		for _, sc := range items[i].Scores {
			names[sc.Name] = true
		}
	}
	evaluators := make([]string, 0, len(names))
	for name := range names {
		evaluators = append(evaluators, name)
	}
	sort.Strings(evaluators)
	// The per-evaluator columns: the session-scope evaluators of the page.
	body["session_evaluators"] = evaluators
	body["content_shown"] = false
	if withContent && s.current(r).Features["content_capture"] {
		if grant, err := s.contentGrant(r.Context(), session); err == nil {
			all, readable := contentTeams(s.current(r), session, grant, func(a contentAccess) bool { return a.Structure })
			body["content_shown"] = all || len(readable) > 0
			// A session's first input is its first trace's root request.
			roots := s.firstRequests(ctx, teams, items)
			for i := range items {
				items[i].Content = s.contentPreview(r, session, grant, items[i].TeamID, roots[[2]string{items[i].TeamID, items[i].FirstTraceID}])
			}
		}
	}
	if v.Get("totals") == "true" {
		t, err := s.explorerSessionTotals(ctx, eq.query)
		if err != nil {
			s.explorerFailure(w, r, err)
			return
		}
		body["totals"] = totalsShown(t, valuation)
	}
	body["data"] = items
	corekit.WriteJSON(w, 200, body)
}

// firstRequests finds the root request of each row's first trace, read
// through the reader's own scope narrowed to the row's team and around the
// session's start (the first trace starts when the session does).
func (s *Server) firstRequests(ctx context.Context, teams []string, items []sessionListItem) map[[2]string]string {
	out := map[[2]string]string{}
	type window struct {
		traces   []string
		from, to time.Time
	}
	byTeam := map[string]*window{}
	for _, it := range items {
		if it.FirstTraceID == "" {
			continue
		}
		w := byTeam[it.TeamID]
		if w == nil {
			w = &window{from: it.FirstAt, to: it.FirstAt}
			byTeam[it.TeamID] = w
		}
		w.traces = append(w.traces, it.FirstTraceID)
		if it.FirstAt.Before(w.from) {
			w.from = it.FirstAt
		}
		if it.FirstAt.After(w.to) {
			w.to = it.FirstAt
		}
	}
	for team, w := range byTeam {
		scope := scopeForTeam(teams, team)
		if scope != nil && len(scope) == 0 {
			continue
		}
		rows, err := s.explorerTraces(ctx, store.TraceQuery{Scope: store.TraceScopeTraces, Teams: scope, From: w.from.Add(-time.Second), To: w.to.Add(time.Second), TraceIDs: w.traces, Limit: len(w.traces),
			Terms: []store.TraceTerm{{Field: "team", Op: store.TermEq, Value: team}}})
		if err != nil {
			continue
		}
		for _, row := range rows {
			out[[2]string{row.TeamID, row.TraceID}] = row.RootRequestID
		}
	}
	return out
}

// sessionOverviewRow is the session page's header for one team.
type sessionOverviewRow struct {
	store.SessionRow
	DurationUS int64 `json:"duration_us"`
}

// sessionOverview answers GET /api/admin/sessions/{id}/overview: the
// session in each of the reader's teams that hold its ID, the sessions
// started from it, its own results and the results of its traces rolled up.
func (s *Server) sessionOverview(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.sessionExplorerReady(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !corekit.ValidEndUser(id) {
		problem(w, 400, "invalid_session_id", "Session ID must be 1–128 printable characters")
		return
	}
	teams, ok = narrowToTeam(w, r, teams)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 8*time.Second)
	defer cancel()
	rows, err := s.sessionsByID(ctx, teams, id, false)
	if err != nil {
		s.explorerFailure(w, r, err)
		return
	}
	rows, org, ok := byOrganization(w, r, ofTeam(r, rows))
	if !ok {
		return
	}
	if len(rows) == 0 {
		problem(w, 404, "not_found", "No session with this ID in your teams")
		return
	}
	children, err := s.sessionsByID(ctx, teams, id, true)
	if err != nil {
		s.explorerFailure(w, r, err)
		return
	}
	_, _, endUser, valuation := s.spanVisibility(r, session)
	headers := make([]sessionOverviewRow, len(rows))
	sessionTeams := []string{}
	for i := range rows {
		redactSessionRow(&rows[i], endUser, valuation)
		headers[i] = sessionOverviewRow{SessionRow: rows[i], DurationUS: max(0, rows[i].LastAt.Sub(rows[i].FirstAt).Microseconds())}
		sessionTeams = append(sessionTeams, rows[i].TeamID)
	}
	// The sessions started from this one in its own teams only (and, with
	// organization, in that organization's part).
	kept := children[:0]
	for _, c := range children {
		if corekit.ContainsString(sessionTeams, c.TeamID) && (org == "" || c.OrganizationID == org) {
			kept = append(kept, c)
		}
	}
	children = kept
	childItems := make([]sessionOverviewRow, len(children))
	for i := range children {
		redactSessionRow(&children[i], endUser, valuation)
		childItems[i] = sessionOverviewRow{SessionRow: children[i], DurationUS: max(0, children[i].LastAt.Sub(children[i].FirstAt).Microseconds())}
	}
	body := map[string]any{"session_id": id, "sessions": headers, "children": childItems, "valuation_shown": valuation}
	// Its results: the session's own (scope session) with their reasoning
	// for content readers, and every result of its traces counted.
	results, err := s.resultsFor(r, session, readerTeamsOf(teams, sessionTeams), store.EvaluationFilter{SessionID: id})
	if err != nil {
		s.log.WarnContext(r.Context(), "session_explorer_evaluations_unavailable", "request_id", requestIDOf(r), "error", err)
		body["evaluations_unavailable"] = true
	}
	own := []evaltypes.EvaluationView{}
	rollup := rowEvaluations{Results: []rowEvaluation{}}
	for _, res := range results {
		if !corekit.ContainsString(sessionTeams, res.TeamID) || org != "" && res.OrganizationID != "" && res.OrganizationID != org {
			continue
		}
		if res.Scope == "session" {
			own = append(own, res)
			continue
		}
		rollup.add(res.EvalScore)
	}
	body["evaluations_shown"] = results != nil
	body["evaluations"] = own
	body["trace_evaluations"] = rollup
	corekit.WriteJSON(w, 200, body)
}

// readerTeamsOf narrows the reader's scope to the teams a session was found
// in (nil scope: the teams themselves).
func readerTeamsOf(scope, found []string) []string {
	if scope == nil {
		return found
	}
	return scope
}

// narrowToTeam applies an optional team parameter to the reader's scope:
// a team the scope does not hold reads nothing. A gateway-wide reader keeps
// its unscoped read (a scope of one team would apply the team's
// current-organization rule and hide what the team recorded before it
// moved): the caller keeps that reader's rows of the team.
func narrowToTeam(w http.ResponseWriter, r *http.Request, teams []string) ([]string, bool) {
	team := r.URL.Query().Get("team")
	if team == "" || teams == nil {
		if len(team) > 256 || !utf8.ValidString(team) {
			problem(w, 400, "invalid_request", "team must be a team ID")
			return nil, false
		}
		return teams, true
	}
	if len(team) > 256 || !utf8.ValidString(team) {
		problem(w, 400, "invalid_request", "team must be a team ID")
		return nil, false
	}
	return scopeForTeam(teams, team), true
}

// ofTeam keeps the rows of the team parameter, when one is named.
func ofTeam(r *http.Request, rows []store.SessionRow) []store.SessionRow {
	team := r.URL.Query().Get("team")
	if team == "" {
		return rows
	}
	out := []store.SessionRow{}
	for _, row := range rows {
		if row.TeamID == team {
			out = append(out, row)
		}
	}
	return out
}

// scopeForTeam narrows a reader scope to one team: the team itself when the
// scope holds it, and what the team recorded in each organization the
// reader reads by organization (nil scope: the team).
func scopeForTeam(teams []string, team string) []string {
	if teams == nil {
		return []string{team}
	}
	plain, organizations, pairs := store.SplitReaderScope(teams)
	out := []string{}
	if corekit.ContainsString(plain, team) {
		out = append(out, team)
	}
	for _, o := range organizations {
		out = append(out, store.OrganizationTeamScope(o, team))
	}
	for _, p := range pairs {
		if p[1] == team {
			out = append(out, store.OrganizationTeamScope(p[0], p[1]))
		}
	}
	return out
}

// transcriptTurn is one trace of a session in its transcript.
type transcriptTurn struct {
	store.TraceListRow
	DurationUS  int64           `json:"duration_us"`
	Evaluations *rowEvaluations `json:"evaluations,omitempty"`
	Content     *rowContent     `json:"content,omitempty"`
	// CanAnnotate says this session may record a result on the turn (its
	// thumbs): the checks POST /api/admin/evaluations makes for the team.
	CanAnnotate bool `json:"can_annotate,omitempty"`
}

// resultWritableTeam reports whether the session may record a console
// result for team, by the checks of POST /api/admin/evaluations: the route
// and its permission, the session's writable teams, the team's plan and an
// active team. The console shows a control only where the write succeeds.
func (s *Server) resultWritableTeam(r *http.Request, session adminSession, team string) bool {
	c := s.current(r)
	if !evaltypes.ResultsOn(c) || !c.Features["evals"] || team == "" {
		return false
	}
	post := r.Clone(r.Context())
	post.Method, post.Pattern = http.MethodPost, "POST /api/admin/evaluations"
	if !(consoleRouteAllowed(session.Role, post) || organizationAdminRouteAllowed(session, post)) || !customRouteAllowed(session, post) {
		return false
	}
	if session.Role != "admin" && !corekit.ContainsString(corekit.KeyAdminTeams(c, session), team) {
		return false
	}
	if !s.keyTeamFeature(r, team, evaltypes.EvaluationResultsFlag) || !s.keyTeamFeature(r, team, "evals") {
		return false
	}
	ok, err := s.store.TeamActive(r.Context(), team)
	return err == nil && ok
}

// transcriptTextRunes bounds each side of a turn.
const transcriptTextRunes = 4000

func transcriptText(text string) string {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) <= transcriptTextRunes {
		return text
	}
	return string([]rune(text)[:transcriptTextRunes]) + "…"
}

// sessionTranscript answers GET /api/admin/sessions/{id}/transcript: the
// session's traces in one team, a page of the most recent ones in the order
// they happened (cursor: the earlier ones), each with its figures, its
// results and, for a reader of the sent view, the user's message and the
// answer.
func (s *Server) sessionTranscript(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.sessionExplorerReady(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !corekit.ValidEndUser(id) {
		problem(w, 400, "invalid_session_id", "Session ID must be 1–128 printable characters")
		return
	}
	teams, ok = narrowToTeam(w, r, teams)
	if !ok {
		return
	}
	v := r.URL.Query()
	limit := 20
	if raw := v.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 50 {
			problem(w, 400, "invalid_request", "limit must be 1 to 50")
			return
		}
		limit = n
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	rows, err := s.sessionsByID(ctx, teams, id, false)
	if err != nil {
		s.explorerFailure(w, r, err)
		return
	}
	rows, _, ok = byOrganization(w, r, ofTeam(r, rows))
	if !ok {
		return
	}
	switch {
	case len(rows) == 0:
		problem(w, 404, "not_found", "No session with this ID in your teams")
		return
	case len(uniqueStrings(sessionTeamsOf(rows))) > 1:
		problem(w, 409, "team_required", "Several of your teams hold this session ID: name one with team")
		return
	case len(rows) > 1:
		problem(w, 409, "organization_required", "The team recorded this session under several organizations: name one with organization")
		return
	}
	row := rows[0]
	q := store.TraceQuery{Scope: store.TraceScopeTraces, Teams: teams, From: row.FirstAt.Add(-time.Second), To: row.LastAt.Add(time.Second), Limit: limit + 1,
		Terms: []store.TraceTerm{{Field: "session", Op: store.TermEq, Value: id}, {Field: "team", Op: store.TermEq, Value: row.TeamID}}}
	switch {
	case row.OrganizationID != "":
		// The organization's part of the session only: its
		// traces are the team's rows recorded there. The reader already
		// reads that session row, so it reads that part.
		q.Teams = []string{store.OrganizationTeamScope(row.OrganizationID, row.TeamID)}
	case teams == nil:
		q.Teams = []string{row.TeamID}
	}
	if raw := v.Get("cursor"); raw != "" {
		c, err := store.ParseTraceCursor(raw)
		if err != nil {
			problem(w, 400, "invalid_request", "cursor is not one this endpoint returned")
			return
		}
		q.After = c
	}
	traces, err := s.explorerTraces(ctx, q)
	if err != nil {
		s.explorerFailure(w, r, err)
		return
	}
	more := len(traces) > limit
	if more {
		traces = traces[:limit]
	}
	_, _, _, valuation := s.spanVisibility(r, session)
	body := map[string]any{"session_id": id, "team_id": row.TeamID, "traces": row.Traces, "valuation_shown": valuation, "has_more": more}
	if more {
		last := traces[len(traces)-1]
		body["next_cursor"] = store.EncodeTraceCursor(store.TraceCursor{At: last.FirstAt, ID: last.TraceID, Team: last.TeamID})
	}
	// The order they happened in.
	for i, j := 0, len(traces)-1; i < j; i, j = i+1, j-1 {
		traces[i], traces[j] = traces[j], traces[i]
	}
	turns := make([]transcriptTurn, len(traces))
	traceIDs := make([]string, len(traces))
	writable := map[string]bool{}
	for i, t := range traces {
		if !valuation {
			t.CostUSD, t.CostState = nil, ""
		}
		t.SessionID, t.EndUser = "", ""
		if t.Models == nil {
			t.Models = []string{}
		}
		w, seen := writable[t.TeamID]
		if !seen {
			w = s.resultWritableTeam(r, session, t.TeamID)
			writable[t.TeamID] = w
		}
		turns[i] = transcriptTurn{TraceListRow: t, DurationUS: max(0, t.LastAt.Sub(t.FirstAt).Microseconds()), CanAnnotate: w}
		traceIDs[i] = t.TraceID
	}
	results, err := s.pageResults(r, session, q.Teams, traceIDs)
	if err != nil {
		s.log.WarnContext(r.Context(), "session_explorer_evaluations_unavailable", "request_id", requestIDOf(r), "error", err)
		body["evaluations_unavailable"] = true
	}
	sort.SliceStable(results, func(i, j int) bool { return results[i].CreatedAt.Before(results[j].CreatedAt) })
	for i := range turns {
		for _, res := range results {
			if res.TraceID == turns[i].TraceID && res.TeamID == turns[i].TeamID && res.Scope != "session" {
				if turns[i].Evaluations == nil {
					turns[i].Evaluations = &rowEvaluations{Results: []rowEvaluation{}}
				}
				turns[i].Evaluations.add(res)
			}
		}
	}
	// The conversation, for a reader of the sent view of the team: one
	// audited read per turn. A reader of the records' existence only sees
	// each turn as withheld; anyone else sees no content at all.
	body["content_shown"] = false
	if s.current(r).Features["content_capture"] && v.Get("content") != "false" {
		if grant, err := s.contentGrant(r.Context(), session); err == nil && contentAccessFor(s.current(r), session, grant, row.TeamID).Structure {
			body["content_shown"] = true
			for i := range turns {
				turns[i].Content = s.contentTexts(r, session, grant, row.TeamID, turns[i].RootRequestID, transcriptText)
			}
		}
	}
	body["turns"] = turns
	corekit.WriteJSON(w, 200, body)
}

// listEndUsers answers GET /api/admin/end-users.
func (s *Server) listEndUsers(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.endUsersReady(w, r)
	if !ok {
		return
	}
	eq, ok := s.explorerRequestIn(w, r, session, teams, store.TraceScopeUsers)
	if !ok {
		return
	}
	s.answerEndUsers(w, r, session, teams, eq, r.URL.Query().Get("totals") == "true")
}

// endUserPage answers GET /api/admin/end-users/{end_user}: the end user in
// each of the reader's teams over the range, and the totals.
func (s *Server) endUserPage(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.endUsersReady(w, r)
	if !ok {
		return
	}
	name := r.PathValue("end_user")
	if !corekit.ValidEndUser(name) {
		problem(w, 400, "invalid_end_user", "End user must be 1–128 printable characters")
		return
	}
	teams, ok = narrowToTeam(w, r, teams)
	if !ok {
		return
	}
	v := r.URL.Query()
	v.Del("q")
	v.Del("cursor")
	r.URL.RawQuery = v.Encode()
	eq, ok := s.explorerRequestIn(w, r, session, teams, store.TraceScopeUsers)
	if !ok {
		return
	}
	eq.query.Terms = []store.TraceTerm{{Field: "end_user", Op: store.TermEq, Value: name}}
	if team := r.URL.Query().Get("team"); team != "" && teams == nil {
		eq.query.Terms = append(eq.query.Terms, store.TraceTerm{Field: "team", Op: store.TermEq, Value: team})
	}
	eq.query.Limit = 200
	s.answerEndUsers(w, r, session, teams, eq, true)
}

func (s *Server) answerEndUsers(w http.ResponseWriter, r *http.Request, session adminSession, teams []string, eq explorerQuery, withTotals bool) {
	q := eq.query
	limit := q.Limit
	q.Limit = limit + 1
	ctx, cancel := s.adminStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	rows, err := s.explorerEndUsers(ctx, q)
	if err != nil {
		s.explorerFailure(w, r, err)
		return
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	_, _, _, valuation := s.spanVisibility(r, session)
	engine := spanSourceDatabase
	if s.base.Spans.AnalyticsStoreEngine() {
		engine = spanSourceAnalyticsStore
	}
	body := map[string]any{"scope": store.TraceScopeUsers, "from": q.From, "to": q.To, "query": eq.raw, "engine": engine, "valuation_shown": valuation, "evaluation_filter_truncated": eq.truncated, "has_more": more}
	if more {
		last := rows[len(rows)-1]
		body["next_cursor"] = store.EncodeTraceCursor(store.TraceCursor{At: last.LastAt, ID: last.EndUser, Team: last.TeamID})
	}
	items := make([]endUserListItem, len(rows))
	names := []string{}
	for i, row := range rows {
		if !valuation {
			row.CostUSD, row.CostState = nil, ""
		}
		items[i] = endUserListItem{EndUserRow: row, Declared: true}
		names = append(names, row.EndUser)
	}
	var results []store.EvalScore
	// A session's owners by team: a team that moved holds the session
	// under two organizations, each part with its own first end user, and
	// a session result (keyed by team and session) shows for each.
	sessionOwner := map[[2]string][]string{}
	if len(names) > 0 {
		// The results of the range's traces: written from its start to a
		// day after its end, as the trace list counts them.
		// Their results, and the results recorded on their sessions.
		owned, serr := s.sessionsOfEndUsers(ctx, teams, uniqueStrings(names))
		if serr != nil {
			s.log.WarnContext(r.Context(), "end_user_sessions_unavailable", "request_id", requestIDOf(r), "error", serr)
		}
		for _, o := range owned {
			k := [2]string{o.TeamID, o.SessionID}
			if !slices.Contains(sessionOwner[k], o.EndUser) {
				sessionOwner[k] = append(sessionOwner[k], o.EndUser)
			}
		}
		results, err = s.listResultsOf(r, session, teams, store.EvaluationFilter{EndUsers: uniqueStrings(names), EndUserSessions: corekit.SessionPairs(owned), CreatedFrom: q.From, CreatedTo: q.To.Add(24 * time.Hour)})
		if err != nil {
			s.log.WarnContext(r.Context(), "end_user_evaluations_unavailable", "request_id", requestIDOf(r), "error", err)
			body["evaluations_unavailable"] = true
		}
	}
	body["evaluations_shown"] = results != nil || err == nil && eq.vis.Results
	// Also when the end users' sessions passed the bound a read resolves:
	// the results of the oldest sessions may be missing.
	body["evaluations_truncated"] = len(results) >= pageResultLimit || len(sessionOwner) >= store.MaxEndUserSessions
	for i := range items {
		for _, res := range results {
			owners := []string{res.EndUser}
			if res.Scope == "session" && res.EndUser == "" {
				owners = sessionOwner[[2]string{res.TeamID, res.SessionID}]
			}
			if slices.Contains(owners, items[i].EndUser) && res.TeamID == items[i].TeamID {
				if items[i].Evaluations == nil {
					items[i].Evaluations = &rowEvaluations{Results: []rowEvaluation{}}
				}
				items[i].Evaluations.add(res)
			}
		}
	}
	if withTotals {
		t, err := s.explorerEndUserTotals(ctx, eq.query)
		if err != nil {
			s.explorerFailure(w, r, err)
			return
		}
		body["totals"] = totalsShown(t, valuation)
	}
	body["data"] = items
	corekit.WriteJSON(w, 200, body)
}

// closeSession answers POST /v1/sessions/{id}/close: a client that knows a
// conversation ended makes the session-scope evaluator runs waiting on it
// due now, instead of after evaluation.session_idle. The key
// needs scores:write; the session is the key's team's.
func (s *Server) closeSession(w http.ResponseWriter, r *http.Request) {
	c := s.current(r)
	if !c.Features[sessionExplorerFlag] || !c.Features[evaltypes.EvaluatorsFlag] {
		problem(w, 404, "feature_disabled", "Closing a session needs session_explorer and evaluators")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Evaluator storage unavailable", errNoStorage)
		return
	}
	k := s.callerFor(w, r, "scores:write")
	if k == nil {
		return
	}
	if k.Team == "" {
		problem(w, 403, "team_required", "A session belongs to a team; use a key of a team")
		return
	}
	id := r.PathValue("id")
	if !corekit.ValidEndUser(id) {
		problem(w, 400, "invalid_session_id", "Session ID must be 1–128 printable characters")
		return
	}
	for _, flag := range []string{sessionExplorerFlag, evaltypes.EvaluatorsFlag} {
		allowed, err := s.teamsWithPlanFeature(r.Context(), c, flag, []string{k.Team})
		if err != nil {
			s.fail(w, r, 503, "entitlement_unavailable", "Feature plan lookup unavailable", err)
			return
		}
		if len(allowed) == 0 {
			problem(w, 404, "feature_disabled", "Not in the team's plan")
			return
		}
	}
	n, err := s.store.CloseSession(r.Context(), k.Team, id)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Evaluator storage unavailable", err)
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"session_id": id, "runs_due": n})
}

// byOrganization applies an optional organization parameter to the rows of
// one session ID: a team that moved has one row per organization.
func byOrganization(w http.ResponseWriter, r *http.Request, rows []store.SessionRow) ([]store.SessionRow, string, bool) {
	org, set := r.URL.Query()["organization"]
	if !set {
		return rows, "", true
	}
	want := ""
	if len(org) > 0 {
		want = org[0]
	}
	if len(want) > 256 || !utf8.ValidString(want) {
		problem(w, 400, "invalid_request", "organization must be an organization ID")
		return nil, "", false
	}
	out := []store.SessionRow{}
	for _, row := range rows {
		if row.OrganizationID == want {
			out = append(out, row)
		}
	}
	return out, want, true
}

func sessionTeamsOf(rows []store.SessionRow) []string {
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = row.TeamID
	}
	return out
}

// sessionsOfEndUsers lists the end users' sessions on the engine that holds
// the spans.
func (s *Server) sessionsOfEndUsers(ctx context.Context, teams, users []string) ([]store.EndUserSession, error) {
	if !s.base.Spans.AnalyticsStoreEngine() {
		return s.store.SessionsOfEndUsers(ctx, teams, users)
	}
	ch, err := s.engineSpansFor(ctx, teams)
	if err != nil {
		return nil, err
	}
	out, err := ch.SessionsOfEndUsers(ctx, teams, users)
	if err != nil {
		return nil, &copyReadError{Err: err}
	}
	return out, nil
}
