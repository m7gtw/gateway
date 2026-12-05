package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Saved views (trace_query). A view is a named query of the
// trace explorer or the request log with its columns, sort, lens and time
// range, kept private, for a team or for an organization. It stores no
// telemetry: opening a view runs its query with the reader's own live
// authorization, so a shared view never shows a reader more than the
// screen would. Who may keep, share and manage views follows three
// permissions of the roles (saved_views:read, saved_views:save,
// saved_views:share); the store applies the resulting scope in each
// statement. This file owns the definition's schema.

const (
	permSavedViewsRead  = "saved_views:read"
	permSavedViewsSave  = "saved_views:save"
	permSavedViewsShare = "saved_views:share"
)

var savedViewIDPattern = lazyregexp.New(`^sv_[a-f0-9]{24}$`)

const (
	savedViewSchemaVersion = 1
	maxSavedViewColumns    = 40
	maxSavedViewFacets     = 12
	maxSavedViewFilters    = 16
)

// savedViewDefinition is what a view restores on its screen.
type savedViewDefinition struct {
	Schema int `json:"schema"`
	// Scope is what the query selects: traces or spans (the trace
	// explorer), or logs (the request log).
	Scope string `json:"scope"`
	Query string `json:"query"`
	// Range is a preset (15m, 1h, 6h, 24h, 7d, 30d) or custom with From
	// and To.
	Range string `json:"range"`
	From  string `json:"from,omitempty"`
	To    string `json:"to,omitempty"`
	// Lens is the explorer's lens: overview, evaluations or feedback.
	Lens    string         `json:"lens,omitempty"`
	Columns []string       `json:"columns,omitempty"`
	Sort    *savedViewSort `json:"sort,omitempty"`
	// Facets are the extra facets the rail counts.
	Facets []string `json:"facets,omitempty"`
	// Filters are a screen's own filters outside the query (the request
	// log's form), by name.
	Filters map[string]string `json:"filters,omitempty"`
	Chart   *savedViewChart   `json:"chart,omitempty"`
	// Internal lists the gateway's own calls (judges, helpers) in the
	// trace explorer, which leaves them out by default.
	Internal bool `json:"internal,omitempty"`
}

type savedViewSort struct {
	Field string `json:"field"`
	Order string `json:"order"`
}

type savedViewChart struct {
	Metric string `json:"metric"`
	By     string `json:"by"`
	Form   string `json:"form,omitempty"`
}

var (
	savedViewRanges = map[string]bool{"15m": true, "1h": true, "6h": true, "24h": true, "7d": true, "30d": true, "custom": true}
	savedViewToken  = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.:<>-]{0,127}$`)
)

// savedViewSurface is the screen a scope belongs to.
func savedViewSurface(scope string) string {
	if scope == querylang.ScopeLogs {
		return store.SavedViewSurfaceLogs
	}
	return store.SavedViewSurfaceTraces
}

// decodeSavedViewDefinition validates a definition and returns its
// canonical JSON, or the reason it was refused. The query must be one the
// language reads; whether a given reader may use each of its fields is
// decided when the reader runs it.
func decodeSavedViewDefinition(raw json.RawMessage) (json.RawMessage, string, string) {
	var d savedViewDefinition
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&d) != nil || dec.More() {
		return nil, "", "definition fields are schema, scope, query, range, from, to, lens, columns, sort, facets, filters, chart and internal"
	}
	if d.Schema != savedViewSchemaVersion {
		return nil, "", "definition.schema must be 1"
	}
	if d.Scope != querylang.ScopeTraces && d.Scope != querylang.ScopeSpans && d.Scope != querylang.ScopeLogs {
		return nil, "", "definition.scope must be traces, spans or logs"
	}
	if d.Internal && d.Scope == querylang.ScopeLogs {
		return nil, "", "definition.internal is a trace explorer setting (scope traces or spans)"
	}
	if !utf8.ValidString(d.Query) || len(d.Query) > querylang.MaxBytes {
		return nil, "", "definition.query is too long"
	}
	e, err := querylang.Parse(d.Query, querylang.Options{Scope: d.Scope, Vis: querylang.Everything})
	if err != nil {
		return nil, "", "definition.query: " + err.Error()
	}
	_ = e
	if !savedViewRanges[d.Range] {
		return nil, "", "definition.range must be 15m, 1h, 6h, 24h, 7d, 30d or custom"
	}
	if d.Range == "custom" {
		from, e1 := time.Parse(time.RFC3339, d.From)
		to, e2 := time.Parse(time.RFC3339, d.To)
		if e1 != nil || e2 != nil || !from.Before(to) || to.Sub(from) > explorerMaxRange {
			return nil, "", "a custom range takes RFC 3339 from and to, at most 92 days apart"
		}
	} else if d.From != "" || d.To != "" {
		return nil, "", "from and to belong to a custom range"
	}
	switch {
	case d.Scope == querylang.ScopeLogs && d.Lens != "":
		return nil, "", "definition.lens belongs to the trace explorer"
	case d.Lens != "" && d.Lens != "overview" && d.Lens != "evaluations" && d.Lens != "feedback":
		return nil, "", "definition.lens must be overview, evaluations or feedback"
	}
	if len(d.Columns) > maxSavedViewColumns || len(d.Facets) > maxSavedViewFacets || len(d.Filters) > maxSavedViewFilters {
		return nil, "", "a view keeps at most 40 columns, 12 facets and 16 filters"
	}
	for _, list := range [][]string{d.Columns, d.Facets} {
		seen := map[string]bool{}
		for _, v := range list {
			if !savedViewToken.MatchString(v) || seen[v] {
				return nil, "", "columns and facets are distinct names of at most 128 characters"
			}
			seen[v] = true
		}
	}
	for name, value := range d.Filters {
		if !savedViewToken.MatchString(name) || !printableText(value, 256) {
			return nil, "", "filters are named values of at most 256 printable bytes"
		}
	}
	if d.Sort != nil && (!savedViewToken.MatchString(d.Sort.Field) || d.Sort.Order != "asc" && d.Sort.Order != "desc") {
		return nil, "", "definition.sort takes a field and an order of asc or desc"
	}
	if c := d.Chart; c != nil && (!savedViewToken.MatchString(c.Metric) || c.By != "" && !savedViewToken.MatchString(c.By) || c.Form != "" && !savedViewToken.MatchString(c.Form)) {
		return nil, "", "definition.chart takes a metric, a breakdown and a form"
	}
	out, err := json.Marshal(d)
	if err != nil || len(out) > store.MaxSavedViewDefinitionBytes {
		return nil, "", "definition exceeds 16384 bytes"
	}
	return out, savedViewSurface(d.Scope), ""
}

func (s *Server) savedViewRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/views", s.savedViewList)
	mux.HandleFunc("POST /api/admin/views", s.savedViewCreate)
	mux.HandleFunc("PUT /api/admin/views/default", s.savedViewDefault)
	mux.HandleFunc("GET /api/admin/views/{id}", s.savedViewGet)
	mux.HandleFunc("PUT /api/admin/views/{id}", s.savedViewUpdate)
	mux.HandleFunc("DELETE /api/admin/views/{id}", s.savedViewDelete)
}

// savedViewAccessOf turns the session's effective permissions and live
// memberships into what it may do with saved views. Reading names shared
// views of the session's teams (every team for a gateway-wide role);
// keeping views takes an identity that names its owner (the shared viewer
// token and a scoped credential name nobody; the bootstrap administrator
// keeps its own views, as it does saved analytics views);
// sharing reaches the teams the session administers and, for an
// organization admin, its organization.
func savedViewAccessOf(c *config.Config, session adminSession) store.SavedViewAccess {
	perms := effectiveConsolePermissions(session)
	a := store.SavedViewAccess{Actor: corekit.ConsoleActor(session), Teams: []string{}, ShareTeams: []string{}, Organizations: c.Features["organizations"],
		PerOwner: c.TraceQuery.ViewsPerOwner(), Total: c.TraceQuery.ViewsTotal()}
	if !perms[permSavedViewsRead] {
		// Nothing is visible but what the caller could not have made.
		a.Actor = ""
		return a
	}
	global := corekit.ConsoleRoleGlobal(session.Role)
	a.All = global
	if !global {
		a.Teams = append(a.Teams, session.TeamIDs...)
	}
	a.Save = perms[permSavedViewsSave] && a.Actor != "bootstrap_viewer" && session.CredentialID == ""
	if a.Save && perms[permSavedViewsShare] {
		a.ShareAll = global
		a.ShareTeams = corekit.KeyAdminTeams(c, session)
		if a.Organizations {
			a.ShareOrganization = session.OrganizationID
		}
	}
	return a
}

func (s *Server) savedViewsReady(w http.ResponseWriter, r *http.Request, write bool) (store.SavedViewAccess, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !s.requireSession(w, r, write) {
		return store.SavedViewAccess{}, false
	}
	c := s.current(r)
	if !c.Features[corekit.TraceQueryFlag] {
		problem(w, 404, "feature_disabled", "Saved views are disabled")
		return store.SavedViewAccess{}, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Saved views unavailable", errNoStorage)
		return store.SavedViewAccess{}, false
	}
	// The session of the request context carries the teams a plan left.
	session, _ := s.readSession(r)
	if scoped, ok := r.Context().Value(adminSessionContextKey{}).(adminSession); ok {
		session = scoped
	}
	return savedViewAccessOf(c, session), true
}

func (s *Server) savedViewFailure(w http.ResponseWriter, r *http.Request, e error) {
	switch {
	case errors.Is(e, store.ErrSavedViewNotFound):
		problem(w, 404, "view_not_found", "Saved view not found")
	case errors.Is(e, store.ErrSavedViewForbidden):
		problem(w, 403, "role_forbidden", "A private view is edited by its owner; sharing with a team or an organization, and editing what is shared, takes saved_views:share for that team or organization")
	case errors.Is(e, store.ErrConflict):
		problem(w, 409, "version_conflict", "The view changed; reload it before saving")
	case errors.Is(e, store.ErrSavedViewCapacity):
		problem(w, 409, "view_capacity", "Saved view capacity reached (trace_query.saved_views_per_owner, trace_query.saved_views_total)")
	default:
		s.fail(w, r, 503, "storage_unavailable", "Saved views temporarily unavailable", e)
	}
}

// savedViewBody reads {name, description?, visibility, team?,
// organization?, shared_default?, definition[, version]}.
func savedViewBody(w http.ResponseWriter, r *http.Request, update bool) (store.SavedViewInput, int64, bool) {
	in := store.SavedViewInput{Visibility: store.SavedViewPrivate}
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
		case "shared_default":
			err = json.Unmarshal(value, &in.SharedDefault)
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
			problem(w, 400, "invalid_request", "View fields are name, description, visibility, team, organization, shared_default, definition and, to update, version")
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
	}
	if organization != nil {
		in.Organization = *organization
	}
	valid := false
	switch in.Visibility {
	case store.SavedViewPrivate:
		valid = in.Team == "" && in.Organization == ""
	case store.SavedViewTeam:
		valid = in.Team != "" && printableText(in.Team, 256) && in.Organization == ""
	case store.SavedViewOrganization:
		valid = in.Organization != "" && printableText(in.Organization, 256) && in.Team == ""
	}
	if in.SharedDefault && in.Visibility == store.SavedViewPrivate {
		valid = false
	}
	if !valid {
		problem(w, 422, "invalid_view", "visibility is private, team (with team) or organization (with organization); shared_default belongs to a team's or an organization's view")
		return in, 0, false
	}
	if definition == nil {
		problem(w, 422, "invalid_view", "definition is required")
		return in, 0, false
	}
	canonical, surface, reason := decodeSavedViewDefinition(definition)
	if reason != "" {
		problem(w, 422, "invalid_view_definition", reason)
		return in, 0, false
	}
	in.Definition, in.Surface = canonical, surface
	return in, version, true
}

func savedViewPathID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !savedViewIDPattern.MatchString(id) {
		problem(w, 400, "invalid_id", "Invalid saved view ID")
		return "", false
	}
	return id, true
}

func (s *Server) savedViewList(w http.ResponseWriter, r *http.Request) {
	access, ok := s.savedViewsReady(w, r, false)
	if !ok {
		return
	}
	surface := r.URL.Query().Get("surface")
	if surface != "" && surface != store.SavedViewSurfaceTraces && surface != store.SavedViewSurfaceLogs {
		problem(w, 400, "invalid_request", "surface must be traces or logs")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	page, err := s.store.SavedViews(ctx, access, surface)
	if err != nil {
		s.savedViewFailure(w, r, err)
		return
	}
	adminJSONResponse(w, map[string]any{
		"items": page.Items, "truncated": page.Truncated, "own_count": page.OwnCount, "own_limit": page.OwnLimit, "total_limit": page.Total,
		// What this session may do, so the console offers only that.
		"access": map[string]any{"save": access.Save, "share_all": access.ShareAll, "share_teams": access.ShareTeams, "share_organization": access.ShareOrganization, "organizations": access.Organizations},
	})
}

func (s *Server) savedViewGet(w http.ResponseWriter, r *http.Request) {
	access, ok := s.savedViewsReady(w, r, false)
	if !ok {
		return
	}
	id, ok := savedViewPathID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, err := s.store.SavedViewByID(ctx, access, id)
	if err != nil {
		s.savedViewFailure(w, r, err)
		return
	}
	w.Header().Set("ETag", `"`+strconv.FormatInt(v.Version, 10)+`"`)
	adminJSONResponse(w, v)
}

func (s *Server) savedViewCreate(w http.ResponseWriter, r *http.Request) {
	access, ok := s.savedViewsReady(w, r, true)
	if !ok {
		return
	}
	in, _, ok := savedViewBody(w, r, false)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(store.WithAuditActor(r.Context(), access.Actor), 5*time.Second)
	defer cancel()
	v, err := s.store.CreateSavedView(ctx, access, in, telemetry.FromContext(r.Context()).RequestID)
	if err != nil {
		s.savedViewFailure(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("ETag", `"1"`)
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) savedViewUpdate(w http.ResponseWriter, r *http.Request) {
	access, ok := s.savedViewsReady(w, r, true)
	if !ok {
		return
	}
	id, ok := savedViewPathID(w, r)
	if !ok {
		return
	}
	in, version, ok := savedViewBody(w, r, true)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(store.WithAuditActor(r.Context(), access.Actor), 5*time.Second)
	defer cancel()
	v, err := s.store.UpdateSavedView(ctx, access, id, version, in, telemetry.FromContext(r.Context()).RequestID)
	if err != nil {
		s.savedViewFailure(w, r, err)
		return
	}
	w.Header().Set("ETag", `"`+strconv.FormatInt(v.Version, 10)+`"`)
	adminJSONResponse(w, v)
}

func (s *Server) savedViewDelete(w http.ResponseWriter, r *http.Request) {
	access, ok := s.savedViewsReady(w, r, true)
	if !ok {
		return
	}
	id, ok := savedViewPathID(w, r)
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
	ctx, cancel := context.WithTimeout(store.WithAuditActor(r.Context(), access.Actor), 5*time.Second)
	defer cancel()
	if err = s.store.DeleteSavedView(ctx, access, id, version, telemetry.FromContext(r.Context()).RequestID); err != nil {
		s.savedViewFailure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// savedViewDefault sets or clears the caller's default view of a surface:
// {surface, id} with id null to clear. A default is the caller's own
// choice among the views it sees; it changes nothing for anyone else.
func (s *Server) savedViewDefault(w http.ResponseWriter, r *http.Request) {
	access, ok := s.savedViewsReady(w, r, true)
	if !ok {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 4<<10)
	if !ok {
		return
	}
	var in struct {
		Surface string  `json:"surface"`
		ID      *string `json:"id"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil || in.Surface != store.SavedViewSurfaceTraces && in.Surface != store.SavedViewSurfaceLogs || in.ID != nil && !savedViewIDPattern.MatchString(*in.ID) {
		problem(w, 400, "invalid_request", "The body is {surface: traces|logs, id: a view ID or null}")
		return
	}
	if !access.Save {
		problem(w, 403, "role_forbidden", "Choosing a default view takes saved_views:save in a named session")
		return
	}
	id := ""
	if in.ID != nil {
		id = *in.ID
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.store.SetSavedViewDefault(ctx, access, in.Surface, id); err != nil {
		s.savedViewFailure(w, r, err)
		return
	}
	adminJSONResponse(w, map[string]any{"surface": in.Surface, "id": in.ID})
}
