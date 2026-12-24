package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// setupFixture is a gateway on its own PostgreSQL that waits for its first
// administrator: no shared admin token, a generated setup token. It
// returns a second gateway on the same database (another replica, with its
// own memory and its log captured) and the token.
func setupFixture(t *testing.T) (a, b *Server, token string, logs *bytes.Buffer) {
	t.Helper()
	a, db, _ := ownershipFixture(t, "http://localhost:12345/v1")
	token = corekit.RandomHex(24)
	t.Setenv("TEST_SETUP_TOKEN", token)
	t.Setenv("TEST_ADMIN_HASH", "")
	editLiveConfig(a, func(cfg *liveConfig) {
		cfg.Features["setup_token"] = true
		cfg.Admin.SetupTokenEnv = "TEST_SETUP_TOKEN"
	})
	if err := a.current(httptest.NewRequest("GET", "/", nil)).Validate(); err != nil {
		t.Fatal("a configuration with a setup token and no admin hash must start:", err)
	}
	logs = &bytes.Buffer{}
	b = New(testConfigCopy(a.config.Load()), slog.New(slog.NewTextHandler(&syncWriter{w: logs}, &slog.HandlerOptions{Level: slog.LevelDebug})))
	b.SetStore(db, 0)
	return a, b, token, logs
}

type syncWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func setupBody(token, name string) string {
	b, _ := json.Marshal(map[string]string{"setup_token": token, "name": name})
	return string(b)
}

// setupCall posts a setup request from a client address.
func setupCall(s *Server, client, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/v1/admin/setup", strings.NewReader(body))
	r.RemoteAddr = client + ":40000"
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(loginBodyRecorder{ResponseRecorder: w}, r)
	return w
}

func setupRequired(t *testing.T, s *Server) bool {
	t.Helper()
	w := adminGet(s, "/api/v1/admin/setup", "")
	var out struct {
		Required *bool `json:"required"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Required == nil || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("setup state = %d %s", w.Code, w.Body.String())
	}
	return *out.Required
}

// The journey and its one use: the first-visit state, one administrator
// out of many concurrent requests on two replicas, a sign-in with the
// disclosed credential, and the token dead from then on.
func TestSetupTokenCreatesTheFirstAdministratorOncePostgres(t *testing.T) {
	a, b, token, logs := setupFixture(t)
	if !setupRequired(t, a) || !setupRequired(t, b) {
		t.Fatal("a gateway without an administrator must ask for setup")
	}
	// The shared admin token no longer exists: nothing signs in yet.
	if w := loginBodyCall(a, "/api/v1/admin/login", `{"token":"`+tokenLoginAdminToken+`"}`); w.Code != 401 {
		t.Fatalf("login without any administrator = %d", w.Code)
	}
	// Four at a time per replica: the public sign-in capacity (login_busy
	// beyond it); the store's own test runs 24 against two pools.
	const callers = 8
	results := make([]*httptest.ResponseRecorder, callers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range callers {
		wg.Go(func() {
			s := a
			if i%2 == 1 {
				s = b
			}
			<-start
			results[i] = setupCall(s, fmt.Sprintf("198.51.100.%d", i+1), setupBody(token, fmt.Sprintf("Admin %d", i)))
		})
	}
	close(start)
	wg.Wait()
	var created *httptest.ResponseRecorder
	for i, w := range results {
		switch w.Code {
		case 201:
			if created != nil {
				t.Fatal("two requests created an administrator")
			}
			created = w
		case 409:
			if !strings.Contains(w.Body.String(), `"code":"setup_unavailable"`) {
				t.Fatalf("caller %d: %s", i, w.Body.String())
			}
		default:
			t.Fatalf("caller %d = %d %s", i, w.Code, w.Body.String())
		}
	}
	if created == nil {
		t.Fatal("no request created the administrator")
	}
	var out struct {
		User struct {
			ID   string `json:"id"`
			Role string `json:"role"`
		} `json:"user"`
		Secret string `json:"secret"`
	}
	if json.Unmarshal(created.Body.Bytes(), &out) != nil || out.User.Role != "admin" || !strings.HasPrefix(out.User.ID, "usr_") || !strings.HasPrefix(out.Secret, "gw_console_") || len(out.Secret) != len("gw_console_")+64 {
		t.Fatalf("created = %s", created.Body.String())
	}
	if created.Header().Get("Cache-Control") != "no-store" || strings.Contains(created.Body.String(), token) || len(created.Result().Cookies()) != 0 {
		t.Fatal("the answer must be no-store, never echo the setup token and open no session by itself")
	}
	// The disclosed credential is the administrator's sign-in, on any replica.
	for _, s := range []*Server{a, b} {
		login := loginBodyCall(s, "/api/v1/admin/login", `{"token":"`+out.Secret+`"}`)
		if login.Code != 200 || !strings.Contains(login.Body.String(), `"role":"admin"`) || !strings.Contains(login.Body.String(), out.User.ID) {
			t.Fatalf("login with the new credential = %d %s", login.Code, login.Body.String())
		}
		if got := adminGet(s, "/api/v1/admin/users", login.Result().Cookies()[0].String()); got.Code != 200 || !strings.Contains(got.Body.String(), out.User.ID) {
			t.Fatalf("administrator session = %d %s", got.Code, got.Body.String())
		}
	}
	// Spent: the right token and a wrong one get the same refusal, so the
	// answer confirms nothing about the dead token; the state says so too.
	for _, s := range []*Server{a, b} {
		right := setupCall(s, "198.51.100.200", setupBody(token, "Again"))
		wrong := setupCall(s, "198.51.100.201", setupBody(corekit.RandomHex(24), "Again"))
		if right.Code != 409 || wrong.Code != 409 || right.Body.String() != wrong.Body.String() {
			t.Fatalf("reuse = %d %s, wrong = %d %s", right.Code, right.Body.String(), wrong.Code, wrong.Body.String())
		}
		if setupRequired(t, s) {
			t.Fatal("setup is still offered after its use")
		}
	}
	// The setup token is not a console credential either.
	if w := loginBodyCall(a, "/api/v1/admin/login", `{"token":"`+token+`"}`); w.Code != 401 {
		t.Fatalf("the setup token signed in: %d", w.Code)
	}
	if strings.Contains(logs.String(), token) || strings.Contains(logs.String(), out.Secret) {
		t.Fatal("a secret reached the log")
	}
	if strings.Count(logs.String(), "console_setup_completed") > 1 {
		t.Fatalf("the completion is logged once at most:\n%s", logs.String())
	}
}

// Wrong tokens: refused alike whatever they share with the right one, never
// creating anything, never logged, and limited per client address, the
// right token included once the address is locked out.
func TestSetupTokenWrongGuessesAreRefusedAndLimitedPostgres(t *testing.T) {
	a, b, token, logs := setupFixture(t)
	failures := 4
	for _, s := range []*Server{a, b} {
		editLiveConfig(s, func(cfg *liveConfig) {
			cfg.Admin.LoginLockout = &config.LoginLockout{MaxFailures: &failures, Window: "10m", Lockout: "15m"}
		})
	}
	// Timing-safe by construction (both sides are hashed, then compared in
	// constant time); what a client can observe is one answer for every
	// wrong value: a prefix, an extension, another case, another secret.
	guesses := []string{token[:len(token)-1], token + "0", strings.ToUpper(token), token[:len(token)-1] + "g", corekit.RandomHex(24), "short"}
	var first string
	for i, guess := range guesses {
		w := setupCall(b, fmt.Sprintf("203.0.113.%d", i+1), setupBody(guess, "Mallory"))
		if w.Code != 401 || !strings.Contains(w.Body.String(), `"code":"unauthorized"`) {
			t.Fatalf("guess %d = %d %s", i, w.Code, w.Body.String())
		}
		if first == "" {
			first = w.Body.String()
		}
		if w.Body.String() != first {
			t.Fatalf("guess %d answered differently: %s", i, w.Body.String())
		}
	}
	for _, guess := range guesses {
		if guess != "short" && strings.Contains(logs.String(), guess) {
			t.Fatal("a guessed value reached the log")
		}
	}
	if !strings.Contains(logs.String(), "console_login_rejected") {
		t.Fatal("a wrong setup token is reported without its value")
	}
	// Malformed requests are refused before anything is compared.
	for _, body := range []string{`{}`, `{"setup_token":"` + token + `"}`, `{"setup_token":"` + token + `","name":"x"}`, `{"setup_token":"` + token + `","name":"Ann","role":"admin"}`, setupBody(strings.Repeat("a", config.SetupTokenMaxLength+1), "Ann"), setupBody(token, "two\nlines")} {
		if w := setupCall(b, "203.0.113.50", body); w.Code != 400 {
			t.Fatalf("%s = %d %s", body[:min(len(body), 40)], w.Code, w.Body.String())
		}
	}
	// A cross-site page cannot run setup.
	cross := httptest.NewRequest("POST", "/api/v1/admin/setup", strings.NewReader(setupBody(token, "Ann")))
	cross.Header.Set("Origin", "https://evil.example")
	crossAnswer := httptest.NewRecorder()
	a.Handler().ServeHTTP(loginBodyRecorder{ResponseRecorder: crossAnswer}, cross)
	if crossAnswer.Code != 403 {
		t.Fatalf("cross-origin setup = %d", crossAnswer.Code)
	}
	// One address: max_failures wrong tokens, then even the right one waits.
	for i := range failures {
		if w := setupCall(a, "203.0.113.99", setupBody(corekit.RandomHex(24), "Mallory")); w.Code != 401 {
			t.Fatalf("failure %d = %d", i, w.Code)
		}
	}
	locked := setupCall(a, "203.0.113.99", setupBody(token, "Mallory"))
	if locked.Code != 429 || locked.Header().Get("Retry-After") == "" || !strings.Contains(locked.Body.String(), `"code":"login_locked_out"`) {
		t.Fatalf("locked out = %d %s", locked.Code, locked.Body.String())
	}
	// With the sign-in lockout turned off, setup still limits guesses.
	off := 0
	editLiveConfig(a, func(cfg *liveConfig) { cfg.Admin.LoginLockout = &config.LoginLockout{MaxFailures: &off} })
	for i := range config.DefaultLoginLockoutMaxFailures {
		if w := setupCall(a, "203.0.113.77", setupBody(corekit.RandomHex(24), "Mallory")); w.Code != 401 {
			t.Fatalf("failure %d with the lockout off = %d", i, w.Code)
		}
	}
	if w := setupCall(a, "203.0.113.77", setupBody(token, "Mallory")); w.Code != 429 {
		t.Fatalf("setup with login_lockout off is not limited: %d", w.Code)
	}
	// Nothing was created by any of it, and another client still can.
	if !setupRequired(t, a) {
		t.Fatal("refused attempts closed setup")
	}
	if w := setupCall(a, "203.0.113.10", setupBody(token, "Ann Admin")); w.Code != 201 {
		t.Fatalf("the right token from an address that never failed = %d %s", w.Code, w.Body.String())
	}
}

// Setup is closed, without a database question, whenever the configuration
// already has an administrator credential or offers no token.
func TestSetupTokenRefusedWhenAnAdministratorExists(t *testing.T) {
	s, _ := adminFixture(t)
	token := corekit.RandomHex(24)
	t.Setenv("TEST_SETUP_TOKEN", token)
	refused := func(why string) {
		t.Helper()
		if setupRequired(t, s) {
			t.Fatal(why, "setup offered")
		}
		if w := setupCall(s, "198.51.100.9", setupBody(token, "Ann Admin")); w.Code != 409 || !strings.Contains(w.Body.String(), `"code":"setup_unavailable"`) {
			t.Fatalf("%s: %d %s", why, w.Code, w.Body.String())
		}
	}
	editLiveConfig(s, func(cfg *liveConfig) {
		cfg.Features["console_users"], cfg.Features["setup_token"] = true, true
		cfg.Admin.SetupTokenEnv = "TEST_SETUP_TOKEN"
	})
	refused("the shared admin token is configured:")
	t.Setenv("TEST_ADMIN_HASH", "")
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["setup_token"] = false })
	refused("the flag is off:")
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["setup_token"] = true })
	t.Setenv("TEST_SETUP_TOKEN", "")
	refused("no token is configured:")
	t.Setenv("TEST_SETUP_TOKEN", strings.Repeat("a", 40))
	token = strings.Repeat("a", 40)
	refused("the configured token is too weak to use:")
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["ui"] = false })
	if w := adminGet(s, "/api/v1/admin/setup", ""); w.Code != 404 {
		t.Fatalf("setup state with the console off = %d", w.Code)
	}
}

// The boot's check for a gateway without a shared admin token: a database
// that never had an administrator needs a usable setup token; after setup
// the token may be removed; and a gateway nobody can administer says so.
func TestCheckConsoleAdministratorPostgres(t *testing.T) {
	a, _, token, _ := setupFixture(t)
	c := a.current(httptest.NewRequest("GET", "/", nil))
	logs := &bytes.Buffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	check := func() error { return CheckConsoleAdministrator(t.Context(), a.store, c, log) }

	if err := check(); err != nil || !strings.Contains(logs.String(), "console_setup_pending") || strings.Contains(logs.String(), token) {
		t.Fatalf("a usable setup token on a fresh database: %v\n%s", err, logs.String())
	}
	t.Setenv("TEST_SETUP_TOKEN", "")
	if err := check(); err != nil || !strings.Contains(logs.String(), "ui has no administrator credential") || !strings.Contains(logs.String(), "TEST_SETUP_TOKEN") || !strings.Contains(logs.String(), "TEST_ADMIN_HASH") {
		t.Fatalf("no credential and no administrator must warn and allow startup: %v", err)
	}
	// A shared admin token is a credential: the database is not asked.
	t.Setenv("TEST_ADMIN_HASH", strings.Repeat("a", 64))
	if err := check(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_ADMIN_HASH", "")

	t.Setenv("TEST_SETUP_TOKEN", token)
	created := setupCall(a, "198.51.100.7", setupBody(token, "Ann Admin"))
	var out struct {
		User struct {
			ID      string `json:"id"`
			Version int64  `json:"version"`
		} `json:"user"`
		Secret string `json:"secret"`
	}
	if created.Code != 201 || json.Unmarshal(created.Body.Bytes(), &out) != nil {
		t.Fatalf("setup = %d %s", created.Code, created.Body.String())
	}
	// Setup done, the spent token deleted from the environment: it starts.
	t.Setenv("TEST_SETUP_TOKEN", "")
	logs.Reset()
	if err := check(); err != nil || logs.Len() != 0 {
		t.Fatalf("after setup, without the token: %v %s", err, logs.String())
	}

	// The only administrator cannot remove or demote itself while no shared
	// admin token exists: nobody could sign in again.
	login := loginBodyCall(a, "/api/v1/admin/login", `{"token":"`+out.Secret+`"}`)
	var session struct {
		CSRF string `json:"csrf_token"`
	}
	if login.Code != 200 || json.Unmarshal(login.Body.Bytes(), &session) != nil {
		t.Fatalf("login = %d %s", login.Code, login.Body.String())
	}
	cookie := login.Result().Cookies()[0].String()
	if w := adminSetupCall(a, "DELETE", "/api/v1/admin/users/"+out.User.ID, cookie, session.CSRF, ""); w.Code != 409 || !strings.Contains(w.Body.String(), `"code":"last_administrator"`) {
		t.Fatalf("disable the only administrator = %d %s", w.Code, w.Body.String())
	}
	if w := adminSetupCall(a, "PUT", "/api/v1/admin/users/"+out.User.ID, cookie, session.CSRF, `{"version":0,"name":"Ann Admin","role":"viewer","team_ids":[]}`); w.Code != 409 || !strings.Contains(w.Body.String(), `"code":"last_administrator"`) {
		t.Fatalf("demote the only administrator = %d %s", w.Code, w.Body.String())
	}
	// With a second administrator the first may go.
	second := adminSetupCall(a, "POST", "/api/v1/admin/users", cookie, session.CSRF, `{"name":"Second admin","role":"admin","team_ids":[]}`)
	var secondOut struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	if second.Code != 201 || json.Unmarshal(second.Body.Bytes(), &secondOut) != nil {
		t.Fatalf("second administrator = %d %s", second.Code, second.Body.String())
	}
	if w := adminSetupCall(a, "DELETE", "/api/v1/admin/users/"+secondOut.User.ID, cookie, session.CSRF, ""); w.Code != 204 {
		t.Fatalf("disable one of two administrators = %d %s", w.Code, w.Body.String())
	}
	// With a shared admin token configured, the old behaviour: no guard.
	t.Setenv("TEST_ADMIN_HASH", strings.Repeat("a", 64))
	if w := adminSetupCall(a, "DELETE", "/api/v1/admin/users/"+out.User.ID, cookie, session.CSRF, ""); w.Code != 204 {
		t.Fatalf("with a shared admin token, disabling the last named administrator = %d %s", w.Code, w.Body.String())
	}
	t.Setenv("TEST_ADMIN_HASH", "")
	// Nobody is left and no token is configured: the start goes on, since
	// inference does not depend on the console, and the log says how to
	// get back in.
	logs.Reset()
	if err := check(); err != nil || !strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), "console_without_administrator") || !strings.Contains(logs.String(), "TEST_ADMIN_HASH") {
		t.Fatalf("no active administrator: %v\n%s", err, logs.String())
	}
	if setupRequired(t, a) {
		t.Fatal("setup is never offered twice")
	}
}

func adminSetupCall(s *Server, method, path, cookie, csrf, body string) *httptest.ResponseRecorder {
	return gatewaytest.AdminRequest(s, method, path, cookie, csrf, body)
}

// An identity provider cannot deactivate or delete the only active
// administrator of a gateway without a shared admin token either.
func TestLastAdministratorGuardCoversSCIMPostgres(t *testing.T) {
	a, _, token, _ := setupFixture(t)
	scim := corekit.RandomHex(24)
	t.Setenv("TEST_SCIM_HASH", hex.EncodeToString(sha256Of(scim)))
	editLiveConfig(a, func(cfg *liveConfig) {
		cfg.Admin.SCIMSHA256Env = "TEST_SCIM_HASH"
		cfg.Features["scim"], cfg.Features["granular_rbac"] = true, true
	})
	// The identity provider provisions a user...
	w := gatewaytest.SCIMRequest(a, "POST", "/scim/v2/Users", scim, `{"userName":"ana","externalId":"sub-ana"}`)
	var provisioned struct{ ID string }
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &provisioned) != nil {
		t.Fatalf("provision = %d %s", w.Code, w.Body.String())
	}
	// ...setup creates the first administrator, who promotes that user and
	// then leaves: the provisioned user is the only administrator.
	created := setupCall(a, "198.51.100.7", setupBody(token, "Ann Admin"))
	var first struct {
		User   struct{ ID string } `json:"user"`
		Secret string              `json:"secret"`
	}
	if created.Code != 201 || json.Unmarshal(created.Body.Bytes(), &first) != nil {
		t.Fatalf("setup = %d %s", created.Code, created.Body.String())
	}
	login := loginBodyCall(a, "/api/v1/admin/login", `{"token":"`+first.Secret+`"}`)
	var session struct {
		CSRF string `json:"csrf_token"`
	}
	if login.Code != 200 || json.Unmarshal(login.Body.Bytes(), &session) != nil {
		t.Fatalf("login = %d %s", login.Code, login.Body.String())
	}
	cookie := login.Result().Cookies()[0].String()
	if w := adminSetupCall(a, "PUT", "/api/v1/admin/users/"+provisioned.ID, cookie, session.CSRF, `{"version":0,"name":"ana","role":"admin","team_ids":[]}`); w.Code != 200 {
		t.Fatalf("promote = %d %s", w.Code, w.Body.String())
	}
	if w := adminSetupCall(a, "DELETE", "/api/v1/admin/users/"+first.User.ID, cookie, session.CSRF, ""); w.Code != 204 {
		t.Fatalf("the first administrator leaves = %d %s", w.Code, w.Body.String())
	}
	for name, call := range map[string]func() *httptest.ResponseRecorder{
		"PATCH active false": func() *httptest.ResponseRecorder {
			return gatewaytest.SCIMRequest(a, "PATCH", "/scim/v2/Users/"+provisioned.ID, scim, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","value":{"active":false}}]}`)
		},
		"DELETE": func() *httptest.ResponseRecorder {
			return gatewaytest.SCIMRequest(a, "DELETE", "/scim/v2/Users/"+provisioned.ID, scim, "")
		},
	} {
		if w := call(); w.Code != 409 || !strings.Contains(w.Body.String(), "last_administrator") {
			t.Fatalf("SCIM %s of the only administrator = %d %s", name, w.Code, w.Body.String())
		}
	}
	if _, active, err := a.store.ConsoleAdministrators(t.Context()); err != nil || active != 1 {
		t.Fatal("the only administrator must still be active", active, err)
	}
	// With a shared admin token the identity provider decides, as before.
	t.Setenv("TEST_ADMIN_HASH", strings.Repeat("a", 64))
	if w := gatewaytest.SCIMRequest(a, "DELETE", "/scim/v2/Users/"+provisioned.ID, scim, ""); w.Code != 204 {
		t.Fatalf("SCIM delete with a shared admin token = %d %s", w.Code, w.Body.String())
	}
}

func sha256Of(value string) []byte {
	sum := sha256.Sum256([]byte(value))
	return sum[:]
}

// A declared key whose digest variable is empty authenticates nothing, and
// starts authenticating when the variable is set.
func TestDeclaredKeyWithoutADigestAuthenticatesNothing(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	models := func(token string) int {
		r := httptest.NewRequest("GET", "/v1/models", nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w.Code
	}
	if got := models(gatewaytest.TestToken); got != 200 {
		t.Fatalf("the fixture's key = %d", got)
	}
	t.Setenv("TEST_NO_CLIENT_KEY", "")
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].SHA256, cfg.Keys[0].SHA256Env = "", "TEST_NO_CLIENT_KEY" })
	if err := s.config.Load().Validate(); err != nil {
		t.Fatal("a declared key without a digest must be a valid configuration:", err)
	}
	for name, token := range map[string]string{"the old token": gatewaytest.TestToken, "no token": "", "an empty-looking token": " "} {
		if got := models(token); got != 401 {
			t.Fatalf("%s with no key configured = %d", name, got)
		}
	}
	t.Setenv("TEST_NO_CLIENT_KEY", hex.EncodeToString(sha256Of(gatewaytest.TestToken)))
	if got := models(gatewaytest.TestToken); got != 200 {
		t.Fatalf("after the digest is set = %d", got)
	}
}
