package config

import (
	"errors"
	"fmt"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// AccessGroupPrefix marks a reusable group reference inside a model allowlist.
const AccessGroupPrefix = "group:"

// AccessGroup is a named, reusable set of model aliases. Keys and team
// policies reference it as "group:<id>"; editing the group changes the access
// of every referencing key on its next request, so mutations are audited and
// show their impact first. A group never exceeds a team ceiling, a plan right
// or a feature flag: references are expanded and then intersected as before.
type AccessGroup struct {
	ID          string   `yaml:"id" json:"id"`
	Name        string   `yaml:"name" json:"name"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Models      []string `yaml:"models" json:"models"`
	// MCPServers lists registry servers the group grants. A server takes part
	// only when it also requires this group in its scopes (group:<id>), so a
	// group can never bypass team scopes or boot execution trust.
	MCPServers []string `yaml:"mcp_servers,omitempty" json:"mcp_servers,omitempty"`
	// MCPTools ("server/tool") narrows a listed server to a toolset. It only
	// restricts: boot execution grants still decide what may run at all.
	MCPTools []string `yaml:"mcp_tools,omitempty" json:"mcp_tools,omitempty"`
	Disabled bool     `yaml:"disabled,omitempty" json:"disabled,omitempty"`
	Source   string   `yaml:"-" json:"-"`
}

var accessGroupID = lazyregexp.New(`^[a-z][a-z0-9_-]{1,63}$`)

func IsGroupRef(value string) bool { return strings.HasPrefix(value, AccessGroupPrefix) }

func (c *Config) accessGroup(id string) *AccessGroup {
	for i := range c.AccessGroups {
		if c.AccessGroups[i].ID == id {
			return &c.AccessGroups[i]
		}
	}
	return nil
}

// KnownGroupRef reports whether a reference names a declared or console group.
func (c *Config) KnownGroupRef(value string) bool {
	return IsGroupRef(value) && c.accessGroup(strings.TrimPrefix(value, AccessGroupPrefix)) != nil
}

// ValidateAccessGroups checks groups and every reference to them. It runs even
// with the flag off so latent configuration cannot hide a broken reference.
func (c *Config) ValidateAccessGroups(models map[string]bool) error {
	if c.Features["access_group_management"] && (!c.Features["access_groups"] || !c.Features["ui"]) {
		return errors.New("access_group_management requires access_groups and ui")
	}
	if len(c.AccessGroups) > 200 {
		return errors.New("access_groups exceed 200 entries")
	}
	seen := map[string]bool{}
	for _, g := range c.AccessGroups {
		if !accessGroupID.MatchString(g.ID) || seen[g.ID] {
			return fmt.Errorf("invalid or duplicate access group %q", g.ID)
		}
		seen[g.ID] = true
		if !ValidWorkloadText(g.Name, g.Description) || g.Name != strings.TrimSpace(g.Name) {
			return fmt.Errorf("access group %q has invalid name or description", g.ID)
		}
		if len(g.Models)+len(g.MCPServers) == 0 || len(g.Models) > 100 || len(g.MCPServers) > 100 {
			return fmt.Errorf("access group %q needs 1–100 models or MCP servers", g.ID)
		}
		servers := map[string]bool{}
		for _, id := range g.MCPServers {
			known := false
			for _, m := range c.MCP {
				known = known || m.ID == id
			}
			if !known || servers[id] {
				return fmt.Errorf("access group %q has unknown or duplicate MCP server %q", g.ID, id)
			}
			servers[id] = true
		}
		tools := map[string]bool{}
		for _, ref := range g.MCPTools {
			server, tool, ok := strings.Cut(ref, "/")
			if !ok || !servers[server] || !ValidMCPToolName(tool) || tools[ref] || len(g.MCPTools) > 200 {
				return fmt.Errorf("access group %q has an invalid or duplicate MCP tool %q (use server/tool for a listed server)", g.ID, ref)
			}
			tools[ref] = true
		}
		unique := map[string]bool{}
		for _, m := range g.Models {
			// No wildcard and no nesting: a group is an explicit finite list.
			if m == "*" || IsGroupRef(m) || !models[m] || unique[m] {
				return fmt.Errorf("access group %q has unknown, duplicate, wildcard or nested model %q", g.ID, m)
			}
			unique[m] = true
		}
	}
	for id := range models {
		if IsGroupRef(id) {
			return fmt.Errorf("model alias %q cannot use the reserved group: prefix", id)
		}
	}
	return nil
}

// ExpandModels replaces group references with their current models when the
// flag is on. With the flag off, or for a disabled group, a reference grants
// nothing: it is dropped rather than interpreted. With model_aliases on, the
// aliases of every granted canonical model are added too.
func (c *Config) ExpandModels(list []string) []string {
	out := make([]string, 0, len(list))
	seen := map[string]bool{}
	add := func(m string) {
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	for _, value := range list {
		if !IsGroupRef(value) {
			add(value)
			continue
		}
		if !c.Features["access_groups"] {
			continue
		}
		if g := c.accessGroup(strings.TrimPrefix(value, AccessGroupPrefix)); g != nil && !g.Disabled {
			for _, m := range g.Models {
				add(m)
			}
		}
	}
	return c.expandAliases(out)
}

// HasGroupRef reports whether a list references any group; expansion is
// skipped entirely for the common case of plain aliases.
func HasGroupRef(list []string) bool {
	for _, v := range list {
		if IsGroupRef(v) {
			return true
		}
	}
	return false
}

// GroupRefs returns the active groups a list references, or nil when none
// grant anything (flag off, unknown or disabled groups).
func (c *Config) GroupRefs(list []string) map[string]bool {
	if !c.Features["access_groups"] {
		return nil
	}
	var out map[string]bool
	for _, value := range list {
		if !IsGroupRef(value) {
			continue
		}
		id := strings.TrimPrefix(value, AccessGroupPrefix)
		if g := c.accessGroup(id); g != nil && !g.Disabled {
			if out == nil {
				out = map[string]bool{}
			}
			out[id] = true
		}
	}
	return out
}

// GroupGrantsMCP reports whether a referenced active group lists the server.
func (c *Config) GroupGrantsMCP(refs map[string]bool, groupID, serverID string) bool {
	if !refs[groupID] {
		return false
	}
	g := c.accessGroup(groupID)
	if g == nil || g.Disabled {
		return false
	}
	for _, id := range g.MCPServers {
		if id == serverID {
			return true
		}
	}
	return false
}

// GroupToolAllowed reports whether the groups that admit a key to a server
// allow a tool. Without any toolset for that server the tool is not narrowed.
func (c *Config) GroupToolAllowed(refs map[string]bool, scopes []string, serverID, tool string) bool {
	restricted := false
	for _, scope := range scopes {
		if !IsGroupRef(scope) {
			continue
		}
		id := strings.TrimPrefix(scope, AccessGroupPrefix)
		if !c.GroupGrantsMCP(refs, id, serverID) {
			continue
		}
		g := c.accessGroup(id)
		for _, ref := range g.MCPTools {
			server, name, _ := strings.Cut(ref, "/")
			if server != serverID {
				continue
			}
			restricted = true
			if name == tool {
				return true
			}
		}
	}
	return !restricted
}
