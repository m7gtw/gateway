package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/mcpclient"

	"github.com/coreos/go-oidc/v3/oidc"
)

// Delegated workload identity (mcp_token_exchange). For a server
// declared auth: token_exchange, an allowed workload key (the actor) calls a
// tool for an end user by presenting that user's access token in
// X-MCP-Subject-Token. The gateway:
//  1. admits only the configured workload keys;
//  2. verifies the subject token (signature through the issuer's JWKS,
//     issuer, expiry) and that it was issued for the gateway
//     (subject_audience in aud) with every scope the exchange requests, so a
//     token meant for another party or with fewer rights is refused before
//     the authorization server is contacted (confused deputy);
//  3. exchanges it once (RFC 8693) for the server's audience and explicit
//     scopes, authenticating as its own client;
//  4. verifies the issued token: same issuer and subject, the server's
//     audience, azp the gateway client, no scope beyond the requested ones
//     and the subject's own;
//  5. sends it to the server for this call only: it is never cached, logged,
//     returned or used for another server, and an unavailable or refusing
//     authorization server never falls back to another credential.

const (
	tokenExchangeGrant = "urn:ietf:params:oauth:grant-type:token-exchange"
	accessTokenType    = "urn:ietf:params:oauth:token-type:access_token"
	subjectTokenHeader = "X-MCP-Subject-Token"
)

func (s *Server) exchangeVerifier(trust *config.MCPExecutionServer, policy mcpclient.NetworkPolicy) (*oidc.IDTokenVerifier, error) {
	te := trust.TokenExchange
	key := trust.ID + "\x00" + te.Issuer + "\x00" + te.JWKSURL
	if v, ok := s.exchangeVerifiers.Load(key); ok {
		return v.(*oidc.IDTokenVerifier), nil
	}
	client, err := mcpclient.NewHTTPClient(te.JWKSURL, policy)
	if err != nil {
		return nil, err
	}
	// timeout-policy:outbound the HTTP client of the token exchange at the identity provider
	client.Timeout = 10 * time.Second
	keys := oidc.NewRemoteKeySet(oidc.ClientContext(context.Background(), client), te.JWKSURL)
	v := oidc.NewVerifier(te.Issuer, keys, &oidc.Config{SkipClientIDCheck: true, SupportedSigningAlgs: []string{"RS256", "ES256", "PS256"}})
	actual, _ := s.exchangeVerifiers.LoadOrStore(key, v)
	return actual.(*oidc.IDTokenVerifier), nil
}

type exchangeClaims struct {
	Scope string `json:"scope"`
	AZP   string `json:"azp"`
	// Typ is the provider's token type claim (Keycloak: Bearer or ID).
	Typ string `json:"typ"`
	// Act is the RFC 8693 actor claim of an already delegated token.
	Act map[string]any `json:"act"`
}

// identityScopes may accompany the requested scopes on an issued token;
// they name the user, they grant no resource access.
var identityScopes = []string{"openid", "profile", "email"}

// accessTokenShape refuses an ID token or another token type from the
// same issuer: the JOSE typ must be empty, JWT or at+jwt, and a provider
// typ claim, when present, must be Bearer.
func accessTokenShape(raw string, c exchangeClaims) bool {
	header, _, ok := strings.Cut(raw, ".")
	if !ok {
		return false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(header)
	var h struct {
		Typ string `json:"typ"`
	}
	if err != nil || json.Unmarshal(decoded, &h) != nil {
		return false
	}
	switch strings.ToLower(h.Typ) {
	case "", "jwt", "at+jwt", "application/at+jwt":
	default:
		return false
	}
	return c.Typ == "" || strings.EqualFold(c.Typ, "bearer")
}

func (c exchangeClaims) scopes() []string { return strings.Fields(c.Scope) }

// exchangeProblem writes a fixed refusal; causes are logged without tokens.
func (s *Server) exchangeProblem(w http.ResponseWriter, r *http.Request, status int, code, detail string, cause error) {
	if status >= 500 {
		s.failAs(w, r, "mcp_token_exchange_failed", status, code, detail, cause)
		return
	}
	// gateway:problem-client a refused delegation is the caller's or its token's fault; nothing was sent
	problem(w, status, code, detail)
}

// mcpExchangedCredential returns the per-call token for a token_exchange
// server, or answers and returns false.
func (s *Server) mcpExchangedCredential(ctx context.Context, w http.ResponseWriter, r *http.Request, trust *config.MCPExecutionServer, k *config.Key) (string, bool) {
	te := trust.TokenExchange
	if !s.current(r).Features["mcp_token_exchange"] || te == nil {
		// gateway:problem-policy delegated execution is disabled by the operator
		problem(w, 503, "mcp_token_exchange_disabled", "This MCP server acts for end users through token exchange, which is disabled")
		return "", false
	}
	if !slices.Contains(te.AllowedKeyIDs, k.ID) {
		s.exchangeProblem(w, r, 403, "mcp_delegation_forbidden", "This key may not act for users on this MCP server", nil)
		return "", false
	}
	values := r.Header.Values(subjectTokenHeader)
	if len(values) != 1 || len(values[0]) > 8192 || strings.Count(values[0], ".") != 2 {
		s.exchangeProblem(w, r, 401, "mcp_subject_token_required", "Send the end user's access token in X-MCP-Subject-Token", nil)
		return "", false
	}
	subjectToken := values[0]
	x := s.base.MCPExecution
	policy := mcpclient.NetworkPolicy{AllowedOrigins: x.AllowedOrigins, AllowedPrivateCIDRs: x.AllowedPrivateCIDRs, AllowLoopbackHTTP: x.AllowLoopbackHTTP}
	verifier, err := s.exchangeVerifier(trust, policy)
	if err != nil {
		s.exchangeProblem(w, r, 503, "mcp_token_exchange_unavailable", "The token exchange trust is unavailable", err)
		return "", false
	}
	// timeout-policy:outbound the subject token's verification (the identity provider's keys) and the exchange itself
	vctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	subject, err := verifier.Verify(vctx, subjectToken)
	if err != nil {
		var netErr net.Error
		if vctx.Err() != nil || errors.As(err, &netErr) || strings.Contains(err.Error(), "fetching keys") {
			s.exchangeProblem(w, r, 503, "mcp_token_exchange_unavailable", "The identity provider's keys are unavailable; nothing was sent", errors.New("subject token keys unavailable"))
			return "", false
		}
		s.exchangeProblem(w, r, 401, "mcp_subject_token_invalid", "The subject token is invalid, expired or from another issuer", nil)
		return "", false
	}
	var sc exchangeClaims
	if subject.Claims(&sc) != nil || subject.Subject == "" || !slices.Contains(subject.Audience, te.SubjectAudience) || !accessTokenShape(subjectToken, sc) {
		// A token issued for another party, or not an access token, is
		// never exchanged by the gateway.
		s.exchangeProblem(w, r, 401, "mcp_subject_token_invalid", "The subject token was not issued for this gateway", nil)
		return "", false
	}
	if sc.Act != nil {
		// An already delegated token is not delegated again: the chain
		// stays one user and one gateway.
		s.exchangeProblem(w, r, 401, "mcp_subject_token_invalid", "The subject token is already delegated to another actor", nil)
		return "", false
	}
	if !scopesWithin(te.Scopes, sc.scopes()) {
		s.exchangeProblem(w, r, 403, "mcp_subject_scope_insufficient", "The subject token does not grant every scope this server needs", nil)
		return "", false
	}
	issued, status, err := s.exchangeToken(vctx, te, subjectToken, policy)
	switch {
	case status == 503:
		s.exchangeProblem(w, r, 503, "mcp_token_exchange_unavailable", "The authorization server is unavailable; the call was not sent", err)
		return "", false
	case status == 403:
		s.exchangeProblem(w, r, 403, "mcp_token_exchange_denied", "The authorization server refused the exchange; the call was not sent", nil)
		return "", false
	case status == 401:
		// The gateway's own client was refused: an operator setting.
		s.exchangeProblem(w, r, 503, "mcp_token_exchange_misconfigured", "The authorization server refused the gateway's client credentials; the call was not sent", err)
		return "", false
	case err != nil:
		s.exchangeProblem(w, r, 502, "mcp_token_exchange_invalid", "The authorization server answered outside the exchange profile; the call was not sent", err)
		return "", false
	}
	token, err := verifier.Verify(vctx, issued)
	var ic exchangeClaims
	if err == nil {
		err = token.Claims(&ic)
	}
	// The configured scopes are the ceiling: only identity scopes may come
	// with them. The audience must be exactly the server's, so the token
	// is good nowhere else, not even as a new subject token.
	allowed := append(append([]string{}, te.Scopes...), identityScopes...)
	actorOK := ic.Act == nil || ic.Act["sub"] == te.ClientID || ic.Act["client_id"] == te.ClientID
	if err != nil || token.Subject != subject.Subject || len(token.Audience) != 1 || token.Audience[0] != te.Audience || ic.AZP != te.ClientID || !accessTokenShape(issued, ic) || !actorOK || !scopesWithin(ic.scopes(), allowed) || !scopesWithin(te.Scopes, ic.scopes()) || token.Expiry.After(subject.Expiry) && !subject.Expiry.IsZero() {
		s.exchangeProblem(w, r, 502, "mcp_token_exchange_invalid", "The exchanged token does not match the delegation profile; the call was not sent", errors.New("issued token failed verification"))
		return "", false
	}
	audit := mcpAuditFrom(ctx)
	audit.setCredential("token_exchange")
	audit.setSubject(te.Issuer, subject.Subject)
	return issued, true
}

// exchangeToken performs one RFC 8693 request: 503 for an unreachable or
// failing server, 403 for an explicit refusal.
func (s *Server) exchangeToken(ctx context.Context, te *config.MCPTokenExchange, subjectToken string, policy mcpclient.NetworkPolicy) (string, int, error) {
	client, err := mcpclient.NewHTTPClient(te.TokenEndpoint, policy)
	if err != nil {
		return "", 503, err
	}
	// timeout-policy:outbound the HTTP client of the token exchange at the identity provider
	client.Timeout = 10 * time.Second
	defer client.CloseIdleConnections()
	form := url.Values{
		"grant_type":           {tokenExchangeGrant},
		"subject_token":        {subjectToken},
		"subject_token_type":   {accessTokenType},
		"requested_token_type": {accessTokenType},
		"audience":             {te.Audience},
		"scope":                {strings.Join(te.Scopes, " ")},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, te.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 503, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(url.QueryEscape(te.ClientID), url.QueryEscape(config.Secret(te.ClientSecretEnv)))
	resp, err := client.Do(req)
	if err != nil {
		return "", 503, errors.New("token endpoint unreachable")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", 503, errors.New("token endpoint answer unreadable")
	}
	var oauthErr struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &oauthErr)
	switch {
	case oauthErr.Error == "invalid_client" || oauthErr.Error == "unauthorized_client" || resp.StatusCode == 401:
		return "", 401, errors.New("token endpoint refused the client: invalid_client")
	case resp.StatusCode == 400 || resp.StatusCode == 401 || resp.StatusCode == 403:
		if code := oauthErr.Error; len(code) <= 64 && strings.Trim(code, "abcdefghijklmnopqrstuvwxyz_") == "" {
			s.log.WarnContext(ctx, "mcp_token_exchange_refused", "request_id", requestIDFrom(ctx), "oauth_error", code)
		}
		return "", 403, nil
	case resp.StatusCode >= 500:
		return "", 503, errors.New("token endpoint failed")
	case resp.StatusCode != 200:
		return "", 502, errors.New("unexpected token endpoint status")
	}
	var out struct {
		AccessToken     string `json:"access_token"`
		IssuedTokenType string `json:"issued_token_type"`
		TokenType       string `json:"token_type"`
	}
	if json.Unmarshal(body, &out) != nil || out.AccessToken == "" || out.IssuedTokenType != accessTokenType || !strings.EqualFold(out.TokenType, "bearer") || out.AccessToken == subjectToken {
		return "", 502, errors.New("token exchange answer outside the profile")
	}
	return out.AccessToken, 200, nil
}
