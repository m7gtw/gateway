package gatewaytest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

// TestToken is the secret of the key Fixture configures.
const TestToken = "gw_test_token_with_enough_entropy_for_auth"

// AdmissionTimeout is the storage.database.admission_timeout of every
// fixture's gateway: the bound of each database step of a request's
// admission, its durable receipt and its quota settlement. The shipped 2 s
// is a production latency budget; on a test machine whose PostgreSQL is
// shared by parallel suites a step outlasted it and the request was
// refused with 503 quota_unavailable or durable_usage_unavailable, a
// failure of the machine, not of the test. It is the parameter's
// maximum: with two suites on one server a commit was measured to stall up
// to 15 s. The tests of the bound itself set theirs on the server. The
// console and background step bounds (admin_timeout, background_timeout)
// get the same value for the same reason.
const AdmissionTimeout = "30s"

// BootstrapKeys supplies the platform team for fixtures without an explicit
// team. Each bootstrap key declares its team for the startup directory.
func BootstrapKeys(keys ...config.Key) []config.Key {
	for i := range keys {
		if keys[i].Team == "" {
			keys[i].Team = "platform"
		}
	}
	return keys
}

// ManualTextPrice gives a synthetic upstream an explicit test rate.
func ManualTextPrice(provider, model string) config.ManualPrice {
	return config.ManualPrice{ProviderID: provider, ModelID: model,
		InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2000-01-01T00:00:00Z",
		SourceURL: "https://example.test/pricing"}
}

// PriceModels fills the price book for synthetic text targets after a fixture
// defines or replaces its aliases. Existing explicit prices take precedence.
func PriceModels(c *config.Config) {
	for _, model := range c.Models {
		for _, target := range model.Targets {
			AddTextPrices(c, target.Provider, target.Model)
		}
	}
}

// AddTextPrices supplies missing fixture prices for exact provider/model pairs.
func AddTextPrices(c *config.Config, provider string, models ...string) {
	if len(models) == 0 {
		return
	}
	if c.Features == nil {
		c.Features = make(map[string]bool)
	}
	c.Features["manual_price_catalog"] = true
	for _, model := range models {
		if !hasPrice(c, provider, model) {
			c.PriceBook = append(c.PriceBook, ManualTextPrice(provider, model))
		}
	}
}

func hasPrice(c *config.Config, provider, model string) bool {
	for _, price := range c.PriceBook {
		if price.ProviderID == provider && price.ModelID == model {
			return true
		}
	}
	return false
}

// Fixture is a gateway with one key, one public model and an OpenAI
// provider per upstream URL.
func Fixture[S Server](t *testing.T, build func(*config.Config, *slog.Logger) S, urls ...string) S {
	t.Helper()
	s, _ := fixture(t, build, urls...)
	return s
}

// fixture is Fixture and the configuration the gateway was started with:
// the fixtures built on it change that configuration in place before the
// gateway serves anything.
func fixture[S Server](t *testing.T, build func(*config.Config, *slog.Logger) S, urls ...string) (S, *config.Config) {
	t.Helper()
	t.Setenv("TEST_PROVIDER_KEY", "upstream-secret")
	hash := sha256.Sum256([]byte(TestToken))
	c := &config.Config{Version: 1, Storage: config.Storage{Database: config.DatabaseConfig{AdmissionTimeout: AdmissionTimeout, AdminTimeout: AdmissionTimeout, BackgroundTimeout: AdmissionTimeout}}, Features: map[string]bool{"mcp_registry": true, "metrics_endpoint": true}, Keys: BootstrapKeys(config.Key{ID: "test", Principal: "app", Kind: "service_account", SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"mcp:read", "route:*"}}), Models: []config.Model{{ID: "public"}}, MCP: []config.MCPServer{{ID: "open", Name: "Open", Transport: "streamable_http", URL: "https://example.org/mcp"}, {ID: "private", Name: "Private", Transport: "streamable_http", URL: "https://private.example.org/mcp", Scopes: []string{"team:private"}}}}
	for i, u := range urls {
		id := string(rune('a' + i))
		c.Providers = append(c.Providers, config.Provider{ID: id, Protocol: "openai", BaseURL: u, APIKeyEnv: "TEST_PROVIDER_KEY"})
		c.Models[0].Targets = append(c.Models[0].Targets, config.Target{Provider: id, Model: "upstream-model"})
	}
	PriceModels(c)
	for _, flag := range []string{"chat_completions", "embeddings", "image_generation", "audio_speech", "audio_transcriptions", "video_generation", "rerank", "openai_decisions", "moderations"} {
		c.Features[flag] = true
	}
	return Build(t, build, c, slog.New(slog.NewTextHandler(io.Discard, nil))), c
}

// AdminFixture is Fixture with the console on and the bootstrap
// administrator signed in; it returns the session cookie.
func AdminFixture[S Server](t *testing.T, build func(*config.Config, *slog.Logger) S) (S, string) {
	t.Helper()
	s, cfg := fixture(t, build, "http://localhost:12345/v1")
	token := "gw_admin_test_token_with_enough_entropy"
	hash := sha256.Sum256([]byte(token))
	t.Setenv("TEST_ADMIN_HASH", hex.EncodeToString(hash[:]))
	t.Setenv("TEST_SESSION_KEY", strings.Repeat("x", 40))
	cfg.Admin = config.Admin{TokenSHA256Env: "TEST_ADMIN_HASH", SessionKeyEnv: "TEST_SESSION_KEY", AllowInsecureHTTP: true}
	for _, flag := range []string{"ui", "usage_analytics", "request_logs", "api_access_catalog"} {
		cfg.Features[flag] = true
	}
	r := httptest.NewRequest("POST", "/api/admin/login", strings.NewReader(`{"token":"`+token+`"}`))
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(LoginBodyRecorder{ResponseRecorder: w}, r)
	if w.Code != 200 {
		t.Fatalf("login: %d %s", w.Code, w.Body.String())
	}
	return s, loginCookie(t, w)
}

// OwnershipFixture is Fixture on a PostgreSQL database of the test's own,
// with identity management on and the bootstrap administrator signed in.
func OwnershipFixture[S Server](t *testing.T, build func(*config.Config, *slog.Logger) S, upstream string) (S, *store.Store, string) {
	t.Helper()
	db, databaseURL := IsolatedPostgresStore(t)
	t.Setenv("TEST_OWNERSHIP_DATABASE_URL", databaseURL)
	s, c := fixture(t, build, upstream)
	token := "gw_admin_test_token_with_enough_entropy"
	hash := sha256.Sum256([]byte(token))
	t.Setenv("TEST_ADMIN_HASH", hex.EncodeToString(hash[:]))
	t.Setenv("TEST_SESSION_KEY", strings.Repeat("x", 40))
	// every managed key write refreshes control first, and the
	// refresh validates a configuration that must name its PostgreSQL URL.
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	c.Admin = config.Admin{TokenSHA256Env: "TEST_ADMIN_HASH", SessionKeyEnv: "TEST_SESSION_KEY", AllowInsecureHTTP: true}
	for _, flag := range []string{"ui", "usage_analytics", "request_logs", "console_users", "identity_management", "team_management", "team_scoped_console", "team_admin_console", "identity_inventory", "identity_details"} {
		c.Features[flag] = true
	}
	s.SetStore(db, 0)
	login := AdminRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+token+`"}`)
	if login.Code != 200 {
		t.Fatal(login.Code, login.Body.String())
	}
	return s, db, loginCookie(t, login)
}

// NamedConsoleUser creates a console user with a role and signs it in; it
// returns the user's ID and session cookie.
func NamedConsoleUser(t *testing.T, s Server, admin, csrf, role string, teams ...string) (string, string) {
	t.Helper()
	ids, _ := json.Marshal(teams)
	if teams == nil {
		ids = []byte("[]")
	}
	created := AdminRequest(s, "POST", "/api/admin/users", admin, csrf, `{"name":"`+role+` user","role":"`+role+`","team_ids":`+string(ids)+`}`)
	if created.Code != 201 {
		t.Fatal(created.Code, created.Body.String())
	}
	var user struct {
		User   struct{ ID string } `json:"user"`
		Secret string              `json:"secret"`
	}
	json.Unmarshal(created.Body.Bytes(), &user)
	login := AdminRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+user.Secret+`"}`)
	if login.Code != 200 {
		t.Fatal(login.Code, login.Body.String())
	}
	return user.User.ID, loginCookie(t, login)
}

func loginCookie(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	cookies := response.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("login returned status %d without a session cookie", response.Code)
	}
	return cookies[0].String()
}

// AdminRequest sends one console request with a session cookie and its
// CSRF token.
func AdminRequest(s Server, method, path, cookie, csrf, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Cookie", cookie)
	r.Header.Set("X-CSRF-Token", csrf)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	if path == "/api/admin/login" || path == "/api/v1/admin/login" || strings.HasSuffix(path, "/invitations/accept") {
		s.Handler().ServeHTTP(LoginBodyRecorder{ResponseRecorder: w}, r)
	} else {
		s.Handler().ServeHTTP(w, r)
	}
	return w
}

// SCIMRequest sends one SCIM request with a bearer token.
func SCIMRequest(s Server, method, path, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	r.Header.Set("Content-Type", "application/scim+json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// LoginBodyRecorder is a recorder the login handlers can set a read
// deadline on, as on a real connection.
type LoginBodyRecorder struct{ *httptest.ResponseRecorder }

func (LoginBodyRecorder) SetReadDeadline(time.Time) error { return nil }

// RotatedSessionConfig is a copy of old whose session key rotated: old's
// key stays valid as the previous one until deadline.
func RotatedSessionConfig(t *testing.T, s Server, old *config.Config, deadline string) *config.Config {
	t.Helper()
	next, err := CloneConfig(s, old)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ROTATION_PREVIOUS", string(old.SessionSigningKey()))
	t.Setenv("ROTATION_CURRENT", strings.Repeat("new-session-material-", 3))
	next.Features["session_key_rotation"] = true
	next.Admin.SessionKeyEnv = "ROTATION_CURRENT"
	next.Admin.SessionPreviousKeyEnv = "ROTATION_PREVIOUS"
	next.Admin.SessionPreviousKeyValidUntil = deadline
	if err := next.CaptureSessionKeyring(); err != nil {
		t.Fatal(err)
	}
	return next
}

// BareHost is the host of a gateway with an empty configuration and no
// database, for a module's unit tests: request decoding, problem bodies and
// configuration clones are the gateway's own.
func BareHost[S Server](build func(*config.Config, *slog.Logger) S) eehooks.Host {
	c := &config.Config{Version: 1, Features: map[string]bool{}}
	h := hostOf(build(c, slog.New(slog.NewTextHandler(io.Discard, nil))), c)
	if h == nil {
		panic("gatewaytest: no Enterprise module that hands out a host is linked")
	}
	return h
}
