package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Public hub listing kinds. Each has its own operator flag under
// public_model_hub; a listing never grants inference, MCP or A2A access.
const (
	HubKindMCPServers = "mcp_servers"
	HubKindAgents     = "agents"
	HubKindSkills     = "skills"
	MaxHubListings    = 200
)

// HubListingFeature maps a listing kind to its disclosure flag.
var HubListingFeature = map[string]string{
	HubKindMCPServers: "public_hub_mcp_servers",
	HubKindAgents:     "public_hub_agents",
	HubKindSkills:     "public_hub_skills",
}

// HubListing is explicit operator-approved public text for one registry item.
// It names the item by ID only; everything else shown publicly is derived
// from an allowlist at read time, never copied from the item's configuration.
type HubListing struct {
	ID          string   `yaml:"id" json:"id"`
	Published   bool     `yaml:"published" json:"published"`
	Title       string   `yaml:"title,omitempty" json:"title,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Tags        []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// HubCachePolicy bounds anonymous skill-listing work per replica. Empty
// fields retain defaults; it is managed with the publication decision.
type HubCachePolicy struct {
	TTL         string `yaml:"ttl,omitempty" json:"ttl,omitempty"`
	ErrorTTL    string `yaml:"error_ttl,omitempty" json:"error_ttl,omitempty"`
	ReadTimeout string `yaml:"read_timeout,omitempty" json:"read_timeout,omitempty"`
}

func (p HubCachePolicy) Effective() HubCachePolicy {
	if p.TTL == "" {
		p.TTL = "30s"
	}
	if p.ErrorTTL == "" {
		p.ErrorTTL = "5s"
	}
	if p.ReadTimeout == "" {
		p.ReadTimeout = "5s"
	}
	return p
}
func (p HubCachePolicy) TTLDuration() time.Duration {
	d, _ := time.ParseDuration(p.Effective().TTL)
	return d
}
func (p HubCachePolicy) ErrorDuration() time.Duration {
	d, _ := time.ParseDuration(p.Effective().ErrorTTL)
	return d
}
func (p HubCachePolicy) ReadTimeoutDuration() time.Duration {
	d, _ := time.ParseDuration(p.Effective().ReadTimeout)
	return d
}
func (p HubCachePolicy) Validate() error {
	p = p.Effective()
	for _, v := range []struct {
		value, name string
		min, max    time.Duration
	}{
		{p.TTL, "ttl", time.Second, 5 * time.Minute},
		{p.ErrorTTL, "error_ttl", 0, 30 * time.Second},
		{p.ReadTimeout, "read_timeout", 100 * time.Millisecond, 30 * time.Second},
	} {
		d, err := time.ParseDuration(v.value)
		if len(v.value) > 64 || err != nil || d < v.min || d > v.max {
			return fmt.Errorf("public_hub.cache.%s must be %s..%s", v.name, v.min, v.max)
		}
	}
	return nil
}
func (p *HubCachePolicy) UnmarshalJSON(raw []byte) error {
	m, err := realtimeObject(raw)
	if err != nil {
		return errors.New("invalid public hub cache policy")
	}
	var out HubCachePolicy
	for name, value := range m {
		var target *string
		switch name {
		case "ttl":
			target = &out.TTL
		case "error_ttl":
			target = &out.ErrorTTL
		case "read_timeout":
			target = &out.ReadTimeout
		default:
			return errors.New("unknown public hub cache parameter")
		}
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) || json.Unmarshal(value, target) != nil {
			return errors.New("invalid public hub cache duration")
		}
	}
	if err := out.Validate(); err != nil {
		return err
	}
	*p = out
	return nil
}
func (p *HubCachePolicy) UnmarshalYAML(node *yaml.Node) error {
	var value map[string]any
	if node.Kind != yaml.MappingNode || node.Decode(&value) != nil {
		return errors.New("invalid public hub cache policy")
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return p.UnmarshalJSON(raw)
}

// CachePolicy returns the effective policy without mutating the snapshot.
func (p PublicHubListings) CachePolicy() HubCachePolicy {
	if p.Cache == nil {
		return (HubCachePolicy{}).Effective()
	}
	return p.Cache.Effective()
}

// PublicHubListings is the complete publication decision for the three
// non-model kinds. YAML declares the base; a console override replaces it whole.
type PublicHubListings struct {
	MCPServers []HubListing    `yaml:"mcp_servers,omitempty" json:"mcp_servers"`
	Agents     []HubListing    `yaml:"agents,omitempty" json:"agents"`
	Skills     []HubListing    `yaml:"skills,omitempty" json:"skills"`
	Cache      *HubCachePolicy `yaml:"cache,omitempty" json:"cache,omitempty"`
}

var hubListingID = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// Exact canonical members only: Go's case-insensitive field matching and null
// members must not turn a reviewed publication into a different value.
func (l *HubListing) UnmarshalJSON(raw []byte) error {
	invalid := errors.New("invalid hub listing")
	m, err := realtimeObject(raw)
	if err != nil {
		return invalid
	}
	idRaw, ok := m["id"]
	if !ok {
		return invalid
	}
	var out HubListing
	if bytes.Equal(bytes.TrimSpace(idRaw), []byte("null")) || json.Unmarshal(idRaw, &out.ID) != nil {
		return invalid
	}
	delete(m, "id")
	rest, err := json.Marshal(m)
	if err != nil {
		return invalid
	}
	var meta ModelHubPublication
	if err = meta.UnmarshalJSON(rest); err != nil {
		return invalid
	}
	out.Published, out.Title, out.Description, out.Tags = meta.Published, meta.Title, meta.Description, meta.Tags
	*l = out
	return nil
}

func (l *HubListing) UnmarshalYAML(node *yaml.Node) error {
	var value map[string]any
	if node.Kind != yaml.MappingNode || node.Decode(&value) != nil {
		return errors.New("invalid hub listing")
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return errors.New("invalid hub listing")
	}
	return l.UnmarshalJSON(raw)
}

func (p *PublicHubListings) UnmarshalJSON(raw []byte) error {
	m, err := realtimeObject(raw)
	invalid := errors.New("public hub listings require mcp_servers, agents and skills arrays")
	if err != nil || len(m) < 3 || len(m) > 4 {
		return invalid
	}
	var out PublicHubListings
	for _, required := range []string{HubKindMCPServers, HubKindAgents, HubKindSkills} {
		if _, ok := m[required]; !ok {
			return invalid
		}
	}
	for key, value := range m {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return invalid
		}
		var target *[]HubListing
		switch key {
		case HubKindMCPServers:
			target = &out.MCPServers
		case HubKindAgents:
			target = &out.Agents
		case HubKindSkills:
			target = &out.Skills
		case "cache":
			var policy HubCachePolicy
			if json.Unmarshal(value, &policy) != nil {
				return invalid
			}
			out.Cache = &policy
			continue
		default:
			return invalid
		}
		var items []HubListing
		if json.Unmarshal(value, &items) != nil {
			return invalid
		}
		*target = items
	}
	*p = out.Clone()
	return nil
}

// YAML may omit an empty listing kind, but explicit nulls, aliases in key
// spelling, unknown fields and duplicate keys must not become defaults.
func (p *PublicHubListings) UnmarshalYAML(node *yaml.Node) error {
	var value map[string]any
	if node.Kind != yaml.MappingNode || node.Decode(&value) != nil {
		return errors.New("invalid public hub listings")
	}
	for _, kind := range []string{HubKindMCPServers, HubKindAgents, HubKindSkills} {
		if _, ok := value[kind]; !ok {
			value[kind] = []any{}
		}
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return p.UnmarshalJSON(raw)
}

func cloneHubListings(in []HubListing) []HubListing {
	out := make([]HubListing, 0, len(in))
	for _, l := range in {
		l.Tags = append([]string(nil), l.Tags...)
		out = append(out, l)
	}
	return out
}

// Clone always returns non-nil slices so JSON views are stable arrays.
func (p PublicHubListings) Clone() PublicHubListings {
	out := PublicHubListings{MCPServers: cloneHubListings(p.MCPServers), Agents: cloneHubListings(p.Agents), Skills: cloneHubListings(p.Skills)}
	if p.Cache != nil {
		copy := *p.Cache
		out.Cache = &copy
	}
	return out
}

// Kind returns the listings of one kind (nil for an unknown kind).
func (p PublicHubListings) Kind(kind string) []HubListing {
	switch kind {
	case HubKindMCPServers:
		return p.MCPServers
	case HubKindAgents:
		return p.Agents
	case HubKindSkills:
		return p.Skills
	}
	return nil
}

// Published returns the published listings of one kind keyed by item ID.
func (p PublicHubListings) Published(kind string) map[string]HubListing {
	out := map[string]HubListing{}
	for _, l := range p.Kind(kind) {
		if l.Published {
			out[l.ID] = l
		}
	}
	return out
}

// Validate checks bounds only. A listing may name an item that does not exist
// (yet); the public read lists only items active in their own registry.
func (p PublicHubListings) Validate() error {
	if p.Cache != nil {
		if err := p.Cache.Validate(); err != nil {
			return err
		}
	}
	for _, kind := range []string{HubKindMCPServers, HubKindAgents, HubKindSkills} {
		items := p.Kind(kind)
		if len(items) > MaxHubListings {
			return fmt.Errorf("public_hub.%s: at most %d listings", kind, MaxHubListings)
		}
		seen := map[string]bool{}
		for _, l := range items {
			if !hubListingID.MatchString(l.ID) || seen[l.ID] {
				return fmt.Errorf("public_hub.%s: invalid or duplicate id %q", kind, l.ID)
			}
			seen[l.ID] = true
			meta := ModelHubPublication{Published: l.Published, Title: l.Title, Description: l.Description, Tags: l.Tags}
			if err := validateModelHub(Model{ID: l.ID, Hub: &meta}); err != nil {
				return fmt.Errorf("public_hub.%s: listing %q has invalid title, description or tags", kind, l.ID)
			}
		}
	}
	return nil
}
