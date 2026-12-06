package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// The widget library, the dashboards the product maintains and the copy of
// a dashboard, all behind custom_dashboards.
//
// A library widget is a widget kept by itself, private, of a team or of an
// organization. A dashboard links it by ID and keeps only its place and
// size: what it shows is read from the library with the dashboard, so one
// change reaches every dashboard that links it. A shared dashboard shows
// its whole audience the same widgets, so it may link only what was shared
// with that audience: a team's dashboard the team's and its organization's
// library widgets, an organization's dashboard the organization's. A link
// that no longer holds (the widget was removed, or made private) is said
// in the widget's place.
//
// A built-in dashboard is defined here, in the product: it has no row, no
// owner and no versions, it reads with the reader's own permissions like a
// private dashboard, and it changes only with the product. A team makes it
// its own by copying it.

// builtinWidget is shorthand for the definitions below.
type builtinWidget = dashboardWidget

type builtinDashboard struct {
	id, name, description string
	// needs are the features every widget of the dashboard reads.
	needs   []string
	rng     string
	widgets []builtinWidget
}

var builtinDashboards = []builtinDashboard{
	{id: "dbb_traffic", name: "Traffic and errors", description: "Requests, errors and latency of the last 24 hours, by model and by provider.", rng: "24h", widgets: []builtinWidget{
		{ID: "w_requests", Type: dashboardWidgetSingleMetric, Title: "Requests", Source: dashboardSourceUsage, Metric: "requests"},
		{ID: "w_errorrate", Type: dashboardWidgetSingleMetric, Title: "Error rate", Source: dashboardSourceUsage, Metric: "error_rate"},
		{ID: "w_lat95", Type: dashboardWidgetSingleMetric, Title: "Latency, p95", Source: dashboardSourceUsage, Metric: "p95_latency_ms"},
		{ID: "w_bymodel", Type: dashboardWidgetTimeSeries, Title: "Requests by model", Source: dashboardSourceUsage, Metric: "requests", GroupBy: "model", Chart: "line"},
		{ID: "w_errors", Type: dashboardWidgetTimeSeries, Title: "Errors by provider", Source: dashboardSourceUsage, Metric: "errors", GroupBy: "provider", Chart: "bar"},
		{ID: "w_models", Type: dashboardWidgetTable, Title: "Models", Size: "full", Source: dashboardSourceUsage, Metrics: []string{"requests", "errors", "error_rate", "p95_latency_ms", "total_tokens"}, GroupBy: "model", Limit: 20},
	}},
	{id: "dbb_cost", name: "Cost", description: "Spend of the last 30 days: in all, per request, by model and by team.", needs: []string{"usage_valuation"}, rng: "30d", widgets: []builtinWidget{
		{ID: "w_cost", Type: dashboardWidgetSingleMetric, Title: "Cost", Source: dashboardSourceUsage, Metric: "cost_usd"},
		{ID: "w_unpriced", Type: dashboardWidgetSingleMetric, Title: "Unpriced requests", Description: "Requests with no known cost; they are not counted as zero.", Source: dashboardSourceUsage, Metric: "unpriced_requests"},
		{ID: "w_tokens", Type: dashboardWidgetSingleMetric, Title: "Tokens", Source: dashboardSourceUsage, Metric: "total_tokens"},
		{ID: "w_bymodel", Type: dashboardWidgetTimeSeries, Title: "Cost by model", Size: "large", Source: dashboardSourceUsage, Metric: "cost_usd", GroupBy: "model", Chart: "bar"},
		{ID: "w_teams", Type: dashboardWidgetTable, Title: "Teams", Size: "small", Source: dashboardSourceUsage, Metrics: []string{"cost_usd", "requests"}, GroupBy: "team", Limit: 10},
	}},
	{id: "dbb_latency", name: "Latency", description: "How long requests took in the last 24 hours, by model and by provider.", rng: "24h", widgets: []builtinWidget{
		{ID: "w_lat50", Type: dashboardWidgetSingleMetric, Title: "Latency, median", Source: dashboardSourceUsage, Metric: "p50_latency_ms"},
		{ID: "w_lat95", Type: dashboardWidgetSingleMetric, Title: "Latency, p95", Source: dashboardSourceUsage, Metric: "p95_latency_ms"},
		{ID: "w_lat99", Type: dashboardWidgetSingleMetric, Title: "Latency, p99", Source: dashboardSourceUsage, Metric: "p99_latency_ms"},
		{ID: "w_bymodel", Type: dashboardWidgetTimeSeries, Title: "Latency, p95, by model", Source: dashboardSourceUsage, Metric: "p95_latency_ms", GroupBy: "model", Chart: "line"},
		{ID: "w_providers", Type: dashboardWidgetTable, Title: "Providers", Source: dashboardSourceUsage, Metrics: []string{"requests", "p50_latency_ms", "p95_latency_ms", "p99_latency_ms"}, GroupBy: "provider", Limit: 20},
	}},
	{id: "dbb_quality", name: "Quality", description: "Evaluation results of the last 7 days: pass rate, volume and feedback, by evaluation.", needs: []string{"evaluation_metrics", "evaluation_results", "evals"}, rng: "7d", widgets: []builtinWidget{
		{ID: "w_passrate", Type: dashboardWidgetSingleMetric, Title: "Pass rate", Source: dashboardSourceUsage, Metric: "pass_rate"},
		{ID: "w_results", Type: dashboardWidgetSingleMetric, Title: "Evaluation results", Source: dashboardSourceUsage, Metric: "evaluations"},
		{ID: "w_feedback", Type: dashboardWidgetSingleMetric, Title: "Feedback", Source: dashboardSourceUsage, Metric: "feedback_count"},
		{ID: "w_byevaluation", Type: dashboardWidgetTimeSeries, Title: "Pass rate by evaluation", Source: dashboardSourceUsage, Metric: "pass_rate", GroupBy: "evaluation", Chart: "line"},
		{ID: "w_evaluations", Type: dashboardWidgetTable, Title: "Evaluations", Source: dashboardSourceUsage, Metrics: []string{"evaluations", "pass_rate", "mean_score", "judge_cost_usd"}, GroupBy: "evaluation", Limit: 20},
	}},
	{id: "dbb_traces", name: "Traces", description: "Traces of the last 24 hours: volume, failures and duration, by model.", needs: []string{"span_store", traceExplorerFlag}, rng: "24h", widgets: []builtinWidget{
		{ID: "w_traces", Type: dashboardWidgetSingleMetric, Title: "Traces", Source: dashboardSourceTraces, Metric: "count", Scope: "traces"},
		{ID: "w_failed", Type: dashboardWidgetSingleMetric, Title: "Failed traces", Source: dashboardSourceTraces, Metric: "errors", Scope: "traces"},
		{ID: "w_duration", Type: dashboardWidgetSingleMetric, Title: "Duration, mean", Source: dashboardSourceTraces, Metric: "duration", Scope: "traces"},
		{ID: "w_bystatus", Type: dashboardWidgetTimeSeries, Title: "Traces by status", Source: dashboardSourceTraces, Metric: "count", Scope: "traces", GroupBy: "status", Chart: "bar"},
		{ID: "w_bymodel", Type: dashboardWidgetTable, Title: "Duration by model", Source: dashboardSourceTraces, Metric: "duration", Scope: "traces", GroupBy: "model", Limit: 8},
	}},
}

// builtinEpoch is the fixed time a built-in dashboard reports as saved: it
// has no save of its own.
var builtinEpoch = time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)

// builtinDashboardOf builds the built-in dashboard of an ID, when the
// features it reads are on.
func builtinDashboardOf(c *config.Config, id string, withDefinition bool) (store.Dashboard, bool) {
	for _, b := range builtinDashboards {
		if b.id != id {
			continue
		}
		for _, f := range b.needs {
			if !c.Features[f] {
				return store.Dashboard{}, false
			}
		}
		d := store.Dashboard{ID: b.id, Name: b.name, Description: b.description, Owner: "gateway", Visibility: store.DashboardPrivate, Widgets: len(b.widgets),
			Version: 1, CreatedAt: builtinEpoch, UpdatedAt: builtinEpoch, UpdatedBy: "gateway", Builtin: true}
		if withDefinition {
			raw, _ := json.Marshal(dashboardDefinition{Schema: dashboardSchemaVersion, Range: b.rng, Widgets: b.widgets})
			// The canonical form, with every default a saved one has.
			canonical, _, reason := decodeDashboardDefinition(raw, config.DashboardsMaxWidgets)
			if reason != "" {
				return store.Dashboard{}, false
			}
			d.Definition = canonical
		}
		return d, true
	}
	return store.Dashboard{}, false
}

// builtinDashboardList lists the built-in dashboards this gateway offers.
func builtinDashboardList(c *config.Config) []store.Dashboard {
	out := []store.Dashboard{}
	for _, b := range builtinDashboards {
		if d, ok := builtinDashboardOf(c, b.id, false); ok {
			out = append(out, d)
		}
	}
	return out
}

// anyDashboardPathID reads the ID of a stored or a built-in dashboard.
func anyDashboardPathID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !dashboardIDPattern.MatchString(id) && !dashboardBuiltinIDPattern.MatchString(id) {
		problem(w, 400, "invalid_id", "Invalid dashboard ID")
		return "", false
	}
	return id, true
}

// readableDashboard reads a dashboard the session sees: a built-in one, or
// a stored one. It answers the failure itself.
func (s *Server) readableDashboard(ctx context.Context, w http.ResponseWriter, r *http.Request, access store.DashboardAccess, id string) (store.Dashboard, bool) {
	if dashboardBuiltinIDPattern.MatchString(id) {
		d, ok := builtinDashboardOf(s.current(r), id, true)
		if !ok {
			problem(w, 404, "dashboard_not_found", "Dashboard not found")
		}
		return d, ok
	}
	d, err := s.store.DashboardByID(ctx, access, id)
	if err != nil {
		s.dashboardFailure(w, r, err)
		return d, false
	}
	return d, true
}

// libraryLinks lists the library widgets a definition links.
func libraryLinks(def dashboardDefinition) []string {
	ids := []string{}
	for _, w := range def.Widgets {
		if w.Library != "" && !slices.Contains(ids, w.Library) {
			ids = append(ids, w.Library)
		}
	}
	return ids
}

// linkedWidgets reads the library widgets a definition links as the
// dashboard's audience reads them: the owner's own view of the library
// for a private dashboard; for a shared one, what was shared with its
// whole audience (see the top of this file) and the reader sees.
func (s *Server) linkedWidgets(ctx context.Context, access store.DashboardAccess, def dashboardDefinition, scope dashboardScope) (map[string]store.LibraryWidget, error) {
	ids := libraryLinks(def)
	if len(ids) == 0 {
		return nil, nil
	}
	// What the reader itself sees of the library, with what it may do to
	// each. A member of the audience sees everything shared with the whole
	// audience; someone who reads the dashboard only as its author, after
	// leaving the team or the organization, sees none of it.
	own, err := s.store.LibraryWidgetsByIDs(ctx, access, ids)
	if err != nil || scope.Visibility == store.DashboardPrivate {
		return own, err
	}
	team := ""
	if scope.Visibility == store.DashboardTeam {
		team = scope.Team
	}
	shared, err := s.store.SharedLibraryWidgets(ctx, ids, team, scope.Organization)
	if err != nil {
		return nil, err
	}
	for id := range own {
		if _, ok := shared[id]; !ok {
			delete(own, id)
		}
	}
	return own, nil
}

// linkedContent is the widget a link shows: the library's content with the
// link's own id and size.
func linkedContent(link dashboardWidget, entry store.LibraryWidget) (dashboardWidget, bool) {
	var content dashboardWidget
	if json.Unmarshal(entry.Definition, &content) != nil {
		return content, false
	}
	content.ID, content.Library = link.ID, link.Library
	if link.Size != "" {
		content.Size = link.Size
	}
	return content, true
}

// checkLibraryLinks refuses a save whose links its audience could not
// read. The team's organization is the one it is in now, which is where
// the save records the dashboard.
func (s *Server) checkLibraryLinks(ctx context.Context, w http.ResponseWriter, r *http.Request, access store.DashboardAccess, in store.DashboardInput) bool {
	var def dashboardDefinition
	if json.Unmarshal(in.Definition, &def) != nil {
		return true
	}
	ids := libraryLinks(def)
	if len(ids) == 0 {
		return true
	}
	scope := dashboardScope{Visibility: in.Visibility, Team: in.Team, Organization: in.Organization}
	if in.Visibility == store.DashboardTeam && access.Organizations {
		org, err := s.store.TeamOrganization(ctx, in.Team)
		if err != nil {
			s.dashboardFailure(w, r, err)
			return false
		}
		scope.Organization = org
	}
	found, err := s.linkedWidgets(ctx, access, def, scope)
	if err != nil {
		s.dashboardFailure(w, r, err)
		return false
	}
	for i, widget := range def.Widgets {
		if widget.Library == "" {
			continue
		}
		if _, ok := found[widget.Library]; !ok {
			problem(w, 422, "invalid_dashboard_definition", "widget "+strconv.Itoa(i+1)+": the library widget does not exist or is not shared with this dashboard's whole audience (a team's dashboard links the team's and its organization's library widgets, an organization's dashboard the organization's)")
			return false
		}
	}
	return true
}

func (s *Server) dashboardLibraryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/dashboard-widgets", s.libraryList)
	mux.HandleFunc("POST /api/admin/dashboard-widgets", s.libraryCreate)
	mux.HandleFunc("GET /api/admin/dashboard-widgets/{widget}", s.libraryGet)
	mux.HandleFunc("PUT /api/admin/dashboard-widgets/{widget}", s.libraryUpdate)
	mux.HandleFunc("DELETE /api/admin/dashboard-widgets/{widget}", s.libraryDelete)
	mux.HandleFunc("POST /api/admin/dashboards/{id}/copy", s.dashboardCopy)
}

func (s *Server) libraryFailure(w http.ResponseWriter, r *http.Request, e error) {
	switch {
	case errors.Is(e, store.ErrLibraryWidgetNotFound):
		problem(w, 404, "library_widget_not_found", "Library widget not found")
	case errors.Is(e, store.ErrDashboardCapacity):
		problem(w, 409, "library_capacity", "Widget library capacity reached (dashboards.library_per_owner, dashboards.library_total)")
	default:
		s.dashboardFailure(w, r, e)
	}
}

func libraryPathID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("widget")
	if !dashboardLibraryIDPattern.MatchString(id) {
		problem(w, 400, "invalid_id", "Invalid library widget ID")
		return "", false
	}
	return id, true
}

// libraryBody reads {visibility, team?, organization?, widget[, version]}:
// the widget is what it shows, without an id, a size or a link; its title
// is the library widget's name.
func libraryBody(w http.ResponseWriter, r *http.Request, update bool) (store.DashboardInput, int64, bool) {
	in := store.DashboardInput{}
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "The widget library takes no query parameters on write")
		return in, 0, false
	}
	raw, ok := readAdminJSONObject(w, r, 64<<10)
	if !ok {
		return in, 0, false
	}
	var body struct {
		Visibility   string          `json:"visibility"`
		Team         *string         `json:"team"`
		Organization *string         `json:"organization"`
		Widget       dashboardWidget `json:"widget"`
		Version      *int64          `json:"version"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&body) != nil || update == (body.Version == nil) || update && *body.Version < 1 {
		problem(w, 400, "invalid_request", "Library widget fields are visibility, team, organization, widget and, to update, a positive version")
		return in, 0, false
	}
	var valid bool
	if in.Visibility, in.Team, in.Organization, valid = dashboardPlacement(body.Visibility, body.Team, body.Organization); !valid {
		problem(w, 422, "invalid_dashboard", "visibility is private, team (with team) or organization (with organization)")
		return in, 0, false
	}
	if body.Widget.ID != "" || body.Widget.Library != "" || body.Widget.Size != "" {
		problem(w, 422, "invalid_dashboard_definition", "a library widget has no id, size or link of its own: a dashboard that links it gives it those")
		return in, 0, false
	}
	if reason := validateWidgetContent(&body.Widget); reason != "" {
		problem(w, 422, "invalid_dashboard_definition", reason)
		return in, 0, false
	}
	// The size is the dashboard's to choose.
	body.Widget.Size = ""
	definition, err := json.Marshal(body.Widget)
	if err != nil || len(definition) > store.MaxLibraryWidgetBytes || utf8.RuneCountInString(body.Widget.Title) > 120 {
		problem(w, 422, "invalid_dashboard_definition", "a library widget exceeds 32768 bytes")
		return in, 0, false
	}
	in.Name, in.Definition = body.Widget.Title, definition
	version := int64(0)
	if body.Version != nil {
		version = *body.Version
	}
	return in, version, true
}

func (s *Server) libraryList(w http.ResponseWriter, r *http.Request) {
	access, _, ok := s.dashboardsReady(w, r, false)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	items, truncated, err := s.store.LibraryWidgets(ctx, access)
	if err != nil {
		s.libraryFailure(w, r, err)
		return
	}
	d := s.current(r).Dashboards
	adminJSONResponse(w, map[string]any{"items": items, "truncated": truncated, "own_limit": d.LibraryOwnerLimit(), "total_limit": d.LibraryTotalLimit()})
}

func (s *Server) libraryGet(w http.ResponseWriter, r *http.Request) {
	access, _, ok := s.dashboardsReady(w, r, false)
	if !ok {
		return
	}
	id, ok := libraryPathID(w, r)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	entry, err := s.store.LibraryWidgetByID(ctx, access, id)
	if err != nil {
		s.libraryFailure(w, r, err)
		return
	}
	adminJSONResponse(w, entry)
}

func (s *Server) libraryCreate(w http.ResponseWriter, r *http.Request) {
	access, _, ok := s.dashboardsReady(w, r, true)
	if !ok {
		return
	}
	in, _, ok := libraryBody(w, r, false)
	if !ok {
		return
	}
	d := s.current(r).Dashboards
	ctx, cancel := s.adminStoreContext(store.WithAuditActor(r.Context(), access.Actor), 5*time.Second)
	defer cancel()
	entry, err := s.store.CreateLibraryWidget(ctx, access, in, d.LibraryOwnerLimit(), d.LibraryTotalLimit(), telemetry.FromContext(r.Context()).RequestID)
	if err != nil {
		s.libraryFailure(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(entry)
}

func (s *Server) libraryUpdate(w http.ResponseWriter, r *http.Request) {
	access, _, ok := s.dashboardsReady(w, r, true)
	if !ok {
		return
	}
	id, ok := libraryPathID(w, r)
	if !ok {
		return
	}
	in, version, ok := libraryBody(w, r, true)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(store.WithAuditActor(r.Context(), access.Actor), 5*time.Second)
	defer cancel()
	entry, err := s.store.UpdateLibraryWidget(ctx, access, id, version, in, telemetry.FromContext(r.Context()).RequestID)
	if err != nil {
		s.libraryFailure(w, r, err)
		return
	}
	adminJSONResponse(w, entry)
}

func (s *Server) libraryDelete(w http.ResponseWriter, r *http.Request) {
	access, _, ok := s.dashboardsReady(w, r, true)
	if !ok {
		return
	}
	id, ok := libraryPathID(w, r)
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
	if err = s.store.DeleteLibraryWidget(ctx, access, id, version, telemetry.FromContext(r.Context()).RequestID); err != nil {
		s.libraryFailure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// dashboardCopy makes a new dashboard from one the session sees, a
// built-in one included: {name, description?, visibility?, team?,
// organization?}. The copy is the caller's, placed where the body says,
// and starts its own versions.
func (s *Server) dashboardCopy(w http.ResponseWriter, r *http.Request) {
	access, _, ok := s.dashboardsReady(w, r, true)
	if !ok {
		return
	}
	id, ok := anyDashboardPathID(w, r)
	if !ok {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 8<<10)
	if !ok {
		return
	}
	var body struct {
		Name         string  `json:"name"`
		Description  *string `json:"description"`
		Visibility   string  `json:"visibility"`
		Team         *string `json:"team"`
		Organization *string `json:"organization"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&body) != nil {
		problem(w, 400, "invalid_request", "Copy fields are name, description, visibility, team and organization")
		return
	}
	ctx, cancel := s.adminStoreContext(store.WithAuditActor(r.Context(), access.Actor), 5*time.Second)
	defer cancel()
	source, ok := s.readableDashboard(ctx, w, r, access, id)
	if !ok {
		return
	}
	in := store.DashboardInput{Name: strings.TrimSpace(body.Name), Description: source.Description, Definition: source.Definition, Widgets: source.Widgets}
	if body.Description != nil {
		in.Description = *body.Description
	}
	var valid bool
	in.Visibility, in.Team, in.Organization, valid = dashboardPlacement(body.Visibility, body.Team, body.Organization)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 120 || !displayText(in.Name, 480) || utf8.RuneCountInString(in.Description) > 500 || !utf8.ValidString(in.Description) || strings.ContainsRune(in.Description, 0) || !valid {
		problem(w, 422, "invalid_dashboard", "name is 1-120 printable characters, description at most 500, and visibility private, team (with team) or organization (with organization)")
		return
	}
	// A link is kept where the copy's audience reads its library widget;
	// where only the source's does, the copy takes the widget itself; a
	// link that no longer holds on the source is left out, as it shows
	// nothing there.
	var def dashboardDefinition
	if json.Unmarshal(source.Definition, &def) != nil {
		s.fail(w, r, 500, "internal_error", "The dashboard cannot be read", errDashboardDefinition)
		return
	}
	if len(libraryLinks(def)) > 0 {
		target := dashboardScope{Visibility: in.Visibility, Team: in.Team, Organization: in.Organization}
		if in.Visibility == store.DashboardTeam && access.Organizations {
			org, err := s.store.TeamOrganization(ctx, in.Team)
			if err != nil {
				s.dashboardFailure(w, r, err)
				return
			}
			target.Organization = org
		}
		there, err := s.linkedWidgets(ctx, access, def, target)
		if err != nil {
			s.dashboardFailure(w, r, err)
			return
		}
		here, err := s.linkedWidgets(ctx, access, def, dashboardScope{Visibility: source.Visibility, Team: source.Team, Organization: source.Organization})
		if err != nil {
			s.dashboardFailure(w, r, err)
			return
		}
		kept := def.Widgets[:0]
		for _, widget := range def.Widgets {
			if widget.Library != "" {
				if _, ok := there[widget.Library]; !ok {
					entry, ok := here[widget.Library]
					if !ok {
						continue
					}
					content, ok := linkedContent(widget, entry)
					if !ok {
						continue
					}
					content.Library = ""
					widget = content
				}
			}
			kept = append(kept, widget)
		}
		def.Widgets = kept
	}
	raw, _ = json.Marshal(def)
	// The widget bound in effect applies to a copy as to any save.
	canonical, widgets, reason := decodeDashboardDefinition(raw, s.current(r).Dashboards.Widgets())
	if reason != "" {
		problem(w, 422, "invalid_dashboard_definition", reason)
		return
	}
	in.Definition, in.Widgets = canonical, widgets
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
