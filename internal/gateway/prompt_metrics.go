package gateway

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// The prompt page's traffic (prompt_tracking): per revision of
// one prompt, the volume, errors, latency, tokens and cost of the requests
// that recorded it, how the gateway knows each (rendered, declared,
// system), the pass rate of every evaluator over them, a daily series,
// and the experiments that ran the prompt. Everything is read for the
// prompt's own team, in the organization the team is in now, through the
// same queries as the analytics screen and the quality view; a reader who
// may not read the prompt gets 404, as for its content.

const promptMetricsTimeout = 5 * time.Second

// promptRevisionMetrics is one revision's traffic. Revision 0 is the
// requests that named the prompt without a revision.
type promptRevisionMetrics struct {
	Revision         int              `json:"revision"`
	Requests         int64            `json:"requests"`
	Errors           int64            `json:"errors"`
	ErrorRate        float64          `json:"error_rate"`
	AvgLatencyMS     float64          `json:"avg_latency_ms"`
	P50LatencyMS     float64          `json:"p50_latency_ms"`
	P95LatencyMS     float64          `json:"p95_latency_ms"`
	InputTokens      int64            `json:"input_tokens"`
	OutputTokens     int64            `json:"output_tokens"`
	CostUSD          *string          `json:"cost_usd,omitempty"`
	PricedRequests   int64            `json:"priced_requests"`
	UnpricedRequests int64            `json:"unpriced_requests"`
	Sources          map[string]int64 `json:"sources"`
}

type promptEvaluationMetrics struct {
	Revision    int      `json:"revision"`
	Evaluation  string   `json:"evaluation"`
	EvaluatorID string   `json:"evaluator_id,omitempty"`
	Results     int64    `json:"results"`
	Pass        int64    `json:"pass"`
	Fail        int64    `json:"fail"`
	PassRate    *float64 `json:"pass_rate"`
	MeanScore   *float64 `json:"mean_score"`
}

type promptSeriesPoint struct {
	Day      string `json:"day"`
	Revision int    `json:"revision"`
	Requests int64  `json:"requests"`
}

type promptExperiment struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Revision  int       `json:"prompt_revision"`
	Status    string    `json:"status"`
	Total     int       `json:"total"`
	Done      int       `json:"done"`
	CreatedAt time.Time `json:"created_at"`
}

// promptReadableTeam is the owner team of a prompt the session may read:
// any prompt for a global administrator, an owned prompt of an active
// membership for a team reader (prompt_scoped_read). The request's team
// parameter names the team when several hold a prompt of the ID
// (pickPromptEntry).
func (s *Server) promptReadableTeam(ctx context.Context, r *http.Request, id string) (string, error) {
	session, _ := s.readSession(r)
	var entries []promptEntry
	var err error
	if session.Role == "admin" {
		entries, err = s.promptEntries(ctx, r)
	} else {
		entries, err = s.scopedPromptEntries(ctx, r, session.TeamIDs)
	}
	if err != nil {
		return "", err
	}
	entry, err := pickPromptEntry(entries, id, r.URL.Query().Get("team"))
	return entry.Team, err
}

// promptTrackingReady checks the flags, the session and the reader's
// right to the analytics of the prompt's team.
func (s *Server) promptTrackingReady(w http.ResponseWriter, r *http.Request) bool {
	if !s.promptsEnabled(w, r, false, false) {
		return false
	}
	c := s.current(r)
	if !evaltypes.PromptTrackingOn(c) || !c.Features["usage_analytics"] {
		problem(w, 404, "feature_disabled", "Prompt tracking or usage analytics is disabled")
		return false
	}
	session, _ := s.readSession(r)
	if !effectiveConsolePermissions(session)["analytics:read"] {
		problem(w, 403, "permission_denied", "Prompt traffic requires analytics:read")
		return false
	}
	return true
}

func (s *Server) promptMetrics(w http.ResponseWriter, r *http.Request) {
	if !s.promptTrackingReady(w, r) {
		return
	}
	id, ok := promptIDFromRequest(w, r)
	if !ok {
		return
	}
	from, to, err := parseAdminRange(r)
	if err != nil {
		problem(w, 400, "invalid_range", "Range must be valid and within 90 days")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), promptMetricsTimeout)
	defer cancel()
	team, err := s.promptReadableTeam(ctx, r, id)
	if err != nil {
		s.promptFailure(w, r, err)
		return
	}
	c := s.current(r)
	session, _ := s.readSession(r)
	teams := []string{team}
	if entitled, err := s.promptTrackingEntitled(ctx, c, team); err != nil {
		s.fail(w, r, 503, "entitlement_unavailable", "Feature plan lookup unavailable", err)
		return
	} else if !entitled {
		problem(w, 403, "entitlement_forbidden", "The team's plan does not include prompt tracking")
		return
	}
	base := store.UsageQuery{From: from, To: to, Filters: map[string][]string{"prompt_id": {id}}, TagFilters: map[string][]string{}, ScopeTeams: teams, Limit: 1000, Timeout: max(usageQueryTimeout, s.adminBound())}
	byRevision := base
	byRevision.GroupBy = []string{"prompt_revision"}
	byRevision.Metrics = []string{"requests", "errors", "error_rate", "avg_latency_ms", "p50_latency_ms", "p95_latency_ms", "input_tokens", "output_tokens"}
	costVisible := c.Features["usage_valuation"]
	if costVisible {
		byRevision.Metrics = append(byRevision.Metrics, "cost_usd", "priced_requests", "unpriced_requests")
	}
	main, err := s.store.UsageQuery(ctx, byRevision)
	if !s.usageQueryAnswered(w, r, err) {
		return
	}
	bySource := base
	bySource.GroupBy, bySource.Metrics = []string{"prompt_revision", "prompt_source"}, []string{"requests"}
	sources, err := s.store.UsageQuery(ctx, bySource)
	if !s.usageQueryAnswered(w, r, err) {
		return
	}
	daily := base
	daily.GroupBy, daily.Metrics, daily.Bucket = []string{"prompt_revision"}, []string{"requests"}, "day"
	series, err := s.store.UsageQuery(ctx, daily)
	if !s.usageQueryAnswered(w, r, err) {
		return
	}
	revisions := map[int]*promptRevisionMetrics{}
	revisionOf := func(v any) int {
		n, _ := strconv.Atoi(cellText(v))
		return n
	}
	for _, row := range main.Rows {
		m := &promptRevisionMetrics{Revision: revisionOf(row[0]), Sources: map[string]int64{}}
		for i, col := range main.Columns {
			v := row[i]
			switch col {
			case "requests":
				m.Requests = cellInt(v)
			case "errors":
				m.Errors = cellInt(v)
			case "error_rate":
				m.ErrorRate = cellFloat(v)
			case "avg_latency_ms":
				m.AvgLatencyMS = cellFloat(v)
			case "p50_latency_ms":
				m.P50LatencyMS = cellFloat(v)
			case "p95_latency_ms":
				m.P95LatencyMS = cellFloat(v)
			case "input_tokens":
				m.InputTokens = cellInt(v)
			case "output_tokens":
				m.OutputTokens = cellInt(v)
			case "cost_usd":
				if text := cellText(v); text != "" {
					m.CostUSD = &text
				}
			case "priced_requests":
				m.PricedRequests = cellInt(v)
			case "unpriced_requests":
				m.UnpricedRequests = cellInt(v)
			}
		}
		revisions[m.Revision] = m
	}
	for _, row := range sources.Rows {
		if m := revisions[revisionOf(row[0])]; m != nil {
			m.Sources[cellText(row[1])] += cellInt(row[2])
		}
	}
	out := map[string]any{"prompt_id": id, "team": team, "from": from.Format(time.RFC3339), "to": to.Format(time.RFC3339), "cost_visible": costVisible}
	list := make([]*promptRevisionMetrics, 0, len(revisions))
	for _, m := range revisions {
		list = append(list, m)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Revision > list[j].Revision })
	out["revisions"] = list
	points := []promptSeriesPoint{}
	for _, row := range series.Rows {
		points = append(points, promptSeriesPoint{Day: cellText(row[0]), Revision: revisionOf(row[1]), Requests: cellInt(row[2])})
	}
	out["series"] = points
	out["truncated"] = main.Truncated || sources.Truncated || series.Truncated
	// The pass rate of every evaluator over the revision's requests, for a
	// reader of evaluation results (production results: experiments are
	// listed apart).
	if evaltypes.ResultsOn(c) && effectiveConsolePermissions(session)["evals:read"] {
		q := store.EvaluationQuery{From: from, To: to, GroupBy: []string{"prompt_revision", "evaluation", "evaluator_id"}, Filters: map[string][]string{"prompt_id": {id}}, TagFilters: map[string][]string{}, ScopeTeams: teams, Limit: 500, Timeout: max(usageQueryTimeout, s.adminBound())}
		groups, _, err := s.evaluationGroups(ctx, q)
		switch {
		case err == nil:
			evals := []promptEvaluationMetrics{}
			for _, g := range groups {
				if len(g.Keys) < 3 {
					continue
				}
				e := promptEvaluationMetrics{Revision: revisionOf(g.Keys[0]), Evaluation: g.Keys[1], EvaluatorID: g.Keys[2], Results: g.Results, Pass: g.Pass, Fail: g.Fail}
				if judged := g.Pass + g.Fail; judged > 0 {
					rate := float64(g.Pass) / float64(judged)
					e.PassRate = &rate
				}
				if g.Scored > 0 {
					mean := g.ScoreSum / float64(g.Scored)
					e.MeanScore = &mean
				}
				evals = append(evals, e)
			}
			sort.Slice(evals, func(i, j int) bool {
				if evals[i].Revision != evals[j].Revision {
					return evals[i].Revision > evals[j].Revision
				}
				return evals[i].Evaluation < evals[j].Evaluation
			})
			out["evaluations"] = evals
		case errors.Is(err, store.ErrConflict):
			out["evaluations_error"] = "invalid_query"
		default:
			// The traffic stays readable when the results are not.
			s.log.WarnContext(r.Context(), "prompt_metrics_evaluations_unavailable", "prompt_id", id, "error", err)
			out["evaluations_error"] = "unavailable"
		}
	}
	if c.Features["evals"] && effectiveConsolePermissions(session)["evals:read"] {
		if runs, err := s.store.ListRuns(ctx, false, teams, ""); err == nil {
			exps := []promptExperiment{}
			for _, run := range runs {
				if run.PromptID == id {
					exps = append(exps, promptExperiment{ID: run.ID, Name: run.Name, Revision: run.PromptRevision, Status: run.Status, Total: run.Total, Done: run.Done, CreatedAt: run.CreatedAt})
				}
			}
			out["experiments"] = exps
		}
	}
	corekit.WriteManagedJSON(w, 200, out)
}

// promptTrafficCounts adds the requests of the last seven days to each
// prompt of a list, for a reader of analytics; a failed read leaves the
// counts out.
func (s *Server) promptTrafficCounts(ctx context.Context, r *http.Request, entries []promptEntry) {
	c := s.current(r)
	session, _ := s.readSession(r)
	if !evaltypes.PromptTrackingOn(c) || !c.Features["usage_analytics"] || !effectiveConsolePermissions(session)["analytics:read"] || len(entries) == 0 {
		return
	}
	teams, seen := []string{}, map[string]bool{}
	for _, e := range entries {
		if e.Team != "" && !seen[e.Team] {
			teams, seen[e.Team] = append(teams, e.Team), true
		}
	}
	var err error
	if teams, err = s.promptTeamsEntitled(ctx, c, teams); err != nil || len(teams) == 0 {
		return
	}
	to := time.Now().UTC()
	q := store.UsageQuery{From: to.Add(-7 * 24 * time.Hour), To: to, GroupBy: []string{"team", "prompt_id"}, NonEmpty: []string{"prompt_id"}, Metrics: []string{"requests"}, Filters: map[string][]string{}, TagFilters: map[string][]string{}, ScopeTeams: teams, Limit: 1000, Timeout: max(usageQueryTimeout, s.adminBound())}
	result, err := s.store.UsageQuery(ctx, q)
	if err != nil {
		s.log.WarnContext(r.Context(), "prompt_traffic_counts_unavailable", "error", err)
		return
	}
	counts := map[[2]string]int64{}
	for _, row := range result.Rows {
		counts[[2]string{cellText(row[0]), cellText(row[1])}] = cellInt(row[2])
	}
	for i := range entries {
		if !seen[entries[i].Team] || !corekit.ContainsString(teams, entries[i].Team) {
			continue
		}
		n := counts[[2]string{entries[i].Team, entries[i].ID}]
		entries[i].Requests7d = &n
	}
}

// promptTrackingSettings answers the effective prompt_tracking block and
// where each value comes from. The block is YAML, read at startup.
func (s *Server) promptTrackingSettings(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	c := s.current(r)
	if !evaltypes.PromptTrackingOn(c) && !c.Features[config.PromptEventsFlag] {
		problem(w, 404, "feature_disabled", "Prompt tracking and prompt events are disabled")
		return
	}
	source := func(set bool) string {
		if set {
			return "configuration"
		}
		return "default"
	}
	p := c.PromptTracking
	corekit.WriteManagedJSON(w, 200, map[string]any{
		"features": map[string]bool{config.PromptTrackingFlag: c.Features[config.PromptTrackingFlag], config.PromptEventsFlag: c.Features[config.PromptEventsFlag]},
		// The effective block, under its YAML name, and where each value
		// comes from.
		"prompt_tracking": map[string]any{"render_token_ttl": p.TokenTTL().String(), "declared_headers": p.AcceptsDeclared()},
		"sources":         map[string]string{"render_token_ttl": source(p.RenderTokenTTL != ""), "declared_headers": source(p.DeclaredHeaders != nil)},
		"headers":         map[string]string{"render": promptRenderHeader, "id": promptIDHeader, "revision": promptRevisionHeader},
		"events":          config.PromptEvents,
	})
}

// cellText, cellInt and cellFloat read one cell of a usage query row:
// text, bigint and float8 columns as the driver scans them.
func cellText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case *string:
		if x != nil {
			return *x
		}
	case nil:
		return ""
	}
	return strconv.FormatInt(cellInt(v), 10)
}

func cellInt(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int32:
		return int64(x)
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	}
	return 0
}

func cellFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int64:
		return float64(x)
	case string:
		f, _ := strconv.ParseFloat(x, 64)
		return f
	}
	return 0
}
