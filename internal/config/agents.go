package config

import (
	"fmt"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Agent protocols. An agent speaks exactly one; an empty Protocol is A2A,
// so agents stored before the field existed keep their meaning.
const (
	AgentProtocolA2A  = "a2a"
	AgentProtocolAGUI = "ag_ui"
)

// AgentProtocolFlags names the feature flag that serves each protocol.
var AgentProtocolFlags = map[string]string{AgentProtocolA2A: "a2a_agents", AgentProtocolAGUI: "ag_ui_agents"}

// Agent is a remote agent the gateway fronts: clients reach it at
// /a2a/{id} (A2A) or /ag-ui/{id} (AG-UI) with a gateway key, and the
// gateway calls it with the agent's own credential, which never leaves the
// gateway.
type Agent struct {
	ID          string `yaml:"id" json:"id"`
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	// Protocol is a2a (the default) or ag_ui.
	Protocol string `yaml:"protocol,omitempty" json:"protocol,omitempty"`
	// URL is the agent's endpoint: JSON-RPC for A2A, the run endpoint for
	// AG-UI.
	URL string `yaml:"url" json:"url"`
	// CardURL defaults to {URL origin}/.well-known/agent-card.json. A2A only.
	CardURL string `yaml:"card_url,omitempty" json:"card_url,omitempty"`
	// AuthHeader carries SecretEnv; Authorization gets a Bearer prefix.
	AuthHeader string `yaml:"auth_header,omitempty" json:"auth_header,omitempty"`
	SecretEnv  string `yaml:"secret_env,omitempty" json:"-"`
	// Teams may invoke the agent; empty means nobody (deny by default).
	Teams    []string `yaml:"teams" json:"teams"`
	Disabled bool     `yaml:"disabled,omitempty" json:"disabled"`
	Source   string   `yaml:"-" json:"source,omitempty"`
}

// EffectiveProtocol is the protocol the agent speaks.
func (a *Agent) EffectiveProtocol() string {
	if a.Protocol == "" {
		return AgentProtocolA2A
	}
	return a.Protocol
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
		if _, known := AgentProtocolFlags[a.EffectiveProtocol()]; !known {
			return fmt.Errorf("agent %q protocol must be a2a or ag_ui", a.ID)
		}
		if a.EffectiveProtocol() != AgentProtocolA2A && a.CardURL != "" {
			return fmt.Errorf("agent %q: card_url applies to A2A agents only", a.ID)
		}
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
