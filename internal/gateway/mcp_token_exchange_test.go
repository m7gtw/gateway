package gateway

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"
)

// exchangeResource is a small MCP resource server that accepts only a
// token verified by verify, and records the subject it acted for.
func exchangeResource(t *testing.T, verify func(context.Context, string) (string, error)) (*httptest.Server, *atomic.Value) {
	var subject atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sub, err := verify(r.Context(), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if err != nil {
			w.WriteHeader(401)
			return
		}
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		var q struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		json.NewDecoder(r.Body).Decode(&q)
		var result any
		switch q.Method {
		case "notifications/initialized":
			w.WriteHeader(202)
			return
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "tickets", "inputSchema": map[string]any{"type": "object"}}}}
		case "tools/call":
			subject.Store(sub)
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "tickets for " + sub}}}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
	}))
	t.Cleanup(srv.Close)
	return srv, &subject
}

// resourceVerifier accepts what a real resource server would: the
// gateway-issued delegation for audience mcp-resource.
func resourceVerifier(v *oidc.IDTokenVerifier) func(context.Context, string) (string, error) {
	return func(ctx context.Context, raw string) (string, error) {
		tok, err := v.Verify(ctx, raw)
		if err != nil {
			return "", err
		}
		var c struct {
			AZP   string `json:"azp"`
			Scope string `json:"scope"`
		}
		tok.Claims(&c)
		ok := false
		for _, a := range tok.Audience {
			ok = ok || a == "mcp-resource"
		}
		if !ok || c.AZP != "m7gtw" || !strings.Contains(" "+c.Scope+" ", " mcp-tools ") {
			return "", io.EOF
		}
		return tok.Subject, nil
	}
}

func exchangeServer(t *testing.T, issuer, tokenEndpoint, jwks string, rs *httptest.Server, origins ...string) *Server {
	t.Helper()
	db, _ := isolatedPostgresStore(t)
	s := fixture(t)
	c := s.config.Load()
	for _, f := range []string{"mcp_execution", "mcp_token_exchange", "mcp_execution_audit"} {
		c.Features[f] = true
	}
	c.Keys[0].Scopes = []string{"mcp:read", "mcp:execute"}
	c.Keys[0].Team = "platform"
	c.MCP = []config.MCPServer{{ID: "tickets", Name: "Tickets", URL: rs.URL, Transport: "streamable_http"}}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: append([]string{rs.URL}, origins...), AllowLoopbackHTTP: true, Servers: []config.MCPExecutionServer{{ID: "tickets", EndpointURL: rs.URL, Auth: config.MCPAuthTokenExchange,
		TokenExchange: &config.MCPTokenExchange{TokenEndpoint: tokenEndpoint, Issuer: issuer, JWKSURL: jwks, SubjectAudience: "m7gtw", ClientID: "m7gtw", ClientSecretEnv: "TEST_EXCHANGE_SECRET", Audience: "mcp-resource", Scopes: []string{"mcp-tools"}, AllowedKeyIDs: []string{"test"}},
		Tools:         []config.MCPToolGrant{{Name: "tickets", AllowedTeamIDs: []string{"platform"}}}}}}
	if err := c.ValidateMCPExecution(); err != nil {
		t.Fatal(err)
	}
	s.SetStore(db, 0)
	return s
}

func exchangeCall(s *Server, subject string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/v1/mcp/servers/tickets/tools/call", strings.NewReader(`{"name":"tickets","arguments":{}}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	if subject != "" {
		r.Header.Set(subjectTokenHeader, subject)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(mcpExecutionRecorder{w}, r)
	return w
}

func exchangeProblemCode(w *httptest.ResponseRecorder) string {
	var p struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	json.Unmarshal(w.Body.Bytes(), &p)
	return p.Error.Code
}

// fakeExchangeIdP signs subject and exchanged tokens with one RSA key.
type fakeExchangeIdP struct {
	srv                           *httptest.Server
	key                           *rsa.PrivateKey
	calls                         atomic.Int32
	refuse, down, badAZP, sub     atomic.Bool
	wideScope, wideAud, badClient atomic.Bool
}

func newFakeExchangeIdP(t *testing.T) *fakeExchangeIdP {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	f := &fakeExchangeIdP{key: key}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/certs":
			json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Use: "sig", Algorithm: "RS256"}}})
		case "/token":
			f.calls.Add(1)
			if f.down.Load() {
				w.WriteHeader(503)
				return
			}
			r.ParseForm()
			id, secret, _ := r.BasicAuth()
			if f.badClient.Load() {
				w.WriteHeader(401)
				w.Write([]byte(`{"error":"invalid_client"}`))
				return
			}
			if f.refuse.Load() || id != "m7gtw" || secret != os.Getenv("TEST_EXCHANGE_SECRET") || r.Form.Get("grant_type") != tokenExchangeGrant || r.Form.Get("audience") != "mcp-resource" {
				w.WriteHeader(400)
				w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			parts := strings.Split(r.Form.Get("subject_token"), ".")
			payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
			var subject map[string]any
			json.Unmarshal(payload, &subject)
			claims := map[string]any{"iss": f.srv.URL, "sub": subject["sub"], "aud": "mcp-resource", "azp": "m7gtw", "scope": r.Form.Get("scope"), "exp": subject["exp"], "iat": time.Now().Unix()}
			if f.badAZP.Load() {
				claims["azp"] = "agent-app"
			}
			if f.sub.Load() {
				claims["sub"] = "someone-else"
			}
			if f.wideScope.Load() {
				claims["scope"] = r.Form.Get("scope") + " tickets-admin"
			}
			if f.wideAud.Load() {
				claims["aud"] = []string{"mcp-resource", "m7gtw"}
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"access_token": signedJWT(t, key, "k1", "JWT", claims), "issued_token_type": accessTokenType, "token_type": "Bearer", "expires_in": 60})
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeExchangeIdP) subject(t *testing.T, aud any, scope string, ttl time.Duration) string {
	return signedJWT(t, f.key, "k1", "JWT", map[string]any{"iss": f.srv.URL, "sub": "user-alice", "aud": aud, "azp": "agent-app", "scope": scope, "exp": time.Now().Add(ttl).Unix(), "iat": time.Now().Unix()})
}

func TestMCPTokenExchangeDelegationAndConfusedDeputyPostgres(t *testing.T) {
	t.Setenv("TEST_EXCHANGE_SECRET", "synthetic-exchange-secret")
	idp := newFakeExchangeIdP(t)
	keys := &oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{&idp.key.PublicKey}}
	rs, acted := exchangeResource(t, resourceVerifier(oidc.NewVerifier(idp.srv.URL, keys, &oidc.Config{SkipClientIDCheck: true})))
	s := exchangeServer(t, idp.srv.URL, idp.srv.URL+"/token", idp.srv.URL+"/certs", rs, idp.srv.URL)
	good := idp.subject(t, []string{"m7gtw"}, "openid mcp-tools", time.Minute)
	got := exchangeCall(s, good)
	if got.Code != 200 || acted.Load() != "user-alice" || !strings.Contains(got.Body.String(), "tickets for user-alice") {
		t.Fatal(got.Code, got.Body.String())
	}
	rows, _, _ := s.store.ListMCPExecutions(context.Background(), store.MCPExecutionFilter{Operation: "tools/call"}, mcpAuditOpenAfter)
	if len(rows) != 1 || rows[0].CredentialSource != "token_exchange" || rows[0].Subject != "user-alice" || rows[0].SubjectIssuer != idp.srv.URL {
		t.Fatal(rows)
	}
	// Refusals before the authorization server is contacted.
	before := idp.calls.Load()
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	for name, tc := range map[string]struct {
		token, code string
		status      int
	}{
		"missing":      {"", "mcp_subject_token_required", 401},
		"garbage":      {"a.b.c", "mcp_subject_token_invalid", 401},
		"other party":  {idp.subject(t, []string{"agent-app", "mcp-resource"}, "mcp-tools", time.Minute), "mcp_subject_token_invalid", 401},
		"expired":      {idp.subject(t, "m7gtw", "mcp-tools", -time.Minute), "mcp_subject_token_invalid", 401},
		"foreign key":  {signedJWT(t, other, "k1", "JWT", map[string]any{"iss": idp.srv.URL, "sub": "user-alice", "aud": "m7gtw", "scope": "mcp-tools", "exp": time.Now().Add(time.Minute).Unix()}), "mcp_subject_token_invalid", 401},
		"fewer scopes": {idp.subject(t, "m7gtw", "openid", time.Minute), "mcp_subject_scope_insufficient", 403},
		"delegated":    {signedJWT(t, idp.key, "k1", "JWT", map[string]any{"iss": idp.srv.URL, "sub": "user-alice", "aud": "m7gtw", "scope": "mcp-tools", "act": map[string]any{"sub": "other-agent"}, "exp": time.Now().Add(time.Minute).Unix()}), "mcp_subject_token_invalid", 401},
		"id token":     {signedJWT(t, idp.key, "k1", "JWT", map[string]any{"iss": idp.srv.URL, "sub": "user-alice", "aud": "m7gtw", "scope": "mcp-tools", "typ": "ID", "exp": time.Now().Add(time.Minute).Unix()}), "mcp_subject_token_invalid", 401},
	} {
		if got := exchangeCall(s, tc.token); got.Code != tc.status || exchangeProblemCode(got) != tc.code {
			t.Fatal(name, got.Code, got.Body.String())
		}
	}
	if idp.calls.Load() != before {
		t.Fatal("a refused subject reached the authorization server")
	}
	// Only the declared workload keys act for users.
	s.base.MCPExecution.Servers[0].TokenExchange.AllowedKeyIDs = []string{"agent-worker"}
	if got := exchangeCall(s, good); got.Code != 403 || exchangeProblemCode(got) != "mcp_delegation_forbidden" {
		t.Fatal(got.Code, got.Body.String())
	}
	s.base.MCPExecution.Servers[0].TokenExchange.AllowedKeyIDs = []string{"test"}
	// Refused, unavailable and off-profile authorization server answers.
	for name, tc := range map[string]struct {
		set    *atomic.Bool
		code   string
		status int
	}{
		"refused":    {&idp.refuse, "mcp_token_exchange_denied", 403},
		"down":       {&idp.down, "mcp_token_exchange_unavailable", 503},
		"wrong azp":  {&idp.badAZP, "mcp_token_exchange_invalid", 502},
		"other user": {&idp.sub, "mcp_token_exchange_invalid", 502},
		"wide scope": {&idp.wideScope, "mcp_token_exchange_invalid", 502},
		"wide aud":   {&idp.wideAud, "mcp_token_exchange_invalid", 502},
		"bad client": {&idp.badClient, "mcp_token_exchange_misconfigured", 503},
	} {
		tc.set.Store(true)
		acted.Store("")
		got := exchangeCall(s, good)
		tc.set.Store(false)
		if got.Code != tc.status || exchangeProblemCode(got) != tc.code || acted.Load() != "" {
			t.Fatal(name, got.Code, got.Body.String())
		}
	}
	// The subject token never reaches the resource server or the logs.
	if strings.Contains(got.Body.String(), good) {
		t.Fatal("token echoed")
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["mcp_token_exchange"] = false })
	if got := exchangeCall(s, good); got.Code != 503 || exchangeProblemCode(got) != "mcp_token_exchange_disabled" {
		t.Fatal("flag off", got.Code)
	}
}

// TestMCPTokenExchangeKeycloak runs the delegation against a real Keycloak
// realm configured by testdata/keycloak_exchange_realm.py when
// GATEWAY_EXCHANGE_KEYCLOAK names its base URL (skipped otherwise).
func TestMCPTokenExchangeKeycloak(t *testing.T) {
	base := os.Getenv("GATEWAY_EXCHANGE_KEYCLOAK")
	if base == "" {
		t.Skip("set GATEWAY_EXCHANGE_KEYCLOAK to a Keycloak configured by testdata/keycloak_exchange_realm.py")
	}
	t.Setenv("TEST_EXCHANGE_SECRET", "cc-exchange-gateway-secret")
	issuer := base + "/realms/exchange"
	tokenEndpoint := issuer + "/protocol/openid-connect/token"
	jwks := issuer + "/protocol/openid-connect/certs"
	ctx := context.Background()
	rsVerifier := oidc.NewVerifier(issuer, oidc.NewRemoteKeySet(ctx, jwks), &oidc.Config{SkipClientIDCheck: true})
	rs, acted := exchangeResource(t, resourceVerifier(rsVerifier))
	s := exchangeServer(t, issuer, tokenEndpoint, jwks, rs, base)
	form := func(endpoint string, values url.Values, user, pass string) map[string]any {
		req, _ := http.NewRequest("POST", endpoint, strings.NewReader(values.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if user != "" {
			req.SetBasicAuth(user, pass)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		return out
	}
	userToken := func(client, scope string) string {
		out := form(tokenEndpoint, url.Values{"grant_type": {"password"}, "client_id": {client}, "username": {"alice"}, "password": {"cc-exchange-alice"}, "scope": {scope}}, "", "")
		tok, _ := out["access_token"].(string)
		if tok == "" {
			t.Fatal("no user token", out)
		}
		return tok
	}
	good := userToken("agent-app", "openid mcp-tools")
	got := exchangeCall(s, good)
	if got.Code != 200 || acted.Load() == "" {
		t.Fatal(got.Code, got.Body.String())
	}
	sub := acted.Load().(string)
	t.Logf("Keycloak exchange acted for subject %s", sub)
	// A token another client obtained (not issued for the gateway).
	if got := exchangeCall(s, userToken("other-app", "openid mcp-tools")); got.Code != 401 || exchangeProblemCode(got) != "mcp_subject_token_invalid" {
		t.Fatal("other party", got.Code, got.Body.String())
	}
	// A subject without the server's scope.
	if got := exchangeCall(s, userToken("agent-app", "openid")); got.Code != 403 || exchangeProblemCode(got) != "mcp_subject_scope_insufficient" {
		t.Fatal("fewer scopes", got.Code, got.Body.String())
	}
	admin := form(base+"/realms/master/protocol/openid-connect/token", url.Values{"grant_type": {"password"}, "client_id": {"admin-cli"}, "username": {"admin"}, "password": {"cc-exchange-admin"}}, "", "")["access_token"].(string)
	adminCall := func(method, path string, body any) []byte {
		raw, _ := json.Marshal(body)
		var rd io.Reader
		if body != nil {
			rd = strings.NewReader(string(raw))
		}
		req, _ := http.NewRequest(method, base+"/admin/realms/exchange"+path, rd)
		req.Header.Set("Authorization", "Bearer "+admin)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		if resp.StatusCode >= 300 {
			t.Fatal(method, path, resp.StatusCode, string(out))
		}
		return out
	}
	var clients []struct {
		ID string `json:"id"`
	}
	json.Unmarshal(adminCall("GET", "/clients?clientId=m7gtw", nil), &clients)
	// Rotation: a rotated client secret stops the exchange until the
	// gateway's secret is rotated too.
	var rotated struct {
		Value string `json:"value"`
	}
	json.Unmarshal(adminCall("POST", "/clients/"+clients[0].ID+"/client-secret", nil), &rotated)
	t.Cleanup(func() {
		adminCall("PUT", "/clients/"+clients[0].ID, map[string]any{"secret": "cc-exchange-gateway-secret"})
	})
	if got := exchangeCall(s, good); got.Code != 503 || exchangeProblemCode(got) != "mcp_token_exchange_misconfigured" {
		t.Fatal("old secret after rotation", got.Code, got.Body.String())
	}
	t.Setenv("TEST_EXCHANGE_SECRET", rotated.Value)
	if got := exchangeCall(s, good); got.Code != 200 {
		t.Fatal("rotated secret", got.Code, got.Body.String())
	}
	fresh := userToken("agent-app", "openid mcp-tools")
	// Revocation: a disabled user can no longer be acted for.
	var users []struct {
		ID string `json:"id"`
	}
	json.Unmarshal(adminCall("GET", "/users?username=alice&exact=true", nil), &users)
	adminCall("PUT", "/users/"+users[0].ID, map[string]any{"enabled": false})
	t.Cleanup(func() { adminCall("PUT", "/users/"+users[0].ID, map[string]any{"enabled": true}) })
	acted.Store("")
	if got := exchangeCall(s, good); got.Code != 403 || acted.Load() != "" {
		t.Fatal("disabled user acted for", got.Code, got.Body.String())
	}
	// Unavailable broker: nothing is sent, no fallback.
	s.base.MCPExecution.Servers[0].TokenExchange.TokenEndpoint = "http://127.0.0.1:1/token"
	s.base.MCPExecution.AllowedOrigins = append(s.base.MCPExecution.AllowedOrigins, "http://127.0.0.1:1")
	if got := exchangeCall(s, fresh); got.Code != 503 || exchangeProblemCode(got) != "mcp_token_exchange_unavailable" {
		t.Fatal("unavailable broker", got.Code, got.Body.String())
	}
}
