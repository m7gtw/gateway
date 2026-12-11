package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Managed agents (A2A and AG-UI): the console and API create, edit
// and remove agents as versioned overrides, like guardrails; a YAML agent
// can be overridden and reverted. The kill switch disables an agent at once.

type agentInput struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Protocol    string   `json:"protocol"`
	URL         string   `json:"url"`
	CardURL     string   `json:"card_url"`
	AuthHeader  string   `json:"auth_header"`
	SecretEnv   string   `json:"secret_env"`
	Teams       []string `json:"teams"`
	Disabled    bool     `json:"disabled"`
}

func (a agentInput) agent() config.Agent {
	return config.Agent{ID: a.ID, Name: strings.TrimSpace(a.Name), Description: a.Description, Protocol: a.Protocol, URL: a.URL, CardURL: a.CardURL, AuthHeader: a.AuthHeader, SecretEnv: a.SecretEnv, Teams: a.Teams, Disabled: a.Disabled}
}

func (s *Server) agentsWritable(w http.ResponseWriter, r *http.Request) bool {
	if !s.requireSession(w, r, true) {
		return false
	}
	if !agentRegistryEnabled(s.current(r)) {
		problem(w, 404, "feature_disabled", "Agents are disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Agent storage unavailable", errNoStorage)
		return false
	}
	return true
}

func (s *Server) agentMutation(w http.ResponseWriter, ctx context.Context, err error) bool {
	switch {
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return false
	case errors.Is(err, store.ErrAgentNotFound):
		problem(w, 404, "agent_not_found", "No console override for this agent")
		return false
	case err != nil:
		s.failCtx(w, ctx, 503, "storage_unavailable", "Agent could not be saved", err)
		return false
	}
	if err = s.RefreshControl(ctx); err != nil {
		s.failCtx(w, ctx, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return false
	}
	return true
}

// saveAgent validates the whole configuration with the agent in place
// before anything is stored.
func (s *Server) saveAgent(w http.ResponseWriter, r *http.Request, a config.Agent, version int64) bool {
	c, err := cloneConfig(s.config.Load())
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return false
	}
	replaced := false
	for i := range c.Agents {
		if c.Agents[i].ID == a.ID {
			c.Agents[i], replaced = a, true
		}
	}
	if !replaced {
		c.Agents = append(c.Agents, a)
	}
	if err = c.Validate(); err != nil {
		problem(w, 422, "invalid_agent", err.Error())
		return false
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	saved, err := s.store.UpsertAgent(ctx, a, version, requestIDOf(r))
	if !s.agentMutation(w, ctx, err) {
		return false
	}
	// As the list shows it: a hidden part that was kept is not echoed, and
	// url_redacted says there is one.
	redacted := urlHidesParts(a.URL) || urlHidesParts(a.CardURL)
	a.URL, a.CardURL = sanitizedURL(a.URL), sanitizedURL(a.CardURL)
	corekit.WriteJSON(w, 200, map[string]any{"version": saved, "agent": a, "url_redacted": redacted})
	return true
}

func (s *Server) upsertAgent(w http.ResponseWriter, r *http.Request) {
	if !s.agentsWritable(w, r) {
		return
	}
	var input struct {
		Version          *int64     `json:"version"`
		Agent            agentInput `json:"agent"`
		ReplaceHiddenURL bool       `json:"replace_hidden_url"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil || input.Version == nil || input.Agent.ID != r.PathValue("agent_id") {
		problem(w, 400, "invalid_agent", "Version and an agent with the path ID are required")
		return
	}
	a := input.Agent.agent()
	if !input.ReplaceHiddenURL {
		// The stored URL comes from this replica's configuration. A caller
		// ahead of it (it listed on another replica) gets the configuration
		// read again first, so an older hidden part is never written back.
		if *input.Version != s.version.Load() {
			if err := s.RefreshControl(r.Context()); err != nil {
				s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
				return
			}
		}
		s.keepHiddenURLParts(&a)
	}
	if !s.agentSecretEnvAllowed(a) {
		problem(w, 422, "agent_secret_env_refused", "secret_env can keep or clear the variable this agent already uses; a new one must start with "+agentCredentialEnvPrefix+" (set it in the gateway's environment)")
		return
	}
	s.saveAgent(w, r, a, *input.Version)
}

// agentCredentialEnvPrefix starts the name of every variable an API write
// may newly name as an agent's credential.
const agentCredentialEnvPrefix = "AGENT_CREDENTIAL_"

// agentSecretEnvAllowed reports whether an API write may name a's
// secret_env. The gateway sends that variable's value to the agent's URL,
// which the same write chooses: a free name would let anyone who may edit
// agents read any variable of the process (the database URL, the session
// key, a provider key) at an address of their own. A write may keep the
// variable the agent already uses (its current version or its YAML
// declaration), clear it, or name one under the prefix the operator sets
// for agent credentials alone.
func (s *Server) agentSecretEnvAllowed(a config.Agent) bool {
	if a.SecretEnv == "" || strings.HasPrefix(a.SecretEnv, agentCredentialEnvPrefix) && len(a.SecretEnv) > len(agentCredentialEnvPrefix) {
		return true
	}
	for _, agents := range [][]config.Agent{s.config.Load().Agents, s.base.Agents} {
		for _, current := range agents {
			if current.ID == a.ID && current.SecretEnv == a.SecretEnv {
				return true
			}
		}
	}
	return false
}

// urlHidesParts reports whether the admin list leaves part of raw out: a
// query string or a fragment (credentials in a URL are refused when it is
// saved).
func urlHidesParts(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.User != nil)
}

// keepHiddenURLParts restores what the admin list hides. The list returns
// an agent's URLs without their query string and fragment, and an editor
// saves what it was shown: a URL equal to the redacted form of the stored
// one is that URL unchanged, so the stored one stays. Any other URL
// replaces it whole.
func (s *Server) keepHiddenURLParts(a *config.Agent) {
	for _, stored := range s.config.Load().Agents {
		if stored.ID != a.ID {
			continue
		}
		if a.URL == sanitizedURL(stored.URL) {
			a.URL = stored.URL
		}
		if a.CardURL != "" && a.CardURL == sanitizedURL(stored.CardURL) {
			a.CardURL = stored.CardURL
		}
	}
}

// agentKillSwitch disables or re-enables an agent in one call.
func (s *Server) agentKillSwitch(w http.ResponseWriter, r *http.Request) {
	if !s.agentsWritable(w, r) {
		return
	}
	var input struct {
		Version  *int64 `json:"version"`
		Disabled *bool  `json:"disabled"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil || input.Version == nil || input.Disabled == nil {
		problem(w, 400, "invalid_request", "version and disabled are required")
		return
	}
	for _, a := range s.config.Load().Agents {
		if a.ID == r.PathValue("agent_id") {
			a.Disabled, a.Source = *input.Disabled, ""
			a.Teams = append([]string(nil), a.Teams...)
			s.saveAgent(w, r, a, *input.Version)
			return
		}
	}
	problem(w, 404, "agent_not_found", "Agent not found")
}

func (s *Server) deleteAgent(w http.ResponseWriter, r *http.Request) {
	if !s.agentsWritable(w, r) {
		return
	}
	var input struct {
		Version *int64 `json:"version"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&input) != nil || input.Version == nil {
		problem(w, 400, "invalid_request", "version is required")
		return
	}
	// A guardrail that names the agent (agent:<id>) keeps it: without it the
	// configuration would not load on any replica. A YAML agent comes back
	// when its override goes.
	id := r.PathValue("agent_id")
	c, err := cloneConfig(s.config.Load())
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	c.Agents = slices.DeleteFunc(c.Agents, func(a config.Agent) bool { return a.ID == id })
	for _, base := range s.base.Agents {
		if base.ID == id {
			c.Agents = append(c.Agents, base)
		}
	}
	if err = c.Validate(); err != nil {
		problem(w, 422, "agent_in_use", err.Error())
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	version, err := s.store.DeleteAgentOverride(ctx, r.PathValue("agent_id"), *input.Version, requestIDOf(r))
	if !s.agentMutation(w, ctx, err) {
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"version": version})
}
