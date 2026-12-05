package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Managed A2A agents: the console and API create, edit
// and remove agents as versioned overrides, like guardrails; a YAML agent
// can be overridden and reverted. The kill switch disables an agent at once.

type agentInput struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	URL         string   `json:"url"`
	CardURL     string   `json:"card_url"`
	AuthHeader  string   `json:"auth_header"`
	SecretEnv   string   `json:"secret_env"`
	Teams       []string `json:"teams"`
	Disabled    bool     `json:"disabled"`
}

func (a agentInput) agent() config.Agent {
	return config.Agent{ID: a.ID, Name: strings.TrimSpace(a.Name), Description: a.Description, URL: a.URL, CardURL: a.CardURL, AuthHeader: a.AuthHeader, SecretEnv: a.SecretEnv, Teams: a.Teams, Disabled: a.Disabled}
}

func (s *Server) agentsWritable(w http.ResponseWriter, r *http.Request) bool {
	if !s.requireSession(w, r, true) {
		return false
	}
	if !s.current(r).Features["a2a_agents"] {
		problem(w, 404, "feature_disabled", "A2A agents are disabled")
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
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	saved, err := s.store.UpsertAgent(ctx, a, version, requestIDOf(r))
	if !s.agentMutation(w, ctx, err) {
		return false
	}
	corekit.WriteJSON(w, 200, map[string]any{"version": saved, "agent": a})
	return true
}

func (s *Server) upsertAgent(w http.ResponseWriter, r *http.Request) {
	if !s.agentsWritable(w, r) {
		return
	}
	var input struct {
		Version *int64     `json:"version"`
		Agent   agentInput `json:"agent"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil || input.Version == nil || input.Agent.ID != r.PathValue("agent_id") {
		problem(w, 400, "invalid_agent", "Version and an agent with the path ID are required")
		return
	}
	s.saveAgent(w, r, input.Agent.agent(), *input.Version)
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
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	version, err := s.store.DeleteAgentOverride(ctx, r.PathValue("agent_id"), *input.Version, requestIDOf(r))
	if !s.agentMutation(w, ctx, err) {
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"version": version})
}
