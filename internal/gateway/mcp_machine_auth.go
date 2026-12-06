package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/mcpclient"
)

// Machine identities toward upstream MCP servers: auth
// client_credentials mints one bearer per server with the OAuth 2.0 client
// credentials grant and shares it among the callers the grants admit; auth
// aws_sigv4 signs each request with the gateway's AWS identity. Either is a
// boot-configured identity of the gateway, recorded as "boot" in the
// execution trail.

const (
	// clientTokenMargin renews a token this long before it expires.
	clientTokenMargin = time.Minute
	// clientTokenDefaultLife is assumed when the answer has no expires_in.
	clientTokenDefaultLife = 5 * time.Minute
	// clientTokenMaxLife caps how long a token is reused.
	clientTokenMaxLife = 24 * time.Hour
	// A refused client backs off from clientRefusalFirst, doubling up to
	// clientRefusalMax, so a wrong secret does not hammer the server.
	clientRefusalFirst = 30 * time.Second
	clientRefusalMax   = 10 * time.Minute
	// clientUnavailableWait spaces token requests after an unreachable or
	// failing endpoint, so callers queued behind one failure do not each
	// wait for their own timeout.
	clientUnavailableWait = 5 * time.Second
)

type mcpClientToken struct {
	mu       sync.Mutex
	token    string
	expires  time.Time
	refusals int
	until    time.Time
	// refused says whether the wait in until follows a refusal or an
	// unavailable endpoint.
	refused bool
}

var (
	errClientRefused     = errors.New("authorization server refused the gateway's client credentials")
	errClientUnavailable = errors.New("token endpoint unavailable")
)

func (s *Server) mcpClientTokenKey(trust *config.MCPExecutionServer) string {
	cc := trust.ClientCredentials
	return trust.ID + "\x00" + cc.TokenEndpoint + "\x00" + cc.ClientID + "\x00" + cc.ClientSecretEnv + "\x00" + strings.Join(cc.Scopes, " ") + "\x00" + cc.Resource + "\x00" + cc.Audience + "\x00" + cc.ClientAuth
}

// forgetMCPClientToken drops a cached token the MCP server refused (revoked
// before it expired), so the next call mints a new one.
func (s *Server) forgetMCPClientToken(trust *config.MCPExecutionServer, token string) {
	if trust.ClientCredentials == nil || token == "" {
		return
	}
	if v, ok := s.mcpClientTokens.Load(s.mcpClientTokenKey(trust)); ok {
		entry := v.(*mcpClientToken)
		entry.mu.Lock()
		if entry.token == token {
			entry.token = ""
		}
		entry.mu.Unlock()
	}
}

func (s *Server) mcpNow() time.Time {
	if s.mcpClock != nil {
		return s.mcpClock()
	}
	return time.Now()
}

// mcpClientCredential returns the server's shared bearer, minting it when
// none is cached or it is about to expire. Concurrent callers of one server
// wait for a single token request.
func (s *Server) mcpClientCredential(ctx context.Context, w http.ResponseWriter, r *http.Request, trust *config.MCPExecutionServer) (string, bool) {
	if !s.current(r).Features["mcp_client_credentials"] || trust.ClientCredentials == nil {
		// gateway:problem-policy client-credentials execution is disabled by the operator
		problem(w, 503, "mcp_client_credentials_disabled", "This MCP server authenticates with OAuth client credentials, which are disabled")
		return "", false
	}
	token, err := s.mcpClientToken(ctx, trust)
	switch {
	case errors.Is(err, errClientRefused):
		s.failAs(w, r, "mcp_client_credentials_failed", 503, "mcp_client_credentials_refused", "The authorization server refused the gateway's client credentials; the call was not sent", err)
		return "", false
	case err != nil:
		s.failAs(w, r, "mcp_client_credentials_failed", 503, "mcp_client_credentials_unavailable", "The authorization server is unavailable; the call was not sent", err)
		return "", false
	}
	return token, true
}

func (s *Server) mcpClientToken(ctx context.Context, trust *config.MCPExecutionServer) (string, error) {
	cc := trust.ClientCredentials
	v, _ := s.mcpClientTokens.LoadOrStore(s.mcpClientTokenKey(trust), &mcpClientToken{})
	entry := v.(*mcpClientToken)
	entry.mu.Lock()
	defer entry.mu.Unlock()
	now := s.mcpNow()
	if entry.token != "" && now.Add(clientTokenMargin).Before(entry.expires) {
		return entry.token, nil
	}
	if now.Before(entry.until) {
		if entry.refused {
			return "", errClientRefused
		}
		return "", errClientUnavailable
	}
	x := s.base.MCPExecution
	policy := mcpclient.NetworkPolicy{AllowedOrigins: x.AllowedOrigins, AllowedPrivateCIDRs: x.AllowedPrivateCIDRs, AllowLoopbackHTTP: x.AllowLoopbackHTTP}
	// The token serves every queued caller: one caller leaving must not
	// cancel the request the others wait for.
	// timeout-policy:outbound the client credentials grant at the MCP server's token endpoint
	tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	token, life, err := requestClientToken(tctx, cc, policy)
	if errors.Is(err, errClientRefused) {
		wait := clientRefusalFirst << min(entry.refusals, 5)
		entry.refusals++
		entry.until, entry.refused = now.Add(min(wait, clientRefusalMax)), true
		entry.token = ""
		return "", err
	}
	if err != nil {
		entry.until, entry.refused = s.mcpNow().Add(clientUnavailableWait), false
		return "", err
	}
	entry.token, entry.expires, entry.refusals, entry.until, entry.refused = token, now.Add(life), 0, time.Time{}, false
	return token, nil
}

func requestClientToken(ctx context.Context, cc *config.MCPClientCredentials, policy mcpclient.NetworkPolicy) (string, time.Duration, error) {
	client, err := mcpclient.NewHTTPClient(cc.TokenEndpoint, policy)
	if err != nil {
		return "", 0, err
	}
	// timeout-policy:outbound the HTTP client of the client credentials grant at the token endpoint
	client.Timeout = 10 * time.Second
	defer client.CloseIdleConnections()
	secret := config.Secret(cc.ClientSecretEnv)
	if secret == "" {
		return "", 0, errors.New("client secret is not set")
	}
	form := url.Values{"grant_type": {"client_credentials"}}
	if len(cc.Scopes) > 0 {
		form.Set("scope", strings.Join(cc.Scopes, " "))
	}
	if cc.Resource != "" {
		form.Set("resource", cc.Resource)
	}
	if cc.Audience != "" {
		form.Set("audience", cc.Audience)
	}
	post := cc.ClientAuth == "client_secret_post"
	if post {
		form.Set("client_id", cc.ClientID)
		form.Set("client_secret", secret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cc.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if !post {
		req.SetBasicAuth(url.QueryEscape(cc.ClientID), url.QueryEscape(secret))
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, errors.New("token endpoint unreachable")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", 0, errors.New("token endpoint answer unreadable")
	}
	switch {
	case resp.StatusCode == 400 || resp.StatusCode == 401 || resp.StatusCode == 403:
		return "", 0, errClientRefused
	case resp.StatusCode != 200:
		return "", 0, errors.New("unexpected token endpoint status")
	}
	var out struct {
		AccessToken string          `json:"access_token"`
		TokenType   string          `json:"token_type"`
		ExpiresIn   json.RawMessage `json:"expires_in"`
	}
	if json.Unmarshal(body, &out) != nil || out.AccessToken == "" || len(out.AccessToken) > 8192 || strings.ContainsAny(out.AccessToken, "\r\n ") || !strings.EqualFold(out.TokenType, "bearer") || out.AccessToken == secret {
		return "", 0, errors.New("token endpoint answer outside the client credentials profile")
	}
	life := clientTokenDefaultLife
	var seconds float64
	if len(out.ExpiresIn) > 0 && json.Unmarshal(bytes.Trim(out.ExpiresIn, `"`), &seconds) == nil && seconds > 0 {
		life = time.Duration(min(seconds, clientTokenMaxLife.Seconds())) * time.Second
	}
	return out.AccessToken, life, nil
}

// mcpSigV4Transport signs every request to an aws_sigv4 server. The
// credentials come from one cached source per server and identity.
type mcpSigV4Transport struct {
	base    http.RoundTripper
	src     cloudauth.AWSSource
	region  string
	service string
	now     func() time.Time
}

func (t *mcpSigV4Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil && req.Body != http.NoBody {
		if req.GetBody == nil {
			return nil, errors.New("aws_sigv4: request body cannot be read twice")
		}
		rc, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		body, err = io.ReadAll(io.LimitReader(rc, 1<<20+1))
		rc.Close()
		if err != nil {
			return nil, err
		}
		if len(body) > 1<<20 {
			// Never sign a cut body.
			return nil, errors.New("aws_sigv4: request body too large to sign")
		}
	}
	creds, err := t.src.Credentials(req.Context())
	if err != nil {
		return nil, errors.New("aws_sigv4: AWS credentials unavailable")
	}
	signed := req.Clone(req.Context())
	signed.Body = io.NopCloser(bytes.NewReader(body))
	signed.ContentLength = int64(len(body))
	signed.Header.Del("Authorization")
	cloudauth.SignV4(signed, body, creds, t.region, t.service, t.now())
	return t.base.RoundTrip(signed)
}

// mcpSigV4Client wraps client's transport with SigV4 for trust.
func (s *Server) mcpSigV4Client(features map[string]bool, client *http.Client, trust *config.MCPExecutionServer) error {
	if !features["mcp_aws_sigv4"] || trust.AWSSigV4 == nil {
		return errors.New("mcp_aws_sigv4 is disabled")
	}
	a := trust.AWSSigV4
	key := trust.ID + "\x00" + a.Region + "\x00" + a.Credential + "\x00" + a.Profile
	src, ok := s.mcpAWSSources.Load(key)
	if !ok {
		src, _ = s.mcpAWSSources.LoadOrStore(key, cloudauth.NewAWS(a.Credential, a.Region, a.Profile, s.mcpAWSEnv))
	}
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	client.Transport = &mcpSigV4Transport{base: base, src: src.(cloudauth.AWSSource), region: a.Region, service: a.EffectiveService(), now: s.mcpNow}
	return nil
}
