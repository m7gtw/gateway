package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Ask AI actions. With ask_ai_actions on, the model may propose a
// small set of administrative changes. A propose_* tool never changes
// anything: the server builds the exact request from typed arguments (the
// model never supplies a method, a path or a raw body), reads the current
// state with the asker's session for a before/after view, checks the role
// may make the change, and stores a proposal bound to this user and
// session that expires after askProposalTTL on the database clock. The
// console shows it as a card; only the user's confirmation calls the
// confirm endpoint, which claims the proposal once and runs the stored
// request through the existing admin handler with the user's own session,
// CSRF token and permissions, so that handler validates, authorizes and
// audits the change as it does for the screens. The claim is audited as
// ask_ai.<action>.confirm with the confirm request's ID; the handler's own
// audit row carries the derived ID <request_id>.ask-action.

const (
	askProposalTTL         = 10 * time.Minute
	askMaxPendingProposals = 20
	askMaxProposals        = 4
	askActionTimeout       = 15 * time.Second
)

var (
	safeAskProposalID = lazyregexp.New(`^askp_[0-9a-f]{32}$`)
	askManagedKeyID   = lazyregexp.New(`^(vk|sa)_[0-9a-f]{24}$`)
)

// askActionRoutes is the only method and path each stored action may run.
var askActionRoutes = map[string]struct {
	method string
	path   *lazyregexp.Regexp
}{
	"key_create":         {"POST", lazyregexp.New(`^/api/admin/keys$`)},
	"key_revoke":         {"POST", lazyregexp.New(`^/api/admin/keys/(vk|sa)_[0-9a-f]{24}/revoke$`)},
	"team_create":        {"POST", lazyregexp.New(`^/api/admin/teams$`)},
	"budget_set":         {"PUT", lazyregexp.New(`^/api/admin/quota-policies/[a-z][a-z0-9_-]{1,63}$`)},
	"team_member_add":    {"PUT", lazyregexp.New(`^/api/admin/users/usr_[a-f0-9]{32}$`)},
	"team_member_remove": {"PUT", lazyregexp.New(`^/api/admin/users/usr_[a-f0-9]{32}$`)},
}

// askActions is one question's proposal context, or one management MCP
// call's (origin management_mcp, its own binding and time to live).
type askActions struct {
	session   adminSession
	actor     string
	binding   string
	requestID string
	origin    string
	ttl       time.Duration
	proposals []askProposalView
}

type askChange struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

// askCard is what the console shows before the user confirms: the change
// in words, its target and every field that changes with its current and
// new value.
type askCard struct {
	Title       string      `json:"title"`
	Target      string      `json:"target"`
	Destructive bool        `json:"destructive,omitempty"`
	Changes     []askChange `json:"changes"`
	Notes       []string    `json:"notes,omitempty"`
}

type askProposalView struct {
	ID        string          `json:"id"`
	Action    string          `json:"action"`
	Method    string          `json:"method"`
	Path      string          `json:"path"`
	Body      json.RawMessage `json:"body,omitempty"`
	Card      askCard         `json:"card"`
	State     string          `json:"state"`
	ExpiresAt time.Time       `json:"expires_at"`
	// Reused says a retried management MCP call got the proposal already
	// waiting, not a new one.
	Reused bool `json:"-"`
}

type askDraft struct {
	method, path string
	body         any
	card         askCard
}

type askActionSpec struct {
	tool, action, pattern, description string
	features                           []string
	parameters                         map[string]any
	build                              func(ctx context.Context, c askCaller, args map[string]any) (askDraft, *askToolResult)
}

// askSessionBinding ties a proposal to the session that received it: the
// session's CSRF secret, or the bearer actor for an API caller.
func askSessionBinding(session adminSession) string {
	seed := "csrf:" + session.CSRF
	if session.CSRF == "" {
		seed = "bearer:" + session.Role + ":" + corekit.ConsoleActor(session)
	}
	sum := sha256.Sum256([]byte("ask-ai-proposal\x00" + seed))
	return hex.EncodeToString(sum[:])
}

// sessionRouteAllowed is the role check requireSession applies to a route,
// for its pattern: a tool is offered, and a proposal made, only when the
// route it runs would let the session through.
func sessionRouteAllowed(session adminSession, pattern string) bool {
	method, path, _ := strings.Cut(pattern, " ")
	r := &http.Request{Method: method, URL: &url.URL{Path: path}, Pattern: pattern}
	return (consoleRouteAllowed(session.Role, r) || organizationAdminRouteAllowed(session, r)) && customRouteAllowed(session, r)
}

func askActionsEnabled(c *config.Config) bool {
	return c.Features["ask_ai"] && c.Features["ask_ai_actions"] && c.Features["usage_analytics"]
}

// askActionTools are the propose_* tools this session may use: the flag is
// on, every feature the change needs is on and the role may make it.
func (s *Server) askActionTools(c *config.Config, session adminSession) []askToolDef {
	if !askActionsEnabled(c) || s.store == nil {
		return nil
	}
	out := []askToolDef{}
	for _, spec := range askActionSpecs() {
		ok := sessionRouteAllowed(session, spec.pattern)
		for _, f := range spec.features {
			ok = ok && c.Features[f]
		}
		if !ok {
			continue
		}
		spec := spec
		out = append(out, askToolDef{name: spec.tool, description: spec.description + " This only proposes the change: nothing happens until the user confirms the card the console shows.", parameters: spec.parameters, run: func(ctx context.Context, c askCaller, args map[string]any) askToolResult {
			return c.s.runAskProposal(ctx, c, spec, args)
		}})
	}
	return out
}

func askRefusal(status int, code, message string) *askToolResult {
	return &askToolResult{body: map[string]any{"error": code, "message": message}, summary: code, status: status}
}

func (s *Server) runAskProposal(ctx context.Context, c askCaller, spec askActionSpec, args map[string]any) askToolResult {
	view, refused := s.storeAskProposal(ctx, c, spec, args)
	if refused != nil {
		return *refused
	}
	return askToolResult{status: 200, summary: "proposed: " + view.Card.Title + " (awaiting confirmation)", body: map[string]any{
		"proposal_id": view.ID, "status": "awaiting_confirmation", "expires_at": view.ExpiresAt, "card": view.Card,
		"note": "Nothing has changed yet. The console shows this change to the user with Confirm and Cancel; tell the user to review and confirm it there. Never say it was done.",
	}}
}

// storeAskProposal builds the change from typed arguments, checks the
// session may make it and stores it pending; nothing runs. A proposal of an
// origin (management MCP) that is already pending is returned again, not
// stored twice.
func (s *Server) storeAskProposal(ctx context.Context, c askCaller, spec askActionSpec, args map[string]any) (askProposalView, *askToolResult) {
	a := c.actions
	if a == nil || !sessionRouteAllowed(a.session, spec.pattern) {
		return askProposalView{}, askRefusal(403, "role_forbidden", "This user cannot make this change")
	}
	if len(a.proposals) >= askMaxProposals {
		return askProposalView{}, askRefusal(400, "too_many_proposals", fmt.Sprintf("At most %d proposals per question", askMaxProposals))
	}
	draft, refused := spec.build(ctx, c, args)
	if refused != nil {
		return askProposalView{}, refused
	}
	if route, ok := askActionRoutes[spec.action]; !ok || route.method != draft.method || !route.path.MatchString(draft.path) {
		return askProposalView{}, askRefusal(500, "invalid_proposal", "The proposal could not be built")
	}
	var body json.RawMessage
	if draft.body != nil {
		body, _ = json.Marshal(draft.body)
	}
	card, _ := json.Marshal(draft.card)
	ttl := a.ttl
	if ttl == 0 {
		ttl = askProposalTTL
	}
	stored := store.AskProposal{ID: "askp_" + corekit.RandomHex(16), Actor: a.actor, Binding: a.binding, Action: spec.action, Method: draft.method, Path: draft.path, Body: body, Card: card, RequestID: a.requestID, Origin: a.origin}
	if a.origin == "" && a.session.UserID != "" {
		stored.Apart = managementProposalBinding(a.session.UserID)
	}
	p, err := s.store.CreateAskProposal(ctx, stored, ttl, askMaxPendingProposals)
	if errors.Is(err, store.ErrAskProposalLimit) {
		return askProposalView{}, askRefusal(429, "too_many_pending_proposals", fmt.Sprintf("This user already has %d proposals waiting; confirm or cancel them first", askMaxPendingProposals))
	}
	if err != nil {
		s.log.ErrorContext(ctx, "ask_ai_proposal_failed", "request_id", a.requestID, "action", spec.action, "error", err)
		return askProposalView{}, askRefusal(503, "storage_unavailable", "The proposal could not be stored")
	}
	view := askProposalView{ID: p.ID, Action: p.Action, Method: p.Method, Path: p.Path, Body: body, Card: draft.card, State: p.State, ExpiresAt: p.ExpiresAt.UTC(), Reused: p.Reused}
	a.proposals = append(a.proposals, view)
	return view, nil
}

// askGetJSON reads a console endpoint as the asker into dst.
func askGetJSON(ctx context.Context, c askCaller, target string, dst any) *askToolResult {
	status, body := c.get(ctx, target)
	if status != 200 {
		p := askProblem(status, body)
		code, _ := p["error"].(string)
		message, _ := p["message"].(string)
		return askRefusal(status, code, message)
	}
	if json.Unmarshal(body, dst) != nil {
		return askRefusal(502, "unreadable_result", "The current state could not be read")
	}
	return nil
}

func askVisibleTeam(ctx context.Context, c askCaller, id string) (store.Team, *askToolResult) {
	if !corekit.SafeIdentityID.MatchString(id) {
		return store.Team{}, askRefusal(400, "invalid_team", "team is a team ID such as the id field of read_console teams")
	}
	var teams struct {
		Data []store.Team `json:"data"`
	}
	if refused := askGetJSON(ctx, c, "/api/admin/teams", &teams); refused != nil {
		return store.Team{}, refused
	}
	for _, t := range teams.Data {
		if t.ID == id {
			return t, nil
		}
	}
	return store.Team{}, askRefusal(404, "team_not_found", "No team with this ID is visible to this user")
}

func askVisibleKey(ctx context.Context, c askCaller, id string) (store.ManagedKey, *askToolResult) {
	var keys struct {
		Data []store.ManagedKey `json:"data"`
	}
	if refused := askGetJSON(ctx, c, "/api/admin/keys", &keys); refused != nil {
		return store.ManagedKey{}, refused
	}
	for _, k := range keys.Data {
		if k.ID == id {
			return k, nil
		}
	}
	return store.ManagedKey{}, askRefusal(404, "key_not_found", "No key with this ID is visible to this user")
}

func askTeamLabel(t store.Team) string {
	if t.Name == "" || t.Name == t.ID {
		return "team " + t.ID
	}
	return "team " + t.Name + " (" + t.ID + ")"
}

// askText reads a bounded single-line text argument.
func askText(args map[string]any, k string, maxRunes int) string {
	v, _ := args[k].(string)
	v = strings.TrimSpace(v)
	if utf8.RuneCountInString(v) > maxRunes || strings.ContainsAny(v, "\r\n\x00") {
		return "\x00"
	}
	return v
}

func askActionSpecs() []askActionSpec {
	return []askActionSpec{
		{
			tool: "propose_create_key", action: "key_create", pattern: "POST /api/admin/keys", features: []string{"identity_management"},
			description: "Propose creating a virtual key (or service account key) for a team, with explicit models and routes. The secret is shown to the user once, after confirmation.",
			parameters: askObject(map[string]any{
				"team": askStr("team ID"), "alias": askStr("key name, 2-128 characters"), "principal": askStr("who uses the key, 2-128 characters (default: the alias)"),
				"kind":           askEnum("key kind (default virtual)", "virtual", "service_account"),
				"allowed_models": askList("explicit model aliases the key may use (no wildcard)"),
				"scopes":         askList("explicit route scopes such as route:chat, route:embeddings (default [route:chat])"),
				"expires_in":     askStr("optional lifetime such as 30d or 12h; omit for no expiry"),
			}, "team", "alias", "allowed_models"),
			build: buildAskKeyCreate,
		},
		{
			tool: "propose_revoke_key", action: "key_revoke", pattern: "POST /api/admin/keys/{id}/revoke", features: []string{"identity_management"},
			description: "Propose revoking a managed key: it stops authenticating at once and cannot be restored.",
			parameters:  askObject(map[string]any{"key_id": askStr("managed key ID (vk_... or sa_...)")}, "key_id"),
			build:       buildAskKeyRevoke,
		},
		{
			tool: "propose_create_team", action: "team_create", pattern: "POST /api/admin/teams", features: []string{"team_management"},
			description: "Propose creating a team in the default organization.",
			parameters:  askObject(map[string]any{"name": askStr("team name, 2-128 characters")}, "name"),
			build:       buildAskTeamCreate,
		},
		{
			tool: "propose_set_budget", action: "budget_set", pattern: "PUT /api/admin/quota-policies/{id}", features: []string{"quota_management", "budget_limits"},
			description: "Propose setting or changing the USD budget of a team or a key. It updates the subject's existing budget policy, or adds one.",
			parameters: askObject(map[string]any{
				"subject": askEnum("what the budget limits", "team", "key"), "subject_id": askStr("team ID or key ID"),
				"budget_usd":    askStr("budget in USD as a decimal, e.g. 250 or 99.50"),
				"budget_period": askEnum("budget window (default month)", "day", "week", "month", "quarter", "year", "lifetime"),
				"soft_budget":   map[string]any{"type": "boolean", "description": "alert only, never block (default: keep the current setting, or false)"},
			}, "subject", "subject_id", "budget_usd"),
			build: buildAskBudgetSet,
		},
		{
			tool: "propose_add_team_member", action: "team_member_add", pattern: "PUT /api/admin/users/{id}", features: []string{"console_users", "team_management"},
			description: "Propose adding a console user to a team (team-scoped roles only).",
			parameters:  askObject(map[string]any{"user": askStr("console user ID (usr_...) or exact name"), "team": askStr("team ID")}, "user", "team"),
			build: func(ctx context.Context, c askCaller, args map[string]any) (askDraft, *askToolResult) {
				return buildAskMembership(ctx, c, args, true)
			},
		},
		{
			tool: "propose_remove_team_member", action: "team_member_remove", pattern: "PUT /api/admin/users/{id}", features: []string{"console_users", "team_management"},
			description: "Propose removing a console user from a team (team-scoped roles only; a user keeps at least one team).",
			parameters:  askObject(map[string]any{"user": askStr("console user ID (usr_...) or exact name"), "team": askStr("team ID")}, "user", "team"),
			build: func(ctx context.Context, c askCaller, args map[string]any) (askDraft, *askToolResult) {
				return buildAskMembership(ctx, c, args, false)
			},
		},
	}
}

func buildAskKeyCreate(ctx context.Context, c askCaller, args map[string]any) (askDraft, *askToolResult) {
	alias := askText(args, "alias", 128)
	principal := askText(args, "principal", 128)
	if principal == "" {
		principal = alias
	}
	kind := argString(args, "kind")
	if kind == "" {
		kind = "virtual"
	}
	if len(alias) < 2 || alias == "\x00" || len(principal) < 2 || principal == "\x00" || !config.ValidKeyKind(kind) {
		return askDraft{}, askRefusal(400, "invalid_key", "alias and principal are 2-128 characters on one line; kind is virtual or service_account")
	}
	team, refused := askVisibleTeam(ctx, c, argString(args, "team"))
	if refused != nil {
		return askDraft{}, refused
	}
	models := argList(args["allowed_models"])
	known := map[string]bool{}
	for _, m := range c.config.Models {
		if !m.Disabled {
			known[m.ID] = true
		}
	}
	seen := map[string]bool{}
	for _, m := range models {
		if m == "*" || !known[m] || seen[m] {
			return askDraft{}, askRefusal(400, "invalid_models", "allowed_models lists configured, enabled model aliases once each; a wildcard is not proposed")
		}
		seen[m] = true
	}
	if len(models) == 0 || len(models) > 100 {
		return askDraft{}, askRefusal(400, "invalid_models", "allowed_models lists 1-100 model aliases")
	}
	scopes := argList(args["scopes"])
	if len(scopes) == 0 {
		scopes = []string{"route:chat"}
	}
	for _, sc := range scopes {
		if sc == "route:*" || !routeScopes[sc] || seen["scope:"+sc] {
			return askDraft{}, askRefusal(400, "invalid_scopes", "scopes are known route scopes once each, such as route:chat; route:* is not proposed")
		}
		seen["scope:"+sc] = true
	}
	if len(scopes) > 16 {
		return askDraft{}, askRefusal(400, "invalid_scopes", "at most 16 scopes")
	}
	body := map[string]any{"alias": alias, "kind": kind, "principal": principal, "team": team.ID, "allowed_models": models, "scopes": scopes}
	expiry := "never"
	if v := argString(args, "expires_in"); v != "" {
		if _, err := config.ParseKeyDuration(v, false); err != nil {
			return askDraft{}, askRefusal(400, "invalid_expiry", "expires_in is a positive duration such as 30d or 12h; omit it for no expiry")
		}
		body["expires_in"], expiry = v, v
	}
	card := askCard{Title: "Create a " + strings.ReplaceAll(kind, "_", " ") + " key", Target: askTeamLabel(team), Changes: []askChange{
		{"alias", nil, alias}, {"principal", nil, principal}, {"kind", nil, kind}, {"team", nil, team.ID},
		{"allowed_models", nil, models}, {"scopes", nil, scopes}, {"expires_in", nil, expiry},
	}, Notes: []string{"The key's secret is shown once, right after you confirm."}}
	return askDraft{method: "POST", path: "/api/admin/keys", body: body, card: card}, nil
}

func buildAskKeyRevoke(ctx context.Context, c askCaller, args map[string]any) (askDraft, *askToolResult) {
	id := argString(args, "key_id")
	if !askManagedKeyID.MatchString(id) {
		return askDraft{}, askRefusal(400, "invalid_key", "key_id is a managed key ID such as vk_0123456789abcdef01234567")
	}
	k, refused := askVisibleKey(ctx, c, id)
	if refused != nil {
		return askDraft{}, refused
	}
	if k.Source != "console" {
		return askDraft{}, askRefusal(409, "yaml_owned", "This key is declared in YAML; the operator changes it there")
	}
	if k.RevokedAt != nil {
		return askDraft{}, askRefusal(409, "already_revoked", "This key is already revoked")
	}
	card := askCard{Title: "Revoke key " + k.Alias, Target: "key " + k.ID + " of team " + k.Team, Destructive: true, Changes: []askChange{{"state", "active", "revoked"}},
		Notes: []string{"Requests with this key are refused from the moment you confirm. A revoked key cannot be restored."}}
	return askDraft{method: "POST", path: "/api/admin/keys/" + id + "/revoke", card: card}, nil
}

func buildAskTeamCreate(ctx context.Context, c askCaller, args map[string]any) (askDraft, *askToolResult) {
	name := askText(args, "name", 128)
	if len(name) < 2 || name == "\x00" {
		return askDraft{}, askRefusal(400, "invalid_team", "name is 2-128 characters on one line")
	}
	var teams struct {
		Data []store.Team `json:"data"`
	}
	if refused := askGetJSON(ctx, c, "/api/admin/teams", &teams); refused != nil {
		return askDraft{}, refused
	}
	card := askCard{Title: "Create team " + name, Target: "organization " + config.DefaultOrganizationID, Changes: []askChange{{"name", nil, name}}}
	for _, t := range teams.Data {
		if strings.EqualFold(t.Name, name) {
			card.Notes = append(card.Notes, "A team named "+t.Name+" already exists ("+t.ID+"); this creates another one.")
		}
	}
	return askDraft{method: "POST", path: "/api/admin/teams", body: map[string]any{"name": name}, card: card}, nil
}

func buildAskBudgetSet(ctx context.Context, c askCaller, args map[string]any) (askDraft, *askToolResult) {
	subject, id := argString(args, "subject"), argString(args, "subject_id")
	target := ""
	switch subject {
	case "team":
		team, refused := askVisibleTeam(ctx, c, id)
		if refused != nil {
			return askDraft{}, refused
		}
		target = askTeamLabel(team)
	case "key":
		k, refused := askVisibleKey(ctx, c, id)
		if refused != nil {
			return askDraft{}, refused
		}
		target = "key " + k.Alias + " (" + k.ID + ")"
	default:
		return askDraft{}, askRefusal(400, "invalid_subject", "subject is team or key")
	}
	amount := argString(args, "budget_usd")
	if f, ok := args["budget_usd"].(float64); ok {
		amount = strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.6f", f), "0"), ".")
	}
	period := argString(args, "budget_period")
	var catalog struct {
		Version         *int64               `json:"version"`
		BaseFingerprint string               `json:"base_fingerprint"`
		Policies        []config.QuotaPolicy `json:"policies"`
	}
	if refused := askGetJSON(ctx, c, "/api/admin/quota-policies", &catalog); refused != nil {
		return askDraft{}, refused
	}
	if catalog.Version == nil {
		return askDraft{}, askRefusal(502, "unreadable_result", "The quota catalog has no version")
	}
	// The subject's budget policy if it has one, else its other policy
	// (a token ceiling gains a budget), else a new policy.
	var current *config.QuotaPolicy
	sort.Slice(catalog.Policies, func(i, j int) bool { return catalog.Policies[i].ID < catalog.Policies[j].ID })
	for i := range catalog.Policies {
		p := &catalog.Policies[i]
		if p.Subject != subject || p.SubjectID != id {
			continue
		}
		if current == nil || current.BudgetUSD == "" && p.BudgetUSD != "" {
			current = p
		}
	}
	next := config.QuotaPolicy{Subject: subject, SubjectID: id}
	before := config.QuotaPolicy{}
	if current != nil && !askActionRoutes["budget_set"].path.MatchString("/api/admin/quota-policies/"+current.ID) {
		return askDraft{}, askRefusal(409, "unsupported_policy", "The subject's quota policy "+current.ID+" cannot be changed from m7 ai; use the Quotas page")
	}
	if current != nil {
		next, before = *current, *current
	} else {
		next.ID = "budget-" + subject + "-" + id
		if len(next.ID) > 64 {
			sum := sha256.Sum256([]byte(subject + "\x00" + id))
			next.ID = "budget-" + subject + "-" + hex.EncodeToString(sum[:])[:24]
		}
	}
	next.Source = ""
	next.BudgetUSD = amount
	if period != "" {
		next.BudgetPeriod = period
	} else if next.BudgetPeriod == "" {
		next.BudgetPeriod = "month"
	}
	if v, ok := args["soft_budget"].(bool); ok {
		next.SoftBudget = v
	}
	// Setting a budget means enforcing it: a disabled policy is enabled.
	next.Disabled = false
	if err := config.ValidateQuotaConfig(config.QuotaConfig{Policies: []config.QuotaPolicy{next}}); err != nil {
		return askDraft{}, askRefusal(400, "invalid_quota_policy", err.Error())
	}
	if current != nil && current.BudgetUSD == next.BudgetUSD && current.BudgetPeriod == next.BudgetPeriod && current.SoftBudget == next.SoftBudget && !current.Disabled {
		return askDraft{}, askRefusal(409, "no_change", "The budget already has these values")
	}
	text := func(v string) any {
		if v == "" {
			return nil
		}
		return v
	}
	card := askCard{Title: "Set the budget of " + target, Target: target + ", policy " + next.ID, Changes: []askChange{
		{"budget_usd", text(before.BudgetUSD), next.BudgetUSD}, {"budget_period", text(before.BudgetPeriod), next.BudgetPeriod},
		{"soft_budget", current != nil && before.SoftBudget, next.SoftBudget},
	}}
	if current != nil && current.Disabled {
		card.Changes = append(card.Changes, askChange{"disabled", true, false})
	}
	if next.TemporaryBudgetIncrease != nil {
		raw, _ := json.Marshal(next.TemporaryBudgetIncrease)
		card.Notes = append(card.Notes, "The policy's temporary budget increase stays as it is: "+string(raw))
	}
	if next.TPM != 0 || next.TPD != 0 {
		card.Notes = append(card.Notes, fmt.Sprintf("The policy's token limits stay as they are (tpm %d, tpd %d).", next.TPM, next.TPD))
	}
	if next.Child != nil {
		raw, _ := json.Marshal(next.Child)
		note := "The policy's per-child template stays as it is: " + string(raw)
		if next.Child.BudgetUSD != "" && next.Child.BudgetPeriod == "" && before.BudgetPeriod != next.BudgetPeriod {
			note += "; its child budget follows the parent period, now " + next.BudgetPeriod
		}
		card.Notes = append(card.Notes, note)
	}
	if current == nil {
		card.Notes = append(card.Notes, "This subject has no quota policy yet; confirming adds "+next.ID+".")
	}
	card.Notes = append(card.Notes, fmt.Sprintf("Quota catalog version %d: if quotas change before you confirm, the change is refused and must be proposed again.", *catalog.Version))
	body := map[string]any{"version": *catalog.Version, "base_fingerprint": catalog.BaseFingerprint, "policy": next}
	return askDraft{method: "PUT", path: "/api/admin/quota-policies/" + next.ID, body: body, card: card}, nil
}

func buildAskMembership(ctx context.Context, c askCaller, args map[string]any, add bool) (askDraft, *askToolResult) {
	team, refused := askVisibleTeam(ctx, c, argString(args, "team"))
	if refused != nil {
		return askDraft{}, refused
	}
	var users struct {
		Data []store.ConsoleUser `json:"data"`
	}
	if refused := askGetJSON(ctx, c, "/api/admin/users", &users); refused != nil {
		return askDraft{}, refused
	}
	ref := askText(args, "user", 128)
	var user *store.ConsoleUser
	for i := range users.Data {
		u := &users.Data[i]
		if u.DisabledAt != nil || u.ID != ref && u.Name != ref {
			continue
		}
		if user != nil {
			return askDraft{}, askRefusal(409, "ambiguous_user", "Several users have this name; name the user by ID")
		}
		user = u
	}
	if user == nil {
		return askDraft{}, askRefusal(404, "console_user_not_found", "No active console user with this ID or name")
	}
	// Teams from identity-provider groups are effective teams in this list
	// and are not versioned with the user: a later write could freeze one
	// the provider has since removed. The provider owns those users.
	if user.Provisioning == "scim" {
		return askDraft{}, askRefusal(409, "idp_owned", "The identity provider manages this user's teams; change its group membership there")
	}
	if !corekit.ScopedConsoleRole(user.Role) {
		return askDraft{}, askRefusal(409, "global_role", "This user's role ("+user.Role+") covers every team; team membership applies to team-scoped roles only")
	}
	teams := append([]string{}, user.TeamIDs...)
	member := corekit.ContainsString(teams, team.ID)
	switch {
	case add && member:
		return askDraft{}, askRefusal(409, "already_member", "The user is already a member of this team")
	case !add && !member:
		return askDraft{}, askRefusal(409, "not_member", "The user is not a member of this team")
	case add && len(teams) >= 20:
		return askDraft{}, askRefusal(409, "too_many_teams", "A user belongs to at most 20 teams")
	case !add && len(teams) == 1:
		return askDraft{}, askRefusal(409, "last_team", "A team-scoped user keeps at least one team; change the role or disable the user on the Users page instead")
	}
	next := []string{}
	for _, t := range teams {
		if t != team.ID {
			next = append(next, t)
		}
	}
	if add {
		next = append(next, team.ID)
	}
	sort.Strings(teams)
	sort.Strings(next)
	body := map[string]any{"version": user.Version, "name": user.Name, "role": user.Role, "team_ids": next}
	// With membership_roles, per-team roles are sent whole: the current
	// role of every kept team, and member for a new one. Without it a team
	// administrator administers every team it belongs to, which the card
	// says.
	newRole := "member"
	if c.config.Features["membership_roles"] {
		current := map[string]string{}
		for _, m := range user.Memberships {
			current[m.TeamID] = m.Role
		}
		memberships := []store.Membership{}
		for _, t := range next {
			role := current[t]
			if role == "" && corekit.ContainsString(user.AdminTeamIDs, t) {
				role = "admin"
			}
			if role == "" || t == team.ID {
				role = "member"
			}
			memberships = append(memberships, store.Membership{TeamID: t, Role: role})
		}
		body["memberships"] = memberships
	} else if user.Role == "team_admin" {
		newRole = "admin"
	}
	verb, title := "Add", "to"
	if !add {
		verb, title = "Remove", "from"
	}
	card := askCard{Title: verb + " " + user.Name + " " + title + " " + askTeamLabel(team), Target: "user " + user.Name + " (" + user.ID + "), role " + user.Role, Destructive: !add,
		Changes: []askChange{{"team_ids", teams, next}},
		Notes:   []string{"If the user changes before you confirm, the change is refused and must be proposed again."}}
	if add {
		card.Changes = append(card.Changes, askChange{"membership_role", nil, newRole})
		if newRole == "admin" {
			card.Notes = append(card.Notes, "Without membership_roles, a team administrator administers every team it belongs to, keys included.")
		}
	}
	return askDraft{method: "PUT", path: "/api/admin/users/" + user.ID, body: body, card: card}, nil
}

// confirmAskProposal runs a proposal m7 ai made once, as the confirming
// user; confirmManagementProposal one a management MCP key made.
func (s *Server) confirmAskProposal(w http.ResponseWriter, r *http.Request) {
	s.confirmProposal(w, r, "ask_ai")
}

func (s *Server) confirmManagementProposal(w http.ResponseWriter, r *http.Request) {
	s.confirmProposal(w, r, managementMCPOrigin)
}

// confirmProposal runs a proposal of origin once, as the confirming user.
func (s *Server) confirmProposal(w http.ResponseWriter, r *http.Request, origin string) {
	session, id, bindings, ok := s.askProposalRequest(w, r, origin)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	p, err := s.store.ClaimAskProposal(ctx, id, corekit.ConsoleActor(session), requestIDOf(r), bindings)
	cancel()
	if !s.askProposalDecision(w, r, p, err) {
		return
	}
	route, known := askActionRoutes[p.Action]
	if !known || route.method != p.Method || !route.path.MatchString(p.Path) {
		_ = s.store.FinishAskProposal(context.WithoutCancel(r.Context()), id, 500)
		s.fail(w, r, 500, "invalid_proposal", "The stored proposal is not a known action", fmt.Errorf("stored ask ai proposal %s has action %q and route %s %s", id, p.Action, p.Method, p.Path))
		return
	}
	rec := s.askExecute(r, p)
	// The change has happened or not: record it even if the browser left.
	finishCtx, finishCancel := s.adminStoreContext(context.WithoutCancel(r.Context()), 5*time.Second)
	if err := s.store.FinishAskProposal(finishCtx, id, rec.Code); err != nil {
		s.log.ErrorContext(r.Context(), "ask_ai_proposal_finish_failed", "request_id", requestIDOf(r), "proposal_id", id, "status", rec.Code, "error", err)
	}
	finishCancel()
	out := map[string]any{}
	if raw := bytes.TrimSpace(rec.Body.Bytes()); len(raw) > 0 && json.Unmarshal(raw, &out) != nil {
		out = map[string]any{}
	}
	state := "failed"
	if rec.Code >= 200 && rec.Code < 300 {
		state = "executed"
	}
	out["proposal"] = map[string]any{"id": id, "action": p.Action, "state": state, "result_status": rec.Code}
	status := rec.Code
	if status == http.StatusNoContent {
		status = http.StatusOK
	}
	// gateway:problem-logged the admin handler that ran the change owns its failure cause and status; this relays its answer
	corekit.WriteManagedJSON(w, status, out)
}

// cancelAskProposal declines a proposal m7 ai made, and
// cancelManagementProposal one a management MCP key made; nothing runs.
func (s *Server) cancelAskProposal(w http.ResponseWriter, r *http.Request) {
	s.cancelProposal(w, r, "ask_ai")
}

func (s *Server) cancelManagementProposal(w http.ResponseWriter, r *http.Request) {
	s.cancelProposal(w, r, managementMCPOrigin)
}

func (s *Server) cancelProposal(w http.ResponseWriter, r *http.Request, origin string) {
	session, id, bindings, ok := s.askProposalRequest(w, r, origin)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	p, err := s.store.CancelAskProposal(ctx, id, corekit.ConsoleActor(session), requestIDOf(r), bindings)
	cancel()
	if !s.askProposalDecision(w, r, p, err) {
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"proposal": map[string]any{"id": id, "action": p.Action, "state": p.State}})
}

func (s *Server) askProposalRequest(w http.ResponseWriter, r *http.Request, origin string) (adminSession, string, []store.ProposalBinding, bool) {
	if !s.requireSession(w, r, true) {
		return adminSession{}, "", nil, false
	}
	session, _ := s.readSession(r)
	bindings := s.proposalBindings(r, session, origin)
	if len(bindings) == 0 {
		problem(w, 404, "feature_disabled", "These proposals are disabled, or this session cannot decide them")
		return adminSession{}, "", nil, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Proposal storage unavailable", errNoStorage)
		return adminSession{}, "", nil, false
	}
	id := r.PathValue("id")
	if !safeAskProposalID.MatchString(id) {
		problem(w, 404, "proposal_not_found", "Proposal not found")
		return adminSession{}, "", nil, false
	}
	return session, id, bindings, true
}

// proposalBindings are the proposals of origin a session may decide: those
// m7 ai made in this session (ask_ai_actions), or those its user's
// management MCP keys made (management_mcp with writes: propose), which a
// signed-in console session decides, never an admin API bearer or a key.
func (s *Server) proposalBindings(r *http.Request, session adminSession, origin string) []store.ProposalBinding {
	c := s.current(r)
	switch {
	case origin == "ask_ai" && askActionsEnabled(c):
		return []store.ProposalBinding{{Value: askSessionBinding(session), Audit: "ask_ai"}}
	case origin == managementMCPOrigin && managementProposalsOn(c) && !session.Bearer && session.KeyID == "" && session.UserID != "":
		return []store.ProposalBinding{{Value: managementProposalBinding(session.UserID), Audit: managementMCPOrigin}}
	}
	return nil
}

func (s *Server) askProposalDecision(w http.ResponseWriter, r *http.Request, p store.AskProposal, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, store.ErrAskProposalNotFound):
		problem(w, 404, "proposal_not_found", "Proposal not found for this user and session")
	case errors.Is(err, store.ErrAskProposalExpired):
		problem(w, 410, "proposal_expired", "This proposal expired; ask again for a fresh one")
	case errors.Is(err, store.ErrAskProposalDecided):
		problem(w, 409, "proposal_decided", "This proposal was already "+p.State)
	default:
		s.fail(w, r, 503, "storage_unavailable", "Proposal storage unavailable", err)
	}
	return false
}

// askActionRequestID derives the confirmed change's request ID, cutting a
// long client ID so the derived one stays within the accepted 128 bytes.
func askActionRequestID(id string) string {
	const suffix = ".ask-action"
	if len(id)+len(suffix) > 128 {
		id = id[:128-len(suffix)]
	}
	return id + suffix
}

// dropAskProposals cancels the proposals of a question that failed before
// its answer reached the user: nobody saw their cards, so none may wait.
func (s *Server) dropAskProposals(r *http.Request, a *askActions) {
	ctx, cancel := s.adminStoreContext(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancel()
	for _, p := range a.proposals {
		if _, err := s.store.CancelAskProposal(ctx, p.ID, a.actor, a.requestID, []store.ProposalBinding{{Value: a.binding, Audit: "ask_ai"}}); err != nil {
			s.log.ErrorContext(r.Context(), "ask_ai_proposal_drop_failed", "request_id", a.requestID, "proposal_id", p.ID, "error", err)
		}
	}
}

// askExecute sends the stored request through the gateway's own handler
// with the confirming request's session (carried in its context) and CSRF
// token, so the admin route authorizes, validates and audits it as usual.
func (s *Server) askExecute(r *http.Request, p store.AskProposal) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	handler, _ := s.self.Load().(http.Handler)
	if handler == nil {
		s.log.ErrorContext(r.Context(), "ask_ai_action_unavailable", "request_id", requestIDOf(r), "proposal_id", p.ID, "status", http.StatusServiceUnavailable, "code", "internal_handler_unavailable", "error", "internal gateway handler is not installed")
		// gateway:problem-logged ask_ai_action_unavailable records the missing handler before this recorded answer
		rec.WriteHeader(http.StatusServiceUnavailable)
		_, _ = rec.WriteString(`{"error":{"code":"unavailable","message":"Gateway handler unavailable"}}`)
		return rec
	}
	// timeout-policy:fixed caps the replayed console request as a whole; the admin handler it runs bounds its own database steps
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), askActionTimeout)
	defer cancel()
	req := httptest.NewRequest(p.Method, p.Path, bytes.NewReader(p.Body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", r.Header.Get("X-CSRF-Token"))
	req.Header.Set("X-Request-Id", askActionRequestID(requestIDOf(r)))
	if parent := telemetry.FromContext(r.Context()); parent.TraceID != "" {
		if _, _, _, ok := telemetry.ParseTraceparent(parent.Traceparent()); ok {
			req.Header.Set("traceparent", parent.Traceparent())
		}
	}
	req.RemoteAddr = r.RemoteAddr
	handler.ServeHTTP(rec, req)
	return rec
}
