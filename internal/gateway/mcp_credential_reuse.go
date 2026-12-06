package gateway

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/store"
)

// Consented credential reuse (mcp_credential_reuse). A per-user
// OAuth server that declares oauth.reuse_from may use the caller's grant of
// that source server, never because hosts, teams or issuers happen to match:
// the operator declares the pair with the same pre-registered client and
// audience (the RFC 8707 resource both grants are bound to), each user
// consents to the pair, and every use re-checks the binding:
//   - the consent names the declared source, client and audience;
//   - the target's scopes are within the consented scopes (an expansion
//     needs a new consent) and within the scopes granted to the source;
//   - the target's discovered authorization server is the issuer of the
//     source grant.
// The token is never copied or disclosed: the source grant is the only
// ciphertext, refreshed under its cross-replica claim. Revoking one consent
// leaves the source and other consents; disconnecting the source revokes
// every consent built on it.

func (s *Server) mcpCredentialReuseRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/mcp/oauth/reuse", s.listMCPReuse)
	mux.HandleFunc("POST /api/admin/mcp/servers/{id}/oauth/reuse", s.consentMCPReuse)
	mux.HandleFunc("DELETE /api/admin/mcp/servers/{id}/oauth/reuse", s.revokeMCPReuse)
}

// reuseTarget is a boot per-user OAuth server declaring reuse_from, and its
// source; managed servers never reuse.
func (s *Server) reuseTarget(id string) (*config.MCPExecutionServer, *config.MCPExecutionServer) {
	var target, source *config.MCPExecutionServer
	for i := range s.base.MCPExecution.Servers {
		if t := &s.base.MCPExecution.Servers[i]; t.ID == id && t.Auth == config.MCPAuthPerUserOAuth && t.OAuth != nil && t.OAuth.ReuseFrom != "" {
			target = t
		}
	}
	if target == nil {
		return nil, nil
	}
	for i := range s.base.MCPExecution.Servers {
		if t := &s.base.MCPExecution.Servers[i]; t.ID == target.OAuth.ReuseFrom && t.Auth == config.MCPAuthPerUserOAuth && t.OAuth != nil {
			source = t
		}
	}
	if source == nil {
		return nil, nil
	}
	return target, source
}

func grantedScopes(token store.MCPUserToken, source *config.MCPExecutionServer) []string {
	if strings.TrimSpace(token.Scope) == "" {
		// RFC 6749 5.1: an omitted scope is the requested scope.
		return source.OAuth.Scopes
	}
	return strings.Fields(token.Scope)
}

func scopesWithin(want, have []string) bool {
	for _, scope := range want {
		if !slices.Contains(have, scope) {
			return false
		}
	}
	return true
}

// mcpReusedToken returns the source grant's access token for a consented,
// still matching binding; errMCPNotConnected when there is none.
func (s *Server) mcpReusedToken(ctx context.Context, trust *config.MCPExecutionServer, user string) (string, error) {
	target, source := s.reuseTarget(trust.ID)
	if target == nil || target.EndpointURL != trust.EndpointURL {
		return "", errMCPNotConnected
	}
	consent, err := s.store.MCPReuseConsentFor(ctx, user, target.ID)
	if errors.Is(err, store.ErrIdentityNotFound) {
		return "", errMCPNotConnected
	}
	if err != nil {
		return "", err
	}
	if consent.SourceServerID != source.ID || consent.ClientID != target.OAuth.ClientID || consent.Audience != target.OAuth.Audience || consent.TargetEndpoint != mcpclient.CanonicalResource(target.EndpointURL) || !scopesWithin(target.OAuth.Scopes, consent.Scopes) {
		// The declaration changed since the consent: ask again.
		return "", errMCPNotConnected
	}
	grant, err := s.store.MCPUserToken(ctx, user, source.ID)
	if errors.Is(err, store.ErrIdentityNotFound) {
		return "", errMCPNotConnected
	}
	if err != nil {
		return "", err
	}
	if !reusableGrant(grant, consent, target, source) {
		return "", errMCPNotConnected
	}
	resolved, err := s.mcpOAuthResolve(ctx, target, false)
	if err != nil {
		return "", err
	}
	if resolved.as.Issuer != consent.Issuer {
		return "", errMCPNotConnected
	}
	access, err := s.mcpUserToken(ctx, source, user)
	if err != nil {
		return "", err
	}
	// The served grant may be a refresh or a reconnect of the one checked
	// above: check what is about to be sent again.
	if served, err := s.store.MCPUserToken(ctx, user, source.ID); err != nil || !reusableGrant(served, consent, target, source) {
		return "", errMCPNotConnected
	}
	mcpAuditFrom(ctx).setCredential("user_oauth_reused")
	return access, nil
}

// reusableGrant binds a source grant to the consent: same issuer, obtained
// for the consented audience, with every scope the target needs.
func reusableGrant(grant store.MCPUserToken, consent store.MCPReuseConsent, target, source *config.MCPExecutionServer) bool {
	return grant.Status == "active" && grant.Issuer == consent.Issuer && grant.Resource == consent.Audience && scopesWithin(target.OAuth.Scopes, grantedScopes(grant, source))
}

type reuseOffer struct {
	ServerID string `json:"server_id"`
	// Endpoint is where the token would be sent.
	Endpoint        string                 `json:"endpoint"`
	SourceServerID  string                 `json:"source_server_id"`
	Audience        string                 `json:"audience"`
	Scopes          []string               `json:"scopes"`
	SourceConnected bool                   `json:"source_connected"`
	Consent         *store.MCPReuseConsent `json:"consent,omitempty"`
	// Current is false when the declaration changed since the consent.
	Current bool `json:"current"`
}

func (s *Server) mcpReuseReady(w http.ResponseWriter, r *http.Request, write bool) (adminSession, bool) {
	session, ok := s.mcpOAuthReady(w, r, write)
	if !ok {
		return session, false
	}
	if !s.current(r).Features["mcp_credential_reuse"] {
		problem(w, 404, "feature_disabled", "MCP credential reuse is disabled")
		return session, false
	}
	return session, true
}

func (s *Server) listMCPReuse(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mcpReuseReady(w, r, false)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	consents, err := s.store.ListMCPReuseConsents(ctx, session.UserID)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Connection storage unavailable", err)
		return
	}
	byTarget := map[string]store.MCPReuseConsent{}
	for _, c := range consents {
		byTarget[c.TargetServerID] = c
	}
	offers := []reuseOffer{}
	for _, t := range s.base.MCPExecution.Servers {
		target, source := s.reuseTarget(t.ID)
		if target == nil {
			continue
		}
		o := reuseOffer{ServerID: target.ID, Endpoint: mcpclient.CanonicalResource(target.EndpointURL), SourceServerID: source.ID, Audience: target.OAuth.Audience, Scopes: target.OAuth.Scopes}
		if grant, err := s.store.MCPUserToken(ctx, session.UserID, source.ID); err == nil && grant.Status == "active" {
			o.SourceConnected = true
		}
		if c, ok := byTarget[target.ID]; ok {
			o.Consent = &c
			o.Current = c.SourceServerID == source.ID && c.ClientID == target.OAuth.ClientID && c.Audience == target.OAuth.Audience && c.TargetEndpoint == o.Endpoint && scopesWithin(target.OAuth.Scopes, c.Scopes)
		}
		offers = append(offers, o)
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": offers})
}

func (s *Server) consentMCPReuse(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mcpReuseReady(w, r, true)
	if !ok {
		return
	}
	target, source := s.reuseTarget(r.PathValue("id"))
	if target == nil {
		problem(w, 404, "not_found", "No MCP server declares reuse of another grant under this ID")
		return
	}
	// The database steps follow admin_timeout; the authorization server's
	// discovery in between keeps its own outbound bound.
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	grant, err := s.store.MCPUserToken(ctx, session.UserID, source.ID)
	cancel()
	if errors.Is(err, store.ErrIdentityNotFound) || err == nil && grant.Status != "active" {
		problem(w, 409, "mcp_reuse_source_not_connected", "Connect your account on "+source.ID+" first")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Connection storage unavailable", err)
		return
	}
	if grant.Resource != target.OAuth.Audience {
		problem(w, 409, "mcp_reuse_resource_mismatch", "Your grant on "+source.ID+" was obtained for another resource; reconnect "+source.ID+" first")
		return
	}
	if !scopesWithin(target.OAuth.Scopes, grantedScopes(grant, source)) {
		problem(w, 409, "mcp_reuse_scope_not_granted", "Your grant on "+source.ID+" does not include every scope this server needs; connect it directly")
		return
	}
	// timeout-policy:outbound the authorization server's metadata discovery
	octx, ocancel := context.WithTimeout(r.Context(), 15*time.Second)
	resolved, err := s.mcpOAuthResolve(octx, target, false)
	ocancel()
	if err != nil {
		s.fail(w, r, 503, "mcp_oauth_unavailable", "The server's authorization metadata is unavailable", err)
		return
	}
	if resolved.as.Issuer != grant.Issuer {
		problem(w, 409, "mcp_reuse_issuer_mismatch", "This server trusts another authorization server than the one that issued your grant; connect it directly")
		return
	}
	ctx, cancel = s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	consent, err := s.store.ConsentMCPReuse(ctx, store.MCPReuseConsent{UserID: session.UserID, TargetServerID: target.ID, SourceServerID: source.ID, Issuer: grant.Issuer, ClientID: target.OAuth.ClientID, Audience: target.OAuth.Audience, TargetEndpoint: mcpclient.CanonicalResource(target.EndpointURL), Scopes: append([]string{}, target.OAuth.Scopes...)}, requestIDOf(r))
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 409, "mcp_reuse_source_not_connected", "Connect your account on "+source.ID+" first")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Connection storage unavailable", err)
		return
	}
	corekit.WriteManagedJSON(w, 200, consent)
}

func (s *Server) revokeMCPReuse(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mcpReuseReady(w, r, true)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	err := s.store.RevokeMCPReuse(ctx, session.UserID, r.PathValue("id"), requestIDOf(r))
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "not_found", "No consent for this server")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Connection storage unavailable", err)
		return
	}
	w.WriteHeader(204)
}
