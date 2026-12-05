package config

import (
	"errors"
	"fmt"
)

// Request ceilings (request_ceilings). An organization, a team, a key
// or one end user of a team may carry three ceilings on the requests made
// under it:
//
//   - max_output_tokens: the most output tokens a request may ask for. A
//     larger limit is lowered; a request without one gets it.
//   - reasoning_effort: the most reasoning a request may ask for. A higher
//     effort (or a larger thinking token budget) is lowered; a request that
//     asks for none gets none.
//   - default_model: the model alias of a chat, Responses or Messages
//     request that names none, resolved and access-checked like a model the
//     client named.
//
// The levels are inherited down organization -> team -> key -> end user and
// the tightest wins: the effective output cap is the smallest one set at any
// level and the effective effort the lowest, so a child never loosens its
// parent. The default model is the most specific one set.
type RequestCeiling struct {
	// Exactly one of Organization, Team or Key names the subject; EndUser
	// with Team names one end user of that team.
	Organization    string `yaml:"organization,omitempty" json:"organization,omitempty"`
	Team            string `yaml:"team,omitempty" json:"team,omitempty"`
	Key             string `yaml:"key,omitempty" json:"key,omitempty"`
	EndUser         string `yaml:"end_user,omitempty" json:"end_user,omitempty"`
	MaxOutputTokens int    `yaml:"max_output_tokens,omitempty" json:"max_output_tokens,omitempty"`
	ReasoningEffort string `yaml:"reasoning_effort,omitempty" json:"reasoning_effort,omitempty"`
	DefaultModel    string `yaml:"default_model,omitempty" json:"default_model,omitempty"`
}

// RequestCeilingsFlag gates every ceiling, YAML and stored alike.
const RequestCeilingsFlag = "request_ceilings"

// Request ceiling scopes, from the widest to the narrowest.
const (
	CeilingOrganization = "organization"
	CeilingTeam         = "team"
	CeilingKey          = "key"
	CeilingEndUser      = "end_user"
)

// MaxRequestCeilings bounds the YAML list.
const MaxRequestCeilings = 10000

// reasoningEfforts ranks the effort words of every provider: OpenAI's
// none, minimal, low, medium, high and xhigh, and Claude's max above them.
var reasoningEfforts = map[string]int{"none": 0, "minimal": 1, "low": 2, "medium": 3, "high": 4, "xhigh": 5, "max": 6}

// ReasoningEffortRank is an effort word's place in that order.
func ReasoningEffortRank(effort string) (int, bool) {
	rank, ok := reasoningEfforts[effort]
	return rank, ok
}

// Subject is the ceiling's scope, its subject ID and, for an end user, the
// team; empty scope when the entry does not name exactly one subject.
func (c RequestCeiling) Subject() (scope, id, team string) {
	named := 0
	for _, v := range []string{c.Organization, c.Team, c.Key} {
		if v != "" {
			named++
		}
	}
	switch {
	case c.EndUser != "" && c.Team != "" && c.Organization == "" && c.Key == "":
		return CeilingEndUser, c.EndUser, c.Team
	case c.EndUser != "" || named != 1:
		return "", "", ""
	case c.Organization != "":
		return CeilingOrganization, c.Organization, ""
	case c.Team != "":
		return CeilingTeam, c.Team, c.Team
	}
	return CeilingKey, c.Key, ""
}

// Empty reports a ceiling that sets nothing.
func (c RequestCeiling) Empty() bool {
	return c.MaxOutputTokens == 0 && c.ReasoningEffort == "" && c.DefaultModel == ""
}

// ValidateSettings checks the three values of one ceiling. models, when not
// nil, reports whether a default model names a model alias.
func (c RequestCeiling) ValidateSettings(models func(string) bool) error {
	if c.MaxOutputTokens < 0 || c.MaxOutputTokens > QuotaMaxOutputTokensBound {
		return fmt.Errorf("max_output_tokens must be 1-%d", QuotaMaxOutputTokensBound)
	}
	if _, ok := ReasoningEffortRank(c.ReasoningEffort); c.ReasoningEffort != "" && !ok {
		return errors.New("reasoning_effort must be none, minimal, low, medium, high, xhigh or max")
	}
	if c.DefaultModel != "" {
		if len(c.DefaultModel) > 256 {
			return errors.New("default_model is up to 256 characters")
		}
		if models != nil && !models(c.DefaultModel) {
			return fmt.Errorf("default_model %q is not a model alias", c.DefaultModel)
		}
	}
	if c.Empty() {
		return errors.New("a request ceiling sets max_output_tokens, reasoning_effort or default_model")
	}
	return nil
}

// ValidRequestCeilingSubject bounds a subject ID: an organization, team or
// key ID, or an end user as the gateway accepts it (1 to 128 characters).
func ValidRequestCeilingSubject(scope, id string) bool {
	if scope == CeilingEndUser {
		if id == "" || len(id) > 128 {
			return false
		}
		for _, r := range id {
			if r < 0x20 || r == 0x7f {
				return false
			}
		}
		return true
	}
	return id != "" && len(id) <= 64 && teamID.MatchString(id)
}

// ValidateRequestCeilings checks the request_ceilings list even with the
// flag off, so turning the flag on never applies a ceiling it cannot read.
func (c *Config) ValidateRequestCeilings() error {
	if len(c.RequestCeilings) > MaxRequestCeilings {
		return fmt.Errorf("request_ceilings holds at most %d entries", MaxRequestCeilings)
	}
	seen := map[string]bool{}
	for i, ceiling := range c.RequestCeilings {
		scope, id, team := ceiling.Subject()
		if scope == "" {
			return fmt.Errorf("request_ceilings[%d] names exactly one of organization, team or key, or end_user with team", i)
		}
		if !ValidRequestCeilingSubject(scope, id) || team != "" && !ValidRequestCeilingSubject(CeilingTeam, team) {
			return fmt.Errorf("request_ceilings[%d] has an invalid %s ID", i, scope)
		}
		subject := scope + "\x00" + id + "\x00" + team
		if seen[subject] {
			return fmt.Errorf("request_ceilings[%d] repeats the %s %q", i, scope, id)
		}
		seen[subject] = true
		if err := ceiling.ValidateSettings(func(alias string) bool {
			m, _ := c.ResolveModel(alias)
			return m != nil
		}); err != nil {
			return fmt.Errorf("request_ceilings[%d]: %w", i, err)
		}
	}
	return nil
}
