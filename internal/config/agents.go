package config

import (
	"fmt"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Agent is a remote A2A agent the gateway fronts: clients reach
// it at /a2a/{id} with a gateway key, and the gateway calls it with the
// agent's own credential, which never leaves the gateway.
type Agent struct {
	ID          string `yaml:"id" json:"id"`
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	// URL is the agent's JSON-RPC endpoint.
	URL string `yaml:"url" json:"url"`
	// CardURL defaults to {URL origin}/.well-known/agent-card.json.
	CardURL string `yaml:"card_url,omitempty" json:"card_url,omitempty"`
	// AuthHeader carries SecretEnv; Authorization gets a Bearer prefix.
	AuthHeader string `yaml:"auth_header,omitempty" json:"auth_header,omitempty"`
	SecretEnv  string `yaml:"secret_env,omitempty" json:"-"`
	// Teams may invoke the agent; empty means nobody (deny by default).
	Teams    []string `yaml:"teams" json:"teams"`
	Disabled bool     `yaml:"disabled,omitempty" json:"disabled"`
	Source   string   `yaml:"-" json:"source,omitempty"`
}

var agentID = lazyregexp.New(`^[a-z0-9][a-z0-9_-]{0,62}$`)
var agentHeader = lazyregexp.New(`^[A-Za-z0-9-]{1,64}$`)

func (c *Config) validateAgents() error {
	seen := map[string]bool{}
	for _, a := range c.Agents {
		if !agentID.MatchString(a.ID) || seen[a.ID] || a.Name == "" || len(a.Name) > 120 || len(a.Description) > 1000 {
			return fmt.Errorf("agent %q needs a unique lowercase id and a name", a.ID)
		}
		seen[a.ID] = true
		if err := validURL(a.URL); err != nil {
			return fmt.Errorf("agent %q url: %w", a.ID, err)
		}
		if a.CardURL != "" {
			if err := validURL(a.CardURL); err != nil {
				return fmt.Errorf("agent %q card_url: %w", a.ID, err)
			}
		}
		if (a.AuthHeader != "" || a.SecretEnv != "") && (!agentHeader.MatchString(a.AuthHeader) || a.SecretEnv == "") {
			return fmt.Errorf("agent %q: auth_header and secret_env go together", a.ID)
		}
		for _, t := range a.Teams {
			if !teamID.MatchString(t) {
				return fmt.Errorf("agent %q has invalid team %q", a.ID, t)
			}
		}
	}
	return nil
}
