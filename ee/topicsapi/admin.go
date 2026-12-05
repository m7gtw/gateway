package topicsapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/ee/topics"
	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// The Topics admin API. Reads take topics:read, writes
// topics:manage, the gateway-wide settings topics:configure; team-scoped
// roles see the maps of their teams and, for an organization admin, of its
// organization, applied in SQL. Summary text is content derived from the
// sent view: a route returns it only for the teams of which the session
// holds content_sent:read (the one rule of content_access.go), and says
// content_hidden otherwise. A missing and a foreign object answer the same
// 404.

// topicsAccess is what a session may do with Topics.
type topicsAccess struct {
	session      eehooks.TopicsSession
	c            *config.Config
	read, manage store.TopicVisibility
	global       bool
}

// topicsReady gates a Topics route: the flag, the session and storage. The
// route's permission was checked by the session gate (controlRoutePermissions).
func (s *module) topicsReady(w http.ResponseWriter, r *http.Request, write bool) (topicsAccess, bool) {
	c := s.Config(r)
	if !s.topicsOn(c) {
		s.Problem(w, 404, "feature_disabled", "Topics are disabled")
		return topicsAccess{}, false
	}
	if s.Store() == nil {
		s.Fail(w, r, 503, "storage_unavailable", "Topics storage unavailable", errNoStorage)
		return topicsAccess{}, false
	}
	if !s.RequireSession(w, r, write) {
		return topicsAccess{}, false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return s.topicsAccessOf(c, s.TopicsSession(c, r)), true
}

// topicsAccessOf turns a session's effective permissions into what it may
// see and change: a gateway-wide role every map; a team-scoped one the
// maps of its teams and of its organization; managing follows the teams
// the session administers.
func (s *module) topicsAccessOf(c *config.Config, session eehooks.TopicsSession) topicsAccess {
	a := topicsAccess{session: session, c: c, global: session.Global}
	perms := session.Permissions
	if a.global {
		a.read = store.TopicVisibility{All: perms[permTopicsRead]}
		a.manage = store.TopicVisibility{All: perms[permTopicsManage]}
		return a
	}
	if perms[permTopicsRead] {
		// The reader scope of every recorded row: the session's teams and,
		// for an organization administrator, what was recorded in its
		// organization, also by a team that left (org:X, org:X/T).
		organization := ""
		if session.OrganizationReads {
			organization = session.OrganizationID
		}
		scope := session.ReaderScope
		if scope == nil {
			scope = append([]string{}, session.TeamIDs...)
		}
		a.read = store.TopicReadVisibility(scope, organization)
	}
	if perms[permTopicsManage] {
		// Organization maps are managed only by an administrator who reads
		// that organization on this route (its plan includes Topics).
		organization := ""
		if session.OrganizationReads {
			organization = session.OrganizationID
		}
		a.manage = store.TopicVisibility{Teams: session.AdminTeams, Organization: organization}
	}
	return a
}

func (s *module) topicsProblem(w http.ResponseWriter, r *http.Request, err error) {
	var qerr *querylang.Error
	switch {
	case errors.Is(err, store.ErrIdentityNotFound):
		s.Problem(w, 404, "not_found", "Not found")
	case errors.Is(err, store.ErrIdentityExists):
		s.Problem(w, 409, "duplicate", "Another object of this owner has that name")
	case errors.Is(err, store.ErrEvalState):
		s.Problem(w, 409, "invalid_state", "The object's state does not allow this action")
	case errors.Is(err, store.ErrTopicLimit):
		s.Problem(w, 409, "limit_reached", "The limit of Topics objects for this owner was reached")
	case errors.Is(err, store.ErrTopicCooldown):
		s.Problem(w, 429, "refresh_cooldown", "This map was refreshed recently; wait for the cooldown")
	case errors.Is(err, store.ErrConflict):
		s.Problem(w, 409, "version_conflict", "The settings changed; reload before saving")
	case errors.As(err, &qerr), errors.Is(err, store.ErrTraceQuery):
		s.Problem(w, 400, "invalid_query", strings.TrimPrefix(err.Error(), store.ErrTraceQuery.Error()+": "))
	case store.IsInvalidInput(err):
		s.Problem(w, 400, "invalid_request", "A value holds bytes the database does not store")
	default:
		s.Fail(w, r, 503, "storage_unavailable", "Topics storage unavailable", err)
	}
}

// --- settings ---

func (s *module) topicSettingsBody(ctx context.Context) map[string]any {
	s.forgetTopicSettings()
	view := s.topicSettings(ctx)
	a := view.Applied
	model, dims, count, _ := s.Store().TopicEmbeddingLock(ctx)
	effective := map[string]any{
		"summary_model": a.SummaryModel, "embedding_model": a.EmbeddingModel, "embedding_dimensions": a.EmbeddingDimensions, "naming_model": a.NamingModel,
		"readiness_idle": a.ReadinessIdle.String(), "refit": map[string]any{"schedule": a.RefitSchedule, "window_days": a.WindowDays, "min_summaries": a.MinSummaries},
		"budget_usd_per_day": a.BudgetUSDPerDay, "max_input_chars": a.MaxInputChars, "max_maps_per_team": a.MaxMapsPerTeam, "max_topics_per_facet": a.MaxTopicsPerFacet, "min_topic_members": a.MinTopicMembers,
		"retention_days": a.RetentionDays, "fit_max_summaries": a.FitMaxSummaries, "setup_backfill": a.SetupBackfill, "snapshot_max_new_summaries": a.SnapshotMaxNew, "refresh_cooldown": a.RefreshCooldown.String(),
		"label_split_min": a.LabelSplitMin, "metric_topic_labels": a.MetricTopicLabels,
		"worker": map[string]any{"interval": a.WorkerInterval.String(), "batch_size": a.WorkerBatch, "concurrency": a.WorkerConcurrency},
		"findings": map[string]any{"interval": a.Findings.Interval.String(), "window": a.Findings.Window.String(), "min_units": a.Findings.MinUnits, "spike_ratio": a.Findings.SpikeRatio, "negative_share": a.Findings.NegativeShare,
			"pass_rate_drop": a.Findings.PassRateDrop, "cache_prefix_tokens": a.Findings.CachePrefixTokens, "large_tool_result_tokens": a.Findings.LargeToolResultTokens, "verbose_ratio": a.Findings.VerboseRatio,
			"tool_error_min": a.Findings.ToolErrorMin, "retry_loop_min": a.Findings.RetryLoopMin, "min_impact_usd": a.Findings.MinImpactUSD, "severity": a.Findings.Severity, "channels": a.Findings.Channels},
	}
	return map[string]any{"version": view.Version, "source": view.Source, "topics": effective, "configured": view.Raw, "yaml": s.Base().Topics, "restart_required": false, "applies_to": "next_worker_tick",
		"embedding_lock": map[string]any{"locked": count > 0, "model": model, "dimensions": dims, "summaries": count},
		"flags":          map[string]bool{topicsFlag: true, topicsFindingsFlag: s.Running().Features[topicsFindingsFlag], topicsCustomFacetsFlag: s.Running().Features[topicsCustomFacetsFlag]}}
}

func (s *module) getTopicSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.topicsReady(w, r, false); !ok {
		return
	}
	s.JSON(w, 200, s.topicSettingsBody(r.Context()))
}

func (s *module) putTopicSettings(w http.ResponseWriter, r *http.Request) {
	s.writeTopicSettings(w, r, false)
}
func (s *module) revertTopicSettings(w http.ResponseWriter, r *http.Request) {
	s.writeTopicSettings(w, r, true)
}

// writeTopicSettings stores the whole topics block (PUT) or removes the
// stored one (DELETE), at the version the editor read. The embedding model
// and its size may not change while embedded summaries exist.
func (s *module) writeTopicSettings(w http.ResponseWriter, r *http.Request, revert bool) {
	if _, ok := s.topicsReady(w, r, true); !ok {
		return
	}
	raw, ok := s.ReadAdminJSON(w, r, 32<<10)
	if !ok {
		return
	}
	var in struct {
		Version *int64               `json:"version"`
		Topics  *config.TopicsConfig `json:"topics"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || in.Version == nil || *in.Version < 0 || !revert && in.Topics == nil || revert && in.Topics != nil {
		s.Problem(w, 400, "invalid_topics_settings", "Send version and, for PUT, the whole topics block with known fields only; DELETE takes version alone")
		return
	}
	next := s.Base().Topics
	if !revert {
		if err := in.Topics.Validate(); err != nil {
			s.Problem(w, 400, "invalid_topics_settings", err.Error())
			return
		}
		next = *in.Topics
	}
	a := next.Applied()
	if model, dims, count, err := s.Store().TopicEmbeddingLock(r.Context()); err != nil {
		s.topicsProblem(w, r, err)
		return
	} else if count > 0 && a.EmbeddingModel != "" && (a.EmbeddingModel != model || a.EmbeddingDimensions != 0 && a.EmbeddingDimensions != dims) {
		s.Problem(w, 409, "embedding_locked", "Summaries are embedded with "+model+" at "+strconv.Itoa(dims)+" dimensions; reset Topics (POST /api/v1/admin/topics/reset) before changing the embedding model or its size")
		return
	}
	for name, alias := range map[string]string{"summary_model": a.SummaryModel, "embedding_model": a.EmbeddingModel, "naming_model": a.NamingModel} {
		if alias != "" && topicModel(s.Config(r), alias) == nil {
			s.Problem(w, 400, "invalid_topics_settings", "topics."+name+" names no model alias")
			return
		}
	}
	actor, _, _ := s.Session(r)
	version, err := s.Store().SetTopicSettings(store.WithAuditActor(r.Context(), actor), in.Topics, *in.Version, s.RequestID(r))
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	s.forgetTopicSettings()
	s.JSON(w, 200, map[string]any{"version": version})
}

// resetTopics deletes every stored summary, topic and assignment: the
// explicit step that unlocks the embedding model.
func (s *module) resetTopics(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.topicsReady(w, r, true); !ok {
		return
	}
	raw, ok := s.ReadAdminJSON(w, r, 1<<10)
	if !ok {
		return
	}
	var in struct {
		Confirm string `json:"confirm"`
	}
	if json.Unmarshal(raw, &in) != nil || in.Confirm != "delete summaries" {
		s.Problem(w, 400, "confirmation_required", `Send {"confirm":"delete summaries"}: this deletes every stored summary, topic and assignment of every team`)
		return
	}
	actor, _, _ := s.Session(r)
	n, err := s.Store().ResetTopics(store.WithAuditActor(r.Context(), actor), s.RequestID(r))
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	s.JSON(w, 200, map[string]any{"deleted_summaries": n})
}

// --- facets ---

type topicFacetView struct {
	topics.Facet
	ID        string `json:"id,omitempty"`
	TeamID    string `json:"team_id,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

func (s *module) listTopicFacets(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, false)
	if !ok {
		return
	}
	out := []topicFacetView{}
	for _, f := range topics.Builtin() {
		// A built-in's prompt is the gateway's own text, shown to every
		// reader: an operator must know what its model is told.
		out = append(out, topicFacetView{Facet: f})
	}
	if a.c.Features[topicsCustomFacetsFlag] {
		rows, err := s.Store().ListTopicFacets(r.Context(), a.read.All, a.read.Teams)
		if err != nil {
			s.topicsProblem(w, r, err)
			return
		}
		for _, row := range rows {
			out = append(out, topicFacetView{Facet: facetOfRow(row), ID: row.ID, TeamID: row.TeamID, UpdatedAt: row.UpdatedAt.UTC().Format(time.RFC3339)})
		}
	}
	s.JSON(w, 200, map[string]any{"facets": out, "custom_facets": a.c.Features[topicsCustomFacetsFlag], "max_per_team": store.MaxTopicFacetsPerTeam})
}

func (a topicsAccess) managesTeam(team string) bool {
	return a.manage.All || corekit.ContainsString(a.manage.Teams, team)
}

func (s *module) putTopicFacet(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, true)
	if !ok {
		return
	}
	if !a.c.Features[topicsCustomFacetsFlag] {
		s.Problem(w, 404, "feature_disabled", "Custom facets are disabled")
		return
	}
	raw, ok := s.ReadAdminJSON(w, r, 16<<10)
	if !ok {
		return
	}
	var in struct {
		TeamID string   `json:"team_id"`
		Name   string   `json:"name"`
		Prompt string   `json:"prompt"`
		Labels []string `json:"labels"`
	}
	key := r.PathValue("key")
	if json.Unmarshal(raw, &in) != nil || !validTopicFacetKey(key) {
		s.Problem(w, 400, "invalid_request", "A facet key is 2 to 32 lowercase letters, digits or underscores, starting with a letter")
		return
	}
	if _, builtin := topics.BuiltinFacet(key); builtin {
		s.Problem(w, 409, "builtin_facet", "This key names a built-in facet")
		return
	}
	in.Name, in.Prompt = strings.TrimSpace(in.Name), strings.TrimSpace(in.Prompt)
	if in.Name == "" || len(in.Name) > 60 || in.Prompt == "" || len(in.Prompt) > 4000 || len(in.Labels) > 16 {
		s.Problem(w, 400, "invalid_request", "name takes 1 to 60 characters, prompt 1 to 4000, labels at most 16")
		return
	}
	seen := map[string]bool{}
	for i, l := range in.Labels {
		l = strings.TrimSpace(l)
		if l == "" || len(l) > 40 || seen[strings.ToLower(l)] || strings.ContainsAny(l, ":\"\n") {
			s.Problem(w, 400, "invalid_request", "a label takes 1 to 40 characters, once, without a colon or a quote")
			return
		}
		seen[strings.ToLower(l)], in.Labels[i] = true, l
	}
	if !s.ValidIdentityID(in.TeamID) || !a.managesTeam(in.TeamID) {
		s.Problem(w, 403, "team_forbidden", "This team is outside the session administration")
		return
	}
	out, err := s.Store().SaveTopicFacet(store.WithAuditActor(r.Context(), a.session.UserID), store.TopicFacetRow{TeamID: in.TeamID, Key: key, Name: in.Name, Prompt: in.Prompt, Labels: in.Labels}, s.RequestID(r))
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	s.JSON(w, 200, topicFacetView{Facet: facetOfRow(out), ID: out.ID, TeamID: out.TeamID, UpdatedAt: out.UpdatedAt.UTC().Format(time.RFC3339)})
}

func (s *module) deleteTopicFacet(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, true)
	if !ok {
		return
	}
	team := r.URL.Query().Get("team")
	if !a.c.Features[topicsCustomFacetsFlag] || !s.ValidIdentityID(team) || !a.managesTeam(team) {
		s.Problem(w, 404, "not_found", "Not found")
		return
	}
	if err := s.Store().DeleteTopicFacet(store.WithAuditActor(r.Context(), a.session.UserID), team, r.PathValue("key"), s.RequestID(r)); err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- maps ---

type topicMapView struct {
	store.TopicMap
	Units       *store.TopicUnitCounts            `json:"units,omitempty"`
	Assignments map[string]store.TopicFacetCounts `json:"assignments,omitempty"`
	Spend       *store.TopicSpend                 `json:"spend,omitempty"`
	CanManage   bool                              `json:"can_manage"`
}

func (s *module) listTopicMaps(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, false)
	if !ok {
		return
	}
	maps, err := s.Store().ListTopicMaps(r.Context(), a.read)
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	out := make([]topicMapView, len(maps))
	for i, m := range maps {
		out[i] = topicMapView{TopicMap: m, CanManage: a.manage.Allows(m.Scope, m.OrganizationID, m.TeamID)}
	}
	set := s.topicSettings(r.Context()).Applied
	s.JSON(w, 200, map[string]any{"maps": out, "max_maps_per_team": set.MaxMapsPerTeam, "models_configured": set.SummaryModel != "" && set.EmbeddingModel != "", "units": store.TopicUnits})
}

// topicMapInput is the body of a create.
type topicMapInput struct {
	Scope          string   `json:"scope"`
	TeamID         string   `json:"team_id"`
	OrganizationID string   `json:"organization_id"`
	Name           string   `json:"name"`
	Kind           string   `json:"kind"`
	Unit           string   `json:"unit"`
	Filter         string   `json:"filter"`
	SampleRate     *float64 `json:"sample_rate"`
	Facets         []string `json:"facets"`
	WindowFrom     string   `json:"window_from"`
	WindowTo       string   `json:"window_to"`
	SmallSample    bool     `json:"small_sample"`
	SummariseNew   *int     `json:"summarise_new"`
	BudgetUSD      *float64 `json:"budget_usd_per_day"`
}

// validTopicMapFacets checks the facets a map may carry: built-ins, and for
// a team's map that team's own facets.
func (s *module) validTopicMapFacets(ctx context.Context, a topicsAccess, scope, team string, facets []string) (string, bool) {
	if len(facets) == 0 || len(facets) > 8 {
		return "facets takes 1 to 8 facet keys", false
	}
	var custom []store.TopicFacetRow
	seen := map[string]bool{}
	for _, key := range facets {
		if seen[key] {
			return "a facet is listed once", false
		}
		seen[key] = true
		if _, ok := topics.BuiltinFacet(key); ok {
			continue
		}
		if scope != store.TopicScopeTeam || !a.c.Features[topicsCustomFacetsFlag] {
			return "unknown facet " + strconv.Quote(corekit.BoundText(key, 40)), false
		}
		if custom == nil {
			rows, err := s.Store().ListTopicFacets(ctx, false, []string{team})
			if err != nil {
				return "facets unavailable", false
			}
			custom = append([]store.TopicFacetRow{}, rows...)
		}
		found := false
		for _, row := range custom {
			found = found || row.Key == key
		}
		if !found {
			return "unknown facet " + strconv.Quote(corekit.BoundText(key, 40)), false
		}
	}
	return "", true
}

func (s *module) readTopicMapInput(w http.ResponseWriter, r *http.Request, a topicsAccess) (store.TopicMap, bool) {
	var m store.TopicMap
	raw, ok := s.ReadAdminJSON(w, r, 16<<10)
	if !ok {
		return m, false
	}
	var in topicMapInput
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		s.Problem(w, 400, "invalid_request", "The map has an unknown or mistyped field")
		return m, false
	}
	bad := func(detail string) (store.TopicMap, bool) {
		s.Problem(w, 400, "invalid_request", detail)
		return m, false
	}
	if in.Scope == "" {
		in.Scope = store.TopicScopeTeam
	}
	if in.Kind == "" {
		in.Kind = store.TopicMapLive
	}
	if in.Unit == "" {
		in.Unit = store.TopicUnitTrace
	}
	in.Name = strings.TrimSpace(in.Name)
	switch {
	case in.Name == "" || len(in.Name) > 120:
		return bad("name takes 1 to 120 characters")
	case in.Kind != store.TopicMapLive && in.Kind != store.TopicMapSnapshot:
		return bad("kind is live or snapshot")
	case !corekit.ContainsString(store.TopicUnits, in.Unit):
		return bad("unit is trace, session or run")
	case in.Unit == store.TopicUnitSession && !a.c.Features["session_tracking"]:
		return bad("a map of sessions needs session_tracking")
	case in.Unit == store.TopicUnitRun && !a.c.Features[agentRecognitionFlag]:
		return bad("a map of runs needs agent_recognition")
	case len(in.Filter) > 4000:
		return bad("filter takes at most 4000 bytes")
	}
	if _, err := topicFilter(in.Filter, a.c.Features[corekit.TraceQueryFlag]); err != nil {
		s.Problem(w, 400, "invalid_query", "filter: "+err.Error())
		return m, false
	}
	m = store.TopicMap{Scope: in.Scope, Name: in.Name, Kind: in.Kind, Unit: in.Unit, Filter: strings.TrimSpace(in.Filter), SampleRate: 1, Facets: in.Facets, SmallSample: in.SmallSample}
	if in.SampleRate != nil {
		if *in.SampleRate <= 0 || *in.SampleRate > 1 {
			return bad("sample_rate is above 0 and at most 1")
		}
		m.SampleRate = *in.SampleRate
	}
	switch in.Scope {
	case store.TopicScopeTeam:
		if !s.ValidIdentityID(in.TeamID) || !a.managesTeam(in.TeamID) {
			s.Problem(w, 403, "team_forbidden", "This team is outside the session administration")
			return m, false
		}
		m.TeamID = in.TeamID
	case store.TopicScopeOrganization:
		// An organization's map reads every team of it: an organization
		// admin of that organization, or a gateway-wide administrator.
		if !a.c.Features["organizations"] || !s.ValidIdentityID(in.OrganizationID) || !a.manage.All && (a.manage.Organization == "" || a.manage.Organization != in.OrganizationID) {
			s.Problem(w, 403, "organization_forbidden", "An organization's map takes an administrator of that organization")
			return m, false
		}
		m.OrganizationID = in.OrganizationID
	default:
		return bad("scope is team or organization")
	}
	if detail, ok := s.validTopicMapFacets(r.Context(), a, m.Scope, m.TeamID, in.Facets); !ok {
		return bad(detail)
	}
	set := s.topicSettings(r.Context()).Applied
	if m.Kind == store.TopicMapSnapshot {
		from, errFrom := time.Parse(time.RFC3339, in.WindowFrom)
		to, errTo := time.Parse(time.RFC3339, in.WindowTo)
		if errFrom != nil || errTo != nil || !to.After(from) || to.Sub(from) > config.TopicsMaxWindowDays*24*time.Hour || to.After(time.Now().Add(time.Minute)) {
			return bad("a snapshot takes window_from and window_to (RFC 3339), at most 30 days apart and not in the future")
		}
		m.WindowFrom, m.WindowTo = &from, &to
		m.SummariseNew = set.SnapshotMaxNew
		if in.SummariseNew != nil {
			if *in.SummariseNew < 0 || *in.SummariseNew > set.SnapshotMaxNew {
				return bad("summarise_new is 0 to " + strconv.Itoa(set.SnapshotMaxNew))
			}
			m.SummariseNew = *in.SummariseNew
		}
	} else if in.WindowFrom != "" || in.WindowTo != "" || in.SummariseNew != nil {
		return bad("window_from, window_to and summarise_new belong to a snapshot")
	}
	if in.BudgetUSD != nil {
		if *in.BudgetUSD < 0 || *in.BudgetUSD > config.TopicsMaxBudgetUSD {
			return bad("budget_usd_per_day is 0 to 100000")
		}
		v := strconv.FormatFloat(*in.BudgetUSD, 'f', -1, 64)
		m.BudgetUSD = &v
	}
	return m, true
}

func (s *module) createTopicMap(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, true)
	if !ok {
		return
	}
	m, ok := s.readTopicMapInput(w, r, a)
	if !ok {
		return
	}
	set := s.topicSettings(r.Context()).Applied
	facets := []topics.Facet{}
	for _, key := range m.Facets {
		if f, ok := topics.BuiltinFacet(key); ok {
			facets = append(facets, f)
		} else {
			facets = append(facets, topics.Facet{Key: key})
		}
	}
	if !topicsModelFree(facets) && (set.SummaryModel == "" || set.EmbeddingModel == "") {
		s.Problem(w, 409, "models_not_configured", "Name topics.summary_model and topics.embedding_model first; a map of the Signals facet alone needs no model")
		return
	}
	out, err := s.Store().CreateTopicMap(store.WithAuditActor(r.Context(), a.session.UserID), m, set.MaxMapsPerTeam, s.RequestID(r))
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	s.JSON(w, 201, topicMapView{TopicMap: out, CanManage: true})
}

func (s *module) getTopicMap(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, false)
	if !ok {
		return
	}
	m, err := s.Store().TopicMapByID(r.Context(), r.PathValue("id"), a.read)
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	view := topicMapView{TopicMap: m, CanManage: a.manage.Allows(m.Scope, m.OrganizationID, m.TeamID)}
	if units, err := s.Store().CountTopicUnits(r.Context(), m.ID); err == nil {
		view.Units = &units
	}
	view.Assignments, _ = s.Store().CountTopicAssignments(r.Context(), m.ID)
	// What the map's own model calls cost, from the ledger, for a reader
	// who sees costs.
	if s.EvalCostVisible(r) {
		if spend, err := s.Store().TopicLedgerSpend(r.Context(), nil, m.ID, m.CreatedAt.Add(-time.Minute)); err == nil {
			view.Spend = &spend
		}
	}
	s.JSON(w, 200, view)
}

func (s *module) patchTopicMap(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, true)
	if !ok {
		return
	}
	raw, ok := s.ReadAdminJSON(w, r, 16<<10)
	if !ok {
		return
	}
	var in struct {
		Name       *string          `json:"name"`
		Filter     *string          `json:"filter"`
		SampleRate *float64         `json:"sample_rate"`
		Facets     []string         `json:"facets"`
		Status     *string          `json:"status"`
		BudgetUSD  *json.RawMessage `json:"budget_usd_per_day"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		s.Problem(w, 400, "invalid_request", "A map's name, filter, sample_rate, facets, status and budget_usd_per_day can change")
		return
	}
	m, err := s.Store().TopicMapByID(r.Context(), r.PathValue("id"), a.manage)
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	p := store.TopicMapPatch{Name: in.Name, Filter: in.Filter, SampleRate: in.SampleRate, Facets: in.Facets, Status: in.Status}
	switch {
	case in.Name != nil && (strings.TrimSpace(*in.Name) == "" || len(*in.Name) > 120):
		s.Problem(w, 400, "invalid_request", "name takes 1 to 120 characters")
		return
	case in.SampleRate != nil && (*in.SampleRate <= 0 || *in.SampleRate > 1):
		s.Problem(w, 400, "invalid_request", "sample_rate is above 0 and at most 1")
		return
	case in.Status != nil && *in.Status != store.TopicMapActive && *in.Status != store.TopicMapPaused:
		s.Problem(w, 400, "invalid_request", "status is active (resume) or paused")
		return
	}
	if in.Filter != nil {
		if _, err := topicFilter(*in.Filter, a.c.Features[corekit.TraceQueryFlag]); err != nil || len(*in.Filter) > 4000 {
			s.Problem(w, 400, "invalid_query", "filter cannot be read")
			return
		}
	}
	if in.Facets != nil {
		if detail, ok := s.validTopicMapFacets(r.Context(), a, m.Scope, m.TeamID, in.Facets); !ok {
			s.Problem(w, 400, "invalid_request", detail)
			return
		}
	}
	if in.BudgetUSD != nil {
		v := ""
		var n float64
		if string(*in.BudgetUSD) != "null" {
			if json.Unmarshal(*in.BudgetUSD, &n) != nil || n < 0 || n > config.TopicsMaxBudgetUSD {
				s.Problem(w, 400, "invalid_request", "budget_usd_per_day is 0 to 100000, or null to clear it")
				return
			}
			v = strconv.FormatFloat(n, 'f', -1, 64)
		}
		p.BudgetUSD = &v
	}
	out, err := s.Store().UpdateTopicMap(store.WithAuditActor(r.Context(), a.session.UserID), m.ID, p, a.manage, s.RequestID(r))
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	s.JSON(w, 200, topicMapView{TopicMap: out, CanManage: true})
}

func (s *module) deleteTopicMap(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, true)
	if !ok {
		return
	}
	if err := s.Store().DeleteTopicMap(store.WithAuditActor(r.Context(), a.session.UserID), r.PathValue("id"), a.manage, s.RequestID(r)); err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *module) refreshTopicMap(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, true)
	if !ok {
		return
	}
	set := s.topicSettings(r.Context()).Applied
	out, err := s.Store().RequestTopicFit(store.WithAuditActor(r.Context(), a.session.UserID), r.PathValue("id"), set.RefreshCooldown, a.manage, s.RequestID(r))
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	s.JSON(w, 202, topicMapView{TopicMap: out, CanManage: true})
}

func (s *module) listTopicRuns(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, false)
	if !ok {
		return
	}
	m, err := s.Store().TopicMapByID(r.Context(), r.PathValue("id"), a.read)
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	runs, err := s.Store().ListTopicRuns(r.Context(), m.ID, 50)
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	s.JSON(w, 200, map[string]any{"runs": runs})
}

// estimateTopicMap prices what a map would spend, with no model call: it
// renders nothing and reads no content, only the token counts the gateway
// already holds of a sample of matching traces.
func (s *module) estimateTopicMap(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, true)
	if !ok {
		return
	}
	m, ok := s.readTopicMapInput(w, r, a)
	if !ok {
		return
	}
	set := s.topicSettings(r.Context()).Applied
	teams, err := s.topicMapTeams(r.Context(), m)
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	expr, _ := topicFilter(m.Filter, a.c.Features[corekit.TraceQueryFlag])
	from, to := time.Now().AddDate(0, 0, -7), time.Now()
	if m.Kind == store.TopicMapSnapshot {
		from, to = *m.WindowFrom, *m.WindowTo
	}
	q := store.TraceQuery{Scope: store.TraceScopeTraces, Teams: teams, From: from, To: to, Expr: expr, Limit: 50}
	for _, origin := range topicExcludedOrigins {
		q.Terms = append(q.Terms, store.TraceTerm{Field: "origin", Op: store.TermEq, Value: origin, Negate: true})
	}
	sample, err := s.ExplorerTraces(r.Context(), q)
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	stats, err := s.ExplorerStats(r.Context(), q)
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	modelFacets := []topics.Facet{}
	for _, key := range m.Facets {
		if f, ok := topics.BuiltinFacet(key); ok && !f.ModelFree {
			modelFacets = append(modelFacets, f)
		} else if !ok {
			modelFacets = append(modelFacets, topics.Facet{Key: key, Name: key, Prompt: strings.Repeat("x", 600)})
		}
	}
	// A transcript is about the input of the unit's last model call (the
	// conversation so far) plus its answer.
	var inputs int64
	for _, row := range sample {
		if row.InputTokens != nil && row.LLMCalls > 0 {
			inputs += *row.InputTokens / int64(row.LLMCalls)
		}
		if row.OutputTokens != nil && row.LLMCalls > 0 {
			inputs += *row.OutputTokens / int64(row.LLMCalls)
		}
	}
	perUnit := int64(0)
	if len(sample) > 0 {
		perUnit = inputs / int64(len(sample))
	}
	prefix := int64(len(topics.SummaryInstructions(modelFacets)) / 4)
	output := int64(60 * len(modelFacets))
	units := float64(stats.Rows) * m.SampleRate
	if m.Kind == store.TopicMapSnapshot && units > float64(m.SummariseNew) {
		units = float64(m.SummariseNew)
	}
	out := map[string]any{"window_from": from.UTC().Format(time.RFC3339), "window_to": to.UTC().Format(time.RFC3339), "matching_units": stats.Rows, "sampled_units": int64(units), "sample_size": len(sample),
		"per_unit": map[string]any{"transcript_tokens": perUnit, "instruction_tokens": prefix, "output_tokens": output, "embedding_tokens": output}, "model_free": len(modelFacets) == 0, "cost": nil,
		"note": "Token counts are the gateway's own figures of a sample of matching traces; no content is read and no model is called."}
	if in, outPrice, ok := s.ManualPrice(a.c, set.SummaryModel); ok && len(modelFacets) > 0 && s.EvalCostVisible(r) {
		uncached := (float64(perUnit+prefix)*in + float64(output)*outPrice) / 1e6
		// Providers that cache prompt prefixes bill the instructions at a
		// fraction after the first call; a tenth is the common rate.
		cached := (float64(perUnit)*in + float64(prefix)*in*0.1 + float64(output)*outPrice) / 1e6
		out["cost"] = map[string]any{"per_unit_usd": uncached, "per_unit_with_cache_reads_usd": cached, "total_usd": uncached * units, "total_with_cache_reads_usd": cached * units, "budget_usd_per_day": set.BudgetUSDPerDay,
			"basis": "the manual price of the summary model; embeddings and naming add a small share"}
	}
	s.JSON(w, 200, out)
}

// --- topics ---

type topicView struct {
	store.Topic
	Metrics  *store.TopicMetric `json:"metrics,omitempty"`
	Previous *store.TopicMetric `json:"previous,omitempty"`
	// Share is the topic's share of the assigned units of the window.
	Share float64 `json:"share"`
	// New: the topic was first seen inside the window.
	New bool `json:"new"`
	// PassRate is passed over passed plus failed evaluation results; nil
	// with none.
	PassRate *float64 `json:"pass_rate,omitempty"`
}

// topicWindow reads from and to (RFC 3339); the default is the last seven
// days, a snapshot's default its own window.
func (s *module) topicWindow(w http.ResponseWriter, r *http.Request, m store.TopicMap) (from, to time.Time, ok bool) {
	to = time.Now().Add(time.Minute)
	from = to.AddDate(0, 0, -7)
	if m.Kind == store.TopicMapSnapshot {
		from, to = *m.WindowFrom, m.WindowTo.Add(time.Minute)
	}
	q := r.URL.Query()
	var err error
	if v := q.Get("from"); v != "" {
		if from, err = time.Parse(time.RFC3339, v); err != nil {
			s.Problem(w, 400, "invalid_request", "from is an RFC 3339 time")
			return from, to, false
		}
	}
	if v := q.Get("to"); v != "" {
		if to, err = time.Parse(time.RFC3339, v); err != nil {
			s.Problem(w, 400, "invalid_request", "to is an RFC 3339 time")
			return from, to, false
		}
	}
	if !to.After(from) || to.Sub(from) > 93*24*time.Hour {
		s.Problem(w, 400, "invalid_request", "the window is at most 93 days, from before to")
		return from, to, false
	}
	return from, to, true
}

// topicMetrics reads the figures of a map's facet from the engine that
// holds the spans, for the reader's teams.
func (s *module) topicMetrics(ctx context.Context, a topicsAccess, m store.TopicMap, facet string, from, to time.Time) ([]store.TopicMetric, error) {
	// A reader who sees the map reads its figures whole: what was recorded
	// in the map's organization, by its team or by any team of it.
	q := store.TopicMetricsQuery{Map: m, Facet: facet, From: from, To: to, Teams: topicReadScope(m)}
	if !s.Base().Spans.AnalyticsStoreEngine() {
		return s.Store().TopicMetrics(ctx, q)
	}
	ch, err := s.EngineSpansFor(ctx, q.Teams)
	if err != nil {
		return nil, err
	}
	out, err := ch.TopicMetrics(ctx, q)
	if err != nil {
		return nil, s.CopyReadError(err)
	}
	return out, nil
}

func (s *module) listTopicsOfMap(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, false)
	if !ok {
		return
	}
	m, err := s.Store().TopicMapByID(r.Context(), r.PathValue("id"), a.read)
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	facet := r.URL.Query().Get("facet")
	if facet == "" {
		facet = m.Facets[0]
	}
	if !corekit.ContainsString(m.Facets, facet) {
		s.Problem(w, 400, "invalid_request", "facet is one of the map's facets")
		return
	}
	from, to, ok := s.topicWindow(w, r, m)
	if !ok {
		return
	}
	list, err := s.Store().ListTopics(r.Context(), m.ID, facet, r.URL.Query().Get("retired") == "true", false)
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	out, summary, err := s.topicViews(r, a, m, facet, list, from, to)
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	counts, _ := s.Store().CountTopicAssignments(r.Context(), m.ID)
	s.JSON(w, 200, map[string]any{"map_id": m.ID, "facet": facet, "from": from.UTC().Format(time.RFC3339), "to": to.UTC().Format(time.RFC3339), "topics": out, "unassigned": summary,
		"counts": counts[facet], "cost_shown": s.EvalCostVisible(r), "min_topic_members": s.topicSettings(r.Context()).Applied.MinTopicMembers})
}

// topicViews joins topics with their figures in a window and in the window
// of the same length before it. Cost is shown as the request log shows it
// (usage_valuation and analytics:read).
func (s *module) topicViews(r *http.Request, a topicsAccess, m store.TopicMap, facet string, list []store.Topic, from, to time.Time) ([]topicView, *store.TopicMetric, error) {
	metrics, err := s.topicMetrics(r.Context(), a, m, facet, from, to)
	if err != nil {
		return nil, nil, err
	}
	var before []store.TopicMetric
	if m.Kind == store.TopicMapLive {
		if before, err = s.topicMetrics(r.Context(), a, m, facet, from.Add(-to.Sub(from)), from); err != nil {
			return nil, nil, err
		}
	}
	cost := s.EvalCostVisible(r)
	index := func(rows []store.TopicMetric) map[string]*store.TopicMetric {
		out := map[string]*store.TopicMetric{}
		for i := range rows {
			if !cost {
				rows[i].CostUSD = nil
			}
			out[rows[i].TopicID] = &rows[i]
		}
		return out
	}
	now, was := index(metrics), index(before)
	var assigned int64
	for id, mt := range now {
		if id != "" {
			assigned += mt.Units
		}
	}
	out := make([]topicView, 0, len(list))
	for _, t := range list {
		v := topicView{Topic: t, Metrics: now[t.ID], Previous: was[t.ID], New: !t.FirstSeenAt.Before(from) && m.Kind == store.TopicMapLive}
		if v.Metrics != nil {
			if assigned > 0 {
				v.Share = float64(v.Metrics.Units) / float64(assigned)
			}
			if n := v.Metrics.EvalPassed + v.Metrics.EvalFailed; n > 0 {
				rate := float64(v.Metrics.EvalPassed) / float64(n)
				v.PassRate = &rate
			}
		}
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool {
		ui, uj := int64(0), int64(0)
		if out[i].Metrics != nil {
			ui = out[i].Metrics.Units
		}
		if out[j].Metrics != nil {
			uj = out[j].Metrics.Units
		}
		if ui != uj {
			return ui > uj
		}
		return out[i].MemberCount > out[j].MemberCount
	})
	return out, now[""], nil
}

// summaryReader says of which teams the session reads summary text.
func (s *module) summaryReader(r *http.Request, a topicsAccess) (func(team string) bool, error) {
	sent, err := s.ContentSentReader(a.c, r)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	return func(team string) bool {
		if v, ok := seen[team]; ok {
			return v
		}
		v := a.c.Features["content_capture"] && sent(team)
		seen[team] = v
		return v
	}, nil
}

type topicSummaryView struct {
	TeamID   string `json:"team_id"`
	UnitID   string `json:"unit_id"`
	UnitType string `json:"unit_type"`
	Facet    string `json:"facet"`
	State    string `json:"state"`
	Label    string `json:"label,omitempty"`
	// Summary is the text for a reader with content_sent:read of the
	// unit's team; otherwise ContentHidden is true and there is no text.
	Summary       string    `json:"summary,omitempty"`
	ContentHidden bool      `json:"content_hidden,omitempty"`
	TopicID       string    `json:"topic_id,omitempty"`
	Assigned      bool      `json:"assigned"`
	Origin        string    `json:"origin,omitempty"`
	Distance      *float32  `json:"distance,omitempty"`
	UnitStart     time.Time `json:"unit_start"`
}

// summaryViews opens the text of the rows the reader may read and marks
// the others hidden.
func (s *module) summaryViews(r *http.Request, a topicsAccess, rows []store.TopicSummaryRow) ([]topicSummaryView, error) {
	may, err := s.summaryReader(r, a)
	if err != nil {
		return nil, err
	}
	keys, _ := config.ContentEncryptionKeys(a.c.Storage)
	out := make([]topicSummaryView, 0, len(rows))
	for _, row := range rows {
		v := topicSummaryView{TeamID: row.TeamID, UnitID: row.UnitID, UnitType: row.UnitType, Facet: row.Facet, State: row.State, Label: row.Label, TopicID: row.TopicID, Assigned: row.Assigned, Origin: row.Origin, Distance: row.Distance, UnitStart: row.UnitStart}
		if len(row.Ciphertext) > 0 {
			if may(row.TeamID) {
				if text, err := s.OpenTopicSummary(keys, row.TopicSummary); err == nil {
					v.Summary = text
				} else {
					v.ContentHidden = true
				}
			} else {
				v.ContentHidden = true
			}
		}
		out = append(out, v)
	}
	return out, nil
}

func encodeTopicCursor(at time.Time, unit string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(at.UTC().Format(time.RFC3339Nano) + "\n" + unit))
}

func parseTopicCursor(raw string) (*time.Time, string, bool) {
	if raw == "" {
		return nil, "", true
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(b) > 512 {
		return nil, "", false
	}
	at, unit, ok := strings.Cut(string(b), "\n")
	t, err := time.Parse(time.RFC3339Nano, at)
	if !ok || err != nil {
		return nil, "", false
	}
	return &t, unit, true
}

func (s *module) topicLimit(w http.ResponseWriter, r *http.Request, def, max int) (int, bool) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > max {
		s.Problem(w, 400, "invalid_request", "limit is 1 to "+strconv.Itoa(max))
		return 0, false
	}
	return n, true
}

// listTopicSummaries lists the summaries of a map's units for a facet,
// newest first: all of them, those of one topic, or the outliers.
func (s *module) listTopicSummaries(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	m, err := s.Store().TopicMapByID(r.Context(), q.Get("map"), a.read)
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	facet := q.Get("facet")
	limit, ok := s.topicLimit(w, r, 50, 200)
	after, unit, cursorOK := parseTopicCursor(q.Get("cursor"))
	if !ok {
		return
	}
	if !corekit.ContainsString(m.Facets, facet) || !cursorOK {
		s.Problem(w, 400, "invalid_request", "facet is one of the map's facets; cursor comes from a previous page")
		return
	}
	rows, err := s.Store().ListTopicSummaries(r.Context(), store.TopicSummaryFilter{Map: m, Facet: facet, TopicID: q.Get("topic"), Outliers: q.Get("assignment") == "outlier", Limit: limit, AfterStart: after, AfterUnit: unit})
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		next = encodeTopicCursor(last.UnitStart, store.TopicPageKey(last.UnitID, last.TeamID, ""))
	}
	views, err := s.summaryViews(r, a, rows)
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	s.JSON(w, 200, map[string]any{"summaries": views, "next_cursor": next})
}

func (s *module) listTopicAssignments(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	m, err := s.Store().TopicMapByID(r.Context(), q.Get("map"), a.read)
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	limit, ok := s.topicLimit(w, r, 100, 1000)
	after, unit, cursorOK := parseTopicCursor(q.Get("cursor"))
	if !ok {
		return
	}
	if facet := q.Get("facet"); facet != "" && !corekit.ContainsString(m.Facets, facet) || !cursorOK {
		s.Problem(w, 400, "invalid_request", "facet is one of the map's facets; cursor comes from a previous page")
		return
	}
	rows, err := s.Store().ListTopicAssignments(r.Context(), store.TopicAssignmentFilter{MapID: m.ID, Facet: q.Get("facet"), TopicID: q.Get("topic"), Outliers: q.Get("assignment") == "outlier", Limit: limit + 1, AfterStart: after, AfterUnit: unit})
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		next = encodeTopicCursor(last.UnitStart, store.TopicPageKey(last.UnitID, last.TeamID, last.Facet))
	}
	s.JSON(w, 200, map[string]any{"assignments": rows, "next_cursor": next})
}

// topicPointsMax bounds the scatter: the newest points of the fit.
const topicPointsMax = 5000

// listTopicPoints returns the scatter of a facet: the units the last fit
// placed, with their coordinates and topic. No text: a point's summary is
// read from the summaries route, under its own rule.
func (s *module) listTopicPoints(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, false)
	if !ok {
		return
	}
	m, err := s.Store().TopicMapByID(r.Context(), r.PathValue("id"), a.read)
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	facet := r.URL.Query().Get("facet")
	if !corekit.ContainsString(m.Facets, facet) {
		s.Problem(w, 400, "invalid_request", "facet is one of the map's facets")
		return
	}
	rows, err := s.Store().ListTopicAssignments(r.Context(), store.TopicAssignmentFilter{MapID: m.ID, Facet: facet, Mapped: true, Limit: topicPointsMax + 1})
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	truncated := len(rows) > topicPointsMax
	if truncated {
		rows = rows[:topicPointsMax]
	}
	type point struct {
		TeamID  string  `json:"team_id"`
		UnitID  string  `json:"unit_id"`
		TopicID string  `json:"topic_id"`
		X       float32 `json:"x"`
		Y       float32 `json:"y"`
	}
	points := make([]point, 0, len(rows))
	for _, row := range rows {
		points = append(points, point{row.TeamID, row.UnitID, row.TopicID, *row.X, *row.Y})
	}
	s.JSON(w, 200, map[string]any{"facet": facet, "points": points, "truncated": truncated, "projection": "pca"})
}

// getUnitTopics lists a unit's topics in the live maps the reader sees:
// the chips of a trace or session.
func (s *module) getUnitTopics(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	team, unit := q.Get("team"), q.Get("unit")
	if !s.ValidIdentityID(team) || unit == "" || len(unit) > 256 || !a.read.All && !corekit.ContainsString(a.read.Teams, team) {
		s.JSON(w, 200, map[string]any{"topics": []store.UnitTopic{}})
		return
	}
	found, err := s.Store().UnitTopics(r.Context(), team, []string{unit}, a.read)
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	out := found[unit]
	if out == nil {
		out = []store.UnitTopic{}
	}
	s.JSON(w, 200, map[string]any{"topics": out})
}

func (s *module) getTopic(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, false)
	if !ok {
		return
	}
	t, m, err := s.Store().TopicByID(r.Context(), r.PathValue("id"), a.read)
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	from, to, ok := s.topicWindow(w, r, m)
	if !ok {
		return
	}
	views, _, err := s.topicViews(r, a, m, t.Facet, []store.Topic{t}, from, to)
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	out := map[string]any{"cost_shown": s.EvalCostVisible(r), "topic": views[0], "map": topicMapView{TopicMap: m, CanManage: a.manage.Allows(m.Scope, m.OrganizationID, m.TeamID)}, "query": (&querylang.Expr{Kind: querylang.KindTopic, Topic: querylang.TopicTerm{Mode: querylang.TopicID, Value: t.ID}}).String()}
	if trend, err := s.Store().TopicTrend(r.Context(), m.ID, t.Facet, t.ID, from, to); err == nil {
		out["trend"] = trend
	}
	// The representative summaries, under the content rule.
	if len(t.Representatives) > 0 {
		if rows, err := s.Store().ListTopicSummaries(r.Context(), store.TopicSummaryFilter{Map: m, Facet: t.Facet, Units: t.Representatives, Limit: 10}); err == nil {
			if reps, err := s.summaryViews(r, a, rows); err == nil {
				out["representatives"] = reps
			}
		}
	}
	// The topic's model deployments (the task profile).
	dq := store.TopicMetricsQuery{Map: m, Facet: t.Facet, From: from, To: to, TopicID: t.ID}
	dq.Teams = topicReadScope(m)
	var deployments []store.TopicDeployment
	var derr error
	if s.Base().Spans.AnalyticsStoreEngine() {
		var ch clickhousestore.SpanSink
		if ch, derr = s.EngineSpansFor(r.Context(), dq.Teams); derr == nil {
			deployments, derr = ch.TopicDeployments(r.Context(), dq)
		}
	} else {
		deployments, derr = s.Store().TopicDeployments(r.Context(), dq)
	}
	if derr == nil {
		if !s.EvalCostVisible(r) {
			for i := range deployments {
				deployments[i].CostUSD, deployments[i].AvgCostUSD = nil, nil
			}
		}
		out["deployments"] = deployments
	}
	if children, err := s.Store().ListTopics(r.Context(), m.ID, t.Facet, false, false); err == nil {
		kids := []map[string]any{}
		for _, c := range children {
			if c.ParentID == t.ID {
				kids = append(kids, map[string]any{"id": c.ID, "name": c.Name, "member_count": c.MemberCount})
			}
			if c.ID == t.ParentID {
				out["parent"] = map[string]any{"id": c.ID, "name": c.Name}
			}
		}
		out["children"] = kids
	}
	s.JSON(w, 200, out)
}

func (s *module) patchTopic(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, true)
	if !ok {
		return
	}
	raw, ok := s.ReadAdminJSON(w, r, 4<<10)
	if !ok {
		return
	}
	var in struct {
		Name          *string `json:"name"`
		Description   *string `json:"description"`
		NamePinned    *bool   `json:"name_pinned"`
		FindingsMuted *bool   `json:"findings_muted"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		s.Problem(w, 400, "invalid_request", "A topic's name, description, name_pinned and findings_muted can change")
		return
	}
	if in.Name != nil {
		name := strings.Join(strings.Fields(*in.Name), " ")
		if name == "" || len(name) > topics.MaxNameChars {
			s.Problem(w, 400, "invalid_request", "name takes 1 to 80 characters")
			return
		}
		in.Name = &name
	}
	if in.Description != nil && len(*in.Description) > 400 {
		s.Problem(w, 400, "invalid_request", "description takes at most 400 characters")
		return
	}
	out, err := s.Store().UpdateTopic(store.WithAuditActor(r.Context(), a.session.UserID), r.PathValue("id"), store.TopicPatch{Name: in.Name, Description: in.Description, NamePinned: in.NamePinned, FindingsMuted: in.FindingsMuted}, a.manage, s.RequestID(r))
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	s.JSON(w, 200, out)
}

func (s *module) mergeTopic(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, true)
	if !ok {
		return
	}
	raw, ok := s.ReadAdminJSON(w, r, 1<<10)
	if !ok {
		return
	}
	var in struct {
		Into string `json:"into"`
	}
	if json.Unmarshal(raw, &in) != nil || in.Into == "" {
		s.Problem(w, 400, "invalid_request", "into names the topic that takes the units")
		return
	}
	out, err := s.Store().MergeTopics(store.WithAuditActor(r.Context(), a.session.UserID), r.PathValue("id"), in.Into, a.manage, s.RequestID(r))
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	s.JSON(w, 200, out)
}

// topicDatasetMax bounds the units one import takes from a topic.
const topicDatasetMax = 100

// topicToDataset adds the captured requests of a topic's newest units to a
// dataset, through the dataset's own import: the session's write right on
// the dataset, content_sent:read of the team and the audit of the read are
// that route's, unchanged. Units with no capture the importer can read are
// left out and counted.
func (s *module) topicToDataset(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, true)
	if !ok {
		return
	}
	raw, ok := s.ReadAdminJSON(w, r, 4<<10)
	if !ok {
		return
	}
	var in struct {
		DatasetID     string `json:"dataset_id"`
		Limit         int    `json:"limit"`
		IncludeOutput *bool  `json:"include_output"`
	}
	if json.Unmarshal(raw, &in) != nil || in.DatasetID == "" || in.Limit < 0 || in.Limit > topicDatasetMax {
		s.Problem(w, 400, "invalid_request", "dataset_id is required; limit is 1 to 100 units (default 25)")
		return
	}
	if in.Limit == 0 {
		in.Limit = 25
	}
	t, m, err := s.Store().TopicByID(r.Context(), r.PathValue("id"), a.read)
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	units, err := s.Store().ListTopicAssignments(r.Context(), store.TopicAssignmentFilter{MapID: m.ID, Facet: t.Facet, TopicID: t.ID, Limit: in.Limit})
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	var ids []string
	skipped := 0
	for _, u := range units {
		requests, err := s.Store().TopicUnitRequests(r.Context(), u.TeamID, u.UnitType, u.UnitID, 50)
		if err != nil {
			s.topicsProblem(w, r, err)
			return
		}
		// The unit's newest request that has a capture: its conversation
		// holds the turns before it.
		found := false
		for i := len(requests) - 1; i >= 0 && !found; i-- {
			if _, err := s.Store().GetCapture(r.Context(), u.TeamID, requests[i].RequestID, a.manage.All, a.manage.Teams); err == nil {
				ids, found = append(ids, requests[i].RequestID), true
			}
		}
		if !found {
			skipped++
		}
	}
	if len(ids) == 0 {
		s.Problem(w, 409, "no_captured_units", "No unit of this topic has captured content you can import")
		return
	}
	body, _ := json.Marshal(map[string]any{"request_ids": ids, "include_output": in.IncludeOutput})
	inner, _ := http.NewRequestWithContext(r.Context(), "POST", r.URL.Path, bytes.NewReader(body)) // #nosec G704 -- an in-process request handed to DatasetItemsFromCaptures below, never sent
	inner.Header = r.Header.Clone()
	inner.SetPathValue("id", in.DatasetID)
	inner.Pattern = "POST /api/admin/evals/datasets/{id}/items/from-captures"
	w.Header().Set("X-Topic-Units-Skipped", strconv.Itoa(skipped))
	s.DatasetItemsFromCaptures(w, inner)
}

// topicEvaluatorDraft returns an evaluator a person can save, written from
// a topic: a judge prompt that carries the topic's description and its
// representative summaries (when the reader may read them), and the rule
// filter that targets the topic. Nothing is stored: the evaluator editor
// saves it through its own routes and rights.
func (s *module) topicEvaluatorDraft(w http.ResponseWriter, r *http.Request) {
	a, ok := s.topicsReady(w, r, true)
	if !ok {
		return
	}
	t, m, err := s.Store().TopicByID(r.Context(), r.PathValue("id"), a.read)
	if err != nil {
		s.topicsProblem(w, r, err)
		return
	}
	var b strings.Builder
	issue := t.Facet == topics.FacetIssues
	if issue {
		b.WriteString("Decide whether the answer below shows this defect: \"" + t.Name + "\".\n")
	} else {
		b.WriteString("The request below belongs to the topic \"" + t.Name + "\". Decide whether the answer handles it well.\n")
	}
	if t.Description != "" {
		b.WriteString("\nWhat the topic is: " + t.Description + "\n")
	}
	if len(t.Representatives) > 0 {
		if rows, err := s.Store().ListTopicSummaries(r.Context(), store.TopicSummaryFilter{Map: m, Facet: t.Facet, Units: t.Representatives, Limit: 10}); err == nil {
			if views, err := s.summaryViews(r, a, rows); err == nil {
				first := true
				for _, v := range views {
					if v.Summary == "" {
						continue
					}
					if first {
						b.WriteString("\nExamples of runs in this topic:\n")
						first = false
					}
					b.WriteString("- " + v.Summary + "\n")
				}
			}
		}
	}
	b.WriteString("\nRequest:\n{{input}}\n\nAnswer:\n{{output}}\n")
	if issue {
		b.WriteString("\nScore true when the answer is free of this defect, false when it shows it.")
	} else {
		b.WriteString("\nScore true when the answer handles the request well, false otherwise.")
	}
	query := (&querylang.Expr{Kind: querylang.KindTopic, Topic: querylang.TopicTerm{Facet: t.Facet, Mode: querylang.TopicName, Value: t.Name}}).String()
	s.JSON(w, 200, map[string]any{
		"evaluator":   map[string]any{"team_id": m.TeamID, "name": corekit.BoundText("topic "+lowerTrim(t.Name), 80), "prompt": b.String(), "output": map[string]any{"data_type": "boolean"}},
		"rule_filter": map[string]any{"query": query},
		"note":        "A rule with this filter judges a request when its unit is assigned to the topic, not when the request is captured.",
	})
}
