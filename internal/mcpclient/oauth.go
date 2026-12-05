package mcpclient

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
)

// OAuth client for per-user MCP authorization (MCP spec
// 2025-11-25). Every request goes through the guarded client, so metadata
// documents can only point at origins the operator already trusts in
// mcp_execution.allowed_origins; redirects are never followed.

var (
	ErrOAuthMetadata = errors.New("OAuth metadata unavailable or invalid")
	ErrNoS256        = errors.New("authorization server does not advertise PKCE S256")
	ErrOAuthGrant    = errors.New("authorization server refused the grant")
	// ErrOAuthInvalidGrant is the token endpoint answering 400/401 (RFC 6749
	// section 5.2: invalid_grant, invalid_client, ...): the grant or client
	// is no longer usable and only a new authorization fixes it.
	ErrOAuthInvalidGrant = fmt.Errorf("%w: grant or client rejected by the token endpoint", ErrOAuthGrant)
	// ErrOAuthUnavailable is everything else the token endpoint can do wrong:
	// network failure, timeout, 5xx, 429, or a malformed success. The grant
	// may still be valid, so callers must keep it and retry later.
	ErrOAuthUnavailable = errors.New("token endpoint unavailable or returned an invalid response")
)

type ProtectedResource struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
}

type AuthServer struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	RegistrationEndpoint  string   `json:"registration_endpoint"`
	RevocationEndpoint    string   `json:"revocation_endpoint"`
	CodeChallengeMethods  []string `json:"code_challenge_methods_supported"`
	ScopesSupported       []string `json:"scopes_supported"`
	// IssParameter is RFC 9207 authorization_response_iss_parameter_supported:
	// the authorization response then must carry iss.
	IssParameter bool `json:"authorization_response_iss_parameter_supported"`
	// ClientIDMetadataDocument is client_id_metadata_document_supported:
	// the server accepts an https URL of a client metadata document as
	// client_id (MCP authorization, the preferred client identification).
	ClientIDMetadataDocument bool `json:"client_id_metadata_document_supported"`
}

// ValidResponseIssuer applies RFC 9207 to an authorization response (MCP
// 2026-07-28, SEP-2468): a present iss must equal the issuer recorded for
// the flow, and it must be present when the server advertises it. It guards
// against authorization server mix-up before the code is redeemed.
func ValidResponseIssuer(as AuthServer, recorded, iss string) bool {
	if iss == "" {
		return !as.IssParameter
	}
	return iss == recorded
}

type OAuthClient struct{ ID, Secret string }

type Token struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
}

func origin(u *url.URL) string { return u.Scheme + "://" + u.Host }

// send performs one guarded request and returns the bounded body.
func (p NetworkPolicy) send(ctx context.Context, req *http.Request) (int, string, []byte, error) {
	client, err := NewHTTPClient(origin(req.URL), p)
	if err != nil {
		return 0, "", nil, err
	}
	req = req.WithContext(ctx)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req) // #nosec G704 -- client from NewHTTPClient enforces the MCP network policy (SSRF guard)
	if err != nil {
		return 0, "", nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10+1))
	if err != nil || len(raw) > 64<<10 {
		return resp.StatusCode, "", nil, ErrOAuthMetadata
	}
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return resp.StatusCode, media, raw, nil
}

func (p NetworkPolicy) do(ctx context.Context, req *http.Request, dst any) (int, error) {
	status, media, raw, err := p.send(ctx, req)
	if err != nil {
		return status, err
	}
	if dst == nil || status/100 != 2 {
		return status, nil
	}
	if media != "application/json" {
		return status, ErrOAuthMetadata
	}
	if json.Unmarshal(raw, dst) != nil {
		return status, ErrOAuthMetadata
	}
	return status, nil
}

func (p NetworkPolicy) getJSON(ctx context.Context, raw string, dst any) bool {
	req, err := http.NewRequest(http.MethodGet, raw, nil)
	if err != nil {
		return false
	}
	status, err := p.do(ctx, req, dst)
	return err == nil && status == http.StatusOK
}

// canonicalResource is the MCP server URI the token must be bound to (RFC
// 8707): scheme and host lowercased, no fragment, no trailing slash.
func canonicalResource(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	u.Scheme, u.Host, u.Fragment = strings.ToLower(u.Scheme), strings.ToLower(u.Host), ""
	return strings.TrimSuffix(u.String(), "/")
}

func CanonicalResource(endpoint string) string { return canonicalResource(endpoint) }

// DiscoverProtectedResource reads RFC 9728 metadata, trying the path-aware
// well-known first and then the root, and checks it describes this server.
func DiscoverProtectedResource(ctx context.Context, endpoint string, p NetworkPolicy) (ProtectedResource, error) {
	var pr ProtectedResource
	u, err := url.Parse(endpoint)
	if err != nil {
		return pr, ErrOAuthMetadata
	}
	candidates := []string{}
	if path := strings.TrimSuffix(u.EscapedPath(), "/"); path != "" {
		candidates = append(candidates, origin(u)+"/.well-known/oauth-protected-resource"+path)
	}
	candidates = append(candidates, origin(u)+"/.well-known/oauth-protected-resource")
	for _, c := range candidates {
		pr = ProtectedResource{}
		if !p.getJSON(ctx, c, &pr) {
			continue
		}
		if canonicalResource(pr.Resource) != canonicalResource(endpoint) || len(pr.AuthorizationServers) == 0 {
			return pr, ErrOAuthMetadata
		}
		return pr, nil
	}
	return pr, ErrOAuthMetadata
}

// DiscoverAuthServer follows the MCP order: RFC 8414 then OIDC discovery,
// with path insertion for issuers that have a path. The issuer must match
// exactly and S256 must be advertised, otherwise the flow is refused.
func DiscoverAuthServer(ctx context.Context, issuer string, p NetworkPolicy) (AuthServer, error) {
	var as AuthServer
	u, err := url.Parse(issuer)
	if err != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return as, ErrOAuthMetadata
	}
	path := strings.TrimSuffix(u.EscapedPath(), "/")
	var candidates []string
	if path != "" {
		candidates = []string{origin(u) + "/.well-known/oauth-authorization-server" + path, origin(u) + "/.well-known/openid-configuration" + path, origin(u) + path + "/.well-known/openid-configuration"}
	} else {
		candidates = []string{origin(u) + "/.well-known/oauth-authorization-server", origin(u) + "/.well-known/openid-configuration"}
	}
	for _, c := range candidates {
		as = AuthServer{}
		if !p.getJSON(ctx, c, &as) {
			continue
		}
		if as.Issuer != issuer || as.AuthorizationEndpoint == "" || as.TokenEndpoint == "" {
			return as, ErrOAuthMetadata
		}
		for _, m := range as.CodeChallengeMethods {
			if m == "S256" {
				return as, nil
			}
		}
		return as, ErrNoS256
	}
	return as, ErrOAuthMetadata
}

// NewPKCE returns a 43-character verifier and its S256 challenge.
func NewPKCE() (verifier, challenge string) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	verifier = base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

// AuthorizeURL builds the authorization request; resource is omitted only
// when the server is configured to opt out.
func AuthorizeURL(as AuthServer, client OAuthClient, redirect, state, challenge, resource string, scopes []string) (string, error) {
	u, err := url.Parse(as.AuthorizationEndpoint)
	if err != nil || u.Host == "" {
		return "", ErrOAuthMetadata
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", client.ID)
	q.Set("redirect_uri", redirect)
	q.Set("state", state)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	if resource != "" {
		q.Set("resource", resource)
	}
	if len(scopes) > 0 {
		q.Set("scope", strings.Join(scopes, " "))
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// ClientIdentity is what the gateway tells an authorization server about
// itself: client_name, and client_uri and logo_uri when set.
type ClientIdentity struct{ Name, URI, LogoURI string }

// ClientMetadataDocument is the OAuth Client ID Metadata Document
// (draft-ietf-oauth-client-id-metadata-document) of a public client whose
// client_id is the document's own https URL. The fields are in a fixed
// order and the encoding is deterministic, so the same configuration always
// serves the same bytes. It never carries a secret: the client
// authenticates with PKCE only (token_endpoint_auth_method none).
type ClientMetadataDocument struct {
	ClientID                string   `json:"client_id"`
	ClientName              string   `json:"client_name"`
	ClientURI               string   `json:"client_uri,omitempty"`
	LogoURI                 string   `json:"logo_uri,omitempty"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	ApplicationType         string   `json:"application_type"`
}

// MetadataDocument returns the document for clientID and its bytes.
func MetadataDocument(clientID, redirect string, id ClientIdentity) []byte {
	raw, _ := json.Marshal(ClientMetadataDocument{ClientID: clientID, ClientName: id.Name, ClientURI: id.URI, LogoURI: id.LogoURI, RedirectURIs: []string{redirect},
		GrantTypes: []string{"authorization_code", "refresh_token"}, ResponseTypes: []string{"code"}, TokenEndpointAuthMethod: "none", ApplicationType: "web"})
	return raw
}

// Register performs RFC 7591 dynamic registration with the gateway's fixed
// redirect, used when no client is pre-registered in YAML and the server
// does not accept the client metadata document.
func Register(ctx context.Context, as AuthServer, redirect string, id ClientIdentity, p NetworkPolicy) (OAuthClient, error) {
	if as.RegistrationEndpoint == "" {
		return OAuthClient{}, ErrOAuthMetadata
	}
	metadata := map[string]any{"client_name": id.Name, "redirect_uris": []string{redirect}, "grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}, "token_endpoint_auth_method": "client_secret_basic",
		// The redirect is the console's https callback (MCP 2026-07-28,
		// SEP-837: name the application type to avoid OpenID Connect
		// redirect URI conflicts).
		"application_type": "web"}
	if id.URI != "" {
		metadata["client_uri"] = id.URI
	}
	if id.LogoURI != "" {
		metadata["logo_uri"] = id.LogoURI
	}
	body, _ := json.Marshal(metadata)
	req, err := http.NewRequest(http.MethodPost, as.RegistrationEndpoint, strings.NewReader(string(body)))
	if err != nil {
		return OAuthClient{}, ErrOAuthMetadata
	}
	req.Header.Set("Content-Type", "application/json")
	var out struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	status, err := p.do(ctx, req, &out)
	if err != nil || status/100 != 2 || out.ClientID == "" {
		return OAuthClient{}, ErrOAuthGrant
	}
	return OAuthClient{ID: out.ClientID, Secret: out.ClientSecret}, nil
}

func (p NetworkPolicy) tokenRequest(ctx context.Context, as AuthServer, client OAuthClient, form url.Values) (Token, error) {
	form.Set("client_id", client.ID)
	req, err := http.NewRequest(http.MethodPost, as.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, ErrOAuthMetadata
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if client.Secret != "" {
		req.SetBasicAuth(url.QueryEscape(client.ID), url.QueryEscape(client.Secret))
	}
	status, media, raw, err := p.send(ctx, req)
	if err != nil {
		return Token{}, fmt.Errorf("%w: %w", ErrOAuthUnavailable, err)
	}
	if status == http.StatusBadRequest || status == http.StatusUnauthorized {
		// RFC 6749 errors are final for this grant, except the two codes a
		// server uses to ask the client to come back later.
		var e struct {
			Error string `json:"error"`
		}
		if media == "application/json" && json.Unmarshal(raw, &e) == nil && (e.Error == "temporarily_unavailable" || e.Error == "slow_down") {
			return Token{}, fmt.Errorf("%w: %s", ErrOAuthUnavailable, e.Error)
		}
		return Token{}, ErrOAuthInvalidGrant
	}
	if status != http.StatusOK {
		return Token{}, fmt.Errorf("%w: status %d", ErrOAuthUnavailable, status)
	}
	var t Token
	if media != "application/json" || json.Unmarshal(raw, &t) != nil || t.AccessToken == "" || !strings.EqualFold(t.TokenType, "bearer") || strings.ContainsAny(t.AccessToken, "\r\n") {
		return Token{}, fmt.Errorf("%w: malformed token response", ErrOAuthUnavailable)
	}
	return t, nil
}

func ExchangeCode(ctx context.Context, as AuthServer, client OAuthClient, code, verifier, redirect, resource string, p NetworkPolicy) (Token, error) {
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}, "code_verifier": {verifier}}
	if resource != "" {
		form.Set("resource", resource)
	}
	return p.tokenRequest(ctx, as, client, form)
}

func Refresh(ctx context.Context, as AuthServer, client OAuthClient, refresh, resource string, p NetworkPolicy) (Token, error) {
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}}
	if resource != "" {
		form.Set("resource", resource)
	}
	return p.tokenRequest(ctx, as, client, form)
}

// Revoke calls RFC 7009 when the server publishes it; disconnecting must end
// the grant at the provider, not only forget it locally.
func Revoke(ctx context.Context, as AuthServer, client OAuthClient, token, hint string, p NetworkPolicy) error {
	if as.RevocationEndpoint == "" || token == "" {
		return nil
	}
	form := url.Values{"token": {token}, "token_type_hint": {hint}, "client_id": {client.ID}}
	req, err := http.NewRequest(http.MethodPost, as.RevocationEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return ErrOAuthMetadata
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if client.Secret != "" {
		req.SetBasicAuth(url.QueryEscape(client.ID), url.QueryEscape(client.Secret))
	}
	status, err := p.do(ctx, req, nil)
	if err != nil || status != http.StatusOK {
		return ErrOAuthGrant
	}
	return nil
}
