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

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// The admin API of alert rules and alerts.
//
// Access is decided from the session's effective permissions, never from
// its role name: alert_rules:read lists alerts and rules, alert_rules:manage
// changes them, and alert_rules:global widens both from the session's own
// teams and organization to every team, every organization and the global
// (operational) rules. A custom role narrows each as a ceiling. An object
// outside the session's scope answers 404, exactly as a missing one.

func (s *Server) alertRuleRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/alerts", s.listAlerts)
	mux.HandleFunc("GET /api/admin/alerts/{id}", s.getAlert)
	mux.HandleFunc("POST /api/admin/alerts/{id}/{action}", s.changeAlert)
	mux.HandleFunc("GET /api/admin/alert-rules", s.listAlertRules)
	mux.HandleFunc("POST /api/admin/alert-rules", s.createAlertRule)
	mux.HandleFunc("POST /api/admin/alert-rules/preview", s.previewAlertRule)
	mux.HandleFunc("PUT /api/admin/alert-rules/{id}", s.updateAlertRule)
	mux.HandleFunc("DELETE /api/admin/alert-rules/{id}", s.deleteAlertRule)
	mux.HandleFunc("POST /api/admin/alert-rules/{id}/mute", s.muteAlertRule)
}

// alertAccess is what one session may read and change.
type alertAccess struct {
	session adminSession
	read    store.AlertVisibility
	manage  store.AlertVisibility
	// canManage is false for a reader: manage then matches nothing.
	canManage bool
}

// alertAccessOf derives the scopes from the effective permissions.
func alertAccessOf(c *config.Config, session adminSession) alertAccess {
	perms := effectiveConsolePermissions(session)
	a := alertAccess{session: session, canManage: perms["alert_rules:manage"]}
	if !perms["alert_rules:read"] {
		return a
	}
	if perms["alert_rules:global"] {
		a.read = store.AlertVisibility{All: true}
		a.manage = store.AlertVisibility{All: a.canManage}
		return a
	}
	a.read = store.AlertVisibility{Teams: append([]string{}, session.TeamIDs...), Organization: session.OrganizationID, Recorded: true}
	if a.canManage {
		a.manage = store.AlertVisibility{Teams: corekit.KeyAdminTeams(c, session), Organization: session.OrganizationID}
	}
	return a
}

func (s *Server) alertRulesReady(w http.ResponseWriter, r *http.Request, write bool) (alertAccess, bool) {
	// The session first, as on the channel routes: an anonymous caller
	// learns nothing about which features are on.
	if !s.requireSession(w, r, write) {
		return alertAccess{}, false
	}
	if !s.current(r).Features["alert_rules"] {
		problem(w, 404, "feature_disabled", "Alert rules are disabled")
		return alertAccess{}, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Alert storage unavailable", errNoStorage)
		return alertAccess{}, false
	}
	session, _ := s.readSession(r)
	return alertAccessOf(s.current(r), session), true
}

func (s *Server) alertProblem(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "not_found", "Not found")
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "The rule changed; reload it and try again")
	case errors.Is(err, store.ErrAlertState):
		problem(w, 409, "invalid_state", "The alert state does not allow this action")
	case errors.Is(err, store.ErrAlertRuleLimit):
		problem(w, 409, "rule_limit", "The gateway stores at most "+strconv.Itoa(store.MaxStoredAlertRules)+" alert rules")
	case errors.Is(err, store.ErrIdentityExists):
		problem(w, 409, "duplicate", "A rule with this ID already exists")
	default:
		s.failAs(w, r, "alert_storage_failed", 503, "storage_unavailable", "Alert storage unavailable", err)
	}
}

func splitQueryList(v string, allowed []string) ([]string, bool) {
	if v == "" {
		return nil, true
	}
	out := []string{}
	for _, part := range strings.Split(v, ",") {
		if !slices.Contains(allowed, part) || slices.Contains(out, part) {
			return nil, false
		}
		out = append(out, part)
	}
	return out, true
}

var alertStates = []string{"open", "acknowledged", "resolved"}

func (s *Server) listAlerts(w http.ResponseWriter, r *http.Request) {
	access, ok := s.alertRulesReady(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	f := store.AlertFilter{RuleID: q.Get("rule_id"), Team: q.Get("team"), Organization: q.Get("organization"), Scope: q.Get("scope"), Query: q.Get("q"), Source: q.Get("source")}
	var okStates, okSeverities bool
	f.States, okStates = splitQueryList(q.Get("state"), alertStates)
	f.Severities, okSeverities = splitQueryList(q.Get("severity"), config.AlertSeverities)
	if !okStates || !okSeverities || f.Source != "" && !alertSignalSource(f.Source) || len(f.RuleID) > 128 || len(f.Query) > 100 || f.Team != "" && !corekit.SafeIdentityID.MatchString(f.Team) || f.Organization != "" && !organizationRef.MatchString(f.Organization) ||
		f.Scope != "" && f.Scope != config.AlertScopeGlobal && f.Scope != config.AlertScopeOrganization && f.Scope != config.AlertScopeTeam {
		problem(w, 400, "invalid_request", "Invalid alert filter")
		return
	}
	f.Limit = 50
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			problem(w, 400, "invalid_request", "limit must be from 1 to 200")
			return
		}
		f.Limit = n
	}
	if cursor := q.Get("cursor"); cursor != "" {
		at, id, found := strings.Cut(cursor, ".")
		micros, err := strconv.ParseInt(at, 10, 64)
		if !found || err != nil || len(id) > 64 || id == "" {
			problem(w, 400, "invalid_request", "Invalid cursor")
			return
		}
		f.BeforeAt, f.BeforeID = time.UnixMicro(micros).UTC(), id
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	page, err := s.store.ListAlerts(ctx, f, access.read)
	if err != nil {
		s.alertProblem(w, r, err)
		return
	}
	counts, err := s.store.CountAlerts(ctx, access.read)
	if err != nil {
		s.alertProblem(w, r, err)
		return
	}
	manageable := make([]bool, len(page.Items))
	for i, a := range page.Items {
		manageable[i] = access.manage.Allows(a.Scope, a.OrganizationID, a.TeamID)
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": page.Items, "can_manage": manageable, "next_cursor": page.NextCursor, "counts": counts})
}

func (s *Server) getAlert(w http.ResponseWriter, r *http.Request) {
	access, ok := s.alertRulesReady(w, r, false)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	a, err := s.store.AlertByID(ctx, r.PathValue("id"), access.read)
	if err != nil {
		s.alertProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"alert": a, "can_manage": access.manage.Allows(a.Scope, a.OrganizationID, a.TeamID)})
}

// Mute durations an operator may ask for.
const (
	minAlertMute = time.Minute
	maxAlertMute = 30 * 24 * time.Hour
)

func parseAlertMute(w http.ResponseWriter, raw string) (time.Duration, bool) {
	d, err := time.ParseDuration(raw)
	if err != nil || d < minAlertMute || d > maxAlertMute {
		problem(w, 400, "invalid_request", "duration must be from 1m to 720h")
		return 0, false
	}
	return d, true
}

func (s *Server) changeAlert(w http.ResponseWriter, r *http.Request) {
	access, ok := s.alertRulesReady(w, r, true)
	if !ok {
		return
	}
	action := r.PathValue("action")
	var in struct {
		Duration string `json:"duration"`
	}
	if !decodeAdminJSON(w, r, &in, 1<<10) {
		return
	}
	change := store.AlertChange{Action: action}
	switch action {
	case "acknowledge", "resolve", "unmute":
		if in.Duration != "" {
			problem(w, 400, "invalid_request", "duration applies only to mute")
			return
		}
	case "mute":
		d, ok := parseAlertMute(w, in.Duration)
		if !ok {
			return
		}
		change.Until = time.Now().Add(d)
	default:
		problem(w, 404, "not_found", "Unknown alert action")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	id := r.PathValue("id")
	if action == "resolve" {
		// The resolution goes to the channels the rule delivers to now.
		if current, err := s.store.AlertByID(ctx, id, access.manage); err == nil {
			change.Channels = s.alertChannelsOfAlert(ctx, s.current(r), current)
		}
	}
	a, err := s.store.ChangeAlert(ctx, id, change, access.manage, requestIDOf(r))
	if err != nil {
		s.alertProblem(w, r, err)
		return
	}
	if transition := map[string]string{"acknowledge": "acknowledged", "resolve": "resolved"}[action]; transition != "" {
		s.noteAlert(r.Context(), transition, a, nil)
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"alert": a, "can_manage": true})
}

// alertChannelsOfAlert finds the channels of the rule that raised an
// alert, for its resolution; none when the rule no longer exists.
func (s *Server) alertChannelsOfAlert(ctx context.Context, c *config.Config, a store.Alert) []string {
	if a.Source != "rule" {
		return nil
	}
	rules, err := s.effectiveAlertRules(ctx, c)
	if err != nil {
		return nil
	}
	for _, r := range rules {
		if r.ID == a.RuleID {
			return s.alertRuleChannels(ctx, c, r.AlertRule)
		}
	}
	return nil
}

// alertRuleView is a rule with its state and what the session may do.
type alertRuleView struct {
	config.AlertRule
	Version   int64                `json:"version,omitempty"`
	CreatedBy string               `json:"created_by,omitempty"`
	UpdatedBy string               `json:"updated_by,omitempty"`
	CreatedAt *time.Time           `json:"created_at,omitempty"`
	UpdatedAt *time.Time           `json:"updated_at,omitempty"`
	Applied   alertRuleApplied     `json:"applied"`
	State     store.AlertRuleState `json:"state"`
	CanManage bool                 `json:"can_manage"`
	// CanMute also covers YAML rules inside the session's scope.
	CanMute bool `json:"can_mute"`
}

// alertRuleApplied are a rule's effective values, defaults filled in.
type alertRuleApplied struct {
	Mode            string  `json:"mode"`
	Signal          string  `json:"signal"`
	Metric          string  `json:"metric,omitempty"`
	Operator        string  `json:"operator,omitempty"`
	Threshold       float64 `json:"threshold"`
	Window          string  `json:"window,omitempty"`
	Schedule        string  `json:"schedule,omitempty"`
	Every           string  `json:"every,omitempty"`
	Severity        string  `json:"severity"`
	Cooldown        string  `json:"cooldown"`
	Multiplier      float64 `json:"multiplier,omitempty"`
	MinimumIncrease float64 `json:"minimum_increase,omitempty"`
	BaselineDays    int     `json:"baseline_days,omitempty"`
	MinSamples      int     `json:"min_samples,omitempty"`
}

func alertRuleAppliedView(r config.AlertRule) alertRuleApplied {
	a := r.Applied()
	v := alertRuleApplied{Mode: a.Mode, Signal: a.Signal, Severity: a.Severity, Cooldown: a.CooldownD.String(), MinSamples: a.MinSamples}
	if a.Mode == config.AlertModeScheduled {
		v.Metric, v.Operator, v.Threshold, v.Window = a.Metric, a.Operator, a.Threshold, a.WindowD.String()
		if a.Cron != nil {
			v.Schedule = a.Schedule
		} else {
			v.Every = a.EveryD.String()
		}
	}
	if a.Builtin != "" {
		v.Operator, v.Threshold = "", 0
		v.Multiplier, v.MinimumIncrease, v.BaselineDays = a.Multiplier, a.MinimumIncrease, a.BaselineDays
	}
	return v
}

// alertChannelChoice is a channel a session may attach to a rule: its ID
// and name, and which of the session's own scopes it is open to. The
// channel's full owner lists are never shown: they name other tenants.
type alertChannelChoice struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Kind         string   `json:"kind"`
	Global       bool     `json:"global"`
	Organization bool     `json:"organization"`
	Teams        []string `json:"teams"`
	// RuleOrganizations and RuleTeams are the channel's owner lists, for a
	// session with every scope only (it already manages or reads the
	// channels): the editor offers the channel to a team or organization
	// rule only when that owner is listed.
	RuleOrganizations []string `json:"rule_organizations,omitempty"`
	RuleTeams         []string `json:"rule_teams,omitempty"`
}

// alertChannelChoices lists the channels the session may attach.
func (s *Server) alertChannelChoices(ctx context.Context, c *config.Config, access alertAccess) []alertChannelChoice {
	out := []alertChannelChoice{}
	if !access.canManage {
		return out
	}
	orgs := map[string]string{}
	for _, team := range access.manage.Teams {
		orgs[team], _ = s.store.TeamOrganization(ctx, team)
	}
	for _, ch := range c.Alerting.Channels {
		if ch.Disabled || !slices.Contains(ch.Events, config.AlertRuleEvent) {
			continue
		}
		choice := alertChannelChoice{ID: ch.ID, Name: ch.Name, Kind: ch.Kind, Global: access.manage.All, Teams: []string{}}
		if access.manage.All {
			choice.RuleOrganizations, choice.RuleTeams = ch.RuleOrganizations, ch.RuleTeams
		}
		choice.Organization = access.manage.Organization != "" && alertChannelOpenTo(ch, config.AlertScopeOrganization, access.manage.Organization, "")
		for _, team := range access.manage.Teams {
			if alertChannelOpenTo(ch, config.AlertScopeTeam, orgs[team], team) {
				choice.Teams = append(choice.Teams, team)
			}
		}
		if choice.Global || choice.Organization || len(choice.Teams) > 0 {
			out = append(out, choice)
		}
	}
	return out
}

func (s *Server) listAlertRules(w http.ResponseWriter, r *http.Request) {
	access, ok := s.alertRulesReady(w, r, false)
	if !ok {
		return
	}
	c := s.current(r)
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	rules, err := s.effectiveAlertRules(ctx, c)
	if err != nil {
		s.alertProblem(w, r, err)
		return
	}
	visible := []effectiveAlertRule{}
	ids := []string{}
	for _, rule := range rules {
		// The scope filter comes before the count and the state lookup.
		if access.read.Allows(rule.Scope, rule.OrganizationID, rule.TeamID) {
			visible = append(visible, rule)
			ids = append(ids, rule.ID)
		}
	}
	states, err := s.store.AlertRuleStates(ctx, ids)
	if err != nil {
		s.alertProblem(w, r, err)
		return
	}
	views := make([]alertRuleView, 0, len(visible))
	for _, rule := range visible {
		v := alertRuleView{AlertRule: rule.AlertRule, Applied: alertRuleAppliedView(rule.AlertRule), State: states[rule.ID]}
		if rule.Stored != nil {
			v.Version, v.CreatedBy, v.UpdatedBy, v.CreatedAt, v.UpdatedAt = rule.Stored.Version, rule.Stored.CreatedBy, rule.Stored.UpdatedBy, &rule.Stored.CreatedAt, &rule.Stored.UpdatedAt
			v.CanManage = access.manage.Allows(rule.Scope, rule.OrganizationID, rule.TeamID)
		}
		v.CanMute = access.manage.Allows(rule.Scope, rule.OrganizationID, rule.TeamID)
		views = append(views, v)
	}
	scopes := []string{}
	if access.manage.All {
		scopes = append(scopes, config.AlertScopeGlobal, config.AlertScopeOrganization, config.AlertScopeTeam)
	} else if access.canManage {
		if access.manage.Organization != "" {
			scopes = append(scopes, config.AlertScopeOrganization)
		}
		if len(access.manage.Teams) > 0 {
			scopes = append(scopes, config.AlertScopeTeam)
		}
	}
	teams := access.manage.Teams
	if teams == nil {
		teams = []string{}
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{
		// The same names as the YAML block alerting.alert_rules.
		"alert_rules": map[string]any{"tick": c.Alerting.Rules.AppliedTick().String(), "items": views},
		"catalog": map[string]any{
			"signals":   alertSignalCatalog(c),
			"builtin":   config.AlertBuiltinRules,
			"operators": config.AlertRuleOperators, "filter_ops": config.AlertFilterOps, "severities": config.AlertSeverities,
			"limits": map[string]any{"filters": config.MaxAlertRuleFilters, "filter_values": config.MaxAlertRuleFilterValues, "channels": config.MaxAlertRuleChannels, "rules": store.MaxStoredAlertRules},
		},
		"write": map[string]any{"scopes": scopes, "teams": teams, "organization": access.manage.Organization, "all": access.manage.All},
		// Whether delivery is on and the span store holds spans to match.
		"delivery": c.Features["alert_channels"], "span_store": c.Features["span_store"],
		"channels": s.alertChannelChoices(ctx, c, access),
	})
}

// checkAlertRuleWrite validates a rule in full for a session: the shape,
// the scope the session may write, that the owner exists, and that every
// channel is open to that scope. previous lists the channels a stored rule
// already has: an editor may keep those even when it could not add them.
func (s *Server) checkAlertRuleWrite(ctx context.Context, w http.ResponseWriter, r *http.Request, access alertAccess, rule config.AlertRule, previous []string) bool {
	if err := rule.Validate(); err != nil {
		problem(w, 422, "invalid_alert_rule", err.Error())
		return false
	}
	if rule.Signal == config.AlertSignalPrompts && !s.current(r).Features[config.PromptEventsFlag] {
		problem(w, 409, "feature_disabled", "A rule over prompt events needs the prompt_events feature")
		return false
	}
	if rule.Signal == config.AlertSignalExperiments && !evaltypes.ExperimentTracesOn(s.current(r)) {
		problem(w, 409, "feature_disabled", "A rule over finished experiments needs the experiment_traces feature")
		return false
	}
	if !access.manage.Allows(rule.Scope, rule.OrganizationID, rule.TeamID) {
		problem(w, 403, "scope_forbidden", "This scope is outside the session's administration")
		return false
	}
	organization := rule.OrganizationID
	switch rule.Scope {
	case config.AlertScopeTeam:
		active, err := s.store.TeamActive(ctx, rule.TeamID)
		if err != nil {
			s.alertProblem(w, r, err)
			return false
		}
		if !active {
			problem(w, 422, "invalid_alert_rule", "Choose an active team")
			return false
		}
		organization, _ = s.store.TeamOrganization(ctx, rule.TeamID)
	case config.AlertScopeOrganization:
		if _, err := s.store.GetOrganization(ctx, rule.OrganizationID); err != nil {
			problem(w, 422, "invalid_alert_rule", "Choose an existing organization")
			return false
		}
	}
	c := s.current(r)
	for _, id := range rule.Channels {
		if slices.Contains(previous, id) {
			continue
		}
		open := false
		for _, ch := range c.Alerting.Channels {
			open = open || ch.ID == id && slices.Contains(ch.Events, config.AlertRuleEvent) && alertChannelOpenTo(ch, rule.Scope, organization, rule.TeamID)
		}
		if !open {
			// One answer for a missing channel and one of another tenant.
			problem(w, 422, "invalid_alert_rule", "Channel "+id+" does not exist, does not take the "+config.AlertRuleEvent+" event or is not open to this scope")
			return false
		}
	}
	return true
}

func (s *Server) createAlertRule(w http.ResponseWriter, r *http.Request) {
	access, ok := s.alertRulesReady(w, r, true)
	if !ok {
		return
	}
	var rule config.AlertRule
	if !decodeAdminJSON(w, r, &rule, 64<<10) {
		return
	}
	if rule.ID != "" || rule.Source != "" {
		problem(w, 400, "invalid_request", "The gateway assigns the rule ID")
		return
	}
	id, err := store.NewAlertRuleID()
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot create a rule ID", err)
		return
	}
	rule.ID = id
	rule.Name, rule.Description = strings.TrimSpace(rule.Name), strings.TrimSpace(rule.Description)
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if !s.checkAlertRuleWrite(ctx, w, r, access, rule, nil) {
		return
	}
	stored, err := s.store.CreateAlertRule(ctx, rule, requestIDOf(r))
	if err != nil {
		s.alertProblem(w, r, err)
		return
	}
	s.kickAlertRules()
	corekit.WriteManagedJSON(w, 201, alertRuleView{AlertRule: stored.AlertRule, Version: stored.Version, CreatedBy: stored.CreatedBy, UpdatedBy: stored.UpdatedBy, CreatedAt: &stored.CreatedAt, UpdatedAt: &stored.UpdatedAt, Applied: alertRuleAppliedView(stored.AlertRule), CanManage: true, CanMute: true})
}

// yamlAlertRule reports whether id is a rule declared in YAML.
func yamlAlertRule(c *config.Config, id string) bool {
	for _, rule := range c.Alerting.Rules.Items {
		if rule.ID == id {
			return true
		}
	}
	return false
}

func (s *Server) updateAlertRule(w http.ResponseWriter, r *http.Request) {
	access, ok := s.alertRulesReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Version *int64           `json:"version"`
		Rule    config.AlertRule `json:"rule"`
	}
	if !decodeAdminJSON(w, r, &in, 64<<10) {
		return
	}
	id := r.PathValue("id")
	if in.Version == nil || in.Rule.ID != "" && in.Rule.ID != id || in.Rule.Source != "" {
		problem(w, 400, "invalid_request", "Version and a matching rule ID are required")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	// Read inside the session's scope first: a rule of another tenant, or a
	// YAML rule the session cannot see, is simply not found.
	current, err := s.store.AlertRule(ctx, id, access.manage)
	if err != nil {
		if errors.Is(err, store.ErrIdentityNotFound) && yamlAlertRule(s.current(r), id) && access.read.All {
			problem(w, 409, "yaml_owned", "YAML alert rules are changed by the operator")
			return
		}
		s.alertProblem(w, r, err)
		return
	}
	rule := in.Rule
	rule.ID, rule.Scope, rule.OrganizationID, rule.TeamID = id, current.Scope, current.OrganizationID, current.TeamID
	if in.Rule.Scope != "" && (in.Rule.Scope != current.Scope || in.Rule.OrganizationID != current.OrganizationID || in.Rule.TeamID != current.TeamID) {
		problem(w, 400, "invalid_request", "A rule cannot change its scope, organization or team; create another rule")
		return
	}
	rule.Name, rule.Description = strings.TrimSpace(rule.Name), strings.TrimSpace(rule.Description)
	if !s.checkAlertRuleWrite(ctx, w, r, access, rule, current.Channels) {
		return
	}
	stored, err := s.store.UpdateAlertRule(ctx, rule, *in.Version, access.manage, requestIDOf(r))
	if err != nil {
		s.alertProblem(w, r, err)
		return
	}
	s.kickAlertRules()
	states, _ := s.store.AlertRuleStates(ctx, []string{id})
	corekit.WriteManagedJSON(w, 200, alertRuleView{AlertRule: stored.AlertRule, Version: stored.Version, CreatedBy: stored.CreatedBy, UpdatedBy: stored.UpdatedBy, CreatedAt: &stored.CreatedAt, UpdatedAt: &stored.UpdatedAt, Applied: alertRuleAppliedView(stored.AlertRule), State: states[id], CanManage: true, CanMute: true})
}

func (s *Server) deleteAlertRule(w http.ResponseWriter, r *http.Request) {
	access, ok := s.alertRulesReady(w, r, true)
	if !ok {
		return
	}
	version, err := strconv.ParseInt(r.URL.Query().Get("version"), 10, 64)
	if err != nil || version < 1 {
		problem(w, 400, "invalid_request", "version is required")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.store.DeleteAlertRule(ctx, r.PathValue("id"), version, access.manage, requestIDOf(r)); err != nil {
		s.alertProblem(w, r, err)
		return
	}
	s.kickAlertRules()
	w.WriteHeader(204)
}

// muteAlertRule silences a rule's notifications for a duration, or ends
// the mute with an empty duration. It applies to YAML rules too: the mute
// is operational state, not configuration.
func (s *Server) muteAlertRule(w http.ResponseWriter, r *http.Request) {
	access, ok := s.alertRulesReady(w, r, true)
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
	id := r.PathValue("id")
	rules, err := s.effectiveAlertRules(ctx, s.current(r))
	if err != nil {
		s.alertProblem(w, r, err)
		return
	}
	found := false
	for _, rule := range rules {
		found = found || rule.ID == id && access.manage.Allows(rule.Scope, rule.OrganizationID, rule.TeamID)
	}
	if !found {
		problem(w, 404, "not_found", "Not found")
		return
	}
	if err := s.store.MuteAlertRule(ctx, id, until, requestIDOf(r)); err != nil {
		s.alertProblem(w, r, err)
		return
	}
	s.kickAlertRules()
	states, _ := s.store.AlertRuleStates(ctx, []string{id})
	corekit.WriteManagedJSON(w, 200, map[string]any{"state": states[id]})
}

// alertPreview is the backtest of a rule over the last 24 hours.
type alertPreview struct {
	Mode      string    `json:"mode"`
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
	ReadStore string    `json:"read_store"`
	// BucketSeconds is the width of each evaluated window; a scheduled
	// rule is evaluated on tumbling windows of its own window (at least
	// five minutes), which approximates its sliding evaluation.
	BucketSeconds int64 `json:"bucket_seconds"`
	// Matches are the rows the filters matched; Fired the windows (per
	// group) in which the rule would have fired.
	Matches   int64                `json:"matches"`
	Fired     int                  `json:"fired"`
	Windows   []alertPreviewWindow `json:"windows"`
	Samples   []store.AlertSample  `json:"samples"`
	Truncated bool                 `json:"truncated"`
	// Findings are what a built-in rule would raise now.
	Findings []alertPreviewFinding `json:"findings,omitempty"`
	Note     string                `json:"note,omitempty"`
}

type alertPreviewWindow struct {
	From  time.Time `json:"from"`
	Group string    `json:"group,omitempty"`
	Value *float64  `json:"value"`
	Rows  int64     `json:"rows"`
	Fired bool      `json:"fired"`
}

type alertPreviewFinding struct {
	Group  string         `json:"group,omitempty"`
	Title  string         `json:"title"`
	Value  float64        `json:"value"`
	Detail map[string]any `json:"detail"`
}

const alertPreviewRange = 24 * time.Hour

// previewAlertRule answers what an unsaved rule would have matched in the
// last 24 hours. It writes nothing and notifies no one. The rule passes
// the same checks as a create, so a session previews only inside the scope
// it may write.
func (s *Server) previewAlertRule(w http.ResponseWriter, r *http.Request) {
	access, ok := s.alertRulesReady(w, r, true)
	if !ok {
		return
	}
	var rule config.AlertRule
	if !decodeAdminJSON(w, r, &rule, 64<<10) {
		return
	}
	if rule.ID == "" {
		rule.ID = "preview"
	}
	if strings.TrimSpace(rule.Name) == "" {
		rule.Name = "preview"
	}
	rule.Source = ""
	// Channels play no part in a backtest.
	rule.Channels = nil
	if rule.Signal == config.AlertSignalPrompts {
		problem(w, 409, "backtest_unavailable", "A rule over prompt events matches each event as it is recorded and has no backtest")
		return
	}
	if rule.Signal == config.AlertSignalExperiments {
		problem(w, 409, "backtest_unavailable", "A rule over finished experiments matches each run as it finishes and has no backtest")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 2*alertRuleScanTimeout)
	defer cancel()
	if !s.checkAlertRuleWrite(ctx, w, r, access, rule, nil) {
		return
	}
	c := s.current(r)
	applied := rule.Applied()
	// The range ends at this moment, not on the last whole second: the
	// scans' upper bound is exclusive, so a truncated end left out
	// everything recorded earlier in the current second.
	now := s.alertRules.now().UTC()
	out := alertPreview{Mode: applied.Mode, From: now.Add(-alertPreviewRange), To: now, Windows: []alertPreviewWindow{}, Samples: []store.AlertSample{}}
	scope, err := s.alertRuleScope(ctx, rule)
	if err != nil {
		s.alertProblem(w, r, err)
		return
	}
	if applied.Builtin != "" {
		result, err := s.evaluateAlertRule(ctx, c, applied, now)
		if err != nil {
			s.alertPreviewProblem(w, r, err)
			return
		}
		out.ReadStore, out.Matches, out.Fired, out.Truncated = result.readStore, result.rows, len(result.firing), !result.complete
		out.Note = "A built-in rule is evaluated as of now: what it would raise if it ran at this moment."
		for _, f := range result.firing {
			out.Findings = append(out.Findings, alertPreviewFinding{Group: f.group, Title: f.title, Value: f.value, Detail: f.detail})
		}
		corekit.WriteManagedJSON(w, 200, out)
		return
	}
	q := scopedAlertScan(store.AlertScan{Signal: applied.Signal, From: out.From, To: out.To, Filters: applied.Filters, GroupBy: applied.GroupBy, Limit: store.AlertScanMaxRows}, scope)
	if applied.Mode == config.AlertModeRealtime {
		q.Metric, q.BucketSeconds = "count", 3600
	} else {
		q.Metric = applied.Metric
		bucket := max(applied.WindowD, 5*time.Minute)
		if bucket >= alertPreviewRange {
			// One window, as the rule itself would scan it now.
			q.From, out.From = now.Add(-applied.WindowD), now.Add(-applied.WindowD)
		} else {
			q.BucketSeconds = int64(bucket / time.Second)
		}
	}
	if err := s.alertRuleQuery(ctx, c, applied.AlertRule, &q); err != nil {
		s.alertPreviewProblem(w, r, err)
		return
	}
	out.BucketSeconds = q.BucketSeconds
	if out.BucketSeconds == 0 {
		out.BucketSeconds = int64(q.To.Sub(q.From) / time.Second)
	}
	rows, readStore, err := s.alertScan(ctx, c, q)
	if err != nil {
		s.alertPreviewProblem(w, r, err)
		return
	}
	out.ReadStore, out.Truncated = readStore, len(rows) >= store.AlertScanMaxRows
	if q.BucketSeconds > 0 && q.GroupBy == "" && !out.Truncated {
		// A window without a matching row returns no row: an ungrouped
		// rule still judges it (a "no traffic" rule fires exactly there).
		seen := map[int64]bool{}
		for _, row := range rows {
			seen[row.Bucket] = true
		}
		for b := int64(0); b*q.BucketSeconds < int64(q.To.Sub(q.From)/time.Second); b++ {
			if !seen[b] {
				empty := store.AlertScanRow{Bucket: b}
				if q.Metric == "count" || q.Metric == "error_count" || q.Metric == "total_tokens" || q.Metric == "uncached_prompt_tokens" {
					zero := 0.0
					empty.Value = &zero
				}
				rows = append(rows, empty)
			}
		}
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].Bucket > rows[j].Bucket })
	}
	for _, row := range rows {
		out.Matches += row.Rows
		win := alertPreviewWindow{From: q.From.Add(time.Duration(row.Bucket*out.BucketSeconds) * time.Second), Group: row.Group, Value: row.Value, Rows: row.Rows}
		switch {
		case applied.Mode == config.AlertModeRealtime:
			win.Fired = row.Rows > 0
		case row.Value != nil && (applied.Metric == "count" || applied.Metric == "error_count" || row.Rows >= int64(applied.MinSamples)):
			win.Fired = compareAlert(*row.Value, applied.Operator, applied.Threshold)
		}
		if win.Fired {
			out.Fired++
		}
		if len(out.Windows) < 500 {
			out.Windows = append(out.Windows, win)
		} else {
			out.Truncated = true
		}
	}
	if applied.Mode == config.AlertModeRealtime {
		// A realtime rule fires on each match; its cooldown still limits
		// the notifications.
		out.Fired = int(min(out.Matches, 1<<31-1)) // #nosec G115 -- bounded
	}
	sampleScan := q
	sampleScan.BucketSeconds, sampleScan.GroupBy = 0, ""
	out.Samples = s.alertSamples(ctx, sampleScan, readStore, store.AlertScanMaxSamples)
	if out.Samples == nil {
		out.Samples = []store.AlertSample{}
	}
	corekit.WriteManagedJSON(w, 200, out)
}

func (s *Server) alertPreviewProblem(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errAlertSpanStore):
		problem(w, 409, "span_store_disabled", "A span rule, and a span field in a rule's query, need the span store (features.span_store)")
	case errors.Is(err, errAlertQueryTruncated):
		problem(w, 422, "query_truncated", "A span field or an evaluation term of the query matches more than 2000 requests or traces in this window; narrow the term or shorten the window")
	case errors.Is(err, errAlertQueryDisabled):
		problem(w, 409, "feature_disabled", "A rule's query needs the trace_query feature")
	case corekit.IsTraceQueryError(err):
		problem(w, 422, "invalid_alert_rule", "The rule's query cannot be read: "+strings.TrimPrefix(err.Error(), store.ErrTraceQuery.Error()+": "))
	case errors.Is(err, store.ErrConflict):
		problem(w, 422, "invalid_alert_rule", "The rule cannot be scanned over this window")
	case errors.Is(err, context.DeadlineExceeded):
		s.fail(w, r, 504, "scan_timeout", "The backtest did not finish in time; narrow the filters or the window", err)
	default:
		s.alertProblem(w, r, err)
	}
}
