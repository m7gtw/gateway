package gateway

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

type jwtFixture struct {
	rotationFixture
	private *ecdsa.PrivateKey
	kid     string
	key     issuedRotationKey
	mu      sync.Mutex
	jwks    []jose.JSONWebKey
	offline bool
	fetches atomic.Int32
}

func newJWTFixture(t *testing.T) *jwtFixture {
	t.Helper()
	f := &jwtFixture{rotationFixture: newRotationFixture(t), kid: "key-one"}
	var err error
	f.private, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f.jwks = []jose.JSONWebKey{{Key: &f.private.PublicKey, KeyID: f.kid, Use: "sig", Algorithm: "ES256"}}
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.fetches.Add(1)
		if r.Header.Get("Authorization") != "" {
			t.Error("client credential sent to JWKS")
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.offline {
			w.WriteHeader(503)
			return
		}
		w.Header().Set("Content-Type", "application/jwk-set+json")
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: f.jwks})
	}))
	t.Cleanup(jwks.Close)
	c := f.server.base
	c.Features["jwt_inference"] = true
	c.JWTAuth = &config.JWTAuthConfig{IssuerURL: "https://issuer.example", Audience: "m7gtw-inference", JWKSURL: jwks.URL + "/jwks", Algorithms: []string{"ES256", "RS256"}, AllowedOrigins: []string{jwks.URL}, AllowLoopbackHTTP: true, MaxTTLSeconds: 900, ClockSkewSeconds: 0}
	f.server.config.Store(c)
	if err = f.server.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.server.jwtAuth = newJWTAuthenticator(f.server.config.Load())
	f.key = f.issue(t, "service_account", "platform")
	return f
}
func (f *jwtFixture) token(t *testing.T, subject string, change func(map[string]any)) string {
	t.Helper()
	claims := map[string]any{"iss": f.server.base.JWTAuth.IssuerURL, "aud": f.server.base.JWTAuth.Audience, "sub": subject, "iat": time.Now().Unix(), "nbf": time.Now().Add(-time.Second).Unix(), "exp": time.Now().Add(2 * time.Minute).Unix(), "roles": []string{"admin"}, "scope": "mcp:execute route:*"}
	if change != nil {
		change(claims)
	}
	return signedJWT(t, f.private, f.kid, "at+jwt", claims)
}
func signedJWT(t *testing.T, key any, kid, typ string, claims any) string {
	t.Helper()
	algorithm := jose.ES256
	if _, ok := key.(*rsa.PrivateKey); ok {
		algorithm = jose.RS256
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: algorithm, Key: key}, (&jose.SignerOptions{}).WithType(jose.ContentType(typ)).WithHeader("kid", kid))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signer.Sign(raw)
	if err != nil {
		t.Fatal(err)
	}
	token, err := signed.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return token
}
func (f *jwtFixture) binding(t *testing.T, subject string, version int64, disabled bool) *httptest.ResponseRecorder {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"subject": subject, "key_id": f.key.Key.ID, "disabled": disabled, "version": version, "trust_fingerprint": f.server.base.JWTAuth.TrustFingerprint()})
	return adminProviderRequest(f.server, "PUT", "/api/v1/admin/jwt-bindings", f.cookie, f.csrf, string(raw))
}

func TestJWTInferenceBoundIdentityLifecycleWithPostgres(t *testing.T) {
	f := newJWTFixture(t)
	token := f.token(t, "service-a", nil)
	if got := call(f.server, "GET", "/v1/models", token, ""); got.Code != 401 {
		t.Fatalf("unbound=%d", got.Code)
	}
	if got := f.binding(t, "service-a", 0, false); got.Code != 204 {
		t.Fatalf("bind=%d %s", got.Code, got.Body.String())
	}
	for range 2 {
		if got := call(f.server, "GET", "/v1/models", token, ""); got.Code != 200 {
			t.Fatalf("valid=%d %s", got.Code, got.Body.String())
		}
	}
	if f.fetches.Load() != 1 {
		t.Fatalf("JWKS fetches=%d", f.fetches.Load())
	}
	// Claims with admin/route/MCP privileges do not modify identity scopes.
	if got := call(f.server, "GET", "/v1/mcp/servers", token, ""); got.Code != 403 {
		t.Fatalf("claim granted MCP scope=%d", got.Code)
	}
	if got := adminGet(f.server, "/api/v1/admin/jwt-bindings", token); got.Code != 401 {
		t.Fatal("access token became console session")
	}
	if got := f.binding(t, "service-a", 1, true); got.Code != 204 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := call(f.server, "GET", "/v1/models", token, ""); got.Code != 401 {
		t.Fatal("disabled binding cached")
	}
	if got := f.binding(t, "service-a", 2, false); got.Code != 204 {
		t.Fatal(got.Code, got.Body.String())
	}
	conn, err := pgx.Connect(context.Background(), f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err = conn.Exec(context.Background(), `UPDATE gateway_managed_keys SET scopes=ARRAY['route:chat']::text[] WHERE id=$1`, f.key.Key.ID); err != nil {
		t.Fatal(err)
	}
	if got := call(f.server, "GET", "/v1/models", token, ""); got.Code != 403 {
		t.Fatal("identity scopes cached or claims granted route")
	}
	if _, err = conn.Exec(context.Background(), `UPDATE gateway_managed_keys SET scopes=ARRAY['route:*']::text[] WHERE id=$1`, f.key.Key.ID); err != nil {
		t.Fatal(err)
	}
	if got := call(f.server, "GET", "/v1/mcp/servers", token, ""); got.Code != 403 {
		t.Fatal("route wildcard became MCP permission")
	}
	if err = f.db.RevokeManagedKey(context.Background(), f.key.Key.ID, "jwt-revoke"); err != nil {
		t.Fatal(err)
	}
	if got := call(f.server, "GET", "/v1/models", token, ""); got.Code != 401 {
		t.Fatal("revoked identity remained authenticated")
	}
	if got := f.binding(t, "another", 0, false); got.Code != 404 {
		t.Fatal("new binding activated a revoked identity")
	}
}

func TestJWTInferenceClaimAndSignatureRejectionsWithPostgres(t *testing.T) {
	f := newJWTFixture(t)
	if got := f.binding(t, "service-a", 0, false); got.Code != 204 {
		t.Fatal(got.Code)
	}
	for name, change := range map[string]func(map[string]any){
		"issuer": func(c map[string]any) { c["iss"] = "https://attacker.example" }, "audience": func(c map[string]any) { c["aud"] = "console-client" }, "mixed-audience": func(c map[string]any) { c["aud"] = []string{"m7gtw-inference", "console-client"} }, "missing-sub": func(c map[string]any) { delete(c, "sub") }, "expired": func(c map[string]any) { c["exp"] = time.Now().Add(-time.Second).Unix() }, "not-yet-valid": func(c map[string]any) { c["nbf"] = time.Now().Add(time.Minute).Unix() }, "future-iat": func(c map[string]any) { c["iat"] = time.Now().Add(time.Minute).Unix() }, "long-ttl": func(c map[string]any) { c["exp"] = time.Now().Add(time.Hour).Unix() }, "missing-nbf": func(c map[string]any) { delete(c, "nbf") }, "fractional-exp": func(c map[string]any) { c["exp"] = float64(time.Now().Add(time.Minute).Unix()) + 0.5 },
	} {
		t.Run(name, func(t *testing.T) {
			if got := call(f.server, "GET", "/v1/models", f.token(t, "service-a", change), ""); got.Code != 401 {
				t.Fatalf("invalid claim=%d %s", got.Code, got.Body.String())
			}
		})
	}
	valid := f.token(t, "service-a", nil)
	parts := strings.Split(valid, ".")
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"ES256","kid":"key-one","typ":"JWT"}`))
	for _, token := range []string{header + "." + parts[1] + "." + parts[2], strings.Repeat("a", 17000) + ".e.e", parts[0] + "." + parts[1] + ".AA"} {
		if got := call(f.server, "GET", "/v1/models", token, ""); got.Code != 401 {
			t.Fatal("invalid JWT header/signature accepted", got.Code)
		}
	}
	if got := call(f.server, "GET", "/v1/models", valid, ""); got.Code != 200 {
		t.Fatal("valid baseline failed")
	}
	before := f.fetches.Load()
	wrong, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	claimsRaw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims map[string]any
	_ = json.Unmarshal(claimsRaw, &claims)
	if got := call(f.server, "GET", "/v1/models", signedJWT(t, wrong, f.kid, "at+jwt", claims), ""); got.Code != 401 || f.fetches.Load() != before {
		t.Fatal("bad signature fetched keys or authenticated")
	}
}

func TestJWTInferenceJWKSRotationFailureAndSecretFreeLogsWithPostgres(t *testing.T) {
	f := newJWTFixture(t)
	if got := f.binding(t, "service-a", 0, false); got.Code != 204 {
		t.Fatal(got.Code)
	}
	token := f.token(t, "service-a", nil)
	var logs bytes.Buffer
	f.server.log = slog.New(slog.NewJSONHandler(&logs, nil))
	if got := call(f.server, "GET", "/v1/models", token, ""); got.Code != 200 {
		t.Fatal(got.Code)
	}
	next, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	f.mu.Lock()
	f.jwks = []jose.JSONWebKey{{Key: &next.PublicKey, KeyID: "key-two", Use: "sig", Algorithm: "ES256"}}
	f.mu.Unlock()
	f.private, f.kid = next, "key-two"
	rotated := f.token(t, "service-a", nil)
	// Unknown kid cannot trigger an unbounded refresh while within cooldown.
	if got := call(f.server, "GET", "/v1/models", rotated, ""); got.Code != 401 {
		t.Fatal("unknown kid accepted")
	}
	f.server.jwtAuth.mu.Lock()
	f.server.jwtAuth.lastRefresh = time.Now().Add(-time.Minute)
	f.server.jwtAuth.mu.Unlock()
	if got := call(f.server, "GET", "/v1/models", rotated, ""); got.Code != 200 {
		t.Fatal("key rotation failed", got.Code, got.Body.String())
	}
	if got := call(f.server, "GET", "/v1/models", token, ""); got.Code != 401 {
		t.Fatal("removed signing key still cached")
	}
	f.mu.Lock()
	f.offline = true
	f.mu.Unlock()
	f.server.jwtAuth.mu.Lock()
	f.server.jwtAuth.expires = time.Now().Add(-time.Second)
	f.server.jwtAuth.lastRefresh = time.Now().Add(-time.Minute)
	f.server.jwtAuth.mu.Unlock()
	if got := call(f.server, "GET", "/v1/models", rotated, ""); got.Code != 503 {
		t.Fatal("expired JWKS cache authorized during failure", got.Code)
	}
	if got := call(f.server, "GET", "/v1/models", f.token(t, "service-a", func(c map[string]any) { c["exp"] = time.Now().Add(-time.Second).Unix() }), ""); got.Code != 401 {
		t.Fatal("invalid token became availability failure")
	}
	if strings.Contains(logs.String(), token) || strings.Contains(logs.String(), rotated) {
		t.Fatal("JWT was logged")
	}
}

func TestJWTBindingVersionsYAMLRevertAndConcurrentWritersWithPostgres(t *testing.T) {
	f := newJWTFixture(t)
	subject := "yaml-service"
	f.server.base.JWTAuth.Bindings = []config.JWTSubjectBinding{{Subject: subject, KeyID: f.key.Key.ID}}
	f.server.config.Store(f.server.base)
	if err := f.server.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	token := f.token(t, subject, nil)
	if got := call(f.server, "GET", "/v1/models", token, ""); got.Code != 200 {
		t.Fatal("declarative binding unavailable", got.Code)
	}
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); codes <- f.binding(t, subject, 0, true).Code }()
	}
	wg.Wait()
	close(codes)
	success, conflict := 0, 0
	for code := range codes {
		if code == 204 {
			success++
		} else if code == 409 {
			conflict++
		} else {
			t.Fatalf("write=%d", code)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatal("concurrent binding lost update")
	}
	raw := fmt.Sprintf(`{"subject":%q,"version":1,"trust_fingerprint":%q}`, subject, f.server.base.JWTAuth.TrustFingerprint())
	if got := adminProviderRequest(f.server, "DELETE", "/api/v1/admin/jwt-bindings", f.cookie, f.csrf, raw); got.Code != 204 {
		t.Fatal("revert", got.Code, got.Body.String())
	}
	if got := call(f.server, "GET", "/v1/models", token, ""); got.Code != 200 {
		t.Fatal("YAML not restored")
	}
	if got := f.binding(t, subject, 1, true); got.Code != 409 {
		t.Fatal("tombstone reset version (ABA)")
	}
	list := adminGet(f.server, "/api/v1/admin/jwt-bindings", f.cookie)
	if list.Code != 200 || !strings.Contains(list.Body.String(), `"version":2`) || !strings.Contains(list.Body.String(), `"source":"yaml"`) {
		t.Fatal(list.Code, list.Body.String())
	}
	var count int
	conn, err := pgx.Connect(context.Background(), f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if err = conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_control_audit WHERE action LIKE 'jwt_binding.%'`).Scan(&count); err != nil || count != 2 {
		t.Fatal("binding audit missing or conflict audited", count, err)
	}
}

func TestJWTBindingAdministrativeIsolationCSRFAndTrustRevisionWithPostgres(t *testing.T) {
	f := newJWTFixture(t)
	body := fmt.Sprintf(`{"subject":"service-a","key_id":%q,"disabled":false,"version":0,"trust_fingerprint":%q}`, f.key.Key.ID, f.server.base.JWTAuth.TrustFingerprint())
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/jwt-bindings", f.cookie, "wrong-csrf", body); got.Code != 403 {
		t.Fatal("CSRF accepted")
	}
	stale := strings.Replace(body, f.server.base.JWTAuth.TrustFingerprint(), strings.Repeat("0", 64), 1)
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/jwt-bindings", f.cookie, f.csrf, stale); got.Code != 409 {
		t.Fatal("stale trust draft accepted")
	}
	for _, role := range []string{"viewer", "operator", "team_admin", "team_viewer", "user"} {
		input := map[string]any{"name": "JWT guard " + role, "role": role}
		if corekit.ScopedConsoleRole(role) {
			input["team_ids"] = []string{"platform"}
		}
		raw, _ := json.Marshal(input)
		created := adminProviderRequest(f.server, "POST", "/api/v1/admin/users", f.cookie, f.csrf, string(raw))
		if created.Code != 201 {
			t.Fatalf("create %s=%d %s", role, created.Code, created.Body.String())
		}
		var user struct {
			Secret string `json:"secret"`
		}
		_ = json.Unmarshal(created.Body.Bytes(), &user)
		login := adminProviderRequest(f.server, "POST", "/api/v1/admin/login", "", "", `{"token":"`+user.Secret+`"}`)
		if login.Code != 200 {
			t.Fatal("login failed", role, login.Code)
		}
		cookie := login.Result().Cookies()[0].String()
		csrf := strings.Split(cookie, ".")[2]
		for _, method := range []string{"GET", "PUT", "DELETE"} {
			if got := adminProviderRequest(f.server, method, "/api/v1/admin/jwt-bindings", cookie, csrf, body); got.Code != 403 {
				t.Fatalf("%s %s=%d", role, method, got.Code)
			}
		}
	}
	if got := f.binding(t, "service-a", 0, false); got.Code != 204 {
		t.Fatal(got.Code, got.Body.String())
	}
	token := f.token(t, "service-a", nil)
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["team_policy_enforcement"] = true })
	if got := call(f.server, "GET", "/v1/models", token, ""); got.Code != 403 {
		t.Fatal("missing team policy granted JWT routes", got.Code)
	}
	editLiveConfig(f.server, func(cfg *config.Config) {
		cfg.TeamPolicies = []config.TeamPolicy{{Team: "platform", AllowedModels: []string{"public"}, Scopes: []string{"route:models"}}}
	})
	if got := call(f.server, "GET", "/v1/models", token, ""); got.Code != 200 {
		t.Fatal("explicit team policy not applied", got.Code)
	}
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.TeamPolicies[0].Scopes = []string{"route:chat"} })
	if got := call(f.server, "GET", "/v1/models", token, ""); got.Code != 403 {
		t.Fatal("team policy change cached")
	}
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["team_policy_enforcement"] = false })
	conn, err := pgx.Connect(context.Background(), f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err = conn.Exec(context.Background(), `UPDATE gateway_managed_keys SET expires_at=now()-interval '1 second' WHERE id=$1`, f.key.Key.ID); err != nil {
		t.Fatal(err)
	}
	if got := call(f.server, "GET", "/v1/models", token, ""); got.Code != 401 {
		t.Fatal("expired managed identity accepted")
	}
	f.db.Close()
	if got := call(f.server, "GET", "/v1/models", token, ""); got.Code != 503 {
		t.Fatal("database failure did not deny closed", got.Code)
	}
}

func TestJWTBindingRevocationRaceAndNamedAdminDowngradeWithPostgres(t *testing.T) {
	f := newJWTFixture(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `UPDATE gateway_managed_keys SET revoked_at=now() WHERE id=$1`, f.key.Key.ID); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := f.db.SetJWTBinding(ctx, f.server.base.JWTAuth.TrustFingerprint(), store.JWTBinding{Subject: "race-subject", KeyID: f.key.Key.ID}, false, "", "race-binding", nil)
		result <- err
	}()
	// The binding transaction must wait for the identity row whose revocation is
	// still uncommitted; it cannot publish a grant from an earlier snapshot.
	select {
	case err := <-result:
		t.Fatalf("binding skipped identity lock: %v", err)
	case <-time.After(40 * time.Millisecond):
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if !errors.Is(err, store.ErrIdentityNotFound) {
			t.Fatalf("revoked identity bound: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("binding lock did not release")
	}
	created := adminProviderRequest(f.server, "POST", "/api/v1/admin/users", f.cookie, f.csrf, `{"name":"JWT named admin","role":"admin"}`)
	if created.Code != 201 {
		t.Fatal(created.Code)
	}
	var user struct {
		User store.ConsoleUser `json:"user"`
	}
	_ = json.Unmarshal(created.Body.Bytes(), &user)
	if _, err = conn.Exec(ctx, `UPDATE gateway_console_users SET role='viewer' WHERE id=$1`, user.User.ID); err != nil {
		t.Fatal(err)
	}
	_, err = f.db.SetJWTBinding(ctx, f.server.base.JWTAuth.TrustFingerprint(), store.JWTBinding{Subject: "downgraded", KeyID: f.key.Key.ID}, false, user.User.ID, "downgrade-binding", nil)
	if !errors.Is(err, store.ErrTeamForbidden) {
		t.Fatalf("transaction ignored admin downgrade: %v", err)
	}
}

func TestJWTInferenceActualProviderRouteKeepsCredentialAndCorrelationBoundariesWithPostgres(t *testing.T) {
	f := newJWTFixture(t)
	if got := f.binding(t, "service-a", 0, false); got.Code != 204 {
		t.Fatal(got.Code)
	}
	var called atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Add(1)
		if r.Header.Get("Authorization") != "Bearer upstream-secret" {
			t.Error("inference JWT reached provider or provider secret missing")
		}
		if r.Header.Get("X-Request-Id") != "jwt-request" || !strings.Contains(r.Header.Get("traceparent"), strings.Repeat("1", 32)) {
			t.Error("JWT request correlation lost")
		}
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil || body["model"] != "upstream-model" {
			t.Error("upstream model mapping changed")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Providers[0].BaseURL = upstream.URL })
	token := f.token(t, "service-a", nil)
	request := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"test"}]}`))
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-Request-Id", "jwt-request")
	request.Header.Set("traceparent", "00-"+strings.Repeat("1", 32)+"-"+strings.Repeat("2", 16)+"-01")
	response := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(response, request)
	if response.Code != 200 || called.Load() != 1 {
		t.Fatal("JWT did not reach authorized provider route", response.Code, response.Body.String())
	}
	report, err := f.db.ListUsage(context.Background(), store.LogFilter{Filter: store.Filter{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}, Status: "all", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Items) != 1 || report.Items[0].KeyID != f.key.Key.ID || report.Items[0].Team != "platform" || report.Items[0].RequestID != "jwt-request" {
		t.Fatal("usage not attributed to bound identity")
	}
}
