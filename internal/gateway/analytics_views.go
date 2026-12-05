package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Saved analytics views. A view is a typed, versioned definition
// of analytics filters, a time range and up to eight dashboard widgets. It
// stores no usage data: loading a view runs the ordinary analytics report
// with the reader's own live authorization, so a shared view never widens
// what a reader may see. Ownership, sharing and the per-owner bound live in
// the store; this file owns the schema.

var analyticsViewIDPattern = lazyregexp.New(`^av_[a-f0-9]{24}$`)

const analyticsViewSchemaVersion = 1

// MaxAnalyticsViewWidgets bounds one dashboard.
const MaxAnalyticsViewWidgets = 8

type analyticsViewFilters struct {
	Range        string `json:"range"`
	From         string `json:"from,omitempty"`
	To           string `json:"to,omitempty"`
	Principal    string `json:"principal,omitempty"`
	Model        string `json:"model,omitempty"`
	Team         string `json:"team,omitempty"`
	Provider     string `json:"provider,omitempty"`
	KeyID        string `json:"key_id,omitempty"`
	Operation    string `json:"operation,omitempty"`
	EndUser      string `json:"end_user,omitempty"`
	Tags         string `json:"tags,omitempty"`
	TagDimension string `json:"tag_dimension,omitempty"`
}

type analyticsViewWidget struct {
	Title   string `json:"title"`
	Measure string `json:"measure"`
	GroupBy string `json:"group_by"`
	Chart   string `json:"chart"`
	Limit   int    `json:"limit,omitempty"`
}

type analyticsViewDefinition struct {
	Schema  int                   `json:"schema"`
	Filters analyticsViewFilters  `json:"filters"`
	Widgets []analyticsViewWidget `json:"widgets"`
}

var (
	analyticsViewRanges   = map[string]bool{"15m": true, "1h": true, "24h": true, "7d": true, "30d": true, "90d": true, "custom": true}
	analyticsViewMeasures = map[string]bool{"requests": true, "tokens": true, "error_rate": true, "latency": true}
	analyticsViewGroups   = map[string]bool{"time": true, "model": true, "provider": true, "team": true, "principal": true, "key": true, "operation": true}
	analyticsViewCharts   = map[string]bool{"line": true, "bar": true, "table": true}
	analyticsViewTagToken = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
)

func printableText(v string, maxBytes int) bool {
	if len(v) > maxBytes || !utf8.ValidString(v) {
		return false
	}
	for _, c := range v {
		if unicode.IsControl(c) {
			return false
		}
	}
	return true
}

// displayText is printableText without format characters (bidi overrides,
// zero-width), which allow display spoofing in names shown to a team.
func displayText(v string, maxBytes int) bool {
	if !printableText(v, maxBytes) {
		return false
	}
	for _, c := range v {
		if unicode.Is(unicode.Cf, c) {
			return false
		}
	}
	return true
}

// decodeAnalyticsViewDefinition strictly decodes and validates a definition
// and returns its canonical JSON.
func decodeAnalyticsViewDefinition(raw json.RawMessage) (json.RawMessage, string) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	var def analyticsViewDefinition
	if d.Decode(&def) != nil {
		return nil, "definition must match the view schema (schema, filters, widgets) without unknown fields"
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, "definition must be a single JSON object"
	}
	if def.Schema != analyticsViewSchemaVersion {
		return nil, "definition.schema must be 1"
	}
	f := def.Filters
	if !analyticsViewRanges[f.Range] {
		return nil, "filters.range must be 15m, 1h, 24h, 7d, 30d, 90d or custom"
	}
	if f.Range == "custom" {
		from, e1 := time.Parse(time.RFC3339, f.From)
		to, e2 := time.Parse(time.RFC3339, f.To)
		if e1 != nil || e2 != nil || !from.Before(to) || to.Sub(from) > 90*24*time.Hour {
			return nil, "a custom range needs RFC 3339 from < to within 90 days"
		}
	} else if f.From != "" || f.To != "" {
		return nil, "filters.from and filters.to apply only to a custom range"
	}
	for _, v := range []string{f.Principal, f.Model, f.Team, f.Provider, f.KeyID, f.Operation} {
		if !printableText(v, 256) {
			return nil, "exact filters are at most 256 bytes without control characters"
		}
	}
	if f.EndUser != "" && (utf8.RuneCountInString(f.EndUser) > 128 || !printableText(f.EndUser, 512)) {
		return nil, "filters.end_user is at most 128 printable characters"
	}
	if !printableText(f.Tags, 1024) {
		return nil, "filters.tags is at most 1024 bytes without control characters"
	}
	if f.TagDimension != "" && !analyticsViewTagToken.MatchString(f.TagDimension) {
		return nil, "filters.tag_dimension must be an exact tag key"
	}
	if len(def.Widgets) < 1 || len(def.Widgets) > MaxAnalyticsViewWidgets {
		return nil, "a view has 1 to 8 widgets"
	}
	for i := range def.Widgets {
		w := &def.Widgets[i]
		w.Title = strings.TrimSpace(w.Title)
		if w.Title == "" || utf8.RuneCountInString(w.Title) > 80 || !displayText(w.Title, 320) {
			return nil, "widget titles are 1 to 80 printable characters"
		}
		if !analyticsViewMeasures[w.Measure] || !analyticsViewGroups[w.GroupBy] || !analyticsViewCharts[w.Chart] {
			return nil, "widget measure, group_by or chart is not supported"
		}
		// A time series is drawn as a line; a dimension as bars or a table.
		if (w.GroupBy == "time") != (w.Chart == "line") {
			return nil, "group_by time uses chart line; other groupings use bar or table"
		}
		if w.GroupBy == "time" && w.Limit != 0 {
			return nil, "limit applies only to dimension widgets"
		}
		if w.GroupBy != "time" {
			if w.Limit == 0 {
				w.Limit = 10
			}
			if w.Limit < 1 || w.Limit > 20 {
				return nil, "widget limit is 1 to 20 groups"
			}
		}
	}
	out, err := json.Marshal(def)
	if err != nil || len(out) > store.MaxAnalyticsViewDefinitionBytes {
		return nil, "definition exceeds 16384 bytes"
	}
	return out, ""
}

func (s *Server) registerAnalyticsViewRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/analytics/views", s.analyticsViewList)
	mux.HandleFunc("POST /api/admin/analytics/views", s.analyticsViewCreate)
	mux.HandleFunc("GET /api/admin/analytics/views/{id}", s.analyticsViewGet)
	mux.HandleFunc("PUT /api/admin/analytics/views/{id}", s.analyticsViewUpdate)
	mux.HandleFunc("DELETE /api/admin/analytics/views/{id}", s.analyticsViewDelete)
}

func (s *Server) analyticsViewsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	w.Header().Set("Cache-Control", "private, no-store")
	if !s.requireSession(w, r, write) {
		return false
	}
	c := s.current(r)
	if !c.Features["usage_analytics"] || !c.Features["analytics_saved_views"] {
		problem(w, 404, "feature_disabled", "Saved analytics views are disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Saved analytics views unavailable", errNoStorage)
		return false
	}
	// With team plans, a scoped session's teams were narrowed to plans that
	// include usage analytics; shares follow the same ceiling.
	if session, ok := r.Context().Value(adminSessionContextKey{}).(adminSession); ok && c.Features["feature_plan_entitlements"] && corekit.ScopedConsoleRole(session.Role) {
		*r = *r.WithContext(store.WithAnalyticsViewTeamCeiling(r.Context(), session.TeamIDs))
	}
	return true
}

func (s *Server) analyticsViewFailure(w http.ResponseWriter, r *http.Request, e error) {
	switch {
	case errors.Is(e, store.ErrAnalyticsViewNotFound):
		problem(w, 404, "view_not_found", "Analytics view not found")
	case errors.Is(e, store.ErrTeamForbidden):
		problem(w, 403, "role_forbidden", "Only the owner edits a view, a share targets one of your active teams, and only the owner or a global admin deletes")
	case errors.Is(e, store.ErrConflict):
		problem(w, 409, "version_conflict", "The view changed; reload it before saving")
	case errors.Is(e, store.ErrAnalyticsViewCapacity):
		problem(w, 409, "view_capacity", "Saved view capacity reached (50 per owner, 10000 in total)")
	default:
		s.fail(w, r, 503, "storage_unavailable", "Saved analytics views temporarily unavailable", e)
	}
}

// analyticsViewBody reads {name, description?, team?, definition[, version]}.
func analyticsViewBody(w http.ResponseWriter, r *http.Request, update bool) (store.AnalyticsViewInput, int64, bool) {
	in := store.AnalyticsViewInput{}
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "Saved views take no query parameters on write")
		return in, 0, false
	}
	raw, ok := readAdminJSONObject(w, r, 32<<10)
	if !ok {
		return in, 0, false
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	var version int64 = -1
	var team *string
	for name, value := range fields {
		var err error
		switch name {
		case "name":
			err = json.Unmarshal(value, &in.Name)
		case "description":
			err = json.Unmarshal(value, &in.Description)
		case "team":
			err = json.Unmarshal(value, &team)
		case "definition":
			in.Definition = value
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
			problem(w, 400, "invalid_request", "View fields are name, description, team, definition and, to update, version")
			return in, 0, false
		}
	}
	if update && version < 1 {
		problem(w, 400, "invalid_request", "A positive view version is required to update")
		return in, 0, false
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 120 || !displayText(in.Name, 480) || utf8.RuneCountInString(in.Description) > 500 || !utf8.ValidString(in.Description) || strings.ContainsRune(in.Description, 0) {
		problem(w, 422, "invalid_view", "name is 1-120 printable characters and description at most 500 characters")
		return in, 0, false
	}
	if team != nil {
		in.Team = *team
		if in.Team == "" || !printableText(in.Team, 256) {
			problem(w, 422, "invalid_view", "team is a team ID, or null for a private view")
			return in, 0, false
		}
	}
	if in.Definition == nil {
		problem(w, 422, "invalid_view", "definition is required")
		return in, 0, false
	}
	definition, reason := decodeAnalyticsViewDefinition(in.Definition)
	if reason != "" {
		problem(w, 422, "invalid_view_definition", reason)
		return in, 0, false
	}
	in.Definition = definition
	return in, version, true
}

func analyticsViewPathID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !analyticsViewIDPattern.MatchString(id) {
		problem(w, 400, "invalid_id", "Invalid analytics view ID")
		return "", false
	}
	return id, true
}

func (s *Server) analyticsViewList(w http.ResponseWriter, r *http.Request) {
	if !s.analyticsViewsReady(w, r, false) {
		return
	}
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "The view list takes no query parameters")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	page, err := s.store.AnalyticsViews(ctx)
	if err != nil {
		s.analyticsViewFailure(w, r, err)
		return
	}
	adminJSONResponse(w, page)
}

func (s *Server) analyticsViewGet(w http.ResponseWriter, r *http.Request) {
	if !s.analyticsViewsReady(w, r, false) {
		return
	}
	id, ok := analyticsViewPathID(w, r)
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "A view read takes no query parameters")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, err := s.store.AnalyticsView(ctx, id)
	if err != nil {
		s.analyticsViewFailure(w, r, err)
		return
	}
	adminJSONResponse(w, v)
}

func (s *Server) analyticsViewCreate(w http.ResponseWriter, r *http.Request) {
	if !s.analyticsViewsReady(w, r, true) {
		return
	}
	in, _, ok := analyticsViewBody(w, r, false)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, err := s.store.CreateAnalyticsView(ctx, in, telemetry.FromContext(r.Context()).RequestID)
	if err != nil {
		s.analyticsViewFailure(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	adminJSONResponse(w, v)
}

func (s *Server) analyticsViewUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.analyticsViewsReady(w, r, true) {
		return
	}
	id, ok := analyticsViewPathID(w, r)
	if !ok {
		return
	}
	in, version, ok := analyticsViewBody(w, r, true)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, err := s.store.UpdateAnalyticsView(ctx, id, version, in, telemetry.FromContext(r.Context()).RequestID)
	if err != nil {
		s.analyticsViewFailure(w, r, err)
		return
	}
	adminJSONResponse(w, v)
}

func (s *Server) analyticsViewDelete(w http.ResponseWriter, r *http.Request) {
	if !s.analyticsViewsReady(w, r, true) {
		return
	}
	id, ok := analyticsViewPathID(w, r)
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
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err = s.store.DeleteAnalyticsView(ctx, id, version, telemetry.FromContext(r.Context()).RequestID); err != nil {
		s.analyticsViewFailure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
