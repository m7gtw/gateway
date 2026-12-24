package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// First administrator from the console (setup_token).
//
// A deploy platform generates one random secret and hands it to the gateway
// in the variable admin.setup_token_env names. While the gateway has no
// administrator, the console's first-visit screen sends that secret once
// with a name; the gateway creates the first named administrator and
// answers with their personal access token, shown once. The use is
// recorded in PostgreSQL, so the secret is refused from then on, on every
// replica and after every restart.
//
// The token is compared in constant time and never logged, echoed or
// stored. A wrong one counts as a failed console sign-in from the client's
// address (admin.login_lockout), so guesses are limited per client; with
// the lockout turned off for sign-in, setup still applies its defaults.

// setupOffered reports whether this configuration can still hand out the
// first administrator: the flag is on, a usable token is configured and no
// shared admin token exists. The database decides the rest.
func setupOffered(c *config.Config) bool {
	return c.SetupTokenConfigured() && !c.SharedAdminTokenConfigured()
}

// setupPending reports whether the gateway waits for its first
// administrator. A spent token is remembered: the state never goes back.
func (s *Server) setupPending(r *http.Request) (bool, error) {
	if !setupOffered(s.current(r)) || s.setupDone.Load() {
		return false, nil
	}
	if s.store == nil {
		return false, errNoStorage
	}
	// The sign-in page, unauthenticated: the unreserved share.
	ctx, cancel := s.requestStoreContext(r.Context(), 2*time.Second)
	defer cancel()
	done, err := s.store.ConsoleSetupDone(ctx)
	if err != nil {
		return false, err
	}
	if done {
		s.setupDone.Store(true)
	}
	return !done, nil
}

// setupState tells the sign-in page whether to show the first-visit screen.
// It says nothing a failed sign-in would not: no name, no secret.
func (s *Server) setupState(w http.ResponseWriter, r *http.Request) {
	if !s.adminEnabled(w, r) {
		return
	}
	pending, err := s.setupPending(r)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Setup state unavailable", err)
		return
	}
	corekit.WriteJSON(w, 200, map[string]bool{"required": pending})
}

// boundedSetup admits the public setup request like a sign-in: same origin,
// shared capacity, a read deadline and a small body.
func (s *Server) boundedSetup(w http.ResponseWriter, r *http.Request) {
	s.boundedPublicBody(w, r, 2048, s.completeSetup)
}

// setupLockoutPolicy is admin.login_lockout, or its defaults when the
// operator turned the lockout off for sign-in: guessing the setup token is
// always limited per client address.
func setupLockoutPolicy(c *config.Config) config.LoginLockoutPolicy {
	p := c.Admin.LoginLockoutPolicy()
	if !p.Enabled() {
		p = config.Admin{}.LoginLockoutPolicy()
	}
	return p
}

func (s *Server) completeSetup(w http.ResponseWriter, r *http.Request) {
	c := s.current(r)
	// Before any comparison: during a lockout the right token is refused
	// like a wrong one.
	attempt, admitted := s.beginLoginUnder(w, r, setupLockoutPolicy(c))
	if !admitted {
		return
	}
	defer attempt.finish()
	var in struct {
		SetupToken string `json:"setup_token"`
		Name       string `json:"name"`
	}
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(&in) != nil || d.Decode(new(any)) != io.EOF || in.SetupToken == "" || len(in.SetupToken) > config.SetupTokenMaxLength {
		problem(w, 400, "invalid_request", "Invalid setup request")
		return
	}
	name := strings.TrimSpace(in.Name)
	if len(name) < 2 || len(name) > 128 || strings.ContainsAny(name, "\r\n\x00") {
		problem(w, 400, "invalid_request", "The name needs 2 to 128 characters on one line")
		return
	}
	// Closed first, whatever was sent: once an administrator exists the
	// answer does not depend on the token, so it confirms nothing about it.
	pending, err := s.setupPending(r)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Setup state unavailable", err)
		return
	}
	if !pending {
		refuseSetupDone(w)
		return
	}
	presented := sha256.Sum256([]byte(in.SetupToken))
	expected := sha256.Sum256([]byte(config.Secret(c.Admin.SetupTokenEnv)))
	if subtle.ConstantTimeCompare(presented[:], expected[:]) != 1 {
		attempt.fail(r)
		problem(w, 401, "unauthorized", "Invalid setup token")
		return
	}
	// A failure from the same address may have started a lockout while this
	// token was being checked: nothing is created during a lockout.
	if attempt.lockedBeforeSession(w) {
		return
	}
	secret := "gw_console_" + corekit.RandomHex(32)
	digest := sha256.Sum256([]byte(secret))
	ctx, cancel := s.requestStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	user, err := s.store.CompleteConsoleSetup(ctx, name, digest[:], requestIDOf(r))
	switch {
	case errors.Is(err, store.ErrConsoleSetupDone):
		s.setupDone.Store(true)
		refuseSetupDone(w)
	case errors.Is(err, store.ErrIdentityExists):
		problem(w, 409, "credential_collision", "Generated credential collision; retry")
	case err != nil:
		s.fail(w, r, 503, "storage_unavailable", "The first administrator could not be created", err)
	default:
		s.setupDone.Store(true)
		if s.log != nil {
			s.log.InfoContext(r.Context(), "console_setup_completed", "request_id", requestIDOf(r), "user_id", user.ID)
		}
		w.Header().Set("Cache-Control", "no-store")
		corekit.WriteJSON(w, 201, map[string]any{"user": user, "secret": secret})
	}
}

// lastAdministratorGuard protects the only active global administrator of a
// gateway that has no shared admin token: without either, nobody could
// sign in again, and setup is never offered twice.
func lastAdministratorGuard(ctx context.Context, c *config.Config) context.Context {
	if c.SharedAdminTokenConfigured() {
		return ctx
	}
	return store.WithLastAdministratorGuard(ctx)
}

func refuseLastAdministrator(w http.ResponseWriter) {
	problem(w, 409, "last_administrator", "This is the only active administrator and no shared admin token is configured. Create another administrator first")
}

func refuseSetupDone(w http.ResponseWriter) {
	problem(w, 409, "setup_unavailable", "Setup is not available: this gateway already has an administrator, or no setup token is configured. Sign in instead")
}

// CheckConsoleAdministrator is the boot's answer to "can anybody open this
// console?" for a gateway without a shared admin token. A database that
// never had an administrator needs a usable setup token: with none, the
// start stops, as a missing admin token always stopped it. Once setup was
// done the token may be gone from the environment; then the gateway starts,
// and says so loudly when no administrator is active any more.
func CheckConsoleAdministrator(ctx context.Context, db *store.Store, c *config.Config, log *slog.Logger) error {
	if !c.Features["ui"] || c.SharedAdminTokenConfigured() {
		return nil
	}
	ever, active, err := db.ConsoleAdministrators(ctx)
	if err != nil {
		return err
	}
	switch {
	case !ever && !c.SetupTokenConfigured():
		log.Warn("console_without_administrator", "detail", c.NoAdministratorCredential().Error())
	case !ever:
		log.Info("console_setup_pending", "detail", "this gateway has no administrator yet: open /ui/ and create the first one with the setup token", "variable", c.Admin.SetupTokenEnv)
	case active == 0:
		log.Error("console_without_administrator", "detail", "no active administrator and no shared admin token: nobody can administer the console, and setup is not offered twice; set the admin token variable to the SHA-256 of a new token (gateway keygen) and restart", "variable", c.Admin.TokenSHA256Env)
	}
	return nil
}
