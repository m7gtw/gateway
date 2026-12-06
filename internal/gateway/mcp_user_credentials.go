package gateway

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Static per-user MCP credentials (mcp_user_static_credentials). A
// console user stores their own API key for a boot server declared
// auth: per_user_static (required: the call is refused without it, never
// falling back) or allow_user_credential: true (preferred over the team and
// boot credentials). The value is sealed with the control-plane key under a
// label bound to server and user, is never returned, and is used only for
// calls made with a key that user owns. There is no administrative read:
// global and organization administrators manage only their own.

func (s *Server) mcpUserCredentialRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/mcp/user-credentials", s.listMCPUserCredentials)
	mux.HandleFunc("PUT /api/admin/mcp/servers/{id}/user-credential", s.putMCPUserCredential)
	mux.HandleFunc("DELETE /api/admin/mcp/servers/{id}/user-credential", s.deleteMCPUserCredential)
}

func mcpUserCredentialLabel(server, user string) string {
	return "mcp-user-credential:" + server + ":" + user
}

// mcpUserCredentialMode is required, preferred or "" for a boot server.
func mcpUserCredentialMode(trust *config.MCPExecutionServer) string {
	switch {
	case trust == nil || trust.Managed:
		return ""
	case trust.Auth == config.MCPAuthPerUserStatic:
		return "required"
	case trust.Auth == "" && trust.AllowUserCredential:
		return "preferred"
	}
	return ""
}

func (s *Server) mcpUserCredentialTrust(id string) *config.MCPExecutionServer {
	for i := range s.base.MCPExecution.Servers {
		if t := &s.base.MCPExecution.Servers[i]; t.ID == id && mcpUserCredentialMode(t) != "" {
			return t
		}
	}
	return nil
}

func (s *Server) mcpUserCredentialsReady(w http.ResponseWriter, r *http.Request, write bool) (adminSession, bool) {
	c := s.current(r)
	if !c.Features["mcp_user_static_credentials"] || !c.Features["mcp_execution"] {
		problem(w, 404, "feature_disabled", "Per-user MCP credentials are disabled")
		return adminSession{}, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Control storage unavailable", errNoStorage)
		return adminSession{}, false
	}
	if !s.requireSession(w, r, write) {
		return adminSession{}, false
	}
	session, _ := s.readSession(r)
	if session.UserID == "" {
		problem(w, 400, "named_user_required", "Store a credential from a named console user, not the bootstrap token")
		return adminSession{}, false
	}
	return session, true
}

// listMCPUserCredentials lists the servers that take a user credential and
// whether the session user stored one; never the value.
func (s *Server) listMCPUserCredentials(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mcpUserCredentialsReady(w, r, false)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	stored, err := s.store.ListMCPUserCredentials(ctx, session.UserID)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Credentials unavailable", err)
		return
	}
	byServer := map[string]store.MCPUserCredential{}
	for _, c := range stored {
		byServer[c.ServerID] = c
	}
	type item struct {
		ServerID  string     `json:"server_id"`
		Mode      string     `json:"mode"`
		Stored    bool       `json:"stored"`
		UpdatedAt *time.Time `json:"updated_at,omitempty"`
	}
	out := []item{}
	for i := range s.base.MCPExecution.Servers {
		t := &s.base.MCPExecution.Servers[i]
		mode := mcpUserCredentialMode(t)
		if mode == "" {
			continue
		}
		it := item{ServerID: t.ID, Mode: mode}
		if c, found := byServer[t.ID]; found {
			updated := c.UpdatedAt
			it.Stored, it.UpdatedAt = true, &updated
		}
		out = append(out, it)
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": out})
}

func (s *Server) putMCPUserCredential(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mcpUserCredentialsReady(w, r, true)
	if !ok {
		return
	}
	trust := s.mcpUserCredentialTrust(r.PathValue("id"))
	if trust == nil {
		problem(w, 404, "not_found", "No MCP server with this ID takes a user credential")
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
	ct, err := encryptProviderSecret(s.base, mcpUserCredentialLabel(trust.ID, session.UserID), input.Credential)
	if err != nil {
		s.fail(w, r, 503, "encryption_unavailable", "Control-plane encryption key unavailable", err)
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	if err = s.store.SetMCPUserCredential(ctx, session.UserID, trust.ID, ct, requestIDOf(r)); err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Credential could not be saved", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(204)
}

func (s *Server) deleteMCPUserCredential(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mcpUserCredentialsReady(w, r, true)
	if !ok {
		return
	}
	trust := s.mcpUserCredentialTrust(r.PathValue("id"))
	if trust == nil {
		problem(w, 404, "not_found", "No MCP server with this ID takes a user credential")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	err := s.store.DeleteMCPUserCredential(ctx, session.UserID, trust.ID, requestIDOf(r))
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "not_found", "No credential is stored for this server")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Credential could not be deleted", err)
		return
	}
	w.WriteHeader(204)
}

// mcpUserStaticCredential resolves the caller's own static credential. With
// required, a missing one is answered with mcp_auth_required (no fallback);
// otherwise "" means none is stored and the caller falls back. It writes
// the error answer itself.
func (s *Server) mcpUserStaticCredential(ctx context.Context, w http.ResponseWriter, r *http.Request, trust *config.MCPExecutionServer, k *config.Key, required bool) (string, bool) {
	if !s.current(r).Features["mcp_user_static_credentials"] || s.store == nil {
		if !required {
			return "", true
		}
		// gateway:problem-policy per-user static credentials are disabled by the operator
		problem(w, 503, "mcp_user_credentials_disabled", "This MCP server requires a per-user credential, which is disabled")
		return "", false
	}
	if k.Owner == nil || k.Owner.Kind != config.OwnerKindUser {
		if !required {
			return "", true
		}
		mcpAuthRequired(w, trust.ID, "This MCP server uses each user's own credential: call it with a key owned by a console user who stored one")
		return "", false
	}
	read, cancel := s.admissionStepContext(ctx, "mcp_user_credential", 2*time.Second)
	defer cancel()
	ct, err := s.store.MCPUserCredentialCiphertext(read, k.Owner.ID, trust.ID)
	if errors.Is(err, store.ErrMCPUserDisabled) {
		// gateway:problem-policy a disabled owner's credential is never used, nor replaced by another identity
		problem(w, 403, "mcp_user_disabled", "The owner of this key is disabled; their credential is not used")
		return "", false
	}
	if errors.Is(err, store.ErrIdentityNotFound) {
		if !required {
			return "", true
		}
		mcpAuthRequired(w, trust.ID, "Store your own credential for this MCP server in MCP connections")
		return "", false
	}
	if err == nil {
		var value string
		if value, err = decryptProviderSecret(s.base, mcpUserCredentialLabel(trust.ID, k.Owner.ID), ct); err == nil && validMCPCredential(value) {
			return value, true
		}
		if err == nil {
			err = errors.New("stored credential is not usable")
		}
	}
	// A storage or decryption failure never falls back to another identity.
	s.fail(w, r, 503, "mcp_credentials_unavailable", "MCP upstream credential is unavailable", err)
	return "", false
}
