package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// The monitors API. Reading needs monitors:read, writing
// monitors:manage; monitors:global widens either to every team. Without
// it a session reads the monitors of its teams and manages those of the
// teams it administers, and of those only the teams whose plan includes
// evaluation_monitors. A monitor outside the session's scope answers 404,
// like one that does not exist.

func (s *Server) monitorRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/evaluation/settings", s.evaluationSettings)
	mux.HandleFunc("GET /api/admin/monitors", s.listMonitors)
	mux.HandleFunc("POST /api/admin/monitors", s.createMonitor)
	mux.HandleFunc("POST /api/admin/monitors/backtest", s.backtestMonitorDraft)
	mux.HandleFunc("GET /api/admin/monitors/channels", s.listMonitorChannels)
	mux.HandleFunc("GET /api/admin/monitors/{id}", s.getMonitor)
	mux.HandleFunc("PUT /api/admin/monitors/{id}", s.updateMonitor)
	mux.HandleFunc("DELETE /api/admin/monitors/{id}", s.deleteMonitor)
	mux.HandleFunc("POST /api/admin/monitors/{id}/mute", s.muteMonitor)
	mux.HandleFunc("POST /api/admin/monitors/{id}/test", s.testMonitor)
}

// monitorAccess is what one session may read and change.
type monitorAccess struct {
	session      adminSession
	read, manage store.MonitorVisibility
	canManage    bool
}

// monitorAccessOf derives the scopes from the effective permissions and
// the teams' plans.
func (s *Server) monitorAccessOf(ctx context.Context, c *config.Config, session adminSession) (monitorAccess, error) {
	perms := effectiveConsolePermissions(session)
	a := monitorAccess{session: session, canManage: perms["monitors:manage"], read: store.MonitorVisibility{Teams: []string{}}, manage: store.MonitorVisibility{Teams: []string{}}}
	if !perms["monitors:read"] {
		return a, nil
	}
	if perms["monitors:global"] {
		a.read = store.MonitorVisibility{All: true}
		if a.canManage {
			a.manage = store.MonitorVisibility{All: true}
		}
		return a, nil
	}
	teams, err := s.teamsWithPlanFeature(ctx, c, evaltypes.EvaluationMonitorsFlag, append([]string{}, session.TeamIDs...))
	if err != nil {
		return a, err
	}
	a.read = store.MonitorVisibility{Teams: teams}
	if a.canManage {
		managed := []string{}
		for _, team := range corekit.KeyAdminTeams(c, session) {
			if slices.Contains(teams, team) {
				managed = append(managed, team)
			}
		}
		a.manage = store.MonitorVisibility{Teams: managed}
	}
	return a, nil
}

func (s *Server) monitorsReady(w http.ResponseWriter, r *http.Request, write bool) (monitorAccess, bool) {
	// The session first: an anonymous caller learns nothing about which
	// features are on.
	if !s.requireSession(w, r, write) {
		return monitorAccess{}, false
	}
	if !evaltypes.MonitorsOn(s.current(r)) {
		problem(w, 404, "feature_disabled", "Evaluation monitors are disabled")
		return monitorAccess{}, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Monitor storage unavailable", errNoStorage)
		return monitorAccess{}, false
	}
	session, _ := s.readSession(r)
	access, err := s.monitorAccessOf(r.Context(), s.current(r), session)
	if err != nil {
		s.fail(w, r, 503, "entitlement_unavailable", "Feature plan lookup unavailable", err)
		return monitorAccess{}, false
	}
	return access, true
}

func (s *Server) monitorProblem(w http.ResponseWriter, r *http.Request, err error) {
	var unavailable *copyReadError
	var qe *querylang.Error
	switch {
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "not_found", "Not found")
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "The monitor changed; reload it and try again")
	case errors.Is(err, store.ErrMonitorLimit):
		problem(w, 409, "monitor_limit", "The team has reached evaluation.monitors.max_per_team ("+strconv.Itoa(s.current(r).Evaluation.Monitors.PerTeam())+"), or the gateway its bound of stored monitors")
	case errors.Is(err, store.ErrIdentityExists):
		problem(w, 409, "duplicate", "A monitor with this ID already exists")
	case errors.Is(err, errMonitorQueryDisabled):
		problem(w, 422, "invalid_monitor", "A span_query monitor needs the trace_query feature")
	case errors.Is(err, errAlertSpanStore):
		problem(w, 422, "invalid_monitor", "A span_query monitor needs the span_store feature")
	case errors.Is(err, errMonitorQueryTruncated):
		problem(w, 422, "query_too_broad", "A term of the query matches more traces than one query holds in this range; narrow the query")
	case errors.Is(err, errMonitorEvaluator):
		problem(w, 422, "invalid_monitor", "The evaluator does not exist in this team")
	case errors.Is(err, errMonitorLatencyOff):
		problem(w, 403, "entitlement_forbidden", "Average-latency monitors (trace_latency_monitors) are off, or not in the team's plan")
	case errors.As(err, &qe):
		problem(w, 422, "invalid_monitor", "query: "+qe.Error())
	case errors.Is(err, clickhousestore.ErrEvaluationDimension):
		problem(w, 422, "invalid_monitor", "The query reads a field the analytics store does not hold")
	case errors.As(err, &unavailable):
		s.failAs(w, r, "monitor_read_failed", 503, "analytics_store_unavailable", "The analytics store holding evaluation results or spans is unavailable", err)
	case errors.Is(err, context.DeadlineExceeded) || corekit.IsStatementTimeout(err):
		problem(w, 422, "query_too_costly", "The read ran past its time limit; narrow the query or lengthen every")
	default:
		s.failAs(w, r, "monitor_storage_failed", 503, "storage_unavailable", "Monitor storage unavailable", err)
	}
}

// monitorTypesOffered are the monitor types a new monitor may take: every
// type but trace_latency, which its own flag adds.
func monitorTypesOffered(c *config.Config) []string {
	out := []string{}
	for _, t := range config.MonitorTypes {
		if t != config.MonitorTraceLatency || c.Features[traceLatencyMonitorsFlag] {
			out = append(out, t)
		}
	}
	return out
}

// monitorApplied are a monitor's effective values, defaults filled in.
type monitorApplied struct {
	Comparison       string   `json:"comparison"`
	Threshold        float64  `json:"threshold"`
	WarningThreshold *float64 `json:"warning_threshold,omitempty"`
	Window           string   `json:"window"`
	WindowSeconds    int64    `json:"window_seconds"`
	Every            string   `json:"every"`
	EverySeconds     int64    `json:"every_seconds"`
	MinCount         int      `json:"min_count"`
	NoData           string   `json:"no_data"`
	Renotify         string   `json:"renotify,omitempty"`
	Severity         string   `json:"severity"`
	Assessment       string   `json:"assessment,omitempty"`
	Value            string   `json:"value,omitempty"`
	// Counts is what a span_query monitor counts: spans or traces.
	Counts string `json:"counts,omitempty"`
}

func monitorAppliedView(m config.Monitor) monitorApplied {
	a := m.Applied()
	v := monitorApplied{Comparison: a.Comparison, Threshold: a.Threshold, WarningThreshold: a.WarningThreshold, Window: corekit.ShortDuration(a.WindowD), WindowSeconds: int64(a.WindowD / time.Second), Every: corekit.ShortDuration(a.EveryD), EverySeconds: int64(a.EveryD / time.Second),
		MinCount: a.MinCount, NoData: a.NoData, Severity: a.Severity, Assessment: a.Assessment, Value: a.Value}
	if a.RenotifyD > 0 {
		v.Renotify = corekit.ShortDuration(a.RenotifyD)
	}
	if m.Type == config.MonitorSpanQuery {
		v.Counts = m.MonitorCountScope()
	}
	return v
}

// monitorView is a monitor with its state and what the session may do.
type monitorView struct {
	config.Monitor
	Version   int64      `json:"version,omitempty"`
	CreatedBy string     `json:"created_by,omitempty"`
	UpdatedBy string     `json:"updated_by,omitempty"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	// EvaluationName is the evaluator's name of now, when the monitor
	// names an evaluator: it follows a rename.
	EvaluationName string             `json:"evaluation_name,omitempty"`
	Applied        monitorApplied     `json:"applied"`
	State          store.MonitorState `json:"state"`
	// Link opens what the monitor judged in its last window.
	Link        string `json:"link,omitempty"`
	TracesQuery string `json:"traces_query,omitempty"`
	CanManage   bool   `json:"can_manage"`
	// CanMute also covers YAML monitors inside the session's scope.
	CanMute bool `json:"can_mute"`
}

// monitorViews renders monitors with their states. A state written while
// the team was in another organization is shown as never judged.
func (s *Server) monitorViews(ctx context.Context, c *config.Config, access monitorAccess, monitors []effectiveMonitor) ([]monitorView, error) {
	ids, teams, evaluators := []string{}, []string{}, []string{}
	for _, m := range monitors {
		ids = append(ids, m.ID)
		if !slices.Contains(teams, m.TeamID) {
			teams = append(teams, m.TeamID)
		}
		if m.EvaluatorID != "" && !slices.Contains(evaluators, m.EvaluatorID) {
			evaluators = append(evaluators, m.EvaluatorID)
		}
	}
	states, err := s.store.MonitorStates(ctx, ids)
	if err != nil {
		return nil, err
	}
	orgs, err := s.store.CurrentOrganizations(ctx, teams)
	if err != nil {
		return nil, err
	}
	evs, err := s.store.EvaluatorsByID(ctx, evaluators)
	if err != nil {
		return nil, err
	}
	out := make([]monitorView, 0, len(monitors))
	for _, m := range monitors {
		v := monitorView{Monitor: m.Monitor, Applied: monitorAppliedView(m.Monitor), CanManage: m.Stored != nil && access.manage.Allows(m.TeamID), CanMute: access.manage.Allows(m.TeamID)}
		if m.Stored != nil {
			v.Version, v.CreatedBy, v.UpdatedBy, v.CreatedAt, v.UpdatedAt = m.Stored.Version, m.Stored.CreatedBy, m.Stored.UpdatedBy, &m.Stored.CreatedAt, &m.Stored.UpdatedAt
		}
		st, judged := states[m.ID]
		if !judged || st.Organization != orgs[m.TeamID] || st.Team != m.TeamID {
			// Never judged, or judged under the team's former
			// organization or for another team that had this ID: only
			// the mute remains.
			st = store.MonitorState{State: config.MonitorStateOK, MutedUntil: st.MutedUntil, MutedBy: st.MutedBy}
		}
		v.State = st
		name := m.Evaluation
		if ev, ok := evs[m.EvaluatorID]; ok && ev.TeamID == m.TeamID {
			name, v.EvaluationName = ev.Name, ev.Name
		}
		applied := m.Applied()
		query, scope := monitorTracesQuery(applied, name)
		to := monitorStep(time.Now(), applied.EveryD)
		if st.StepAt != nil {
			to = *st.StepAt
		}
		v.TracesQuery, v.Link = query, monitorLink(c, query, scope, to.Add(-applied.WindowD), to)
		out = append(out, v)
	}
	return out, nil
}

func (s *Server) listMonitors(w http.ResponseWriter, r *http.Request) {
	access, ok := s.monitorsReady(w, r, false)
	if !ok {
		return
	}
	c := s.current(r)
	ctx, cancel := s.adminStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	monitors, err := s.effectiveMonitors(ctx, c, access.read)
	if err != nil {
		s.monitorProblem(w, r, err)
		return
	}
	q := r.URL.Query()
	kept := monitors[:0]
	for _, m := range monitors {
		if v := q.Get("team"); v != "" && m.TeamID != v {
			continue
		}
		if v := q.Get("evaluator_id"); v != "" && m.EvaluatorID != v {
			continue
		}
		if v := q.Get("evaluation"); v != "" && m.Evaluation != v {
			continue
		}
		if v := q.Get("type"); v != "" && m.Type != v {
			continue
		}
		kept = append(kept, m)
	}
	views, err := s.monitorViews(ctx, c, access, kept)
	if err != nil {
		s.monitorProblem(w, r, err)
		return
	}
	summary := map[string]int{config.MonitorStateOK: 0, config.MonitorStateWarn: 0, config.MonitorStateAlert: 0, "paused": 0}
	if state := q.Get("state"); state != "" {
		filtered := views[:0]
		for _, v := range views {
			if v.State.State == state && !v.Disabled || state == "paused" && v.Disabled {
				filtered = append(filtered, v)
			}
		}
		views = filtered
	}
	for _, v := range views {
		if v.Disabled {
			summary["paused"]++
		} else {
			summary[v.State.State]++
		}
	}
	m := c.Evaluation.Monitors
	manageTeams := access.manage.Teams
	if manageTeams == nil {
		manageTeams = []string{}
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{
		"monitors": views, "summary": summary, "types": monitorTypesOffered(c), "can_manage": access.canManage && (access.manage.All || len(access.manage.Teams) > 0),
		"manage_all": access.manage.All, "manage_teams": manageTeams,
		"limits": map[string]any{"max_per_team": m.PerTeam(), "backtest_days": int(m.Backtest() / (24 * time.Hour)), "window_min": corekit.ShortDuration(config.MinMonitorWindow), "window_max": corekit.ShortDuration(config.MaxMonitorWindow),
			"every_min": corekit.ShortDuration(config.MinMonitorEvery), "every_max": corekit.ShortDuration(config.MaxMonitorEvery), "max_channels": config.MaxMonitorChannels, "query_bytes": config.MaxMonitorQueryBytes},
		"features":     map[string]bool{"span_query": c.Features[corekit.TraceQueryFlag] && c.Features["span_store"], "trace_latency": c.Features[traceLatencyMonitorsFlag] && c.Features["span_store"], "alert_channels": c.Features["alert_channels"], "alert_rules": c.Features["alert_rules"]},
		"console_url":  m.ConsoleURL,
		"events":       []string{config.MonitorAlertEvent, config.MonitorRecoveredEvent},
		"no_data":      config.MonitorNoDataPolicies,
		"assessments":  config.MonitorAssessments,
		"comparisons":  config.AlertRuleOperators,
		"severities":   config.AlertSeverities,
		"health_state": config.MonitorHealthStates,
	})
}

// monitorChannelChoice is a channel a monitor of one team may name.
type monitorChannelChoice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Alert and Recovered say which of the two events the channel takes.
	Alert     bool `json:"alert"`
	Recovered bool `json:"recovered"`
}

// monitorChannelChoices lists the channels open to a team's monitors.
func (s *Server) monitorChannelChoices(ctx context.Context, c *config.Config, team string) []monitorChannelChoice {
	out := []monitorChannelChoice{}
	if !c.Features["alert_channels"] {
		return out
	}
	organization, _ := s.store.TeamOrganization(ctx, team)
	for _, ch := range c.Alerting.Channels {
		if config.MonitorChannelOpen(ch, team, organization, true) {
			out = append(out, monitorChannelChoice{ID: ch.ID, Name: ch.Name, Kind: ch.Kind, Alert: slices.Contains(ch.Events, config.MonitorAlertEvent), Recovered: slices.Contains(ch.Events, config.MonitorRecoveredEvent)})
		}
	}
	return out
}

// listMonitorChannels answers the channels a monitor of ?team= may name.
// A team outside the session's reach gets the same answer as a team with
// no channel: nothing about another tenant's channels is told.
func (s *Server) listMonitorChannels(w http.ResponseWriter, r *http.Request) {
	access, ok := s.monitorsReady(w, r, false)
	if !ok {
		return
	}
	team := r.URL.Query().Get("team")
	c := s.current(r)
	out := []monitorChannelChoice{}
	if corekit.SafeIdentityID.MatchString(team) && access.read.Allows(team) {
		ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
		defer cancel()
		out = s.monitorChannelChoices(ctx, c, team)
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"channels": out, "delivery": c.Features["alert_channels"]})
}

// checkMonitorWrite validates a monitor and that the session may store
// it: its team is one the session administers, active, with the plan
// right; its evaluator belongs to the team; each channel it adds is open
// to the team. previous lists the channels a stored monitor already has.
func (s *Server) checkMonitorWrite(ctx context.Context, w http.ResponseWriter, r *http.Request, access monitorAccess, m config.Monitor, previous []string) bool {
	if err := m.Validate(); err != nil {
		problem(w, 422, "invalid_monitor", err.Error())
		return false
	}
	if !access.manage.Allows(m.TeamID) {
		problem(w, 403, "team_forbidden", "This team is outside the session's administration")
		return false
	}
	active, err := s.store.TeamActive(ctx, m.TeamID)
	if err != nil {
		s.monitorProblem(w, r, err)
		return false
	}
	if !active {
		problem(w, 422, "invalid_monitor", "Choose an active team")
		return false
	}
	c := s.current(r)
	if !s.teamMonitorsOn(ctx, c, m.TeamID) {
		problem(w, 403, "entitlement_forbidden", "The team's plan does not include evaluation monitors and evaluation results")
		return false
	}
	if m.Type == config.MonitorSpanQuery && !(c.Features[corekit.TraceQueryFlag] && c.Features["span_store"]) {
		problem(w, 422, "invalid_monitor", "A span_query monitor needs the trace_query and span_store features")
		return false
	}
	if m.Type == config.MonitorTraceLatency {
		if !c.Features["span_store"] || m.Query != "" && !c.Features[corekit.TraceQueryFlag] {
			problem(w, 422, "invalid_monitor", "A trace_latency monitor needs the span_store feature, and trace_query for a query")
			return false
		}
		if on, err := s.teamsWithPlanFeature(ctx, c, traceLatencyMonitorsFlag, []string{m.TeamID}); err != nil || len(on) != 1 {
			problem(w, 403, "entitlement_forbidden", "Average-latency monitors (trace_latency_monitors) are off, or not in the team's plan")
			return false
		}
	}
	if m.EvaluatorID != "" {
		evs, err := s.store.EvaluatorsByID(ctx, []string{m.EvaluatorID})
		if err != nil {
			s.monitorProblem(w, r, err)
			return false
		}
		// One answer for a missing evaluator and one of another team.
		if ev, ok := evs[m.EvaluatorID]; !ok || ev.TeamID != m.TeamID {
			problem(w, 422, "invalid_monitor", "The evaluator does not exist in this team")
			return false
		}
	}
	organization, _ := s.store.TeamOrganization(ctx, m.TeamID)
	for _, id := range m.Channels {
		if slices.Contains(previous, id) {
			continue
		}
		open := false
		for _, ch := range c.Alerting.Channels {
			open = open || ch.ID == id && config.MonitorChannelOpen(ch, m.TeamID, organization, true)
		}
		if !open {
			// One answer for a missing channel and one of another tenant.
			problem(w, 422, "invalid_monitor", "Channel "+id+" does not exist, does not take the "+config.MonitorAlertEvent+" or "+config.MonitorRecoveredEvent+" event, or is not open to this team")
			return false
		}
	}
	return true
}

func cleanMonitor(m *config.Monitor) {
	m.Name, m.Description, m.Query = strings.TrimSpace(m.Name), strings.TrimSpace(m.Description), strings.TrimSpace(m.Query)
	m.Evaluation, m.Value, m.Source = strings.TrimSpace(m.Evaluation), strings.TrimSpace(m.Value), ""
}

func (s *Server) declaredMonitors(c *config.Config, team string) int {
	n := 0
	for _, m := range c.Evaluation.Monitors.Items {
		if m.TeamID == team {
			n++
		}
	}
	return n
}

func (s *Server) createMonitor(w http.ResponseWriter, r *http.Request) {
	access, ok := s.monitorsReady(w, r, true)
	if !ok {
		return
	}
	var m config.Monitor
	if !decodeAdminJSON(w, r, &m, 32<<10) {
		return
	}
	if m.ID != "" || m.Source != "" {
		problem(w, 400, "invalid_request", "The gateway assigns the monitor ID")
		return
	}
	id, err := store.NewMonitorID()
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot create a monitor ID", err)
		return
	}
	m.ID = id
	cleanMonitor(&m)
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if !s.checkMonitorWrite(ctx, w, r, access, m, nil) {
		return
	}
	c := s.current(r)
	stored, err := s.store.CreateMonitor(ctx, m, s.declaredMonitors(c, m.TeamID), c.Evaluation.Monitors.PerTeam(), requestIDOf(r))
	if err != nil {
		s.monitorProblem(w, r, err)
		return
	}
	s.kickMonitors()
	views, err := s.monitorViews(ctx, c, access, []effectiveMonitor{{Monitor: stored.Monitor, Stored: &stored}})
	if err != nil || len(views) != 1 {
		s.monitorProblem(w, r, errors.Join(err, errors.New("monitor view")))
		return
	}
	corekit.WriteManagedJSON(w, 201, views[0])
}

// findMonitor returns a monitor of either source inside v.
func (s *Server) findMonitor(ctx context.Context, c *config.Config, id string, v store.MonitorVisibility) (effectiveMonitor, error) {
	for _, m := range c.Evaluation.Monitors.Items {
		if m.ID == id {
			if !v.Allows(m.TeamID) {
				return effectiveMonitor{}, store.ErrIdentityNotFound
			}
			m.Source = "yaml"
			return effectiveMonitor{Monitor: m}, nil
		}
	}
	stored, err := s.store.StoredMonitorByID(ctx, id, v)
	if err != nil {
		return effectiveMonitor{}, err
	}
	return effectiveMonitor{Monitor: stored.Monitor, Stored: &stored}, nil
}

// monitorYAML is a monitor as the configuration declares it, without the
// fields left at their defaults.
type monitorYAML struct {
	ID               string   `yaml:"id"`
	Name             string   `yaml:"name"`
	Description      string   `yaml:"description,omitempty"`
	TeamID           string   `yaml:"team_id"`
	Type             string   `yaml:"type"`
	Evaluation       string   `yaml:"evaluation,omitempty"`
	EvaluatorID      string   `yaml:"evaluator_id,omitempty"`
	Assessment       string   `yaml:"assessment,omitempty"`
	Value            string   `yaml:"value,omitempty"`
	Query            string   `yaml:"query,omitempty"`
	Comparison       string   `yaml:"comparison,omitempty"`
	Threshold        *float64 `yaml:"threshold,omitempty"`
	WarningThreshold *float64 `yaml:"warning_threshold,omitempty"`
	Window           string   `yaml:"window,omitempty"`
	Every            string   `yaml:"every,omitempty"`
	MinCount         int      `yaml:"min_count,omitempty"`
	NoData           string   `yaml:"no_data,omitempty"`
	Renotify         string   `yaml:"renotify,omitempty"`
	Severity         string   `yaml:"severity,omitempty"`
	Channels         []string `yaml:"channels,omitempty"`
	Disabled         bool     `yaml:"disabled,omitempty"`
}

// monitorAsYAML writes a monitor as an evaluation.monitors.items entry.
// A stored monitor's ID (mon_...) is kept: it is a valid YAML ID, and
// keeping it lets the declared monitor take over the stored one's place.
func monitorAsYAML(m config.Monitor) string {
	y := monitorYAML{ID: m.ID, Name: m.Name, Description: m.Description, TeamID: m.TeamID, Type: m.Type, Evaluation: m.Evaluation, EvaluatorID: m.EvaluatorID, Assessment: m.Assessment, Value: m.Value, Query: m.Query,
		Comparison: m.Comparison, WarningThreshold: m.WarningThreshold, Window: m.Window, Every: m.Every, MinCount: m.MinCount, NoData: m.NoData, Renotify: m.Renotify, Severity: m.Severity, Channels: m.Channels, Disabled: m.Disabled}
	if m.Type != config.MonitorHealth {
		y.Threshold = &m.Threshold
	}
	doc := map[string]any{"evaluation": map[string]any{"monitors": map[string]any{"items": []monitorYAML{y}}}}
	raw, err := yaml.Marshal(doc)
	if err != nil {
		return ""
	}
	return string(raw)
}

// monitorExample is the body a webhook channel would receive for the
// monitor in the given state: the documented schema with the monitor's
// own values.
func (s *Server) monitorExample(ctx context.Context, c *config.Config, m config.AppliedMonitor, value *float64, count int64) map[string]any {
	at := monitorStep(time.Now(), m.EveryD)
	if value == nil && m.Type != config.MonitorPassRate {
		v := m.Threshold
		value = &v
	}
	if value == nil {
		v := m.Threshold
		value = &v
	}
	notice := s.monitorNoticeOf(ctx, c, m, config.MonitorStateAlert, config.MonitorStateOK, monitorJudgement{Value: value, Count: count, State: config.MonitorStateAlert}, at)
	notice.TransitionID = "mtr_example"
	p := alertPayload{Event: config.MonitorAlertEvent, DeliveryID: "<channel>:aevt_example", SentAt: at, Monitor: &notice}
	p.Message = alertText(c, p)
	return map[string]any{"event": p.Event, "delivery_id": p.DeliveryID, "sent_at": p.SentAt, "monitor": notice, "message": p.Message,
		"headers": map[string]string{"X-Gateway-Event": p.Event, "Idempotency-Key": p.DeliveryID, "X-Gateway-Signature": "t=<unix seconds>,v1=<hex HMAC-SHA256 of \"<t>.<body>\" with the channel's signing secret>"}}
}

func (s *Server) getMonitor(w http.ResponseWriter, r *http.Request) {
	access, ok := s.monitorsReady(w, r, false)
	if !ok {
		return
	}
	c := s.current(r)
	ctx, cancel := s.adminStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	m, err := s.findMonitor(ctx, c, r.PathValue("id"), access.read)
	if err != nil {
		s.monitorProblem(w, r, err)
		return
	}
	views, err := s.monitorViews(ctx, c, access, []effectiveMonitor{m})
	if err != nil || len(views) != 1 {
		s.monitorProblem(w, r, errors.Join(err, errors.New("monitor view")))
		return
	}
	transitions, err := s.store.MonitorTransitions(ctx, m.ID, access.read, 100)
	if err != nil {
		s.monitorProblem(w, r, err)
		return
	}
	ids := make([]string, 0, len(transitions))
	for _, t := range transitions {
		ids = append(ids, t.ID)
	}
	deliveries, err := s.store.MonitorDeliveries(ctx, ids)
	if err != nil {
		s.monitorProblem(w, r, err)
		return
	}
	history := make([]map[string]any, 0, len(transitions))
	for _, t := range transitions {
		sent := deliveries[t.ID]
		if sent == nil {
			sent = []store.MonitorDelivery{}
		}
		row := map[string]any{"deliveries": sent, "id": t.ID, "kind": t.Kind, "from": t.From, "to": t.To, "at": t.At, "value": t.Value, "count": t.Count, "window_from": t.WindowFrom, "window_to": t.WindowTo, "channels": t.Channels, "muted": t.Muted}
		if n, err := monitorNoticeOfTransition(t); err == nil {
			row["link"], row["severity"] = n.Link, n.Severity
		}
		history = append(history, row)
	}
	view := views[0]
	corekit.WriteManagedJSON(w, 200, map[string]any{"monitor": view, "transitions": history, "yaml": monitorAsYAML(m.Monitor), "channels": s.monitorChannelChoices(ctx, c, m.TeamID),
		"example_payload": s.monitorExample(ctx, c, m.Applied(), view.State.Value, view.State.Count)})
}

func (s *Server) updateMonitor(w http.ResponseWriter, r *http.Request) {
	access, ok := s.monitorsReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		config.Monitor
		Version int64 `json:"version"`
	}
	if !decodeAdminJSON(w, r, &in, 32<<10) {
		return
	}
	id := r.PathValue("id")
	c := s.current(r)
	for _, y := range c.Evaluation.Monitors.Items {
		if y.ID == id {
			if !access.read.Allows(y.TeamID) {
				problem(w, 404, "not_found", "Not found")
				return
			}
			problem(w, 409, "yaml_managed", "This monitor is declared in YAML and is read-only here")
			return
		}
	}
	if in.ID != "" && in.ID != id {
		problem(w, 400, "invalid_request", "The monitor ID cannot change")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	current, err := s.store.StoredMonitorByID(ctx, id, access.manage)
	if err != nil {
		s.monitorProblem(w, r, err)
		return
	}
	m := in.Monitor
	m.ID = id
	if m.TeamID == "" {
		m.TeamID = current.TeamID
	}
	if m.TeamID != current.TeamID {
		problem(w, 422, "invalid_monitor", "A monitor stays with its team; create another for a different team")
		return
	}
	cleanMonitor(&m)
	if !s.checkMonitorWrite(ctx, w, r, access, m, current.Channels) {
		return
	}
	if current.Version != in.Version {
		s.monitorProblem(w, r, store.ErrConflict)
		return
	}
	// The edited monitor is judged afresh: the alert of its former rule
	// is closed, for the channels that were told of it too.
	s.closeMonitor(ctx, c, current.Monitor, "edited")
	stored, err := s.store.UpdateMonitor(ctx, m, in.Version, access.manage, requestIDOf(r))
	if err != nil {
		s.monitorProblem(w, r, err)
		return
	}
	s.kickMonitors()
	views, err := s.monitorViews(ctx, c, access, []effectiveMonitor{{Monitor: stored.Monitor, Stored: &stored}})
	if err != nil || len(views) != 1 {
		s.monitorProblem(w, r, errors.Join(err, errors.New("monitor view")))
		return
	}
	corekit.WriteManagedJSON(w, 200, views[0])
}

func (s *Server) deleteMonitor(w http.ResponseWriter, r *http.Request) {
	access, ok := s.monitorsReady(w, r, true)
	if !ok {
		return
	}
	id := r.PathValue("id")
	version, err := strconv.ParseInt(r.URL.Query().Get("version"), 10, 64)
	if err != nil || version < 1 {
		problem(w, 400, "invalid_request", "version is required")
		return
	}
	for _, y := range s.current(r).Evaluation.Monitors.Items {
		if y.ID == id {
			if !access.read.Allows(y.TeamID) {
				problem(w, 404, "not_found", "Not found")
				return
			}
			problem(w, 409, "yaml_managed", "This monitor is declared in YAML and is read-only here")
			return
		}
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	current, err := s.store.StoredMonitorByID(ctx, id, access.manage)
	if err == nil && current.Version != version {
		err = store.ErrConflict
	}
	if err != nil {
		s.monitorProblem(w, r, err)
		return
	}
	// Nothing would ever close the alert of a monitor that is gone: it is
	// closed first, for the channels that were told of it too.
	s.closeMonitor(ctx, s.current(r), current.Monitor, "deleted")
	if err := s.store.DeleteMonitor(ctx, id, version, access.manage, requestIDOf(r)); err != nil {
		s.monitorProblem(w, r, err)
		return
	}
	w.WriteHeader(204)
}

// muteMonitor silences a monitor's notifications for a duration, or ends
// the mute with an empty duration. It applies to YAML monitors too: the
// mute is operational state, not configuration. A muted monitor keeps
// being judged and keeps its history.
func (s *Server) muteMonitor(w http.ResponseWriter, r *http.Request) {
	access, ok := s.monitorsReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Duration string `json:"duration"`
	}
	if !decodeAdminJSON(w, r, &in, 1<<10) {
		return
	}
	var until *time.Time
	if in.Duration != "" {
		d, ok := parseAlertMute(w, in.Duration)
		if !ok {
			return
		}
		at := time.Now().Add(d)
		until = &at
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	m, err := s.findMonitor(ctx, s.current(r), r.PathValue("id"), access.manage)
	if err != nil {
		s.monitorProblem(w, r, err)
		return
	}
	if err := s.store.MuteMonitor(ctx, m.ID, m.TeamID, until, requestIDOf(r)); err != nil {
		s.monitorProblem(w, r, err)
		return
	}
	views, err := s.monitorViews(ctx, s.current(r), access, []effectiveMonitor{m})
	if err != nil || len(views) != 1 {
		s.monitorProblem(w, r, errors.Join(err, errors.New("monitor view")))
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"state": views[0].State})
}

// testMonitor queues a test notification of the monitor for its channels:
// the same event, signature and delivery path as a real alert, marked
// kind test. Its outcome shows in the channel's deliveries.
func (s *Server) testMonitor(w http.ResponseWriter, r *http.Request) {
	access, ok := s.monitorsReady(w, r, true)
	if !ok {
		return
	}
	c := s.current(r)
	ctx, cancel := s.adminStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	m, err := s.findMonitor(ctx, c, r.PathValue("id"), access.manage)
	if err != nil {
		s.monitorProblem(w, r, err)
		return
	}
	applied := m.Applied()
	organization, _ := s.store.TeamOrganization(ctx, m.TeamID)
	channels := monitorChannels(c, m.Monitor, organization, config.MonitorAlertEvent)
	if len(channels) == 0 {
		problem(w, 422, "no_channel", "The monitor has no channel that takes "+config.MonitorAlertEvent+" and is open to its team, or alert_channels is off")
		return
	}
	// The state as the reader sees it: never another team's or a former
	// organization's value.
	var st store.MonitorState
	if views, err := s.monitorViews(ctx, c, access, []effectiveMonitor{m}); err == nil && len(views) == 1 {
		st = views[0].State
	}
	value := st.Value
	if value == nil {
		v := applied.Threshold
		value = &v
	}
	at := monitorStep(time.Now(), applied.EveryD)
	notice := s.monitorNoticeOf(ctx, c, applied, "test", config.MonitorStateOK, monitorJudgement{Value: value, Count: st.Count, State: config.MonitorStateAlert}, at)
	detail, _ := json.Marshal(notice)
	t, err := s.store.RecordMonitorTest(ctx, store.MonitorTransition{MonitorID: m.ID, TeamID: m.TeamID, Organization: organization, From: config.MonitorStateOK, To: config.MonitorStateAlert, Value: value, Count: st.Count,
		WindowFrom: notice.WindowFrom, WindowTo: notice.WindowTo, Detail: detail, Channels: channels}, config.MonitorAlertEvent)
	if err != nil {
		s.monitorProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 202, map[string]any{"queued": len(channels), "channels": channels, "transition_id": t.ID})
}

// backtestMonitorDraft replays a monitor that may not be stored yet over
// the last days. It checks the draft exactly as a create would and writes
// nothing.
func (s *Server) backtestMonitorDraft(w http.ResponseWriter, r *http.Request) {
	access, ok := s.monitorsReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		config.Monitor
		Version int64 `json:"version"`
	}
	if !decodeAdminJSON(w, r, &in, 32<<10) {
		return
	}
	m := in.Monitor
	c := s.current(r)
	ctx, cancel := s.adminStoreContext(r.Context(), monitorReadTimeout+10*time.Second)
	defer cancel()
	var previous []string
	if m.ID != "" {
		// An existing monitor being edited keeps the channels it has.
		current, err := s.findMonitor(ctx, c, m.ID, access.manage)
		if err != nil {
			s.monitorProblem(w, r, err)
			return
		}
		previous = current.Channels
	} else {
		m.ID = "draft"
	}
	cleanMonitor(&m)
	if !s.checkMonitorWrite(ctx, w, r, access, m, previous) {
		return
	}
	applied := m.Applied()
	out, err := s.backtestMonitor(ctx, c, applied, time.Now())
	if err != nil {
		s.monitorProblem(w, r, err)
		return
	}
	var last *float64
	var count int64
	if n := len(out.Points); n > 0 {
		last, count = out.Points[n-1].Value, out.Points[n-1].Count
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"backtest": out, "applied": monitorAppliedView(m), "example_payload": s.monitorExample(ctx, c, applied, last, count)})
}
