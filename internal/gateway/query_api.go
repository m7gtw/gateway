package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// The query language's own API (trace_query): the field
// catalogue a reader may use in each scope, a validation endpoint for
// editors, and the facet counts of the request log. The trace explorer's
// reads take the same query (trace_explorer.go); the request log takes it
// as q beside its older parameters (admin.go).

func (s *Server) queryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/query/fields", s.queryFields)
	mux.HandleFunc("GET /api/admin/query/settings", s.querySettings)
	mux.HandleFunc("POST /api/admin/query/validate", s.queryValidate)
	mux.HandleFunc("GET /api/admin/logs/facets", s.logFacets)
	s.savedViewRoutes(mux)
	s.dashboardRoutes(mux)
}

// queryReady gates the language's own endpoints: a session with logs:read
// (the route's permission) and the flag.
func (s *Server) queryReady(w http.ResponseWriter, r *http.Request) (adminSession, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !s.requireSession(w, r, false) {
		return adminSession{}, false
	}
	session, _ := s.readSession(r)
	if !s.current(r).Features[corekit.TraceQueryFlag] {
		problem(w, 404, "feature_disabled", "The query language is disabled")
		return session, false
	}
	return session, true
}

// querySettings answers the effective trace_query block (the bounds of
// text search and of saved views) with where each value comes from. The
// block is part of the configuration file and is read at startup: the API
// and the console show it, they do not change it.
func (s *Server) querySettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.queryReady(w, r); !ok {
		return
	}
	c := s.current(r).TraceQuery
	source := func(set bool) string {
		if set {
			return "configuration"
		}
		return "default"
	}
	corekit.WriteJSON(w, 200, map[string]any{
		"trace_query": map[string]int{
			"text_search_max_records":      c.TextSearchRecords(),
			"text_search_max_record_bytes": c.TextSearchRecordBytes(),
			"saved_views_per_owner":        c.ViewsPerOwner(),
			"saved_views_total":            c.ViewsTotal(),
		},
		"sources": map[string]string{
			"text_search_max_records":      source(c.TextSearchMaxRecords != nil),
			"text_search_max_record_bytes": source(c.TextSearchMaxRecordBytes != 0),
			"saved_views_per_owner":        source(c.SavedViewsPerOwner != 0),
			"saved_views_total":            source(c.SavedViewsTotal != 0),
		},
		"applies": "restart",
	})
}

// queryVisibilityFor is what a reader may filter on in a scope. Every
// surface that parses a query asks it, so a field is refused the same way
// everywhere.
func (s *Server) queryVisibilityFor(r *http.Request, session adminSession, scope string, teams []string) (queryVisibility, []string) {
	c := s.current(r)
	tags, sessionShown, endUser, valuation := s.spanVisibility(r, session)
	vis := queryVisibility{Tags: tags, Session: sessionShown, EndUser: endUser, Cost: valuation}
	var resultTeams []string
	switch scope {
	case querylang.ScopeRules:
		// A rule sees a request before anyone judged it, and never its
		// text; it may wait for the request's topic.
		vis.Topics = topicsOn(c) && effectiveConsolePermissions(session)[permTopicsRead]
		return vis, nil
	case querylang.ScopeLogs:
		vis.Spans = c.Features["span_store"] && s.store != nil
		// Columns a request log row shows only with their feature.
		vis.Hidden = map[string]bool{"owner": !c.Features["identity_ownership"], "ttfb": !c.Features["request_timing"], "http_status": !c.Features["request_log_status_code"], "attempts": !c.Features["request_attempts"]}
		// The origin of a request, its helper sub-kind and its parent are
		// shown with evaluation_tracing, per team plan (as the origin
		// parameter and the origin column are).
		// One team named, also as one team's rows of an organization.
		team := ""
		// A scope of several teams shows the fields by the licence alone.
		if plain, organizations, pairs := store.SplitReaderScope(teams); len(organizations) == 0 {
			switch {
			case len(plain) == 1 && len(pairs) == 0:
				team = plain[0]
			case len(pairs) == 1 && (len(plain) == 0 || len(plain) == 1 && plain[0] == pairs[0][1]):
				team = pairs[0][1]
			}
		}
		if !s.sessionTracing(r, team) {
			for _, name := range []string{"origin", "shadow", "helper", "parent_request"} {
				vis.Hidden[name] = true
			}
		}
	}
	// The tool counts are recorded with query_tool_fields, and a
	// review queue is read by a reader of evaluations with its flag.
	if vis.Hidden == nil {
		vis.Hidden = map[string]bool{}
	}
	vis.Hidden["tools.available"] = !c.Features[queryToolFieldsFlag]
	vis.Hidden["tools.called"] = !c.Features[queryToolFieldsFlag]
	// How a prompt revision is known is recorded with
	// prompt_tracking.
	vis.Hidden["prompt.source"] = !c.Features[config.PromptTrackingFlag]
	vis.Hidden["prompt.label"] = !c.Features[config.PromptTrackingFlag] || !c.Features[config.PromptLabelsFlag]
	// Organizations exist with their feature on.
	vis.Hidden[querylang.FieldOrganization] = !c.Features["organizations"]
	vis.Hidden[querylang.FieldReviewQueue] = !(c.Features[queryReviewQueueFlag] && c.Features["evals"] && effectiveConsolePermissions(session)["evals:read"])
	resultTeams, vis.Results = s.resultReaderTeams(r, session, teams)
	// Topic terms: for a reader who reads topics, outside the
	// request log.
	vis.Topics = scope != querylang.ScopeLogs && topicsOn(c) && effectiveConsolePermissions(session)[permTopicsRead]
	vis.Text = c.Features[corekit.TraceQueryFlag] && s.textSearchReady(r, session)
	if scope == querylang.ScopeSessions || scope == querylang.ScopeUsers {
		// A session or an end user is matched by its figures and
		// its results; text and topics are asked of its traces.
		vis.Topics, vis.Text = false, false
	}
	return vis, resultTeams
}

func validQueryScope(scope string) bool {
	for _, known := range querylang.Scopes {
		if scope == known {
			return true
		}
	}
	return false
}

// queryCatalogue is the catalogue of one scope for a reader.
func (s *Server) queryCatalogue(r *http.Request, scope string, vis queryVisibility, full bool) map[string]any {
	c := s.current(r)
	fields, through := []querylang.Field{}, []querylang.Field{}
	direct := map[string]bool{}
	for _, f := range querylang.Fields(scope) {
		if vis.Sees(f) {
			fields = append(fields, f)
			direct[f.Name] = true
		}
	}
	// Span fields a trace or a request is matched through.
	if full && (scope == querylang.ScopeTraces || scope == querylang.ScopeLogs && vis.Spans) {
		for _, f := range querylang.Fields(querylang.ScopeSpans) {
			if vis.Sees(f) && !direct[f.Name] {
				through = append(through, f)
			}
		}
	}
	evaluation := []map[string]string{}
	if vis.Results && scope != querylang.ScopeRules {
		evaluation = []map[string]string{
			{"name": "evaluation.<name>.assessment", "help": "pass, fail or none: the traces with such a result of the evaluator; any for every evaluator"},
			{"name": "evaluation.<name>.value", "help": "The value of a result: compared with a number, or equal to a label"},
			{"name": "evaluation.<name>", "help": "evaluation.<name>:* keeps the traces the evaluator judged"},
			{"name": "feedback.<name>.value", "help": "The value of a human or end-user label: a number or a label"},
			{"name": "feedback.<name>", "help": "feedback.<name>:* keeps the traces with the label"},
			{"name": "trace.failed_evaluations", "help": "Failed results in the trace, compared with a count"},
		}
		// The same terms select sessions or end users by any
		// result of theirs.
		switch scope {
		case querylang.ScopeSessions:
			evaluation[len(evaluation)-1] = map[string]string{"name": "session.failed_evaluations", "help": "Failed results of the session (on the session and on its traces), compared with a count"}
		case querylang.ScopeUsers:
			evaluation[len(evaluation)-1] = map[string]string{"name": "user.failed_evaluations", "help": "Failed results of the end user's traces and sessions, compared with a count"}
		}
	}
	// Topic terms, for a reader who reads topics.
	topicFields := []map[string]string{}
	if vis.Topics && scope != querylang.ScopeLogs {
		topicFields = []map[string]string{
			{"name": "topic.<facet>", "help": `A topic by name, in quotes: topic.intent:"Export Data"; outlier (assigned to no topic), none (not assigned at all) or * (assigned to some topic)`},
			{"name": "topic.id", "help": "One topic by its ID, of a live map or a snapshot"},
		}
	}
	syntax := []string{"field:value", "field:prefix*", "field:* (present)", "-field:value (not)", "field>=n, field>n, field<=n, field<n", `field:"a value with spaces"`}
	examples := map[string][]string{
		querylang.ScopeTraces: {"status:error", "fell_back:true -cache:hit", "model:chat* duration>2s", "trace.errors>=1 origin:app", "evaluation.any.assessment:fail"},
		querylang.ScopeSpans:  {"span.kind:provider_attempt status:error", "provider:openai duration>2s", "tag.env:prod -cache:hit"},
		querylang.ScopeLogs:   {"status:error", "model:chat* duration>2s", "http_status>=500 provider:openai"},
		querylang.ScopeRules:  {"model:chat*", "tag.env:prod -key:k_test", "session:*"},
	}[scope]
	if full {
		syntax = append(syntax, "a b (AND), a OR b, NOT a, (a OR b) c", "field:(a OR b)", "field:[low TO high]")
		switch scope {
		case querylang.ScopeTraces:
			syntax = append(syntax, "child.field:value (a span of the trace)", "a span field without child. (a trace with such a span)")
			examples = append(examples, "(status:error OR fell_back:true) -origin:evaluation", "child.span.kind:tool child.span.status:error", "canary.side:canary evaluation.any.assessment:fail", "customer.org:acme guardrail.flagged:true", "duration:[1s TO 5s] model:(chat OR fast*)")
		case querylang.ScopeSpans:
			syntax = append(syntax, "child.field:value (a direct child span)", "parent.field:value (the parent span)")
			examples = append(examples, "parent.span.kind:request span.kind:tool status:error", "guardrail.pii.outcome:blocked OR guardrail.blocked:true")
		case querylang.ScopeLogs:
			examples = append(examples, "(http_status:429 OR timeout:*) -origin:evaluation", "model:(chat OR fast*) duration:[1s TO 5s]")
			if vis.Spans {
				syntax = append(syntax, "a span field (a request with such a span)")
				examples = append(examples, "canary.side:canary status:error", "cache.kind:semantic customer.org:acme")
			}
		}
		if vis.Text && scope != querylang.ScopeRules {
			syntax = append(syntax, `a word or "a phrase" (captured content)`)
		}
	}
	language := "basic"
	if full {
		language = "full"
	}
	return map[string]any{
		"scope": scope, "language": language, "fields": fields, "span_fields": through, "evaluation_fields": evaluation, "topic_fields": topicFields, "syntax": syntax, "examples": examples,
		"text_search": map[string]any{"available": full && vis.Text && scope != querylang.ScopeRules, "max_records": c.TraceQuery.TextSearchRecords(), "max_record_bytes": c.TraceQuery.TextSearchRecordBytes(), "source": "trace_query (configuration file, read at startup)"},
		"limits": map[string]int{"query_bytes": querylang.MaxBytes, "terms": querylang.MaxTerms, "depth": querylang.MaxDepth, "list_values": querylang.MaxListValues, "value_bytes": querylang.MaxValueBytes,
			"evaluation_traces": store.MaxTraceIDFilter, "span_requests": maxRequestSpanSet, "facet_values": 50, "range_days": 92, "page": 200},
	}
}

// queryFields answers the catalogue of a scope (scope, default traces).
func (s *Server) queryFields(w http.ResponseWriter, r *http.Request) {
	session, ok := s.queryReady(w, r)
	if !ok {
		return
	}
	scope := r.URL.Query().Get("scope")
	if scope == "" {
		scope = querylang.ScopeTraces
	}
	if !validQueryScope(scope) {
		problem(w, 400, "invalid_request", "scope must be one of: "+strings.Join(querylang.Scopes, ", "))
		return
	}
	teams := readerScope(session)
	vis, _ := s.queryVisibilityFor(r, session, scope, teams)
	body := s.queryCatalogue(r, scope, vis, true)
	body["scopes"] = querylang.Scopes
	corekit.WriteJSON(w, 200, body)
}

// queryValidate reads {scope, q} and answers whether the query is one
// this reader may run, its canonical form and the fields it uses, or the
// refusal. It reads no data.
func (s *Server) queryValidate(w http.ResponseWriter, r *http.Request) {
	session, ok := s.queryReady(w, r)
	if !ok {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 16<<10)
	if !ok {
		return
	}
	var in struct {
		Scope string `json:"scope"`
		Q     string `json:"q"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil {
		problem(w, 400, "invalid_request", "The body is {scope, q}")
		return
	}
	if in.Scope == "" {
		in.Scope = querylang.ScopeTraces
	}
	if !validQueryScope(in.Scope) {
		problem(w, 400, "invalid_request", "scope must be one of: "+strings.Join(querylang.Scopes, ", "))
		return
	}
	teams := readerScope(session)
	vis, _ := s.queryVisibilityFor(r, session, in.Scope, teams)
	e, err := corekit.ParseTraceQuery(in.Scope, in.Q, vis, true)
	if err != nil {
		corekit.WriteJSON(w, 200, map[string]any{"valid": false, "scope": in.Scope, "error": err.Error()})
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"valid": true, "scope": in.Scope, "query": e.String(), "fields": e.FieldsUsed(),
		"uses": map[string]bool{"evaluation": e.Has(querylang.KindEval), "text": e.Has(querylang.KindText), "spans": e.Has(querylang.KindRelated)}})
}

// logQueryTeams is a request log filter's Team value as the reader scope
// its query terms are resolved under (the evaluation, text and span terms
// read other tables than the request log): nil for every team; a team; an
// organization, as its teams of now and what was recorded in it
// (store.OrganizationScope); or one team's rows of an organization
// (store.OrganizationTeamScope), with the team itself while it is still in
// that organization. It is the same set of rows the filter's own predicate
// selects (store.teamPredicate), so a term never reaches a row the page
// could not list.
func (s *Server) logQueryTeams(ctx context.Context, team string) ([]string, error) {
	if team == "" {
		return nil, nil
	}
	organization, named := store.SplitTeamFilter(team)
	if organization == "" {
		return []string{named}, nil
	}
	if s.store == nil {
		return []string{}, nil
	}
	current, err := s.store.OrganizationTeams(ctx, organization)
	if err != nil {
		return []string{}, err
	}
	if named == "" {
		return append(append([]string{}, current...), store.OrganizationScope(organization)), nil
	}
	scope := []string{store.OrganizationTeamScope(organization, named)}
	if corekit.ContainsString(current, named) {
		scope = append(scope, named)
	}
	return scope, nil
}

// logQuery reads q for a request log read: parsed for the reader, its
// evaluation, text and span terms resolved. It answers the refusal itself.
func (s *Server) logQuery(w http.ResponseWriter, r *http.Request, filter *store.LogFilter) bool {
	raw := r.URL.Query().Get("q")
	if len(r.URL.Query()["q"]) == 0 || strings.TrimSpace(raw) == "" {
		return true
	}
	if !s.current(r).Features[corekit.TraceQueryFlag] {
		problem(w, 404, "feature_disabled", "The q parameter needs the trace_query feature")
		return false
	}
	session, _ := s.readSession(r)
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	teams, err := s.logQueryTeams(ctx, filter.Team)
	if err != nil {
		s.failAs(w, r, "admin_logs_query_failed", 503, "storage_unavailable", "Logs temporarily unavailable", err)
		return false
	}
	vis, resultTeams := s.queryVisibilityFor(r, session, querylang.ScopeLogs, teams)
	e, err := corekit.ParseTraceQuery(querylang.ScopeLogs, raw, vis, true)
	if err != nil {
		problem(w, 400, "invalid_query", err.Error())
		return false
	}
	resolved, res, err := s.resolveQuery(ctx, querylang.ScopeLogs, e, queryReader{request: r, session: session, teams: teams, resultTeams: resultTeams}, filter.From, filter.To)
	if err != nil {
		s.logQueryFailure(w, r, err)
		return false
	}
	filter.Query = resolved
	// What the resolution left out travels in headers: the page's body
	// keeps its shape, and the export has no body to put it in.
	if res.EvaluationTruncated {
		w.Header().Set("X-Query-Evaluation-Truncated", "true")
	}
	if res.SpanTruncated {
		w.Header().Set("X-Query-Span-Truncated", "true")
	}
	if res.Text != nil && res.Text.Truncated {
		w.Header().Set("X-Query-Text-Truncated", "true")
	}
	return true
}

func (s *Server) logQueryFailure(w http.ResponseWriter, r *http.Request, err error) {
	var qerr *traceQueryError
	switch {
	case errors.As(err, &qerr), corekit.IsTraceQueryError(err):
		problem(w, 400, "invalid_query", strings.TrimPrefix(err.Error(), store.ErrTraceQuery.Error()+": "))
	case errors.Is(err, context.DeadlineExceeded) && r.Context().Err() == nil:
		s.failAs(w, r, "admin_logs_query_timeout", 503, "query_timeout", "The query took too long; choose a shorter time range or add a filter", err)
	default:
		s.failAs(w, r, "admin_logs_query_failed", 503, "storage_unavailable", "Logs temporarily unavailable", err)
	}
}

// logFacets counts the request log rows of a filter by the values of one
// field: GET /api/admin/logs/facets?field=&q= with the log's own filters.
func (s *Server) logFacets(w http.ResponseWriter, r *http.Request) {
	session, ok := s.queryReady(w, r)
	if !ok {
		return
	}
	// The facets count the rows the log page lists: the same scope.
	team, ok := recordedScope(w, r, s.current(r), session)
	if !ok {
		return
	}
	c := s.current(r)
	if !c.Features["request_logs"] || !c.Features["usage_analytics"] {
		problem(w, 404, "feature_disabled", "Usage analytics is disabled")
		return
	}
	if s.usageReader == nil || s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Log storage unavailable", errNoStorage)
		return
	}
	filter, ok := s.parseLogFilter(w, r, team)
	if !ok {
		return
	}
	name := r.URL.Query().Get("field")
	teams, err := s.logQueryTeams(r.Context(), filter.Team)
	if err != nil {
		s.logQueryFailure(w, r, err)
		return
	}
	vis, _ := s.queryVisibilityFor(r, session, querylang.ScopeLogs, teams)
	f, _, found := querylang.FieldOf(querylang.ScopeLogs, name)
	if name == store.FacetTagNames {
		// The tag names in use.
		f, _, found = querylang.FieldOf(querylang.ScopeLogs, "tag.x")
	}
	if !found || !vis.Sees(f) || !querylang.Countable(f) && f.Type != querylang.FieldTag {
		problem(w, 400, "invalid_request", "field must be a text, enum, boolean or tag field of the logs scope: "+strings.Join(countableNames(querylang.ScopeLogs, vis), ", "))
		return
	}
	values, source, err := s.logFacetValues(r, filter, name, 8*time.Second)
	if err != nil {
		s.logQueryFailure(w, r, err)
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"field": name, "from": filter.From, "to": filter.To, "query": r.URL.Query().Get("q"), "values": values, "limit": 50, "read_store": source})
}

// countableNames lists the fields of a scope whose values a facet counts.
func countableNames(scope string, vis queryVisibility) []string {
	out := []string{}
	for _, f := range querylang.Fields(scope) {
		if !vis.Sees(f) {
			continue
		}
		switch {
		case f.Pattern != "":
			out = append(out, f.Pattern)
		case querylang.Countable(f):
			out = append(out, f.Name)
		}
	}
	return out
}

// logFacetValues reads a facet from the store the log page would read.
func (s *Server) logFacetValues(r *http.Request, filter store.LogFilter, field string, budget time.Duration) ([]store.FacetCount, *store.ReadSource, error) {
	deadline := time.Now().Add(budget)
	source := s.readSource(r.Context(), s.current(r), "analytics_store_request_logs")
	if source != nil && source.Source == "clickhouse" && filter.ClientPrefix != "" {
		source = &store.ReadSource{Source: "postgresql", FallbackReason: "unsupported_filter", LagSeconds: source.LagSeconds}
	}
	if source != nil && source.Source == "clickhouse" {
		ctx, cancel := context.WithDeadline(r.Context(), time.Now().Add(budget/2))
		var err error
		// The team catalogue is in PostgreSQL, as for the log page.
		scope, orgErr := s.store.ResolveTeamFilter(ctx, filter.Team)
		var values []store.FacetCount
		if orgErr == nil {
			values, err = s.analyticsStore.LogFacet(ctx, filter, field, scope)
		}
		cancel()
		if orgErr == nil && err == nil {
			return values, source, nil
		}
		if r.Context().Err() != nil {
			return nil, source, r.Context().Err()
		}
		if err != nil && !errors.Is(err, store.ErrConflict) && !corekit.IsTraceQueryError(err) {
			s.noteReadStoreFailure()
			s.log.WarnContext(r.Context(), "analytics_store_read_failed", "purpose", "request_logs", "error_class", clickhousestore.ErrorClass(err))
		}
		source = &store.ReadSource{Source: "postgresql", FallbackReason: "unavailable", LagSeconds: source.LagSeconds}
	}
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	values, err := s.store.LogFacet(ctx, filter, field)
	return values, source, err
}
