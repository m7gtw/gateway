package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Governed attribution groups. A group is a financial grouping
// of one team's traffic (an application, a harness, a repository or a
// custom group). Rules attribute a request to a group only from
// server-owned facts: the authenticated team, the authenticated key and
// the canonical model alias. Client-declared labels (usage tags, end user,
// session headers) never choose a group, so a group can carry a budget.

const (
	MaxAttributionGroups         = 256
	MaxAttributionRules          = 512
	MaxAttributionTeams          = 128
	MaxAttributionRuleKeys       = 64
	MaxAttributionRuleModels     = 32
	MaxAttributionPrecedence     = 100000
	MaxAttributionPolicyBytes    = 256 << 10
	AttributionUnmatchedNone     = "unattributed"
	AttributionUnmatchedDefault  = "default_group"
	AttributionUnmatchedDeny     = "deny"
	AttributionSourceRule        = "rule"
	AttributionSourceTeamDefault = "team_default"
	AttributionSourceUnmatched   = "unmatched"
)

var AttributionGroupKinds = []string{"application", "harness", "repository", "custom"}

var attributionID = lazyregexp.New(`^[a-z][a-z0-9_-]{1,63}$`)
var attributionKeyID = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

type AttributionGroupPolicy struct {
	Groups []AttributionGroup `yaml:"groups,omitempty" json:"groups"`
	Rules  []AttributionRule  `yaml:"rules,omitempty" json:"rules"`
	Teams  []AttributionTeam  `yaml:"teams,omitempty" json:"teams"`
}

type AttributionGroup struct {
	ID     string `yaml:"id" json:"id"`
	Kind   string `yaml:"kind" json:"kind"`
	TeamID string `yaml:"team_id" json:"team_id"`
	Name   string `yaml:"name,omitempty" json:"name,omitempty"`
}

// AttributionRule matches when every listed matcher matches: the request's
// key is one of KeyIDs (when set) and its canonical model alias is one of
// Models (when set). The rule only ever sees requests of its group's team.
type AttributionRule struct {
	ID         string   `yaml:"id" json:"id"`
	Group      string   `yaml:"group" json:"group"`
	Precedence int      `yaml:"precedence" json:"precedence"`
	KeyIDs     []string `yaml:"key_ids,omitempty" json:"key_ids,omitempty"`
	Models     []string `yaml:"models,omitempty" json:"models,omitempty"`
}

// AttributionTeam says what happens to a team request that no rule matches.
type AttributionTeam struct {
	TeamID       string `yaml:"team_id" json:"team_id"`
	Unmatched    string `yaml:"unmatched" json:"unmatched"`
	DefaultGroup string `yaml:"default_group,omitempty" json:"default_group,omitempty"`
}

// Attribution is the captured result for one request.
type Attribution struct {
	Group   string `json:"group,omitempty"`
	Rule    string `json:"rule,omitempty"`
	Source  string `json:"source"`
	Version int64  `json:"version"`
}

var ErrAttributionUnmatched = errors.New("request matches no attribution rule and its team denies unmatched traffic")

func ValidAttributionGroupKind(kind string) bool {
	for _, k := range AttributionGroupKinds {
		if k == kind {
			return true
		}
	}
	return false
}

func ValidAttributionID(id string) bool { return attributionID.MatchString(id) }

func validAttributionModel(model string) bool {
	if model == "" || len(model) > 256 || !utf8.ValidString(model) {
		return false
	}
	for _, r := range model {
		if r <= ' ' || r == 0x7f {
			return false
		}
	}
	return true
}

func validAttributionName(name string) bool {
	if len(name) > 120 || !utf8.ValidString(name) {
		return false
	}
	for _, r := range name {
		if r < ' ' || r == 0x7f {
			return false
		}
	}
	return true
}

// ValidateAttributionGroupPolicy checks bounds and references. It does not
// check that teams or keys exist: a rule naming a removed key never matches.
func ValidateAttributionGroupPolicy(p AttributionGroupPolicy) error {
	if len(p.Groups) > MaxAttributionGroups || len(p.Rules) > MaxAttributionRules || len(p.Teams) > MaxAttributionTeams {
		return fmt.Errorf("attribution groups permit at most %d groups, %d rules and %d team settings", MaxAttributionGroups, MaxAttributionRules, MaxAttributionTeams)
	}
	groups := map[string]AttributionGroup{}
	for _, g := range p.Groups {
		if !ValidAttributionID(g.ID) || !ValidAttributionGroupKind(g.Kind) || !teamID.MatchString(g.TeamID) || !validAttributionName(g.Name) {
			return errors.New("attribution groups require a slug id, a kind (application, harness, repository, custom), a team id and a printable name of up to 120 bytes")
		}
		if _, dup := groups[g.ID]; dup {
			return fmt.Errorf("duplicate attribution group %q", g.ID)
		}
		groups[g.ID] = g
	}
	rules := map[string]bool{}
	precedence := map[string]bool{}
	for _, rule := range p.Rules {
		if !ValidAttributionID(rule.ID) || rules[rule.ID] {
			return errors.New("attribution rules require unique slug ids")
		}
		rules[rule.ID] = true
		g, ok := groups[rule.Group]
		if !ok {
			return fmt.Errorf("attribution rule %q names an unknown group", rule.ID)
		}
		if rule.Precedence < 1 || rule.Precedence > MaxAttributionPrecedence {
			return fmt.Errorf("attribution rule %q precedence must be 1-%d", rule.ID, MaxAttributionPrecedence)
		}
		slot := g.TeamID + "\x00" + fmt.Sprint(rule.Precedence)
		if precedence[slot] {
			return fmt.Errorf("attribution rule %q repeats a precedence already used in team %q", rule.ID, g.TeamID)
		}
		precedence[slot] = true
		if len(rule.KeyIDs) == 0 && len(rule.Models) == 0 {
			return fmt.Errorf("attribution rule %q needs key_ids or models", rule.ID)
		}
		if len(rule.KeyIDs) > MaxAttributionRuleKeys || len(rule.Models) > MaxAttributionRuleModels {
			return fmt.Errorf("attribution rule %q permits at most %d key ids and %d models", rule.ID, MaxAttributionRuleKeys, MaxAttributionRuleModels)
		}
		seen := map[string]bool{}
		for _, k := range rule.KeyIDs {
			if !attributionKeyID.MatchString(k) || seen["k"+k] {
				return fmt.Errorf("attribution rule %q has an invalid or repeated key id", rule.ID)
			}
			seen["k"+k] = true
		}
		for _, m := range rule.Models {
			if !validAttributionModel(m) || seen["m"+m] {
				return fmt.Errorf("attribution rule %q has an invalid or repeated model", rule.ID)
			}
			seen["m"+m] = true
		}
	}
	teams := map[string]bool{}
	for _, t := range p.Teams {
		if !teamID.MatchString(t.TeamID) || teams[t.TeamID] {
			return errors.New("attribution team settings require unique team ids")
		}
		teams[t.TeamID] = true
		switch t.Unmatched {
		case AttributionUnmatchedNone, AttributionUnmatchedDeny:
			if t.DefaultGroup != "" {
				return fmt.Errorf("attribution team %q sets default_group without unmatched: default_group", t.TeamID)
			}
		case AttributionUnmatchedDefault:
			g, ok := groups[t.DefaultGroup]
			if !ok || g.TeamID != t.TeamID {
				return fmt.Errorf("attribution team %q default_group must be a group of the same team", t.TeamID)
			}
		default:
			return fmt.Errorf("attribution team %q unmatched must be unattributed, default_group or deny", t.TeamID)
		}
	}
	raw, err := json.Marshal(NormalizeAttributionGroupPolicy(p))
	if err != nil || len(raw) > MaxAttributionPolicyBytes {
		return errors.New("attribution group policy exceeds 256 KiB")
	}
	return nil
}

// NormalizeAttributionGroupPolicy returns a deep copy in canonical order:
// groups by id, rules by team then precedence, teams by id. Order in the
// input never changes meaning (precedence does), so it never changes the
// fingerprint either.
func NormalizeAttributionGroupPolicy(p AttributionGroupPolicy) AttributionGroupPolicy {
	out := AttributionGroupPolicy{Groups: append([]AttributionGroup{}, p.Groups...), Rules: make([]AttributionRule, 0, len(p.Rules)), Teams: append([]AttributionTeam{}, p.Teams...)}
	team := map[string]string{}
	for _, g := range p.Groups {
		team[g.ID] = g.TeamID
	}
	for _, r := range p.Rules {
		c := r
		c.KeyIDs = append([]string(nil), r.KeyIDs...)
		c.Models = append([]string(nil), r.Models...)
		sort.Strings(c.KeyIDs)
		sort.Strings(c.Models)
		out.Rules = append(out.Rules, c)
	}
	sort.Slice(out.Groups, func(i, j int) bool { return out.Groups[i].ID < out.Groups[j].ID })
	sort.SliceStable(out.Rules, func(i, j int) bool {
		a, b := out.Rules[i], out.Rules[j]
		if team[a.Group] != team[b.Group] {
			return team[a.Group] < team[b.Group]
		}
		if a.Precedence != b.Precedence {
			return a.Precedence < b.Precedence
		}
		return a.ID < b.ID
	})
	sort.Slice(out.Teams, func(i, j int) bool { return out.Teams[i].TeamID < out.Teams[j].TeamID })
	return out
}

func AttributionGroupPolicyFingerprint(p AttributionGroupPolicy) string {
	raw, _ := json.Marshal(NormalizeAttributionGroupPolicy(p))
	sum := sha256.Sum256(append([]byte("attribution-groups-v1\x00"), raw...))
	return hex.EncodeToString(sum[:])
}

// GroupTeam returns the team that owns group id, or "".
func (p AttributionGroupPolicy) GroupTeam(id string) string {
	for _, g := range p.Groups {
		if g.ID == id {
			return g.TeamID
		}
	}
	return ""
}

// Resolve attributes one request. The team is the authenticated team and
// keyID the authenticated key; model is the canonical alias. Rules of
// other teams are never considered, so one team cannot charge another
// team's group. The lowest precedence wins; there are no ties.
func (p AttributionGroupPolicy) Resolve(team, keyID, model string) (Attribution, error) {
	owner := map[string]string{}
	for _, g := range p.Groups {
		owner[g.ID] = g.TeamID
	}
	var best *AttributionRule
	for i := range p.Rules {
		rule := &p.Rules[i]
		if owner[rule.Group] != team || team == "" {
			continue
		}
		if len(rule.KeyIDs) > 0 && !containsString(rule.KeyIDs, keyID) {
			continue
		}
		if len(rule.Models) > 0 && !containsString(rule.Models, model) {
			continue
		}
		if best == nil || rule.Precedence < best.Precedence {
			best = rule
		}
	}
	if best != nil {
		return Attribution{Group: best.Group, Rule: best.ID, Source: AttributionSourceRule}, nil
	}
	for _, t := range p.Teams {
		if t.TeamID != team {
			continue
		}
		switch t.Unmatched {
		case AttributionUnmatchedDefault:
			return Attribution{Group: t.DefaultGroup, Source: AttributionSourceTeamDefault}, nil
		case AttributionUnmatchedDeny:
			return Attribution{Source: AttributionSourceUnmatched}, ErrAttributionUnmatched
		}
	}
	return Attribution{Source: AttributionSourceUnmatched}, nil
}

func containsString(values []string, v string) bool {
	for _, x := range values {
		if x == v {
			return true
		}
	}
	return false
}

// ValidAttributionSource reports a captured source value.
func ValidAttributionSource(s string) bool {
	return s == AttributionSourceRule || s == AttributionSourceTeamDefault || s == AttributionSourceUnmatched
}

// attributionGroupSubject is the quota subject a group budget uses.
const QuotaGroupSubject = "group"

// ValidateQuotaGroupReferences checks that every enabled group policy names
// a group of the attribution policy.
func ValidateQuotaGroupReferences(q QuotaConfig, p AttributionGroupPolicy) error {
	for _, policy := range q.Policies {
		if policy.Subject == QuotaGroupSubject && !policy.Disabled && p.GroupTeam(policy.SubjectID) == "" {
			return fmt.Errorf("quota policy %q names attribution group %q, which is not defined", policy.ID, policy.SubjectID)
		}
	}
	return nil
}

// ValidAttributionCapture checks the shape of a captured attribution: all
// empty (not evaluated), or a source and version with a group unless
// unmatched and a rule exactly when the source is a rule.
func ValidAttributionCapture(group, rule string, version int64, source string) bool {
	if source == "" {
		return group == "" && rule == "" && version == 0
	}
	if !ValidAttributionSource(source) || version <= 0 {
		return false
	}
	if (source == AttributionSourceRule) != (rule != "") || (source == AttributionSourceUnmatched) != (group == "") {
		return false
	}
	return (group == "" || ValidAttributionID(group)) && (rule == "" || ValidAttributionID(rule))
}

// ValidTeamID reports a canonical team id.
func ValidTeamID(id string) bool { return teamID.MatchString(id) }
