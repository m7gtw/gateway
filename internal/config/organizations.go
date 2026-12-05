package config

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Organization groups teams for administration and model ceilings.
// Declared organizations are read-only in the console; their listed teams are
// reassigned at every boot because YAML is the base.
type Organization struct {
	ID            string   `yaml:"id" json:"id"`
	Name          string   `yaml:"name" json:"name"`
	AllowedModels []string `yaml:"allowed_models,omitempty" json:"allowed_models,omitempty"`
	Teams         []string `yaml:"teams,omitempty" json:"teams,omitempty"`
	// JITEmailDomains routes a new JIT user whose verified e-mail has one of
	// these domains to this organization (organization_admins), so its
	// organization admin approves or rejects it.
	JITEmailDomains []string `yaml:"jit_email_domains,omitempty" json:"jit_email_domains,omitempty"`
	// ModelAliases are client names only this organization's keys resolve
	// (organization_model_aliases), read-only in the console.
	ModelAliases []OrganizationModelAlias `yaml:"model_aliases,omitempty" json:"model_aliases,omitempty"`
}

// ValidateJITEmailDomains checks an organization's JIT routing domains:
// lowercase DNS names, unique, at most 50.
func ValidateJITEmailDomains(domains []string) error {
	if len(domains) > 50 {
		return errors.New("jit_email_domains supports at most 50 domains")
	}
	seen := map[string]bool{}
	for _, d := range domains {
		if seen[d] || !validJITDomain(d) {
			return fmt.Errorf("jit_email_domains entry %q must be a unique lowercase domain", d)
		}
		seen[d] = true
	}
	return nil
}

func validJITDomain(d string) bool {
	if len(d) < 3 || len(d) > 253 || strings.HasPrefix(d, ".") || strings.HasSuffix(d, ".") || !strings.Contains(d, ".") || strings.Contains(d, "..") {
		return false
	}
	for _, c := range d {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

// TenantSubject is the quota and rate policy subject of an organization:
// it counts every request of every key of the
// organization's teams. It is distinct from the "organization" quota
// subject, which is a financial account a key is attributed to.
const TenantSubject = "tenant"

// DefaultOrganizationID owns every team no one assigned, so there is a single
// authorization path instead of "teams without organization".
const DefaultOrganizationID = "org_default"

// Declared IDs have no underscore, so they never collide with org_default or
// console-generated org_<hex> IDs.
var organizationID = lazyregexp.New(`^[a-z][a-z0-9-]{1,63}$`)

func ValidOrganizationName(name string) bool {
	return strings.TrimSpace(name) == name && utf8.RuneCountInString(name) >= 1 && utf8.RuneCountInString(name) <= 80 && strings.IndexFunc(name, unicode.IsControl) < 0
}

// ValidateOrganizationModels checks a ceiling against configured aliases and
// access groups; "*" is not a ceiling, so an unrestricted org omits the list.
func (c *Config) ValidateOrganizationModels(models []string, aliases map[string]bool) error {
	if len(models) > 200 {
		return errors.New("organization allowed_models supports at most 200 entries")
	}
	seen := map[string]bool{}
	for _, m := range models {
		if seen[m] || (!aliases[m] && !c.KnownGroupRef(m)) {
			return fmt.Errorf("organization allowed model %q is unknown or repeated", m)
		}
		seen[m] = true
	}
	if models == nil {
		return nil
	}
	if err := c.RoutingHelperGap(models, nil); err != nil {
		return fmt.Errorf("the model ceiling %w", err)
	}
	return nil
}

func (c *Config) validateOrganizations(aliases map[string]bool) error {
	if len(c.Organizations) > 0 && !c.Features["organizations"] {
		return errors.New("organizations declared in YAML require the organizations flag")
	}
	if c.Features["organizations"] && !c.Features["team_management"] {
		return errors.New("organizations requires team_management")
	}
	if c.Features["organization_management"] && (!c.Features["organizations"] || !c.Features["ui"]) {
		return errors.New("organization_management requires organizations and ui")
	}
	if len(c.Organizations) > 200 {
		return errors.New("at most 200 organizations can be declared")
	}
	ids, teams := map[string]bool{}, map[string]string{}
	for _, o := range c.Organizations {
		if !organizationID.MatchString(o.ID) || ids[o.ID] {
			return fmt.Errorf("organization id %q must be unique, lowercase, without underscore", o.ID)
		}
		ids[o.ID] = true
		if !ValidOrganizationName(o.Name) {
			return fmt.Errorf("organization %s name must be 1-80 printable characters", o.ID)
		}
		if err := c.ValidateOrganizationModels(o.AllowedModels, aliases); err != nil {
			return fmt.Errorf("organization %s: %w", o.ID, err)
		}
		if len(o.JITEmailDomains) > 0 && !c.Features["organization_admins"] {
			return fmt.Errorf("organization %s: jit_email_domains requires organization_admins", o.ID)
		}
		if err := ValidateJITEmailDomains(o.JITEmailDomains); err != nil {
			return fmt.Errorf("organization %s: %w", o.ID, err)
		}
		if err := c.validateOrganizationModelAliases(o); err != nil {
			return fmt.Errorf("organization %s: %w", o.ID, err)
		}
		for _, team := range o.Teams {
			if !teamID.MatchString(team) {
				return fmt.Errorf("organization %s lists invalid team %q", o.ID, team)
			}
			if other, dup := teams[team]; dup {
				return fmt.Errorf("team %s is declared in organizations %s and %s; a team belongs to one", team, other, o.ID)
			}
			teams[team] = o.ID
		}
	}
	return nil
}
