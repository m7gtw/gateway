package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func mcpCredentialLabel(server, team string) string { return "mcp-credential:" + server + ":" + team }

func validMCPCredential(v string) bool {
	return len(v) >= 16 && len(v) <= 8192 && !strings.ContainsAny(v, "\r\n")
}

// mcpCredentialWithSource also names the credential class used (team, boot
// or none) for the execution trail; never the value.
func (s *Server) mcpCredentialWithSource(ctx context.Context, r *http.Request, trust *config.MCPExecutionServer, team string) (string, string, error) {
	if s.current(r).Features["mcp_team_credentials"] && s.store != nil && team != "" {
		ct, err := s.store.MCPTeamCredentialCiphertext(ctx, trust.ID, team)
		if err != nil {
			return "", "", err
		}
		if ct != nil {
			value, err := decryptProviderSecret(s.base, mcpCredentialLabel(trust.ID, team), ct)
			if err != nil || !validMCPCredential(value) {
				return "", "", errors.New("team credential unavailable")
			}
			return value, "team", nil
		}
	}
	if trust.CredentialEnv == "" {
		return "", "none", nil
	}
	value := config.Secret(trust.CredentialEnv)
	if !validMCPCredential(value) {
		return "", "", errors.New("boot credential unavailable")
	}
	return value, "boot", nil
}

func (s *Server) mcpCredentialsReady(w http.ResponseWriter, r *http.Request, write bool) (*config.MCPExecutionServer, bool) {
	if !s.requireSession(w, r, write) {
		return nil, false
	}
	c := s.current(r)
	if !c.Features["mcp_team_credentials"] || !c.Features["mcp_execution"] {
		problem(w, 404, "feature_disabled", "MCP team credentials are disabled")
		return nil, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Control storage unavailable", errNoStorage)
		return nil, false
	}
	trust := s.mcpHealthTrust(c, r.PathValue("id"))
	if trust == nil && c.Features["mcp_openapi_tools"] {
		// A generated API source with auth team_credential takes the same
		// encrypted per-team credential.
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		m, err := s.store.GetMCPManaged(ctx, r.PathValue("id"))
		cancel()
		if err == nil && m.Kind == "openapi" && m.Auth == "team_credential" && m.Status != "disabled" {
			trust = &config.MCPExecutionServer{ID: m.ID, Managed: true, Kind: m.Kind}
		}
	}
	if trust == nil {
		problem(w, 409, "mcp_untrusted", "Team credentials apply only to enabled servers with boot execution trust")
		return nil, false
	}
	return trust, true
}

// credentialTeams returns the teams a scoped session may manage, or nil for
// global roles (admin, operator) that may manage any team.
func (s *Server) credentialTeams(r *http.Request) (map[string]bool, bool) {
	session, ok := s.readSession(r)
	if !ok {
		return nil, false
	}
	if !corekit.ScopedConsoleRole(session.Role) {
		return nil, true
	}
	allowed := map[string]bool{}
	for _, id := range corekit.KeyAdminTeams(s.current(r), session) {
		allowed[id] = true
	}
	return allowed, true
}

func (s *Server) listMCPTeamCredentials(w http.ResponseWriter, r *http.Request) {
	trust, ok := s.mcpCredentialsReady(w, r, false)
	if !ok {
		return
	}
	scope, ok := s.credentialTeams(r)
	if !ok {
		problem(w, 401, "unauthorized", "Admin session required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	items, err := s.store.ListMCPTeamCredentials(ctx, trust.ID)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "MCP team credentials unavailable", err)
		return
	}
	if scope != nil {
		visible := items[:0]
		for _, item := range items {
			if scope[item.TeamID] {
				visible = append(visible, item)
			}
		}
		items = visible
	}
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, 200, map[string]any{"items": items, "boot_credential": trust.CredentialEnv != ""})
}

func (s *Server) putMCPTeamCredential(w http.ResponseWriter, r *http.Request) {
	trust, ok := s.mcpCredentialsReady(w, r, true)
	if !ok {
		return
	}
	var input struct {
		Credential string `json:"credential"`
	}
	if !decodeCanonical(w, r, &input, map[string]map[string]bool{"credential": nil}) {
		return
	}
	if !validMCPCredential(input.Credential) {
		problem(w, 422, "invalid_credential", "Credential must be 16-8192 characters without line breaks")
		return
	}
	team := r.PathValue("team")
	if scope, ok := s.credentialTeams(r); !ok || (scope != nil && !scope[team]) {
		problem(w, 403, "team_forbidden", "This team is outside the teams this session administers")
		return
	}
	ct, err := encryptProviderSecret(s.base, mcpCredentialLabel(trust.ID, team), input.Credential)
	if err != nil {
		s.fail(w, r, 503, "encryption_unavailable", "Control-plane encryption key unavailable", err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	err = s.store.SetMCPTeamCredential(ctx, trust.ID, team, ct, requestIDOf(r))
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "team_not_found", "Choose an active team")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Credential could not be saved", err)
		return
	}
	w.WriteHeader(204)
}

func (s *Server) deleteMCPTeamCredential(w http.ResponseWriter, r *http.Request) {
	trust, ok := s.mcpCredentialsReady(w, r, true)
	if !ok {
		return
	}
	if scope, ok := s.credentialTeams(r); !ok || (scope != nil && !scope[r.PathValue("team")]) {
		problem(w, 403, "team_forbidden", "This team is outside the teams this session administers")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	err := s.store.DeleteMCPTeamCredential(ctx, trust.ID, r.PathValue("team"), requestIDOf(r))
	if errors.Is(err, store.ErrMCPCredentialNotFound) {
		problem(w, 404, "credential_not_found", "No credential for this team")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Credential could not be removed", err)
		return
	}
	w.WriteHeader(204)
}
