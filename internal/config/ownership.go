package config

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Workload is a declared non-human owner of keys inside one team. It never
// receives a console session, role, membership or credential by existing.
type Workload struct {
	ID          string `yaml:"id" json:"id"`
	Team        string `yaml:"team" json:"team"`
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	Responsible string `yaml:"responsible,omitempty" json:"responsible,omitempty"`
	Disabled    bool   `yaml:"disabled,omitempty" json:"disabled,omitempty"`
}

// KeyOwner attributes requests to exactly one human console user or workload.
// Ownership is attribution and responsibility; it never grants models or
// scopes. Only with the scope mcp:management, which a global administrator
// grants, does a key act as its user, on the management MCP tools.
type KeyOwner struct {
	Kind string `yaml:"kind" json:"kind"`
	ID   string `yaml:"id" json:"id"`
}

const (
	OwnerKindUser     = "user"
	OwnerKindWorkload = "workload"
	MaxWorkloads      = 1000
)

var ErrInvalidOwner = errors.New("invalid key owner")

// Console workload IDs are generated with the wl_ prefix; declared IDs cannot
// use it, so YAML and console identities never collide by textual coincidence.
var declaredWorkloadID = lazyregexp.New(`^[a-z][a-z0-9_-]{1,63}$`)
var consoleWorkloadID = lazyregexp.New(`^wl_[a-f0-9]{24}$`)
var consoleUserID = lazyregexp.New(`^usr_[a-f0-9]{32}$`)

func ValidWorkloadID(id string) bool {
	return consoleWorkloadID.MatchString(id) || (declaredWorkloadID.MatchString(id) && !strings.HasPrefix(id, "wl_"))
}

func ValidConsoleUserID(id string) bool { return consoleUserID.MatchString(id) }

// ValidateOwnerShape checks the typed reference only; existence, team and state
// are verified against the authoritative directory by the caller.
func ValidateOwnerShape(o *KeyOwner) error {
	if o == nil {
		return nil
	}
	if !ValidOwnerKind(o.Kind) {
		return ErrInvalidOwner
	}
	switch o.Kind {
	case OwnerKindUser:
		if !ValidConsoleUserID(o.ID) {
			return ErrInvalidOwner
		}
	case OwnerKindWorkload:
		if !ValidWorkloadID(o.ID) {
			return ErrInvalidOwner
		}
	default:
		return ErrInvalidOwner
	}
	return nil
}

const MaxProjects = 500

// Project is declared at boot and has an identity within its team.
type Project struct {
	ID       string `yaml:"id" json:"id"`
	TeamID   string `yaml:"team_id" json:"team_id"`
	Name     string `yaml:"name" json:"name"`
	Disabled bool   `yaml:"disabled,omitempty" json:"disabled"`
}

func ValidProject(p Project) bool {
	return teamID.MatchString(p.TeamID) && quotaID.MatchString(p.ID) &&
		len(p.Name) >= 1 && len(p.Name) <= 100 && strings.TrimSpace(p.Name) == p.Name &&
		utf8.ValidString(p.Name) && !strings.ContainsRune(p.Name, 0)
}

func ProjectSubjectID(team, project string) string {
	if team == "" || project == "" {
		return ""
	}
	return team + "/" + project
}

func SplitProject(id string) (team, project string, valid bool) {
	team, project, valid = strings.Cut(id, "/")
	return team, project, valid && teamID.MatchString(team) && quotaID.MatchString(project)
}

const MaxKeyReasonBytes = 512

func ValidKeyReason(reason string) bool {
	return len(reason) <= MaxKeyReasonBytes && utf8.ValidString(reason) && !strings.ContainsRune(reason, 0)
}

func ValidWorkloadText(name, description string) bool {
	name = strings.TrimSpace(name)
	if len(name) < 2 || len(name) > 128 || !utf8.ValidString(name) || strings.ContainsAny(name, "\r\n\x00") {
		return false
	}
	return len(description) <= 512 && utf8.ValidString(description) && !strings.ContainsRune(description, 0)
}

func CloneKeyOwner(o *KeyOwner) *KeyOwner {
	if o == nil {
		return nil
	}
	copy := *o
	return &copy
}

func (c *Config) ValidateOwnership() error {
	if c.Features["identity_ownership"] && (!c.Features["identity_management"] || !c.Features["team_management"] || !c.Features["console_users"]) {
		return errors.New("identity_ownership requires identity_management, team_management and console_users")
	}
	activeProjects := 0
	projects := map[string]bool{}
	for _, p := range c.Projects {
		id := ProjectSubjectID(p.TeamID, p.ID)
		if !ValidProject(p) || projects[id] {
			return fmt.Errorf("invalid or duplicate project %q", id)
		}
		projects[id] = true
		if !p.Disabled {
			activeProjects++
		}
	}
	if activeProjects > MaxProjects {
		return fmt.Errorf("active projects exceed %d entries", MaxProjects)
	}
	if len(c.Workloads) > MaxWorkloads {
		return fmt.Errorf("workloads exceed %d entries", MaxWorkloads)
	}
	workloads := map[string]string{}
	for _, w := range c.Workloads {
		if !declaredWorkloadID.MatchString(w.ID) || strings.HasPrefix(w.ID, "wl_") || workloads[w.ID] != "" {
			return fmt.Errorf("invalid or duplicate workload %q", w.ID)
		}
		if !teamID.MatchString(w.Team) {
			return fmt.Errorf("workload %q has invalid team", w.ID)
		}
		if !ValidWorkloadText(w.Name, w.Description) || w.Name != strings.TrimSpace(w.Name) {
			return fmt.Errorf("workload %q has invalid name or description", w.ID)
		}
		if w.Responsible != "" && !ValidConsoleUserID(w.Responsible) {
			return fmt.Errorf("workload %q has invalid responsible user reference", w.ID)
		}
		workloads[w.ID] = w.Team
	}
	for _, k := range c.Keys {
		if k.ProjectID != "" && (!teamID.MatchString(k.Team) || !quotaID.MatchString(k.ProjectID)) {
			return fmt.Errorf("key %q project_id requires canonical team and project IDs", k.ID)
		}
		if !ValidKeyReason(k.Reason) || ValidateKeyTags(k.Tags) != nil {
			return fmt.Errorf("key %q has invalid reason or tags", k.ID)
		}
		if k.Owner == nil {
			continue
		}
		if err := ValidateOwnerShape(k.Owner); err != nil {
			return fmt.Errorf("key %q has invalid owner", k.ID)
		}
		// Declarative keys can only reference declarative workloads; a console
		// workload has a generated ID that YAML cannot know before it exists.
		if k.Owner.Kind == OwnerKindWorkload && (workloads[k.Owner.ID] == "" || workloads[k.Owner.ID] != k.Team) {
			return fmt.Errorf("key %q owner must be a declared workload of the same team", k.ID)
		}
	}
	return nil
}

// DeclaredUserReferences lists console users that YAML references, so startup
// can prove that each one exists without creating identities from text.
func (c *Config) DeclaredUserReferences() []string {
	seen := map[string]bool{}
	out := []string{}
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, w := range c.Workloads {
		add(w.Responsible)
	}
	for _, k := range c.Keys {
		if k.Owner != nil && k.Owner.Kind == OwnerKindUser {
			add(k.Owner.ID)
		}
	}
	return out
}
