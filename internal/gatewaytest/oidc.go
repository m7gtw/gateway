package gatewaytest

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// OIDCTestUser is the console user OIDCGateway binds to the subject.
const OIDCTestUser = "usr_0123456789abcdef0123456789abcdef"

// FakeOIDC is an identity provider: discovery, keys and a token endpoint
// that enforces PKCE and refuses a replayed code.
type FakeOIDC struct {
	Server           *httptest.Server
	Key              *rsa.PrivateKey
	Mu               sync.Mutex
	Nonce, Challenge string
	Codes            map[string]bool
	Exchanges        int
	// extra claims override the defaults of every issued ID token.
	Extra map[string]any
	// Scope is the scope parameter of the authorize request the test
	// followed; ScopedClaims are claims the provider adds only for a scope
	// it names, as Dex adds groups only for the groups scope.
	Scope        string
	ScopedClaims map[string]map[string]any
}

// NewFakeOIDC starts the identity provider; it stops with the test.
func NewFakeOIDC(t *testing.T) *FakeOIDC {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &FakeOIDC{Key: key, Codes: map[string]bool{}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			json.NewEncoder(w).Encode(map[string]any{"issuer": f.Server.URL, "authorization_endpoint": f.Server.URL + "/authorize", "token_endpoint": f.Server.URL + "/token", "jwks_uri": f.Server.URL + "/keys", "end_session_endpoint": f.Server.URL + "/logout", "id_token_signing_alg_values_supported": []string{"RS256"}})
		case "/keys":
			json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "one", Algorithm: "RS256", Use: "sig"}}})
		case "/token":
			r.ParseForm()
			f.Mu.Lock()
			defer f.Mu.Unlock()
			f.Exchanges++
			code := r.Form.Get("code")
			challenge := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if code == "" || f.Codes[code] || base64.RawURLEncoding.EncodeToString(challenge[:]) != f.Challenge || r.Form.Get("client_secret") != "client-secret-for-test" {
				w.WriteHeader(400)
				io.WriteString(w, `{"error":"invalid_grant"}`)
				return
			}
			f.Codes[code] = true
			json.NewEncoder(w).Encode(map[string]any{"access_token": "never-expose-this-token", "token_type": "Bearer", "id_token": f.Sign(t, f.Claims(f.Nonce))})
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(f.Server.Close)
	return f
}

// Claims are the claims of an ID token for nonce.
func (f *FakeOIDC) Claims(nonce string) map[string]any {
	claims := map[string]any{"iss": f.Server.URL, "sub": "subject-one", "aud": "gateway", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": nonce}
	for k, v := range f.Extra {
		claims[k] = v
	}
	for _, scope := range strings.Fields(f.Scope) {
		for k, v := range f.ScopedClaims[scope] {
			claims[k] = v
		}
	}
	return claims
}

// Sign signs claims as a token of the identity provider.
func (f *FakeOIDC) Sign(t *testing.T, claims map[string]any) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: f.Key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "one"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(claims)
	object, err := signer.Sign(body)
	if err != nil {
		t.Fatal(err)
	}
	token, err := object.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// OIDCGateway is a gateway that signs console users in through f.
func OIDCGateway[S Server](t *testing.T, build func(*config.Config, *slog.Logger) S, f *FakeOIDC) S {
	t.Helper()
	t.Setenv("OIDC_TEST_CLIENT_SECRET", "client-secret-for-test")
	t.Setenv("OIDC_TEST_SESSION_KEY", "32-byte-session-key-for-oidc-test-secret")
	c := &config.Config{Features: map[string]bool{"ui": true, "console_users": true, "oidc_login": true}, Admin: config.Admin{SessionKeyEnv: "OIDC_TEST_SESSION_KEY", AllowInsecureHTTP: true, OIDC: &config.OIDC{Label: "Corporate login", IssuerURL: f.Server.URL, ClientID: "gateway", ClientSecretEnv: "OIDC_TEST_CLIENT_SECRET", RedirectURL: "http://localhost:8080/api/v1/admin/auth/oidc/callback", AllowLoopbackHTTP: true, SubjectUsers: map[string]string{"subject-one": OIDCTestUser}}}}
	return Build(t, build, c, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// LogoutClaims are the claims of a valid logout token of f.
func LogoutClaims(f *FakeOIDC) map[string]any {
	return map[string]any{"iss": f.Server.URL, "aud": "gateway", "iat": time.Now().Unix(), "exp": time.Now().Add(2 * time.Minute).Unix(), "jti": "event-" + corekit.RandomHex(8), "events": map[string]any{OIDCLogoutEventName: map[string]any{}}, "sub": "subject-one"}
}

// InitFederatedMFAAuthority runs the federated MFA step of a control refresh
// (refreshControlSnapshotLocked) on a fixture too partial to refresh in full.
// every sign-in start reads that authority from SQL and refuses
// with 503 until a refresh has initialized it, as one does at boot.
func InitFederatedMFAAuthority(t *testing.T, s Server) {
	t.Helper()
	if err := Store(s).EnsureFederatedMFABase(context.Background(), Base(s).Admin.FederatedMFA, config.FederatedMFAProviders(Base(s)), Version(s), Base(s).Features["federated_mfa"]); err != nil {
		t.Fatal(err)
	}
}

// OIDCLogoutFixture is OIDCGateway on PostgreSQL with back-channel logout
// on and one console user bound to both subjects; it returns the database
// URL and the user's ID last.
func OIDCLogoutFixture[S Server](t *testing.T, build func(*config.Config, *slog.Logger) S) (S, *FakeOIDC, *store.Store, string, string) {
	t.Helper()
	db, databaseURL := IsolatedPostgresStore(t)
	f := NewFakeOIDC(t)
	s := OIDCGateway(t, build, f)
	s.SetStore(db, 0)
	InitFederatedMFAAuthority(t, s)
	c := Running(s)
	c.Features["oidc_backchannel_logout"] = true
	c.Admin.OIDC.SessionEpoch = "backchannel-test-v1"
	digest := sha256.Sum256([]byte("local-console-user-secret-for-logout-test"))
	user, e := db.CreateConsoleUser(context.Background(), "Federated logout test", "admin", nil, digest[:], "test", "create-logout-user")
	if e != nil {
		t.Fatal(e)
	}
	c.Admin.OIDC.SubjectUsers = map[string]string{"subject-one": user.ID, "subject-two": user.ID}
	return s, f, db, databaseURL, user.ID
}

// OIDCSessionRequest reads the console session behind cookie.
func OIDCSessionRequest(s Server, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/session", nil)
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(LogoutRecorder{ResponseRecorder: w}, r)
	return w
}

// LogoutRecorder is a recorder the sign-on handlers can set a read
// deadline on.
type LogoutRecorder struct{ *httptest.ResponseRecorder }

func (LogoutRecorder) SetReadDeadline(time.Time) error { return nil }

// SendOIDCLogout posts a back-channel logout token.
func SendOIDCLogout(s Server, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "http://localhost:8080/api/v1/admin/auth/oidc/backchannel-logout", strings.NewReader(url.Values{"logout_token": []string{token}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("X-Request-Id", "oidc-logout-request")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(LogoutRecorder{ResponseRecorder: w}, r)
	return w
}

// ReviewLogoutBody is a request body that blocks until released, to hold
// a handler in its read.
type ReviewLogoutBody struct {
	Started chan struct{}
	Release <-chan struct{}
	Reader  *strings.Reader
	Once    sync.Once
}

func (b *ReviewLogoutBody) Read(p []byte) (int, error) {
	b.Once.Do(func() { close(b.Started) })
	<-b.Release
	return b.Reader.Read(p)
}

func (*ReviewLogoutBody) Close() error { return nil }
