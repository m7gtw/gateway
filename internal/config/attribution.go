package config

import (
	"errors"
	"fmt"
	"slices"
)

// AttributionRequirement is what every inference request of a key must
// declare: an end user in X-Gateway-End-User and usage tags with the
// listed names. It is set on a key, on a team, or both; the effective
// requirement is their union, so a key can add to its team's requirement but
// never relax it. The zero value requires nothing.
type AttributionRequirement struct {
	EndUser bool     `yaml:"end_user,omitempty" json:"end_user"`
	Tags    []string `yaml:"tags,omitempty" json:"tags"`
}

// TeamRequirement is the YAML form of a team's requirement
// (team_requirements[]); console teams keep theirs in storage.
type TeamRequirement struct {
	Team    string                 `yaml:"team" json:"team"`
	Require AttributionRequirement `yaml:"require" json:"require"`
}

// Empty reports a requirement that asks for nothing.
func (a AttributionRequirement) Empty() bool { return !a.EndUser && len(a.Tags) == 0 }

// Clone returns an independent copy with a non-nil tag list, so API views
// always encode "tags": [].
func (a AttributionRequirement) Clone() AttributionRequirement {
	return AttributionRequirement{EndUser: a.EndUser, Tags: append([]string{}, a.Tags...)}
}

// Union is the stricter of two requirements: an end user if either asks
// for one, and every tag name either lists, in first-seen order.
func (a AttributionRequirement) Union(b AttributionRequirement) AttributionRequirement {
	out := AttributionRequirement{EndUser: a.EndUser || b.EndUser}
	for _, name := range append(append([]string{}, a.Tags...), b.Tags...) {
		if !slices.Contains(out.Tags, name) {
			out.Tags = append(out.Tags, name)
		}
	}
	return out
}

// ValidateAttributionRequirement checks the shape: at most
// MaxUsageTagPairs unique tag names, each a valid usage tag name.
func ValidateAttributionRequirement(a AttributionRequirement) error {
	if len(a.Tags) > MaxUsageTagPairs {
		return fmt.Errorf("require.tags lists at most %d names", MaxUsageTagPairs)
	}
	for i, name := range a.Tags {
		if !ValidUsageTagToken(name) || slices.Contains(a.Tags[:i], name) {
			return errors.New("require.tags must be unique usage tag names (ASCII slugs of 1–64 bytes)")
		}
	}
	return nil
}

// AttributionRequirementUsable checks a non-empty requirement against the
// flags it needs and the tag taxonomy: attribution_requirements to enforce
// it, end_user_tracking to record an end user, usage_tags with each named
// tag in usage_tags.allowed_values. A requirement nobody could meet is a
// configuration mistake, refused when it is written.
func (c *Config) AttributionRequirementUsable(a AttributionRequirement) error {
	if err := ValidateAttributionRequirement(a); err != nil {
		return err
	}
	if a.Empty() {
		return nil
	}
	if !c.Features["attribution_requirements"] {
		return errors.New("require needs the attribution_requirements feature")
	}
	if a.EndUser && !c.Features["end_user_tracking"] {
		return errors.New("require.end_user needs end_user_tracking")
	}
	if len(a.Tags) > 0 && !c.Features["usage_tags"] {
		return errors.New("require.tags needs usage_tags")
	}
	for _, name := range a.Tags {
		if _, ok := c.UsageTags.AllowedValues[name]; !ok {
			return fmt.Errorf("require.tags names %q, which is not in usage_tags.allowed_values", name)
		}
	}
	return nil
}

// TeamRequirementFor is the YAML requirement of a team; zero when none.
func (c *Config) TeamRequirementFor(team string) AttributionRequirement {
	for _, t := range c.TeamRequirements {
		if t.Team == team {
			return t.Require
		}
	}
	return AttributionRequirement{}
}

// validateAttributionRequirements checks only the shape of YAML
// requirements. Flags and the tag taxonomy are runtime settings: checking
// them here would make attribution_requirements, end_user_tracking and
// usage_tags impossible to switch off, and the taxonomy impossible to edit,
// while a YAML requirement exists. A requirement they make impossible to
// meet refuses its requests and says why; the admin API refuses to write one.
func (c *Config) validateAttributionRequirements() error {
	seen := map[string]bool{}
	for _, t := range c.TeamRequirements {
		if !teamID.MatchString(t.Team) || seen[t.Team] {
			return fmt.Errorf("team_requirements: invalid or duplicate team %q", t.Team)
		}
		seen[t.Team] = true
		if err := ValidateAttributionRequirement(t.Require); err != nil {
			return fmt.Errorf("team_requirements %q: %w", t.Team, err)
		}
	}
	for _, k := range c.Keys {
		if err := ValidateAttributionRequirement(k.Require); err != nil {
			return fmt.Errorf("key %q: %w", k.ID, err)
		}
	}
	return nil
}
