package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

const MaxCustomRoleIDBytes = 64
const MaxCustomRoleNameBytes = 128
const MaxCustomRoles = 64
const MaxCustomRoleBindings = 500
const MaxCustomRolePermissions = 64

var customRoleID = lazyregexp.New(`^[a-z][a-z0-9_-]{1,63}$`)

func ValidCustomRoleID(id string) bool {
	return customRoleID.MatchString(id) && id != "admin" && id != "viewer" && id != "operator" && id != "user" && id != "team_viewer" && id != "team_admin"
}

type CustomRole struct {
	ID          string   `yaml:"id" json:"id"`
	Name        string   `yaml:"name" json:"name"`
	BaseRole    string   `yaml:"base_role" json:"base_role"`
	Permissions []string `yaml:"permissions" json:"permissions"`
	Disabled    bool     `yaml:"disabled,omitempty" json:"disabled"`
}
type CustomRoleBinding struct {
	UserID string `yaml:"user_id" json:"user_id"`
	RoleID string `yaml:"role_id" json:"role_id"`
}
type CustomRolesConfig struct {
	Roles    []CustomRole        `yaml:"roles" json:"roles"`
	Bindings []CustomRoleBinding `yaml:"bindings" json:"bindings"`
}
type CustomRolePermission struct {
	ID                 string   `json:"id"`
	BaseRoles          []string `json:"base_roles"`
	Kind               string   `json:"kind"`
	RequiresDelegation bool     `json:"requires_delegation"`
}

var customRoleBases = []string{"viewer", "operator", "user", "team_viewer", "team_admin"}

// These are reviewed existing builtin read/console capabilities, not suffix rules.
var customGlobalReads = []string{"local_inference:read", "boot_settings:read", "destinations:read", "realtime:read", "logging:read", "alerts:read", "alert_rules:read", "alert_rules:global", "monitors:read", "monitors:global", "guardrails:read", "recycle_bin:read", "access_groups:read", "workloads:read", "skills:read", "quotas:read", "resilience:read", "organizations:read", "mcp_connect:read", "vector_stores:read", "evals:read", "batches:read", "fine_tuning:read", "containers:read", "playground:use", "prices:read", "session:read", "config:read", "analytics:read", "logs:read", "audit:read", "teams:read", "keys:read", "catalog:read", "models:read", "providers:read", "mcp:read", "features:read", "rates:read", "endpoints:read", "content_structure:read", "saved_views:read", "dashboards:read"}
var customOperatorReads = []string{"local_inference:read", "alert_rules:read", "alert_rules:global", "quotas:read", "features:read", "resilience:read", "playground:use", "session:read", "config:read", "catalog:read", "models:read", "providers:read", "mcp:read", "rates:read", "endpoints:read", "content_structure:read"}
var customScopedReads = []string{"alert_rules:read", "monitors:read", "skills:read", "prompts:read", "playground:use", "session:read", "config:read", "analytics:read", "logs:read", "teams:read", "keys:read", "vector_stores:read", "evals:read", "fine_tuning:read", "containers:read", "content_structure:read", "saved_views:read", "dashboards:read"}

// customTeamAdminContent are the content permissions a team
// administrator's ceiling may keep beside the member's
// content_structure:read. A ceiling keeps or withholds each; it
// never adds one its base role lacks, so content_received:read, which only
// the administrator and the organization admin hold, is in no ceiling.
// evaluators:publish and evaluators:test are the team
// administrator's too: putting an evaluator on live traffic, and running a
// judge on real traffic from the editor.
var customTeamAdminContent = []string{"content_sent:read", "content_reasoning:read", "content_media:read", "requests:replay", "evaluators:publish", "evaluators:test"}
var customKeyActions = []string{"keys:create", "keys:rotate", "keys:revoke", "keys:delete"}

// customSavedViewActions are the saved view permissions a ceiling may keep
// beside saved_views:read: keeping one's own views, for every
// base role that reads the request log, and sharing them, for the team
// administrator alone. A ceiling keeps or withholds each; it never adds
// one its base role lacks.
var customSavedViewActions = map[string][]string{
	"saved_views:save":  {"viewer", "user", "team_viewer", "team_admin"},
	"saved_views:share": {"team_admin"},
	// Custom dashboards follow the same rule: keeping one's own,
	// and sharing with a team or an organization.
	"dashboards:save":  {"viewer", "user", "team_viewer", "team_admin"},
	"dashboards:share": {"team_admin"},
}

// customArtifactActions are the artifacts permissions a ceiling may keep:
// publishing and sharing one's own pages, for the member and the team
// administrator. artifacts:manage, like every :manage permission, is in no
// ceiling.
var customArtifactActions = map[string][]string{
	"artifacts:publish": {"user", "team_admin"},
	"artifacts:share":   {"user", "team_admin"},
}

// customReviewActions are the review permissions a ceiling may keep:
// reviewing items, for the member and the team administrator;
// assigning items and calibrating, for the team administrator; reading the
// calibration, for the read-only role too. A ceiling keeps or withholds
// each; it never adds one its base role lacks. Managing queues
// (review_queues:manage) is administration and, like every :manage
// permission, is in no ceiling.
var customReviewActions = map[string][]string{
	"reviews:annotate":  {"user", "team_admin"},
	"reviews:assign":    {"team_admin"},
	"reviews:calibrate": {"viewer", "team_admin"},
}

func CustomRolePermissionAllowed(base, permission string) bool {
	if base == "user" || base == "team_admin" {
		for _, p := range PromptDelegationActions() {
			if p == permission {
				return true
			}
		}
	}
	if base == "team_admin" {
		for _, p := range customTeamAdminContent {
			if p == permission {
				return true
			}
		}
	}
	for _, allowed := range customSavedViewActions[permission] {
		if allowed == base {
			return true
		}
	}
	for _, allowed := range customArtifactActions[permission] {
		if allowed == base {
			return true
		}
	}
	for _, allowed := range customReviewActions[permission] {
		if allowed == base {
			return true
		}
	}
	var reads []string
	switch base {
	case "viewer":
		reads = customGlobalReads
	case "operator":
		reads = customOperatorReads
	case "user", "team_viewer", "team_admin":
		reads = customScopedReads
	default:
		return false
	}
	for _, p := range reads {
		if p == permission {
			return true
		}
	}
	if base == "user" || base == "team_viewer" || base == "team_admin" {
		for _, p := range customKeyActions {
			if p == permission {
				return true
			}
		}
	}
	return false
}
func CustomRolePermissionCatalog() []CustomRolePermission {
	m := map[string]bool{}
	for _, base := range customRoleBases {
		for _, p := range append(append([]string{}, customGlobalReads...), append(append([]string{}, customScopedReads...), append(append(append([]string{"saved_views:save", "saved_views:share", "dashboards:save", "dashboards:share", "reviews:annotate", "reviews:assign", "reviews:calibrate"}, customKeyActions...), customTeamAdminContent...), PromptDelegationActions()...)...)...) {
			if CustomRolePermissionAllowed(base, p) {
				m[p] = true
			}
		}
	}
	ids := []string{}
	for p := range m {
		ids = append(ids, p)
	}
	sort.Strings(ids)
	out := []CustomRolePermission{}
	for _, p := range ids {
		row := CustomRolePermission{ID: p, BaseRoles: []string{}, Kind: "read"}
		for _, base := range customRoleBases {
			if CustomRolePermissionAllowed(base, p) {
				row.BaseRoles = append(row.BaseRoles, base)
			}
		}
		for _, a := range customKeyActions {
			if a == p {
				row.Kind = "key_action"
				row.RequiresDelegation = true
			}
		}
		for _, a := range PromptDelegationActions() {
			if p == a {
				row.Kind = "prompt_action"
				row.RequiresDelegation = true
			}
		}
		out = append(out, row)
	}
	return out
}
func CloneCustomRole(r CustomRole) CustomRole {
	r.Permissions = append([]string{}, r.Permissions...)
	return r
}
func CloneCustomRoles(c CustomRolesConfig) CustomRolesConfig {
	out := CustomRolesConfig{Roles: []CustomRole{}, Bindings: append([]CustomRoleBinding{}, c.Bindings...)}
	for _, r := range c.Roles {
		out.Roles = append(out.Roles, CloneCustomRole(r))
	}
	return out
}
func (r CustomRole) Validate() error {
	if !ValidCustomRoleID(r.ID) || strings.TrimSpace(r.Name) != r.Name || len(r.Name) < 1 || len(r.Name) > 128 || !utf8.ValidString(r.Name) || strings.IndexFunc(r.Name, unicode.IsControl) >= 0 || r.Permissions == nil || len(r.Permissions) > MaxCustomRolePermissions {
		return errors.New("invalid custom role")
	}
	seen := map[string]bool{}
	for _, p := range r.Permissions {
		if seen[p] || !CustomRolePermissionAllowed(r.BaseRole, p) {
			return errors.New("invalid custom permission")
		}
		seen[p] = true
	}
	validBase := false
	for _, b := range customRoleBases {
		validBase = validBase || r.BaseRole == b
	}
	if !validBase {
		return errors.New("invalid custom role base")
	}
	return nil
}
func (c CustomRolesConfig) Validate() error {
	if len(c.Roles) > MaxCustomRoles || len(c.Bindings) > MaxCustomRoleBindings {
		return errors.New("custom role catalog exceeds bounds")
	}
	seen := map[string]bool{}
	for _, r := range c.Roles {
		if r.Validate() != nil || seen[r.ID] {
			return errors.New("invalid custom role definitions")
		}
		seen[r.ID] = true
	}
	users := map[string]bool{}
	for _, b := range c.Bindings {
		if !ValidConsoleUserID(b.UserID) || !ValidCustomRoleID(b.RoleID) || users[b.UserID] {
			return errors.New("invalid custom role binding")
		}
		users[b.UserID] = true
	}
	return nil
}
func (c CustomRolesConfig) Fingerprint() string {
	c = CloneCustomRoles(c)
	for i := range c.Roles {
		sort.Strings(c.Roles[i].Permissions)
	}
	sort.Slice(c.Roles, func(i, j int) bool { return c.Roles[i].ID < c.Roles[j].ID })
	sort.Slice(c.Bindings, func(i, j int) bool { return c.Bindings[i].UserID < c.Bindings[j].UserID })
	raw, _ := json.Marshal(c)
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

type CustomRoleLimits struct {
	MaxRoles       int `json:"max_roles"`
	MaxBindings    int `json:"max_bindings"`
	MaxPermissions int `json:"max_permissions"`
	IDMaxBytes     int `json:"id_max_bytes"`
	NameMaxBytes   int `json:"name_max_bytes"`
}

func CustomRoleDefinitionLimits() CustomRoleLimits {
	return CustomRoleLimits{MaxCustomRoles, MaxCustomRoleBindings, MaxCustomRolePermissions, 64, 128}
}
