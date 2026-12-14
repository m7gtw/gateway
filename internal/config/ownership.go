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
		if k.Owner.Kind == OwnerKindUser && k.Team == "" {
			return fmt.Errorf("key %q owner requires a team", k.ID)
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
