package gateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/store"
)

// Per-user OAuth to MCP servers. A server declared per_user_oauth
// only ever uses the calling user's own token: without one the call fails
// with mcp_auth_required and never falls back to a team or boot credential.

func (s *Server) mcpUserOAuthRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/mcp/oauth/connections", s.mcpOAuthConnections)
	mux.HandleFunc("POST /api/admin/mcp/servers/{id}/oauth/connect", s.mcpOAuthConnect)
	mux.HandleFunc("DELETE /api/admin/mcp/servers/{id}/oauth", s.mcpOAuthDisconnect)
	s.mcpCredentialReuseRoutes(mux)
	// The callback is a cross-site navigation from the authorization server,
	// so the SameSite=Strict session cookie is absent; the owner comes from
	// the single-use state sealed when the flow started.
	mux.HandleFunc("GET /api/admin/mcp/oauth/callback", s.mcpOAuthCallback)
	// Fetched by authorization servers, without a session.
	mux.HandleFunc("GET "+config.MCPClientMetadataPath, s.mcpClientMetadata)
}

// mcpClientIdentity is the effective client identity: the boot YAML, then
// the live console branding, then the product's own.
func (s *Server) mcpClientIdentity(ctx context.Context) config.MCPClientIdentityView {
	c, _ := ctx.Value(configContextKey{}).(*config.Config)
	if c == nil {
		c = s.config.Load()
	}
	return s.base.MCPExecution.EffectiveClientIdentity(c.Branding, c.Features["console_branding"])
}

// mcpClientMetadata serves the gateway's OAuth Client ID Metadata Document
// at the URL it uses as client_id. The document is built from configuration
// alone (never from the request's Host), so the same configuration serves
// the same bytes, and it holds no secret.
func (s *Server) mcpClientMetadata(w http.ResponseWriter, r *http.Request) {
	c := s.current(r)
	identity := s.mcpClientIdentity(r.Context())
	if !c.Features["mcp_user_oauth"] || !c.Features["mcp_execution"] || !s.base.MCPExecution.MetadataDocumentServed() {
		problem(w, 404, "not_found", "No client metadata document is published")
		return
	}
	body := mcpclient.MetadataDocument(identity.MetadataDocumentURL, s.base.MCPExecution.OAuthRedirectURL, mcpclient.ClientIdentity{Name: identity.Name, URI: identity.URI, LogoURI: identity.LogoURI})
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	// Authorization servers cache the document by these headers; five
	// minutes is the common minimum they enforce anyway.
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("ETag", etag)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

// mcpMetadataDocumentAllowed applies the server's override of
// client_identity.metadata_document, either way; the document needs an
// https redirect regardless.
func mcpMetadataDocumentAllowed(x *config.MCPExecutionConfig, trust *config.MCPExecutionServer, identity config.MCPClientIdentityView) bool {
	if identity.MetadataDocumentURL == "" {
		return false
	}
	if o := trust.OAuth; o != nil && o.MetadataDocument != nil {
		return *o.MetadataDocument
	}
	return x.ClientIdentity.MetadataDocumentEnabled()
}

// mcpStaleDocumentClient says whether a recorded client is a metadata
// document client that may no longer be used: turned off for the server,
// or a document URL other than the current one (the console origin
// moved). It goes by how the client was obtained, never by the shape of
// its ID: a registered client is never stale.
func mcpStaleDocumentClient(c store.MCPOAuthClientRecord, identity config.MCPClientIdentityView, allowed bool) bool {
	if c.Obtained != store.MCPClientMetadataDocument {
		return false
	}
	return !allowed || c.ID != identity.MetadataDocumentURL
}

type mcpOAuthTarget struct {
	trust    *config.MCPExecutionServer
	as       mcpclient.AuthServer
	client   mcpclient.OAuthClient
	resource string
	scopes   []string
	policy   mcpclient.NetworkPolicy
}

type mcpDiscovery struct {
	as      mcpclient.AuthServer
	scopes  []string
	expires time.Time
}

// mcpDiscoveryCache keeps authorization server discovery for ten minutes.
// It is keyed by server ID plus everything that changes the result (endpoint,
// managed origin, network policy), so editing a server's URL or the trusted
// origins never reuses the old authorization server.
var mcpDiscoveryCache = &mcpDiscoveryEntries{entries: map[string]mcpDiscovery{}}

const (
	mcpDiscoveryTTL   = 10 * time.Minute
	mcpDiscoveryLimit = 256
)

type mcpDiscoveryEntries struct {
	mu      sync.Mutex
	entries map[string]mcpDiscovery
}

func mcpDiscoveryKey(trust *config.MCPExecutionServer, p mcpclient.NetworkPolicy) string {
	parts := []string{trust.EndpointURL, strconv.FormatBool(trust.Managed), strconv.FormatBool(p.AllowLoopbackHTTP), strings.Join(p.AllowedOrigins, " "), strings.Join(p.AllowedPrivateCIDRs, " ")}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return trust.ID + "\x00" + hex.EncodeToString(sum[:])
}

func (c *mcpDiscoveryEntries) load(key string) (mcpDiscovery, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	d, ok := c.entries[key]
	return d, ok && time.Now().Before(d.expires)
}

// store prunes expired entries, then evicts the entry closest to expiry, so
// the map stays bounded by mcpDiscoveryLimit.
func (c *mcpDiscoveryEntries) store(key string, d mcpDiscovery) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.entries[key]; !exists && len(c.entries) >= mcpDiscoveryLimit {
		oldest := ""
		for k, e := range c.entries {
			if !time.Now().Before(e.expires) {
				delete(c.entries, k)
			} else if oldest == "" || e.expires.Before(c.entries[oldest].expires) {
				oldest = k
			}
		}
		if len(c.entries) >= mcpDiscoveryLimit {
			delete(c.entries, oldest)
		}
	}
	c.entries[key] = d
}

func (s *Server) mcpUserOAuthTrust(ctx context.Context, r *http.Request, id string) *config.MCPExecutionServer {
	for i := range s.base.MCPExecution.Servers {
		if t := &s.base.MCPExecution.Servers[i]; t.ID == id && t.Auth == config.MCPAuthPerUserOAuth {
			return t
		}
	}
	// A managed server can be connected before approval so an administrator
	// can test it with their own account; execution stays gated by status.
	if s.current(r).Features["mcp_connect"] && s.store != nil {
		if m, err := s.store.GetMCPManaged(ctx, id); err == nil && m.Auth == config.MCPAuthPerUserOAuth && m.Status != "disabled" && m.Status != "rejected" {
			return managedTrust(m)
		}
	}
	return nil
}

// expectedMCPResource is the RFC 8707 resource mcpOAuthResolve sends for a
// server, computed from configuration alone.
func expectedMCPResource(trust *config.MCPExecutionServer) string {
	if o := trust.OAuth; o != nil && o.Audience != "" {
		return o.Audience
	}
	if trust.OAuth != nil && trust.OAuth.OmitResource {
		return ""
	}
	return mcpclient.CanonicalResource(trust.EndpointURL)
}

func mcpUserTokenLabel(user, server, kind string) string {
	return "mcp-user-token:" + server + ":" + user + ":" + kind
}

// mcpOAuthResolve discovers the authorization server (cached ten minutes)
// and resolves the client: pre-registered in YAML, else a stored dynamic
// registration (grants already issued to it keep working), else the
// gateway's client metadata document URL when the server advertises
// client_id_metadata_document_supported, else a new RFC 7591 registration
// with the fixed redirect.
func (s *Server) mcpOAuthResolve(ctx context.Context, trust *config.MCPExecutionServer, register bool) (mcpOAuthTarget, error) {
	x := s.base.MCPExecution
	t := mcpOAuthTarget{trust: trust, policy: mcpclient.NetworkPolicy{AllowedOrigins: x.AllowedOrigins, AllowedPrivateCIDRs: x.AllowedPrivateCIDRs, AllowLoopbackHTTP: x.AllowLoopbackHTTP}}
	if trust.Managed {
		// Managed servers are not in the boot origin list; their endpoint and
		// the authorization server's origins are reachable only through the
		// guard, which still refuses private and special addresses.
		t.policy.AllowedOrigins = append(append([]string{}, x.AllowedOrigins...), originOf(trust.EndpointURL))
	}
	cacheKey := mcpDiscoveryKey(trust, t.policy)
	if cached, ok := mcpDiscoveryCache.load(cacheKey); ok {
		t.as, t.scopes = cached.as, cached.scopes
	} else {
		pr, err := mcpclient.DiscoverProtectedResource(ctx, trust.EndpointURL, t.policy)
		if err != nil {
			return t, err
		}
		if trust.Managed {
			t.policy.AllowedOrigins = append(t.policy.AllowedOrigins, originOf(pr.AuthorizationServers[0]))
		}
		if t.as, err = mcpclient.DiscoverAuthServer(ctx, pr.AuthorizationServers[0], t.policy); err != nil {
			return t, err
		}
		t.scopes = pr.ScopesSupported
		mcpDiscoveryCache.store(cacheKey, mcpDiscovery{as: t.as, scopes: t.scopes, expires: time.Now().Add(mcpDiscoveryTTL)})
	}
	if trust.Managed {
		for _, endpoint := range []string{t.as.Issuer, t.as.TokenEndpoint, t.as.RegistrationEndpoint, t.as.RevocationEndpoint} {
			if endpoint != "" {
				t.policy.AllowedOrigins = append(t.policy.AllowedOrigins, originOf(endpoint))
			}
		}
	}
	if o := trust.OAuth; o != nil && len(o.Scopes) > 0 {
		t.scopes = o.Scopes
	}
	if trust.OAuth == nil || !trust.OAuth.OmitResource {
		t.resource = mcpclient.CanonicalResource(trust.EndpointURL)
	}
	// A declared audience is the resource of the grant, so
	// servers sharing it accept the same tokens.
	if o := trust.OAuth; o != nil && o.Audience != "" {
		t.resource = o.Audience
	}
	if o := trust.OAuth; o != nil && o.ClientID != "" {
		t.client = mcpclient.OAuthClient{ID: o.ClientID, Secret: config.Secret(o.ClientSecretEnv)}
		return t, nil
	}
	identity := s.mcpClientIdentity(ctx)
	allowed := mcpMetadataDocumentAllowed(&s.base.MCPExecution, trust, identity)
	label := "mcp-oauth-client:" + trust.ID + ":" + t.as.Issuer
	stale := ""
	recorded, err := s.store.MCPOAuthClient(ctx, trust.ID, t.as.Issuer)
	if err == nil && mcpStaleDocumentClient(recorded, identity, allowed) {
		// A document client that is turned off or whose URL changed:
		// grants issued to it can no longer refresh; a new connection
		// replaces exactly that record.
		stale, err = recorded.ID, store.ErrIdentityNotFound
	}
	if err == nil {
		t.client, err = mcpRecordedClient(s.base, label, recorded)
		return t, err
	}
	if !errors.Is(err, store.ErrIdentityNotFound) {
		return t, err
	}
	if t.as.ClientIDMetadataDocument && allowed {
		// A public client identified by its document's URL: nothing to
		// register, PKCE authenticates the code exchange. A connection
		// records it as this server's client for the issuer, like a
		// registration, so every grant of the pair keeps one client: a
		// replica or a later connection never switches it under them.
		t.client = mcpclient.OAuthClient{ID: identity.MetadataDocumentURL}
		if register {
			// Whatever another connection recorded first is used.
			recorded, err = s.store.RecordMCPOAuthClient(ctx, trust.ID, t.as.Issuer, stale, store.MCPOAuthClientRecord{ID: t.client.ID, Obtained: store.MCPClientMetadataDocument})
			if err == nil {
				t.client, err = mcpRecordedClient(s.base, label, recorded)
			}
		}
		return t, err
	}
	if !register {
		return t, err
	}
	if t.client, err = mcpclient.Register(ctx, t.as, x.OAuthRedirectURL, mcpclient.ClientIdentity{Name: identity.Name, URI: identity.URI, LogoURI: identity.LogoURI}, t.policy); err != nil {
		return t, err
	}
	var secretCTNew []byte
	if t.client.Secret != "" {
		if secretCTNew, err = encryptProviderSecret(s.base, label, t.client.Secret); err != nil {
			return t, err
		}
	}
	// Two connections registering at the same moment both continue with
	// the client recorded first; the other registration is left unused.
	if recorded, err = s.store.RecordMCPOAuthClient(ctx, trust.ID, t.as.Issuer, stale, store.MCPOAuthClientRecord{ID: t.client.ID, SecretCT: secretCTNew, Obtained: store.MCPClientRegistered}); err != nil {
		return t, err
	}
	t.client, err = mcpRecordedClient(s.base, label, recorded)
	return t, err
}

// mcpRecordedClient opens a recorded client: its ID, and its secret when
// it has one (a registration; a document client has none).
func mcpRecordedClient(base *config.Config, label string, r store.MCPOAuthClientRecord) (mcpclient.OAuthClient, error) {
	c := mcpclient.OAuthClient{ID: r.ID}
	if len(r.SecretCT) == 0 {
		return c, nil
	}
	var err error
	c.Secret, err = decryptProviderSecret(base, label, r.SecretCT)
	return c, err
}

func (s *Server) mcpOAuthReady(w http.ResponseWriter, r *http.Request, write bool) (adminSession, bool) {
	if !s.current(r).Features["mcp_user_oauth"] || !s.current(r).Features["mcp_execution"] {
		problem(w, 404, "feature_disabled", "Per-user MCP OAuth is disabled")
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
		problem(w, 400, "named_user_required", "Connect an account from a named console user, not the bootstrap token")
		return adminSession{}, false
	}
	return session, true
}

func (s *Server) mcpOAuthConnections(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mcpOAuthReady(w, r, false)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	tokens, err := s.store.ListMCPUserTokens(ctx, session.UserID)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Connections unavailable", err)
		return
	}
	byServer := map[string]store.MCPUserToken{}
	for _, t := range tokens {
		byServer[t.ServerID] = t
	}
	type connection struct {
		ServerID  string     `json:"server_id"`
		Status    string     `json:"status"`
		ExpiresAt *time.Time `json:"expires_at,omitempty"`
		UpdatedAt *time.Time `json:"updated_at,omitempty"`
	}
	out := []connection{}
	for _, trust := range s.base.MCPExecution.Servers {
		if trust.Auth != config.MCPAuthPerUserOAuth {
			continue
		}
		c := connection{ServerID: trust.ID, Status: "not_connected"}
		if t, found := byServer[trust.ID]; found {
			updated := t.UpdatedAt
			c.Status, c.ExpiresAt, c.UpdatedAt = t.Status, t.ExpiresAt, &updated
		}
		out = append(out, c)
	}
	if s.current(r).Features["mcp_connect"] {
		managed, err := s.store.ListMCPManaged(ctx)
		if err != nil {
			s.fail(w, r, 503, "storage_unavailable", "Connections unavailable", err)
			return
		}
		for _, m := range managed {
			if m.Auth != config.MCPAuthPerUserOAuth || m.Status == "disabled" || m.Status == "rejected" {
				continue
			}
			c := connection{ServerID: m.ID, Status: "not_connected"}
			if t, found := byServer[m.ID]; found {
				updated := t.UpdatedAt
				c.Status, c.ExpiresAt, c.UpdatedAt = t.Status, t.ExpiresAt, &updated
			}
			out = append(out, c)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": out})
}

func (s *Server) mcpOAuthConnect(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mcpOAuthReady(w, r, true)
	if !ok {
		return
	}
	trust := s.mcpUserOAuthTrust(r.Context(), r, r.PathValue("id"))
	if trust == nil {
		problem(w, 404, "not_found", "No per-user OAuth MCP server with this ID")
		return
	}
	// timeout-policy:outbound the authorization server's discovery and client registration
	octx, ocancel := context.WithTimeout(r.Context(), 15*time.Second)
	target, err := s.mcpOAuthResolve(octx, trust, true)
	ocancel()
	if errors.Is(err, mcpclient.ErrNoS256) {
		s.fail(w, r, 502, "mcp_oauth_pkce_unsupported", "The authorization server does not advertise PKCE S256; refusing to continue", err)
		return
	}
	if err != nil {
		s.failAs(w, r, "mcp_oauth_discovery_failed", 502, "mcp_oauth_discovery_failed", "Authorization server discovery or registration failed; check mcp_execution.allowed_origins", errors.New(upstreamCause(err)), slog.String("server_id", trust.ID))
		return
	}
	stateRaw := make([]byte, 32)
	if _, err = rand.Read(stateRaw); err != nil {
		s.fail(w, r, 500, "internal_error", "Internal error", err)
		return
	}
	state := base64.RawURLEncoding.EncodeToString(stateRaw)
	verifier, challenge := mcpclient.NewPKCE()
	stateHash := sha256.Sum256([]byte(state))
	verifierCT, err := encryptProviderSecret(s.base, "mcp-oauth-flow:"+trust.ID+":"+session.UserID, verifier)
	if err != nil {
		s.fail(w, r, 503, "encryption_unavailable", "Control-plane encryption key unavailable", err)
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if err = s.store.CreateMCPOAuthFlow(ctx, stateHash[:], store.MCPOAuthFlow{UserID: session.UserID, ServerID: trust.ID, Issuer: target.as.Issuer, VerifierCT: verifierCT}, 10*time.Minute); err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Could not start the connection", err)
		return
	}
	authorize, err := mcpclient.AuthorizeURL(target.as, target.client, s.base.MCPExecution.OAuthRedirectURL, state, challenge, target.resource, target.scopes)
	if err != nil {
		s.fail(w, r, 502, "mcp_oauth_discovery_failed", "Authorization endpoint is invalid", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"authorize_url": authorize})
}

// mcpOAuthCallback never shows details to the browser: success and failure
// return to the console with a fixed fragment.
func (s *Server) mcpOAuthCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	done := func(result string) { http.Redirect(w, r, "/ui/#mcp-oauth="+result, http.StatusSeeOther) } // #nosec G710 -- a fixed same-origin path; result is one of this handler's own literals, never request input
	if !s.current(r).Features["mcp_user_oauth"] || s.store == nil {
		done("failed")
		return
	}
	q := r.URL.Query()
	state, code := q.Get("state"), q.Get("code")
	if state == "" || len(state) > 256 {
		done("failed")
		return
	}
	// The database steps follow admin_timeout; the authorization server's
	// discovery and the code exchange keep their own outbound bound.
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	// Consumed even when the provider reports an error, so a state is never
	// usable twice.
	stateHash := sha256.Sum256([]byte(state))
	flow, err := s.store.ConsumeMCPOAuthFlow(ctx, stateHash[:])
	if err != nil || code == "" || len(code) > 4096 || q.Get("error") != "" {
		done("failed")
		return
	}
	trust := s.mcpUserOAuthTrust(ctx, r, flow.ServerID)
	if trust == nil {
		done("failed")
		return
	}
	// timeout-policy:outbound the authorization server's discovery and the code exchange
	octx, ocancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer ocancel()
	target, err := s.mcpOAuthResolve(octx, trust, false)
	if err != nil || target.as.Issuer != flow.Issuer {
		done("failed")
		return
	}
	if !mcpclient.ValidResponseIssuer(target.as, flow.Issuer, q.Get("iss")) {
		s.log.WarnContext(r.Context(), "mcp_oauth_issuer_mismatch", "request_id", requestIDOf(r), "server_id", trust.ID)
		done("failed")
		return
	}
	verifier, err := decryptProviderSecret(s.base, "mcp-oauth-flow:"+trust.ID+":"+flow.UserID, flow.VerifierCT)
	if err != nil {
		done("failed")
		return
	}
	token, err := mcpclient.ExchangeCode(octx, target.as, target.client, code, verifier, s.base.MCPExecution.OAuthRedirectURL, target.resource, target.policy)
	if err != nil {
		s.log.WarnContext(r.Context(), "mcp_oauth_exchange_failed", "request_id", requestIDOf(r), "server_id", trust.ID, "error", upstreamCause(err))
		done("failed")
		return
	}
	record, err := s.sealMCPToken(flow.UserID, trust.ID, target.as.Issuer, token, nil)
	record.Resource = target.resource
	if err == nil {
		wctx, wcancel := s.adminStoreContext(r.Context(), 5*time.Second)
		err = s.store.SaveMCPUserToken(wctx, record, requestIDOf(r))
		wcancel()
	}
	if err != nil {
		done("failed")
		return
	}
	done("connected")
}

// sealMCPToken encrypts a token response; a refresh without a new refresh
// token keeps the previous one.
func (s *Server) sealMCPToken(user, server, issuer string, t mcpclient.Token, previousRefresh []byte) (store.MCPUserToken, error) {
	rec := store.MCPUserToken{UserID: user, ServerID: server, Issuer: issuer, Scope: t.Scope, RefreshCT: previousRefresh}
	var err error
	if rec.AccessCT, err = encryptProviderSecret(s.base, mcpUserTokenLabel(user, server, "access"), t.AccessToken); err != nil {
		return rec, err
	}
	if t.RefreshToken != "" {
		if rec.RefreshCT, err = encryptProviderSecret(s.base, mcpUserTokenLabel(user, server, "refresh"), t.RefreshToken); err != nil {
			return rec, err
		}
	}
	if t.ExpiresIn > 0 {
		expires := time.Now().Add(time.Duration(t.ExpiresIn) * time.Second)
		rec.ExpiresAt = &expires
	}
	return rec, nil
}

func (s *Server) mcpOAuthDisconnect(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mcpOAuthReady(w, r, true)
	if !ok {
		return
	}
	trust := s.mcpUserOAuthTrust(r.Context(), r, r.PathValue("id"))
	if trust == nil {
		problem(w, 404, "not_found", "No per-user OAuth MCP server with this ID")
		return
	}
	// The database steps follow admin_timeout; the revocation at the
	// authorization server keeps its own outbound bound.
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	t, err := s.store.MCPUserToken(ctx, session.UserID, trust.ID)
	cancel()
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "not_connected", "This account is not connected")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Connection storage unavailable", err)
		return
	}
	// Revoke at the provider first (RFC 7009); the local grant is removed
	// either way so the gateway never uses it again.
	revoked := false
	// Only the authorization server that issued the grant may receive it.
	// timeout-policy:outbound the authorization server's discovery and the revocation (RFC 7009)
	octx, ocancel := context.WithTimeout(r.Context(), 15*time.Second)
	if target, rerr := s.mcpOAuthResolve(octx, trust, false); rerr == nil && target.as.Issuer == t.Issuer {
		kind, ct := "access", t.AccessCT
		if len(t.RefreshCT) > 0 {
			kind, ct = "refresh", t.RefreshCT
		}
		if value, derr := decryptProviderSecret(s.base, mcpUserTokenLabel(session.UserID, trust.ID, kind), ct); derr == nil {
			hint := "access_token"
			if kind == "refresh" {
				hint = "refresh_token"
			}
			revoked = mcpclient.Revoke(octx, target.as, target.client, value, hint, target.policy) == nil && target.as.RevocationEndpoint != ""
		}
	}
	ocancel()
	ctx, cancel = s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if err = s.store.DeleteMCPUserToken(ctx, session.UserID, trust.ID, requestIDOf(r)); err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Could not disconnect", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"revoked_at_provider": revoked})
}

func mcpAuthRequired(w http.ResponseWriter, server, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(401)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "mcp_auth_required", "message": detail, "connect_url": "/ui/#mcp-connect=" + server}})
}

// mcpUserCredential resolves the caller's own token for a per-user server:
// the key must be owned by a console user who connected their account. It
// refreshes under a row lock and writes the error response itself.
func (s *Server) mcpUserCredential(ctx context.Context, w http.ResponseWriter, r *http.Request, trust *config.MCPExecutionServer, k *config.Key) (string, bool) {
	if !s.current(r).Features["mcp_user_oauth"] {
		// gateway:problem-policy per-user OAuth execution is disabled by the operator
		problem(w, 503, "mcp_user_oauth_disabled", "This MCP server requires per-user OAuth, which is disabled")
		return "", false
	}
	if s.store == nil {
		s.fail(w, r, 503, "mcp_user_oauth_disabled", "This MCP server requires per-user OAuth, which is disabled", errNoStorage)
		return "", false
	}
	if k.Owner == nil || k.Owner.Kind != "user" {
		mcpAuthRequired(w, trust.ID, "This MCP server acts as the user: call it with a key owned by a console user who connected their account")
		return "", false
	}
	access, err := s.mcpUserToken(ctx, trust, k.Owner.ID)
	if errors.Is(err, errMCPNotConnected) && s.current(r).Features["mcp_credential_reuse"] {
		// Only a consented, still matching binding reuses the
		// source grant; otherwise the user connects this server.
		if reused, rerr := s.mcpReusedToken(ctx, trust, k.Owner.ID); rerr == nil {
			access, err = reused, nil
		} else if !errors.Is(rerr, errMCPNotConnected) {
			err = rerr
		}
	}
	switch {
	case errors.Is(err, errMCPNotConnected):
		mcpAuthRequired(w, trust.ID, "Connect your account for this MCP server")
		return "", false
	case errors.Is(err, errMCPReconnect):
		mcpAuthRequired(w, trust.ID, "Your connection expired; connect your account again")
		return "", false
	case err != nil:
		s.fail(w, r, 503, "mcp_credentials_unavailable", "MCP upstream credential is unavailable", err)
		return "", false
	}
	return access, true
}

var (
	errMCPNotConnected = errors.New("account not connected")
	errMCPReconnect    = errors.New("connection expired")
)

// mcpRefreshTimeout bounds one refresh (discovery plus token call); it stays
// well under the store's claim lease so a live refresher keeps its claim.
const mcpRefreshTimeout = 20 * time.Second

// mcpUserToken returns a user's live access token, refreshing it when it is
// about to expire. Only an explicit refusal from the token endpoint ends the
// connection; a slow or failing authorization server keeps the grant, uses
// the current access token while it is still valid, and otherwise answers
// with a retryable error.
func (s *Server) mcpUserToken(ctx context.Context, trust *config.MCPExecutionServer, user string) (string, error) {
	t, err := s.store.MCPUserToken(ctx, user, trust.ID)
	if errors.Is(err, store.ErrIdentityNotFound) {
		return "", errMCPNotConnected
	}
	if err != nil {
		return "", err
	}
	expiring := func(t store.MCPUserToken) bool {
		return t.Status == "active" && t.ExpiresAt != nil && time.Until(*t.ExpiresAt) < time.Minute
	}
	usable := func(t store.MCPUserToken) bool {
		return t.Status == "active" && (t.ExpiresAt == nil || time.Now().Before(*t.ExpiresAt))
	}
	refresh := func(rctx context.Context, old store.MCPUserToken) (store.MCPUserToken, error) {
		// The refresh runs to its end even when the caller that started it
		// leaves: an authorization server that rotates refresh tokens has
		// spent the old one once it answers, so an answer dropped here would
		// leave every replica holding a spent token, and the user's next
		// call would find the connection ended.
		// timeout-policy:outbound the token refresh at the MCP server's authorization server; the stored token's read and write follow their caller's bound
		rctx, cancel := context.WithTimeout(context.WithoutCancel(rctx), mcpRefreshTimeout)
		defer cancel()
		refresh, err := decryptProviderSecret(s.base, mcpUserTokenLabel(user, trust.ID, "refresh"), old.RefreshCT)
		if err != nil {
			return old, err
		}
		target, err := s.mcpOAuthResolve(rctx, trust, false)
		if errors.Is(err, store.ErrIdentityNotFound) {
			// The client the grant was issued to is gone (the metadata
			// document was turned off, or the server stopped advertising
			// it): only a new authorization helps. Not wrapped: a wrapped
			// ErrIdentityNotFound reads as "never connected" to the caller.
			return old, fmt.Errorf("%w: the OAuth client of this grant is no longer configured", store.ErrMCPGrantRevoked)
		}
		if err != nil {
			return old, err
		}
		if target.as.Issuer != old.Issuer {
			// The server now names another authorization server: its
			// refresh token is never sent there.
			return old, fmt.Errorf("%w: the server's authorization server changed", store.ErrMCPGrantRevoked)
		}
		next, err := mcpclient.Refresh(rctx, target.as, target.client, refresh, target.resource, target.policy)
		if errors.Is(err, mcpclient.ErrOAuthInvalidGrant) {
			return old, fmt.Errorf("%w: %w", store.ErrMCPGrantRevoked, err)
		}
		if err != nil {
			return old, err
		}
		// RFC 6749 5.1: an omitted scope keeps the granted one.
		if next.Scope == "" {
			next.Scope = old.Scope
		}
		sealed, err := s.sealMCPToken(user, trust.ID, old.Issuer, next, old.RefreshCT)
		sealed.Resource = target.resource
		return sealed, err
	}
	for expiring(t) && len(t.RefreshCT) > 0 {
		var rerr error
		t, rerr = s.store.RefreshMCPUserToken(ctx, user, trust.ID, expiring, refresh)
		switch {
		case errors.Is(rerr, store.ErrIdentityNotFound):
			return "", errMCPNotConnected
		case rerr == nil, errors.Is(rerr, store.ErrMCPGrantRevoked):
		case usable(t):
			// Transient failure or a refresh running elsewhere: the current
			// access token still works for now.
			if !errors.Is(rerr, store.ErrMCPRefreshBusy) {
				s.log.WarnContext(ctx, "mcp_oauth_refresh_failed", "server_id", trust.ID, "error", rerr)
			}
		case errors.Is(rerr, store.ErrMCPRefreshBusy):
			// Expired and another caller is refreshing: wait for its result.
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(150 * time.Millisecond):
			}
			continue
		default:
			s.log.WarnContext(ctx, "mcp_oauth_refresh_failed", "server_id", trust.ID, "error", rerr)
			return "", rerr
		}
		break
	}
	if !usable(t) {
		return "", errMCPReconnect
	}
	// A grant obtained for another resource (an audience edited since) is
	// never sent; the user connects again. Older grants record none.
	if t.Resource != "" && t.Resource != expectedMCPResource(trust) {
		return "", errMCPReconnect
	}
	return decryptProviderSecret(s.base, mcpUserTokenLabel(user, trust.ID, "access"), t.AccessCT)
}
