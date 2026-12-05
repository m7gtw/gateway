package store

import (
	"errors"
	"strings"
	"sync"
	"testing"
)

// Real PostgreSQL upgrade from the original constraint preserves links and
// approvals and supports every issuer admitted by SAML configuration.
func TestFederatedJITIssuerCapacityUpgrade(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	id, _, err := s.CreateFederatedUser(ctx, "saml", "urn:idp:existing", "existing", "existing", "", true, 1000, "before-upgrade")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM gateway_schema_migrations WHERE version=115;
 ALTER TABLE gateway_federated_identities DROP CONSTRAINT gateway_federated_identities_issuer_check;
 ALTER TABLE gateway_federated_identities ADD CONSTRAINT gateway_federated_identities_issuer_check CHECK(char_length(issuer) BETWEEN 1 AND 1024)`); err != nil {
		t.Fatal(err)
	}
	// Preserve the actual original migration receipt across the upgrade.
	var before string
	if err := s.pool.QueryRow(ctx, `SELECT applied_at::text FROM gateway_schema_migrations WHERE version=108`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var after string
	if err := s.pool.QueryRow(ctx, `SELECT applied_at::text FROM gateway_schema_migrations WHERE version=108`).Scan(&after); err != nil || before != after {
		t.Fatal("migration108 history changed", err)
	}
	if got, state, err := s.FederatedUser(ctx, "saml", "urn:idp:existing", "existing"); err != nil || got != id || state != "pending" {
		t.Fatal("existing identity lost during upgrade", got, state, err)
	}
	for _, length := range []int{1024, 1025, 2048} {
		issuer := "urn:idp:" + strings.Repeat("x", length-len("urn:idp:"))
		if _, created, err := s.CreateFederatedUser(ctx, "saml", issuer, "new", "new", "", true, 1000, "after-upgrade"); err != nil || !created {
			t.Fatal("admitted issuer could not be persisted", length, created, err)
		}
	}
	if _, _, err := s.CreateFederatedUser(ctx, "saml", strings.Repeat("x", 2049), "too-long", "too-long", "", true, 1000, "refused"); err == nil {
		t.Fatal("issuer above the persisted bound was accepted")
	}
}

// On real PostgreSQL: a verified federated identity gets exactly one
// local user, with the user role and no teams, pending until an administrator
// decides; a rejected or decided identity is never created again.
func TestFederatedJITLifecycle(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	id, created, err := s.CreateFederatedUser(ctx, "oidc", "https://idp.example", "sub-1", "ana@example.com", "ana@example.com", true, 1000, "req-1")
	if err != nil || !created || id == "" {
		t.Fatal(id, created, err)
	}
	if _, err := s.GetActiveConsoleUser(ctx, id); !errors.Is(err, ErrIdentityNotFound) {
		t.Fatal("pending user is active", err)
	}
	again, created, err := s.CreateFederatedUser(ctx, "oidc", "https://idp.example", "sub-1", "other", "ana@example.com", true, 1000, "req-2")
	if err != nil || created || again != id {
		t.Fatal("second login created another user", again, created, err)
	}
	if got, state, err := s.FederatedUser(ctx, "oidc", "https://idp.example", "sub-1"); err != nil || got != id || state != "pending" {
		t.Fatal(got, state, err)
	}
	// The same subject under another protocol or issuer is another identity.
	if other, _, _ := s.CreateFederatedUser(ctx, "saml", "https://idp.example", "sub-1", "ana", "", true, 1000, "req-3"); other == id {
		t.Fatal("protocols share a link")
	}
	if ok, err := s.FederatedSessionUser(ctx, "oidc", id); err != nil || ok {
		t.Fatal("pending link holds a session", ok, err)
	}
	users, err := s.ListConsoleUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, u := range users {
		if u.ID == id {
			found = u.Provisioning == "jit" && u.Approval == "pending" && u.Federation == "oidc" && u.Role == "user" && u.DisabledAt != nil
		}
	}
	if !found {
		t.Fatal("pending JIT user not listed as such")
	}
	if err := s.DecideFederatedUser(ctx, id, true, "admin", "req-4"); err != nil {
		t.Fatal(err)
	}
	user, err := s.GetActiveConsoleUser(ctx, id)
	if err != nil || user.Role != "user" || len(user.TeamIDs) != 0 {
		t.Fatal("approved user", user, err)
	}
	if ok, err := s.FederatedSessionUser(ctx, "oidc", id); err != nil || !ok {
		t.Fatal("approved link has no session", ok, err)
	}
	if err := s.DecideFederatedUser(ctx, id, false, "admin", "req-5"); !errors.Is(err, ErrJITNotPending) {
		t.Fatal("decided twice", err)
	}

	rejected, _, err := s.CreateFederatedUser(ctx, "saml", "https://idp.example", "sub-2", "bob", "", true, 1000, "req-6")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DecideFederatedUser(ctx, rejected, false, "admin", "req-7"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetActiveConsoleUser(ctx, rejected); !errors.Is(err, ErrIdentityNotFound) {
		t.Fatal("rejected user is active", err)
	}
	if again, created, err := s.CreateFederatedUser(ctx, "saml", "https://idp.example", "sub-2", "bob", "", true, 1000, "req-8"); err != nil || created || again != rejected {
		t.Fatal("rejected identity was created again", again, created, err)
	}
	// SCIM can never reactivate a rejection: it is the console's decision.
	if err := s.ReactivateSCIMUser(ctx, rejected, "req-9"); err == nil {
		t.Fatal("SCIM reactivated a rejected JIT user")
	}
	if err := s.DecideFederatedUser(ctx, "usr_missing", true, "admin", "req-10"); !errors.Is(err, ErrJITNotPending) {
		t.Fatal("decided a missing user", err)
	}

	// Without approval the user is active at once (it still has no teams).
	open, created, err := s.CreateFederatedUser(ctx, "oidc", "https://idp.example", "sub-3", "cy", "cy@example.com", false, 1000, "req-11")
	if err != nil || !created {
		t.Fatal(err)
	}
	if _, err := s.GetActiveConsoleUser(ctx, open); err != nil {
		t.Fatal("unapproved-mode user not active", err)
	}
	if ok, _ := s.FederatedSessionUser(ctx, "oidc", open); !ok {
		t.Fatal("unapproved-mode link has no session")
	}
	// The pending cap: with sub-1 approved, sub-1 under saml is the one pending.
	if _, _, err := s.CreateFederatedUser(ctx, "oidc", "https://idp.example", "over-cap", "x", "", true, 1, "req-12"); !errors.Is(err, ErrJITPendingLimit) {
		t.Fatal("pending cap not enforced", err)
	}
	if _, _, err := s.CreateFederatedUser(ctx, "oidc", "https://idp.example", "under-cap", "y", "", true, 2, "req-13"); err != nil {
		t.Fatal("pending under the cap refused", err)
	}
}

// Concurrent first logins of one identity create one user.
func TestFederatedJITConcurrentFirstLogins(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	var wg sync.WaitGroup
	ids := make([]string, 8)
	errs := make([]error, 8)
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ids[i], _, errs[i] = s.CreateFederatedUser(ctx, "oidc", "https://idp.example", "race", "race", "", true, 1000, "race")
		}(i)
	}
	wg.Wait()
	for i := range ids {
		if errs[i] != nil || ids[i] != ids[0] {
			t.Fatal("concurrent logins diverged", ids, errs)
		}
	}
	var users int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_console_users WHERE name='race'`).Scan(&users); err != nil || users != 1 {
		t.Fatal("users created", users, err)
	}
}
