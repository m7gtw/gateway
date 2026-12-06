package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// These are read projections, never decisions granting inference or mutations.
type IdentityDetail struct {
	Kind             string                   `json:"kind"`
	ID               string                   `json:"id"`
	From             time.Time                `json:"from"`
	To               time.Time                `json:"to"`
	Key              *store.KeyInventoryItem  `json:"key,omitempty"`
	Team             *store.TeamInventoryItem `json:"team,omitempty"`
	User             *store.ConsoleUser       `json:"user,omitempty"`
	Policy           IdentityDetailPolicy     `json:"policy"`
	Usage            IdentityDetailUsage      `json:"usage"`
	Audit            IdentityDetailAudit      `json:"audit"`
	Limits           IdentityDetailLimits     `json:"limits"`
	OperationalGates map[string]bool          `json:"operational_gates"`
}
type IdentityDetailPolicy struct {
	State              string   `json:"state"`
	Enforced           bool     `json:"enforced"`
	Source             string   `json:"source"`
	AllowedModels      []string `json:"allowed_models"`
	Scopes             []string `json:"scopes"`
	ConsolePermissions []string `json:"console_permissions"`
	Note               string   `json:"note"`
}
type IdentityDetailUsage struct {
	State       string             `json:"state"`
	RecentState string             `json:"recent_state"`
	Summary     *store.Summary     `json:"summary,omitempty"`
	Recent      []store.UsageEvent `json:"recent"`
	HasMore     bool               `json:"has_more"`
	Note        string             `json:"note"`
}
type IdentityDetailAudit struct {
	State   string             `json:"state"`
	Items   []store.AuditEvent `json:"items"`
	HasMore bool               `json:"has_more"`
	Note    string             `json:"note"`
}
type IdentityDetailLimits struct {
	State       string                  `json:"state"`
	RPMState    string                  `json:"rpm_state"`
	QuotasState string                  `json:"quotas_state"`
	RPM         *store.RatePolicyStatus `json:"rpm,omitempty"`
	Quotas      *store.QuotaStatus      `json:"quotas,omitempty"`
	Note        string                  `json:"note"`
}

func parseIdentityDetailRange(r *http.Request) (time.Time, time.Time, error) {
	q, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil {
		return time.Time{}, time.Time{}, e
	}
	for k, v := range q {
		if (k != "from" && k != "to") || len(v) != 1 || v[0] == "" {
			return time.Time{}, time.Time{}, store.ErrInventoryFilter
		}
	}
	_, from := q["from"]
	_, to := q["to"]
	if from != to {
		return time.Time{}, time.Time{}, store.ErrInventoryFilter
	}
	return parseAdminRange(r)
}
func (s *Server) keyDetail(w http.ResponseWriter, r *http.Request) {
	s.identityDetail(w, r, "keys", "identity_management")
}
func (s *Server) teamDetail(w http.ResponseWriter, r *http.Request) {
	s.identityDetail(w, r, "teams", "team_management")
}
func (s *Server) userDetail(w http.ResponseWriter, r *http.Request) {
	s.identityDetail(w, r, "users", "console_users")
}
func (s *Server) identityDetail(w http.ResponseWriter, r *http.Request, kind, feature string) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.identityEnabled(w, r, "identity_details", false) {
		return
	}
	c := s.current(r)
	if !c.Features["identity_inventory"] || !c.Features[feature] {
		problem(w, 404, "feature_disabled", "Identity feature is disabled")
		return
	}
	id := r.PathValue("id")
	if !corekit.SafeIdentityID.MatchString(id) {
		problem(w, 400, "invalid_identity", "Invalid identity ID")
		return
	}
	from, to, e := parseIdentityDetailRange(r)
	if e != nil {
		problem(w, 400, "invalid_range", "Use from and to together within 90 days")
		return
	}
	session, _ := s.readSession(r)
	permissions := effectiveConsolePermissions(session)
	scope := readerScope(session)
	summary := c.Features["usage_analytics"] && permissions["analytics:read"]
	recent := c.Features["request_logs"] && permissions["logs:read"]
	audit := c.Features["audit_explorer"] && permissions["audit:read"] && scope == nil
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	ownerUsage := kind == "users" && c.Features["identity_ownership"]
	snap, e := s.store.IdentityDetail(ctx, store.IdentityDetailRead{Kind: kind, ID: id, TeamIDs: scope, From: from, To: to, Summary: summary, Recent: recent, Audit: audit, OwnerUsage: ownerUsage})
	if errors.Is(e, store.ErrIdentityNotFound) {
		problem(w, 404, "identity_not_found", "Identity not found")
		return
	}
	if e != nil {
		s.fail(w, r, 503, "storage_unavailable", "Identity detail unavailable", e)
		return
	}
	out := IdentityDetail{Kind: kind, ID: id, From: from, To: to, Key: snap.Key, Team: snap.Team, User: snap.User, OperationalGates: map[string]bool{}, Policy: departedPolicy(c, snap), Usage: IdentityDetailUsage{State: "disabled", RecentState: "disabled", Recent: []store.UsageEvent{}, Note: "Persisted metadata only; missing usage is not proof of no traffic. No financial total is inferred."}, Audit: IdentityDetailAudit{State: "disabled", Items: []store.AuditEvent{}, Note: "Committed mutations targeting this exact identity only, maximum 50 in the selected period."}, Limits: IdentityDetailLimits{State: "available", RPMState: "disabled", QuotasState: "disabled", Note: "Direct key/team policies only. Other cumulative model, user, project and organization limits may apply. Counters are observed separately from the identity snapshot; budget commitment is not an invoice."}}
	for capability, flag := range config.InferenceCapabilityFlags {
		out.OperationalGates[capability] = c.Features[flag]
	}
	if kind == "users" && !ownerUsage {
		out.Usage.State = "unavailable"
		out.Usage.RecentState = "unavailable"
		out.Usage.Note = "Console users have no implicit ownership of inference keys. Names, principals and current memberships are not ownership bindings."
	} else {
		if ownerUsage {
			out.Usage.Note = "Requests from keys whose captured owner was this user when each request was accepted. Rebinding never reattributes history; names and memberships are not ownership."
		}
		if summary {
			out.Usage.State = "available"
			out.Usage.Summary = snap.Summary
		}
		if recent {
			out.Usage.RecentState = "available"
			out.Usage.Recent = snap.Recent
			s.projectUsageTags(r, out.Usage.Recent)
			out.Usage.HasMore = snap.RecentMore
		}
	}
	if !permissions["audit:read"] || scope != nil {
		out.Audit.State = "restricted"
	} else if audit {
		out.Audit.State = "available"
		out.Audit.Items = snap.Audit
		out.Audit.HasMore = snap.AuditMore
	}
	if e = s.identityDetailLimits(ctx, c, permissions, scope, snap, &out.Limits); e != nil {
		s.fail(w, r, 503, "storage_unavailable", "Identity limits unavailable", e)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func identityDetailPolicy(c *config.Config, snap store.IdentityDetailSnapshot) IdentityDetailPolicy {
	p := IdentityDetailPolicy{State: "configured", Source: "none", AllowedModels: []string{}, Scopes: []string{}, ConsolePermissions: []string{}, Note: "Configured ceiling only. Active identity, memberships, model capability, operational flag, entitlement, admission and provider checks still apply on each request."}
	if snap.User != nil {
		p.State = "console_role"
		p.Source = "console"
		p.ConsolePermissions = permissionNames(snap.User.Role)
		if snap.User.CustomRoleID != "" {
			p.ConsolePermissions = []string{}
			p.Source = "custom_role"
			if snap.User.CustomRoleValid {
				p.ConsolePermissions = append([]string{}, snap.User.CustomPermissions...)
			}
		}
		p.Note = "Configured console role actions, not inference ownership or an authorization decision. Disabled user, role flags and current memberships are checked on every request."
		return p
	}
	teamPolicy := baseTeamPolicy(c, snap.Team.ID)
	if teamPolicy != nil {
		p.Source = "yaml"
	}
	if snap.TeamPolicy != nil {
		teamPolicy = snap.TeamPolicy
		p.Source = "console"
	}
	p.Enforced = c.Features["team_policy_enforcement"]
	if snap.Key == nil {
		if teamPolicy != nil {
			p.AllowedModels = append(p.AllowedModels, teamPolicy.AllowedModels...)
			p.Scopes = append(p.Scopes, teamPolicy.Scopes...)
		} else {
			p.State = "missing"
		}
		return p
	}
	key := &config.Key{AllowedModels: snap.Key.AllowedModels, Scopes: snap.Key.Scopes}
	if p.Enforced {
		key = restrictKeyToTeamPolicy(key, teamPolicy)
		if teamPolicy == nil {
			p.State = "missing"
		}
	} else {
		p.Source = "key"
	}
	p.AllowedModels = append(p.AllowedModels, key.AllowedModels...)
	p.Scopes = append(p.Scopes, key.Scopes...)
	return p
}

func (s *Server) identityDetailLimits(ctx context.Context, c *config.Config, permissions map[string]bool, scope []string, snap store.IdentityDetailSnapshot, out *IdentityDetailLimits) error {
	if snap.User != nil {
		out.State = "unavailable"
		out.RPMState = "unavailable"
		out.QuotasState = "unavailable"
		out.Note = "Console user identity is not an inference quota account binding."
		return nil
	}
	if scope != nil {
		out.State = "restricted"
		out.RPMState = "restricted"
		out.QuotasState = "restricted"
		return nil
	}
	matches := func(subject, id string) bool {
		return subject == "team" && snap.Team != nil && id == snap.Team.ID || subject == "key" && snap.Key != nil && id == snap.Key.ID
	}
	if !permissions["rates:read"] {
		out.RPMState = "restricted"
	} else if c.Features["rate_limits"] {
		policies := []config.RatePolicy{}
		for _, p := range c.RatePolicies {
			// A max_concurrent-only policy (rpm 0) has no minute counter.
			if p.RPM > 0 && matches(p.Subject, p.SubjectID) {
				policies = append(policies, p)
			}
		}
		v, e := s.store.CurrentRPM(ctx, policies)
		if e != nil {
			return e
		}
		out.RPM = &v
		out.RPMState = "available"
	}
	if !permissions["quotas:read"] {
		out.QuotasState = "restricted"
	} else if c.Features["quota_management"] || c.Features["budget_limits"] || c.Features["tpm_limits"] {
		v, e := s.store.QuotaStatus(ctx, c.Quotas, c.Features["tpm_limits"], c.Features["budget_limits"])
		if e != nil {
			return e
		}
		items := []store.QuotaStatusItem{}
		for _, p := range v.Items {
			if matches(p.Subject, p.SubjectID) {
				items = append(items, p)
			}
		}
		v.Items = items
		out.Quotas = &v
		out.QuotasState = "available"
	}
	return nil
}

// departedPolicy is identityDetailPolicy, except for a team that left the
// reader's organization: its policy, also the one the YAML declares, is
// another organization's configuration now and is not shown.
func departedPolicy(c *config.Config, snap store.IdentityDetailSnapshot) IdentityDetailPolicy {
	if snap.Team != nil && snap.Team.Status == "left" {
		return IdentityDetailPolicy{State: "left", Source: "none", AllowedModels: []string{}, Scopes: []string{}, ConsolePermissions: []string{}, Note: "This team left your organization. Its usage recorded here is shown; its configuration is not."}
	}
	return identityDetailPolicy(c, snap)
}
