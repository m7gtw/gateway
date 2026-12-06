package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Custom dashboards (custom_dashboards). A dashboard is a named page
// of widgets with a time range, kept private, for a team or for an
// organization. A widget is a time series (lines or bars), a single figure
// or a Markdown note; a data widget reads the usage query (the gateway's
// metrics and dimensions, evaluation metrics included) or the query
// language of the trace explorer. A dashboard stores no telemetry: each
// widget is answered through the same route a screen would call, with the
// reader's own live authorization (dashboard_data.go), so a shared
// dashboard never shows a reader more than the screens would. Who may
// keep, share and manage dashboards follows three permissions of the
// roles (dashboards:read, dashboards:save, dashboards:share); the store
// applies the resulting scope in each statement. This file owns the
// definition's schema and the dashboard routes.

const (
	permDashboardsRead  = "dashboards:read"
	permDashboardsSave  = "dashboards:save"
	permDashboardsShare = "dashboards:share"
)

var errDashboardDefinition = errors.New("stored dashboard definition is not valid JSON")

var (
	dashboardIDPattern       = lazyregexp.New(`^db_[a-f0-9]{24}$`)
	dashboardWidgetIDPattern = lazyregexp.New(`^w_[a-z0-9]{4,24}$`)
	// A widget of the library, and a dashboard the product maintains.
	dashboardLibraryIDPattern = lazyregexp.New(`^lw_[a-f0-9]{24}$`)
	dashboardBuiltinIDPattern = lazyregexp.New(`^dbb_[a-z]{2,24}$`)
)

const (
	dashboardSchemaVersion = 1

	dashboardWidgetTimeSeries   = "time_series"
	dashboardWidgetSingleMetric = "single_metric"
	dashboardWidgetMarkdown     = "markdown"
	dashboardWidgetTable        = "table"

	dashboardSourceUsage  = "usage"
	dashboardSourceTraces = "traces"
	// dashboardSourceExperiments reads the evaluation results of
	// experiment runs.
	dashboardSourceExperiments = "experiments"

	maxDashboardTableRows = 50
	// maxDashboardTraceTableRows is the trace chart's own bound on groups.
	maxDashboardTraceTableRows = 8
	maxDashboardTableMetrics   = 6

	maxDashboardWidgetFilters = 8
	maxDashboardMarkdownRunes = 4000
	// dashboardBodyLimit bounds a dashboard write: the definition and its
	// envelope.
	dashboardBodyLimit = 384 << 10
)

// dashboardDefinition is what a dashboard shows: its time range and its
// widgets, in the order they are laid out.
type dashboardDefinition struct {
	Schema int `json:"schema"`
	// Range is a preset (1h, 6h, 24h, 7d, 30d, 90d) or custom with From
	// and To.
	Range string `json:"range"`
	From  string `json:"from,omitempty"`
	To    string `json:"to,omitempty"`
	// TimeZone is the IANA zone calendar buckets start in; empty is UTC.
	TimeZone string            `json:"timezone,omitempty"`
	Widgets  []dashboardWidget `json:"widgets"`
}

// dashboardWidget is one widget. Which fields it takes depends on its type
// and, for a data widget, on its source.
type dashboardWidget struct {
	ID string `json:"id"`
	// Type and Title are absent on a link to the widget library.
	Type        string `json:"type,omitempty"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	// Size is the widget's width on the page: small (a third), medium (a
	// half), large (two thirds) or full.
	Size string `json:"size,omitempty"`
	// Source is usage (the usage query) or traces (the query language).
	Source string `json:"source,omitempty"`
	Metric string `json:"metric,omitempty"`
	// GroupBy breaks a time series down by one dimension.
	GroupBy string `json:"group_by,omitempty"`
	// Filters are exact values per dimension of the usage query
	// (tag.<name> for a usage tag).
	Filters map[string][]string `json:"filters,omitempty"`
	// Bucket is the calendar unit of a usage time series; empty picks one
	// from the range.
	Bucket string `json:"bucket,omitempty"`
	// Chart is line or bar.
	Chart string `json:"chart,omitempty"`
	// Scope and Query select rows in the query language (source traces).
	Scope string `json:"scope,omitempty"`
	Query string `json:"query,omitempty"`
	// Text is a Markdown note.
	Text string `json:"text,omitempty"`
	// Metrics are the columns of a table of source usage or experiments,
	// and Limit its rows.
	Metrics []string `json:"metrics,omitempty"`
	Limit   int      `json:"limit,omitempty"`
	// Library links the widget to one of the widget library: what it
	// shows is the library's, read when the dashboard is.
	Library string `json:"library,omitempty"`
}

var (
	dashboardRanges = map[string]time.Duration{"1h": time.Hour, "6h": 6 * time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour, "90d": 90 * 24 * time.Hour}
	dashboardSizes  = map[string]bool{"small": true, "medium": true, "large": true, "full": true}
)

func newDashboardWidgetID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "w_" + hex.EncodeToString(b[:])
}

// dashboardUsageMetric reports a metric of the usage query, over requests
// or over evaluation results.
func dashboardUsageMetric(name string) bool {
	if _, ok := store.UsageQueryMetrics[name]; ok {
		return true
	}
	return slices.Contains(store.EvaluationQueryMetrics, name)
}

// dashboardUsageDimension reports a dimension of the usage query: one of
// its own, one of an evaluation result, or a usage tag (tag:<name> to
// group, tag.<name> to filter; sep is that separator).
func dashboardUsageDimension(name, sep string) bool {
	if tag, ok := strings.CutPrefix(name, "tag"+sep); ok {
		return config.ValidUsageTagToken(tag)
	}
	if _, ok := store.UsageQueryDimensions[name]; ok {
		return true
	}
	return slices.Contains(store.EvaluationOnlyDimensions, name)
}

// validateDashboardWidget checks one widget and fills its defaults. The
// names are checked against the fixed tables; whether a given reader may
// use each of them (a flag, a plan, a permission) is decided when the
// reader's widget is answered.
func validateDashboardWidget(w *dashboardWidget) string {
	if w.ID == "" {
		w.ID = newDashboardWidgetID()
	}
	if !dashboardWidgetIDPattern.MatchString(w.ID) {
		return "a widget id is w_ and 4 to 24 lowercase letters or digits"
	}
	if w.Size != "" && !dashboardSizes[w.Size] {
		return "a widget size is small, medium, large or full"
	}
	if w.Library != "" {
		// A widget of the library: what it shows is the library's, read
		// when the dashboard is; the dashboard keeps its place and size.
		if !dashboardLibraryIDPattern.MatchString(w.Library) {
			return "library is the ID of a widget of the library (lw_...)"
		}
		if w.Type != "" || w.Title != "" || w.Description != "" || w.Source != "" || w.Metric != "" || len(w.Metrics) > 0 || w.GroupBy != "" || len(w.Filters) > 0 || w.Bucket != "" || w.Chart != "" || w.Scope != "" || w.Query != "" || w.Text != "" || w.Limit != 0 {
			return "a widget of the library takes id, library and size alone"
		}
		return ""
	}
	return validateWidgetContent(w)
}

// validateWidgetContent checks what a widget shows (everything but its id
// and its link to the library) and fills the defaults.
func validateWidgetContent(w *dashboardWidget) string {
	w.Title = strings.TrimSpace(w.Title)
	if w.Title == "" || utf8.RuneCountInString(w.Title) > 80 || !displayText(w.Title, 320) {
		return "a widget title is 1 to 80 printable characters"
	}
	if utf8.RuneCountInString(w.Description) > 300 || !displayText(w.Description, 1200) {
		return "a widget description is at most 300 printable characters"
	}
	switch w.Type {
	case dashboardWidgetMarkdown:
		if w.Source != "" || w.Metric != "" || len(w.Metrics) > 0 || w.GroupBy != "" || len(w.Filters) > 0 || w.Bucket != "" || w.Chart != "" || w.Scope != "" || w.Query != "" || w.Limit != 0 {
			return "a markdown widget takes id, title, description, size and text"
		}
		if strings.TrimSpace(w.Text) == "" || utf8.RuneCountInString(w.Text) > maxDashboardMarkdownRunes || !utf8.ValidString(w.Text) || strings.ContainsRune(w.Text, 0) {
			return "a markdown widget's text is 1 to 4000 characters"
		}
		if w.Size == "" {
			w.Size = "full"
		}
		return ""
	case dashboardWidgetTimeSeries:
		if w.Chart == "" {
			w.Chart = "line"
		}
		if w.Chart != "line" && w.Chart != "bar" {
			return "a time series chart is line or bar"
		}
		if w.Size == "" {
			w.Size = "medium"
		}
	case dashboardWidgetSingleMetric:
		if w.GroupBy != "" || w.Bucket != "" || w.Chart != "" {
			return "a single metric widget takes no group_by, bucket or chart"
		}
		if w.Size == "" {
			w.Size = "small"
		}
	case dashboardWidgetTable:
		if w.Bucket != "" || w.Chart != "" {
			return "a table widget takes no bucket or chart"
		}
		if w.GroupBy == "" {
			return "a table widget takes a group_by: its rows"
		}
		// A table of source traces reads the trace chart's totals, which
		// keep its eight largest groups.
		most := maxDashboardTableRows
		if w.Source == dashboardSourceTraces {
			most = maxDashboardTraceTableRows
		}
		if w.Limit == 0 {
			w.Limit = min(10, most)
		}
		if w.Limit < 1 || w.Limit > most {
			return "a table shows 1 to " + strconv.Itoa(most) + " rows (8 over traces, 50 otherwise)"
		}
		if w.Size == "" {
			w.Size = "medium"
		}
	default:
		return "a widget type is time_series, single_metric, table or markdown"
	}
	if w.Text != "" {
		return "text belongs to a markdown widget"
	}
	if w.Type != dashboardWidgetTable {
		if w.Limit != 0 || len(w.Metrics) > 0 {
			return "limit and metrics belong to a table widget"
		}
	} else if w.Source != dashboardSourceTraces {
		// A table of source usage or experiments lists its columns in
		// metrics; metric alone is one column.
		if w.Metric != "" {
			if len(w.Metrics) > 0 {
				return "a table takes metrics, or metric for a single column, not both"
			}
			w.Metrics, w.Metric = []string{w.Metric}, ""
		}
		if len(w.Metrics) < 1 || len(w.Metrics) > maxDashboardTableMetrics || hasDuplicate(w.Metrics) {
			return "a table takes 1 to 6 distinct metrics"
		}
	} else if len(w.Metrics) > 0 {
		return "a table of source traces takes one metric"
	}
	metrics := w.Metrics
	if len(metrics) == 0 {
		metrics = []string{w.Metric}
	}
	switch w.Source {
	case dashboardSourceUsage, dashboardSourceExperiments:
		if w.Scope != "" || w.Query != "" {
			return "scope and query belong to a widget of source traces"
		}
		// One read answers requests or evaluation results, never both: a
		// result's own dimensions go with an evaluation metric, and a
		// result does not join its request's valuation.
		evaluation := slices.Contains(store.EvaluationQueryMetrics, metrics[0])
		for _, m := range metrics {
			if !dashboardUsageMetric(m) {
				return "unknown metric " + strconv.Quote(m) + " for source " + w.Source
			}
			if slices.Contains(store.EvaluationQueryMetrics, m) != evaluation {
				return "a table's metrics are all over requests or all over evaluation results"
			}
		}
		if w.Source == dashboardSourceExperiments {
			if !evaluation {
				return "a widget of source experiments takes an evaluation metric: " + strings.Join(store.EvaluationQueryMetrics, ", ")
			}
			if _, ok := w.Filters["origin"]; ok || w.GroupBy == "origin" {
				return "a widget of source experiments reads experiment results alone: it takes no origin"
			}
		}
		if w.GroupBy != "" && !dashboardUsageDimension(w.GroupBy, ":") {
			return "unknown group_by " + strconv.Quote(w.GroupBy) + " for source " + w.Source
		}
		if w.Bucket != "" && !store.UsageQueryBuckets[w.Bucket] {
			return "bucket is minute, hour, day, week or month, or empty to follow the range"
		}
		if len(w.Filters) > maxDashboardWidgetFilters {
			return "a widget takes at most 8 filters"
		}
		for _, name := range append(slices.Collect(maps.Keys(w.Filters)), w.GroupBy) {
			if !evaluation && slices.Contains(store.EvaluationOnlyDimensions, name) {
				return strconv.Quote(name) + " is a dimension of evaluation results; it goes with an evaluation metric, and " + strconv.Quote(metrics[0]) + " counts requests"
			}
			if evaluation && name == "pricing_status" {
				return "pricing_status goes with a metric over requests, not with " + strconv.Quote(metrics[0])
			}
		}
		total := 0
		for name, values := range w.Filters {
			if !dashboardUsageDimension(name, ".") {
				return "unknown filter " + strconv.Quote(name) + " for source " + w.Source
			}
			if len(values) < 1 || len(values) > usageQueryMaxValues || hasDuplicate(values) {
				return "a filter takes 1 to 20 distinct values"
			}
			// The values of the breakdown's own groups are added when the
			// widget is read, so they count here.
			if total += len(values); total > usageQueryMaxFilterTotal-dashboardSeriesLimit-1 {
				return "a widget's filters take at most " + strconv.Itoa(usageQueryMaxFilterTotal-dashboardSeriesLimit-1) + " values in all"
			}
			for _, v := range values {
				if !printableText(v, 256) {
					return "filter values are up to 256 bytes without control characters"
				}
			}
		}
	case dashboardSourceTraces:
		if len(w.Filters) > 0 || w.Bucket != "" {
			return "filters and bucket belong to a widget of source usage; a widget of source traces filters with its query"
		}
		if w.Scope == "" {
			w.Scope = querylang.ScopeTraces
		}
		if w.Scope != querylang.ScopeTraces && w.Scope != querylang.ScopeSpans {
			return "scope is traces or spans"
		}
		if !slices.Contains(store.ChartMetrics, w.Metric) {
			return "a widget of source traces takes the metric " + strings.Join(store.ChartMetrics, ", ")
		}
		if w.GroupBy != "" && (w.GroupBy == "none" || !slices.Contains(store.ChartGroups, w.GroupBy)) {
			return "a widget of source traces groups by status, origin, team or model"
		}
		if !utf8.ValidString(w.Query) || len(w.Query) > querylang.MaxBytes {
			return "the query is too long"
		}
		if _, err := querylang.Parse(w.Query, querylang.Options{Scope: w.Scope, Vis: querylang.Everything}); err != nil {
			return "query: " + err.Error()
		}
		// On a shared dashboard the query is read behind a team or an
		// organization term and inside parentheses: it must still be
		// within the language's bounds then, or the widget would be saved
		// and never answered.
		if strings.TrimSpace(w.Query) != "" {
			// The longest term: an organization ID of 256 bytes.
			wrapped := querylang.FieldOrganization + `:"` + strings.Repeat("t", 256) + `" (` + w.Query + ")"
			if _, err := querylang.Parse(wrapped, querylang.Options{Scope: w.Scope, Vis: querylang.Everything}); err != nil || len(wrapped) > querylang.MaxBytes {
				return "query: it must leave room for the team or organization term of a shared dashboard (one term, one level of parentheses and 280 bytes under the language's limits)"
			}
		}
	default:
		return "a widget source is usage, traces or experiments"
	}
	return ""
}

// decodeDashboardDefinition validates a definition and returns its
// canonical JSON and its widget count, or the reason it was refused.
func decodeDashboardDefinition(raw json.RawMessage, maxWidgets int) (json.RawMessage, int, string) {
	var d dashboardDefinition
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&d) != nil || dec.More() {
		return nil, 0, "definition fields are schema, range, from, to, timezone and widgets; a widget takes id, type, title, description, size, source, metric, metrics, group_by, filters, bucket, chart, scope, query, text, limit and library"
	}
	if d.Schema != dashboardSchemaVersion {
		return nil, 0, "definition.schema must be 1"
	}
	if _, ok := dashboardRanges[d.Range]; !ok && d.Range != "custom" {
		return nil, 0, "definition.range must be 1h, 6h, 24h, 7d, 30d, 90d or custom"
	}
	if d.Range == "custom" {
		from, e1 := time.Parse(time.RFC3339, d.From)
		to, e2 := time.Parse(time.RFC3339, d.To)
		if e1 != nil || e2 != nil || !from.Before(to) || to.Sub(from) > 90*24*time.Hour || to.After(time.Now().Add(time.Minute)) {
			return nil, 0, "a custom range takes RFC 3339 from and to, at most 90 days apart and not in the future"
		}
	} else if d.From != "" || d.To != "" {
		return nil, 0, "from and to belong to a custom range"
	}
	if d.TimeZone != "" && (len(d.TimeZone) > 64 || !timeZoneName.MatchString(d.TimeZone)) {
		return nil, 0, "definition.timezone must be an IANA time zone such as UTC or America/Sao_Paulo"
	}
	if len(d.Widgets) > maxWidgets {
		return nil, 0, "a dashboard holds at most " + strconv.Itoa(maxWidgets) + " widgets (dashboards.widgets_per_dashboard)"
	}
	if d.Widgets == nil {
		d.Widgets = []dashboardWidget{}
	}
	seen := map[string]bool{}
	for i := range d.Widgets {
		w := &d.Widgets[i]
		if reason := validateDashboardWidget(w); reason != "" {
			return nil, 0, "widget " + strconv.Itoa(i+1) + ": " + reason
		}
		if seen[w.ID] {
			return nil, 0, "widget ids are distinct within a dashboard"
		}
		seen[w.ID] = true
	}
	out, err := json.Marshal(d)
	if err != nil || len(out) > store.MaxDashboardDefinitionBytes {
		return nil, 0, "definition exceeds 262144 bytes"
	}
	return out, len(d.Widgets), ""
}

func (s *Server) dashboardRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/dashboards", s.dashboardList)
	mux.HandleFunc("POST /api/admin/dashboards", s.dashboardCreate)
	mux.HandleFunc("GET /api/admin/dashboards/settings", s.dashboardSettings)
	mux.HandleFunc("POST /api/admin/dashboards/preview", s.dashboardPreview)
	s.dashboardLibraryRoutes(mux)
	mux.HandleFunc("GET /api/admin/dashboards/{id}", s.dashboardGet)
	mux.HandleFunc("PUT /api/admin/dashboards/{id}", s.dashboardUpdate)
	mux.HandleFunc("DELETE /api/admin/dashboards/{id}", s.dashboardDelete)
	mux.HandleFunc("GET /api/admin/dashboards/{id}/versions", s.dashboardVersions)
	mux.HandleFunc("GET /api/admin/dashboards/{id}/versions/{version}", s.dashboardVersionGet)
	mux.HandleFunc("POST /api/admin/dashboards/{id}/versions/{version}/restore", s.dashboardRestore)
	mux.HandleFunc("GET /api/admin/dashboards/{id}/widgets/{widget}/data", s.dashboardWidgetData)
}

// dashboardAccessOf turns the session's effective permissions and live
// memberships into what it may do with dashboards, by the rule of saved
// views. Reading names the shared dashboards of the session's teams (every
// team for a gateway-wide role); keeping dashboards takes an identity that
// names its owner (the shared viewer token and a scoped credential name
// nobody); sharing reaches the teams the session administers and, for an
// organization admin, its organization.
func dashboardAccessOf(c *config.Config, session adminSession) store.DashboardAccess {
	perms := effectiveConsolePermissions(session)
	a := store.DashboardAccess{Actor: corekit.ConsoleActor(session), Teams: []string{}, ShareTeams: []string{}, Organizations: c.Features["organizations"],
		PerOwner: c.Dashboards.OwnerLimit(), Total: c.Dashboards.TotalLimit(), Versions: c.Dashboards.Versions()}
	if !perms[permDashboardsRead] {
		// Nothing is visible but what the caller could not have made.
		a.Actor = ""
		return a
	}
	global := corekit.ConsoleRoleGlobal(session.Role)
	a.All = global
	if !global {
		a.Teams = append(a.Teams, session.TeamIDs...)
	}
	a.Save = perms[permDashboardsSave] && a.Actor != "bootstrap_viewer" && session.CredentialID == ""
	if a.Save && perms[permDashboardsShare] {
		a.ShareAll = global
		a.ShareTeams = corekit.KeyAdminTeams(c, session)
		if a.Organizations {
			a.ShareOrganization = session.OrganizationID
		}
	}
	return a
}

// dashboardsReady admits a dashboard route: the session, the flag and the
// store. It returns what the session may do with dashboards and the
// session itself, as its team plan left it.
func (s *Server) dashboardsReady(w http.ResponseWriter, r *http.Request, write bool) (store.DashboardAccess, adminSession, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !s.requireSession(w, r, write) {
		return store.DashboardAccess{}, adminSession{}, false
	}
	c := s.current(r)
	if !c.Features[config.CustomDashboardsFlag] {
		problem(w, 404, "feature_disabled", "Custom dashboards are disabled")
		return store.DashboardAccess{}, adminSession{}, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Dashboards unavailable", errNoStorage)
		return store.DashboardAccess{}, adminSession{}, false
	}
	// The session of the request context carries the teams a plan left.
	session, _ := s.readSession(r)
	if scoped, ok := r.Context().Value(adminSessionContextKey{}).(adminSession); ok {
		session = scoped
	}
	return dashboardAccessOf(c, session), session, true
}

func (s *Server) dashboardFailure(w http.ResponseWriter, r *http.Request, e error) {
	switch {
	case errors.Is(e, store.ErrDashboardNotFound):
		problem(w, 404, "dashboard_not_found", "Dashboard not found")
	case errors.Is(e, store.ErrDashboardForbidden):
		problem(w, 403, "role_forbidden", "A private dashboard is edited by its owner; sharing with a team or an organization, and editing what is shared, takes dashboards:share for that team or organization")
	case errors.Is(e, store.ErrConflict):
		problem(w, 409, "version_conflict", "The dashboard changed; reload it before saving")
	case errors.Is(e, store.ErrDashboardCapacity):
		problem(w, 409, "dashboard_capacity", "Dashboard capacity reached (dashboards.per_owner, dashboards.total)")
	default:
		s.fail(w, r, 503, "storage_unavailable", "Dashboards temporarily unavailable", e)
	}
}

// dashboardPlacement reads and checks where a dashboard lives:
// visibility with its team or organization.
func dashboardPlacement(visibility string, team, organization *string) (string, string, string, bool) {
	t, o := "", ""
	if team != nil {
		t = *team
	}
	if organization != nil {
		o = *organization
	}
	if visibility == "" {
		visibility = store.DashboardPrivate
	}
	switch visibility {
	case store.DashboardPrivate:
		return visibility, t, o, t == "" && o == ""
	case store.DashboardTeam:
		return visibility, t, o, t != "" && printableText(t, 256) && o == ""
	case store.DashboardOrganization:
		return visibility, t, o, o != "" && printableText(o, 256) && t == ""
	}
	return visibility, t, o, false
}

// dashboardBody reads {name, description?, visibility, team?,
// organization?, definition[, version]}.
func (s *Server) dashboardBody(w http.ResponseWriter, r *http.Request, update bool) (store.DashboardInput, int64, bool) {
	in := store.DashboardInput{}
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "Dashboards take no query parameters on write")
		return in, 0, false
	}
	raw, ok := readAdminJSONObject(w, r, dashboardBodyLimit)
	if !ok {
		return in, 0, false
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	var version int64 = -1
	var team, organization *string
	var definition json.RawMessage
	for name, value := range fields {
		var err error
		switch name {
		case "name":
			err = json.Unmarshal(value, &in.Name)
		case "description":
			err = json.Unmarshal(value, &in.Description)
		case "visibility":
			err = json.Unmarshal(value, &in.Visibility)
		case "team":
			err = json.Unmarshal(value, &team)
		case "organization":
			err = json.Unmarshal(value, &organization)
		case "definition":
			definition = value
		case "version":
			if !update {
				err = errors.New("version on create")
			} else {
				err = json.Unmarshal(value, &version)
			}
		default:
			err = errors.New("unknown field")
		}
		if err != nil {
			problem(w, 400, "invalid_request", "Dashboard fields are name, description, visibility, team, organization, definition and, to update, version")
			return in, 0, false
		}
	}
	if update && version < 1 {
		problem(w, 400, "invalid_request", "A positive dashboard version is required to update")
		return in, 0, false
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 120 || !displayText(in.Name, 480) || utf8.RuneCountInString(in.Description) > 500 || !utf8.ValidString(in.Description) || strings.ContainsRune(in.Description, 0) {
		problem(w, 422, "invalid_dashboard", "name is 1-120 printable characters and description at most 500 characters")
		return in, 0, false
	}
	var valid bool
	if in.Visibility, in.Team, in.Organization, valid = dashboardPlacement(in.Visibility, team, organization); !valid {
		problem(w, 422, "invalid_dashboard", "visibility is private, team (with team) or organization (with organization)")
		return in, 0, false
	}
	if definition == nil {
		problem(w, 422, "invalid_dashboard", "definition is required")
		return in, 0, false
	}
	canonical, widgets, reason := decodeDashboardDefinition(definition, s.current(r).Dashboards.Widgets())
	if reason != "" {
		problem(w, 422, "invalid_dashboard_definition", reason)
		return in, 0, false
	}
	in.Definition, in.Widgets = canonical, widgets
	return in, version, true
}

func dashboardPathID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !dashboardIDPattern.MatchString(id) {
		problem(w, 400, "invalid_id", "Invalid dashboard ID")
		return "", false
	}
	return id, true
}

func dashboardPathVersion(w http.ResponseWriter, r *http.Request) (int64, bool) {
	raw := r.PathValue("version")
	version, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || version < 1 || strings.TrimLeft(raw, "0123456789") != "" {
		problem(w, 400, "invalid_id", "A dashboard version is a positive number")
		return 0, false
	}
	return version, true
}

func (s *Server) dashboardList(w http.ResponseWriter, r *http.Request) {
	access, _, ok := s.dashboardsReady(w, r, false)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	page, err := s.store.Dashboards(ctx, access)
	if err != nil {
		s.dashboardFailure(w, r, err)
		return
	}
	adminJSONResponse(w, map[string]any{
		"items": page.Items, "truncated": page.Truncated, "own_count": page.OwnCount, "own_limit": page.OwnLimit, "total_limit": page.Total,
		// The dashboards the product maintains: read-only, copied to be
		// changed.
		"builtin": builtinDashboardList(s.current(r)),
		// What this session may do, so the console offers only that.
		"access": map[string]any{"save": access.Save, "share_all": access.ShareAll, "share_teams": access.ShareTeams, "share_organization": access.ShareOrganization, "organizations": access.Organizations},
	})
}

// dashboardSettings answers the effective dashboards block with where each
// value comes from, and the names a widget may use. The block is part of
// the configuration file and is read at startup: the API and the console
// show it, they do not change it.
func (s *Server) dashboardSettings(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.dashboardsReady(w, r, false); !ok {
		return
	}
	c := s.current(r)
	d := c.Dashboards
	source := func(set bool) string {
		if set {
			return "configuration"
		}
		return "default"
	}
	usageMetrics := make([]string, 0, len(store.UsageQueryMetrics))
	for m := range store.UsageQueryMetrics {
		// A metric whose flag is off would only be refused when read.
		if flag, ok := usageQueryMetricFlags[m]; ok && !c.Features[flag] {
			continue
		}
		usageMetrics = append(usageMetrics, m)
	}
	slices.Sort(usageMetrics)
	usageDimensions := make([]string, 0, len(store.UsageQueryDimensions))
	for name := range store.UsageQueryDimensions {
		if flag, ok := usageQueryFlags[name]; ok && !c.Features[flag] {
			continue
		}
		usageDimensions = append(usageDimensions, name)
	}
	slices.Sort(usageDimensions)
	evaluationMetrics, evaluationDimensions := []string{}, []string{}
	if evaltypes.EvaluationMetricsOn(c) {
		evaluationMetrics = append(evaluationMetrics, store.EvaluationQueryMetrics...)
		evaluationDimensions = append(evaluationDimensions, store.EvaluationOnlyDimensions...)
	}
	traces := c.Features["span_store"] && c.Features[traceExplorerFlag]
	groups := []string{}
	for _, g := range store.ChartGroups {
		if g != "none" {
			groups = append(groups, g)
		}
	}
	corekit.WriteJSON(w, 200, map[string]any{
		"dashboards": map[string]int{
			"per_owner":             d.OwnerLimit(),
			"total":                 d.TotalLimit(),
			"widgets_per_dashboard": d.Widgets(),
			"versions_kept":         d.Versions(),
			"library_per_owner":     d.LibraryOwnerLimit(),
			"library_total":         d.LibraryTotalLimit(),
		},
		"sources": map[string]string{
			"per_owner":             source(d.PerOwner != 0),
			"total":                 source(d.Total != 0),
			"widgets_per_dashboard": source(d.WidgetsPerDashboard != 0),
			"versions_kept":         source(d.VersionsKept != 0),
			"library_per_owner":     source(d.LibraryPerOwner != 0),
			"library_total":         source(d.LibraryTotal != 0),
		},
		"applies": "restart",
		// What a widget may name on this gateway now.
		"widget": map[string]any{
			"types":   []string{dashboardWidgetTimeSeries, dashboardWidgetSingleMetric, dashboardWidgetTable, dashboardWidgetMarkdown},
			"ranges":  []string{"1h", "6h", "24h", "7d", "30d", "90d", "custom"},
			"buckets": []string{"minute", "hour", "day", "week", "month"},
			"charts":  []string{"line", "bar"},
			"sizes":   []string{"small", "medium", "large", "full"},
			// The experiments source reads evaluation results of experiment
			// runs: the evaluation metrics and dimensions, with the run.
			"experiments": evaltypes.EvaluationMetricsOn(c),
			"series":      dashboardSeriesLimit,
			"usage": map[string]any{"metrics": usageMetrics, "dimensions": usageDimensions, "evaluation_metrics": evaluationMetrics, "evaluation_dimensions": evaluationDimensions,
				"tags": c.Features["usage_tags"]},
			"traces": map[string]any{"available": traces, "query_language": c.Features[corekit.TraceQueryFlag], "scopes": []string{querylang.ScopeTraces, querylang.ScopeSpans}, "metrics": store.ChartMetrics, "group_by": groups},
		},
	})
}

func (s *Server) dashboardGet(w http.ResponseWriter, r *http.Request) {
	access, _, ok := s.dashboardsReady(w, r, false)
	if !ok {
		return
	}
	id, ok := anyDashboardPathID(w, r)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	d, ok := s.readableDashboard(ctx, w, r, access, id)
	if !ok {
		return
	}
	if !s.fillLibrary(ctx, w, r, access, &d, d.Definition) {
		return
	}
	w.Header().Set("ETag", `"`+strconv.FormatInt(d.Version, 10)+`"`)
	adminJSONResponse(w, d)
}

// fillLibrary attaches the library widgets a definition links, as the
// dashboard's audience reads them.
func (s *Server) fillLibrary(ctx context.Context, w http.ResponseWriter, r *http.Request, access store.DashboardAccess, d *store.Dashboard, definition json.RawMessage) bool {
	var def dashboardDefinition
	if json.Unmarshal(definition, &def) != nil {
		return true
	}
	linked, err := s.linkedWidgets(ctx, access, def, dashboardScope{Visibility: d.Visibility, Team: d.Team, Organization: d.Organization})
	if err != nil {
		s.dashboardFailure(w, r, err)
		return false
	}
	d.Library = linked
	return true
}

func (s *Server) dashboardCreate(w http.ResponseWriter, r *http.Request) {
	access, _, ok := s.dashboardsReady(w, r, true)
	if !ok {
		return
	}
	in, _, ok := s.dashboardBody(w, r, false)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(store.WithAuditActor(r.Context(), access.Actor), 5*time.Second)
	defer cancel()
	if !s.checkLibraryLinks(ctx, w, r, access, in) {
		return
	}
	d, err := s.store.CreateDashboard(ctx, access, in, telemetry.FromContext(r.Context()).RequestID)
	if err != nil {
		s.dashboardFailure(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("ETag", `"1"`)
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(d)
}

func (s *Server) dashboardUpdate(w http.ResponseWriter, r *http.Request) {
	access, _, ok := s.dashboardsReady(w, r, true)
	if !ok {
		return
	}
	id, ok := dashboardPathID(w, r)
	if !ok {
		return
	}
	in, version, ok := s.dashboardBody(w, r, true)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(store.WithAuditActor(r.Context(), access.Actor), 5*time.Second)
	defer cancel()
	if !s.checkLibraryLinks(ctx, w, r, access, in) {
		return
	}
	d, err := s.store.UpdateDashboard(ctx, access, id, version, in, telemetry.FromContext(r.Context()).RequestID)
	if err != nil {
		s.dashboardFailure(w, r, err)
		return
	}
	w.Header().Set("ETag", `"`+strconv.FormatInt(d.Version, 10)+`"`)
	adminJSONResponse(w, d)
}

func (s *Server) dashboardDelete(w http.ResponseWriter, r *http.Request) {
	access, _, ok := s.dashboardsReady(w, r, true)
	if !ok {
		return
	}
	id, ok := dashboardPathID(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	raw := q.Get("version")
	version, err := strconv.ParseInt(raw, 10, 64)
	if len(q) != 1 || len(q["version"]) != 1 || err != nil || version < 1 || strings.TrimLeft(raw, "0123456789") != "" {
		problem(w, 400, "invalid_request", "Delete takes exactly one positive version query parameter")
		return
	}
	ctx, cancel := s.adminStoreContext(store.WithAuditActor(r.Context(), access.Actor), 5*time.Second)
	defer cancel()
	if err = s.store.DeleteDashboard(ctx, access, id, version, telemetry.FromContext(r.Context()).RequestID); err != nil {
		s.dashboardFailure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) dashboardVersions(w http.ResponseWriter, r *http.Request) {
	access, _, ok := s.dashboardsReady(w, r, false)
	if !ok {
		return
	}
	id, ok := dashboardPathID(w, r)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	versions, err := s.store.DashboardVersions(ctx, access, id)
	if err != nil {
		s.dashboardFailure(w, r, err)
		return
	}
	adminJSONResponse(w, map[string]any{"items": versions, "kept": access.Versions})
}

func (s *Server) dashboardVersionGet(w http.ResponseWriter, r *http.Request) {
	access, _, ok := s.dashboardsReady(w, r, false)
	if !ok {
		return
	}
	id, ok := dashboardPathID(w, r)
	if !ok {
		return
	}
	version, ok := dashboardPathVersion(w, r)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	v, err := s.store.DashboardVersionByNumber(ctx, access, id, version)
	if err != nil {
		if errors.Is(err, store.ErrDashboardNotFound) {
			problem(w, 404, "dashboard_not_found", "Dashboard or version not found (the oldest versions are dropped past dashboards.versions_kept)")
			return
		}
		s.dashboardFailure(w, r, err)
		return
	}
	// The library widgets this version links, as the dashboard's audience
	// reads them now.
	d, err := s.store.DashboardByID(ctx, access, id)
	if err != nil {
		s.dashboardFailure(w, r, err)
		return
	}
	if !s.fillLibrary(ctx, w, r, access, &d, v.Definition) {
		return
	}
	adminJSONResponse(w, struct {
		store.DashboardVersion
		Library map[string]store.LibraryWidget `json:"library,omitempty"`
	}{v, d.Library})
}

// dashboardRestore saves a kept version again as the newest one:
// {version} is the dashboard's current version, as on an update.
func (s *Server) dashboardRestore(w http.ResponseWriter, r *http.Request) {
	access, _, ok := s.dashboardsReady(w, r, true)
	if !ok {
		return
	}
	id, ok := dashboardPathID(w, r)
	if !ok {
		return
	}
	restore, ok := dashboardPathVersion(w, r)
	if !ok {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 4<<10)
	if !ok {
		return
	}
	var in struct {
		Version int64 `json:"version"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil || in.Version < 1 {
		problem(w, 400, "invalid_request", "The body is {version: the dashboard's current version}")
		return
	}
	ctx, cancel := s.adminStoreContext(store.WithAuditActor(r.Context(), access.Actor), 5*time.Second)
	defer cancel()
	// A kept version was valid when it was saved; the widget bound may
	// have been lowered since, and a restore is a save like any other.
	kept, err := s.store.DashboardVersionByNumber(ctx, access, id, restore)
	if err != nil {
		if errors.Is(err, store.ErrDashboardNotFound) {
			problem(w, 404, "dashboard_not_found", "Dashboard or version not found (the oldest versions are dropped past dashboards.versions_kept)")
			return
		}
		s.dashboardFailure(w, r, err)
		return
	}
	if _, _, reason := decodeDashboardDefinition(kept.Definition, s.current(r).Dashboards.Widgets()); reason != "" {
		problem(w, 422, "invalid_dashboard_definition", "This version can no longer be saved as it is: "+reason)
		return
	}
	d, err := s.store.RestoreDashboard(ctx, access, id, in.Version, restore, telemetry.FromContext(r.Context()).RequestID)
	if err != nil {
		s.dashboardFailure(w, r, err)
		return
	}
	w.Header().Set("ETag", `"`+strconv.FormatInt(d.Version, 10)+`"`)
	adminJSONResponse(w, d)
}
