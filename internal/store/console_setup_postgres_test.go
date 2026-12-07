package store

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"testing"
)

func setupDigest(seed string) []byte {
	d := sha256.Sum256([]byte("setup " + seed))
	return d[:]
}

func setupCounts(t *testing.T, s *Store) (rows, admins, audits int) {
	t.Helper()
	if err := s.pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM gateway_console_setup),(SELECT count(*) FROM gateway_console_users WHERE role='admin'),(SELECT count(*) FROM gateway_identity_audit WHERE action='console_setup.complete')`).Scan(&rows, &admins, &audits); err != nil {
		t.Fatal(err)
	}
	return rows, admins, audits
}

// The setup token is spent exactly once: of many concurrent calls through
// two replicas, one creates the administrator and every other is refused,
// and so is every later call.
func TestConsoleSetupIsSpentOnceAcrossReplicasPostgres(t *testing.T) {
	a, ctx := inventoryTestStore(t)
	b := secondReplica(t, a)
	if done, err := a.ConsoleSetupDone(ctx); err != nil || done {
		t.Fatal("a fresh database is waiting for its first administrator", done, err)
	}
	const callers = 24
	var wg sync.WaitGroup
	results := make([]error, callers)
	users := make([]ConsoleUser, callers)
	start := make(chan struct{})
	for i := range callers {
		wg.Go(func() {
			s := a
			if i%2 == 1 {
				s = b
			}
			<-start
			users[i], results[i] = s.CompleteConsoleSetup(ctx, fmt.Sprintf("Admin %d", i), setupDigest(fmt.Sprint(i)), fmt.Sprintf("req-setup-%d", i))
		})
	}
	close(start)
	wg.Wait()
	won := -1
	for i, err := range results {
		switch {
		case err == nil && won == -1:
			won = i
		case err == nil:
			t.Fatalf("callers %d and %d both created an administrator", won, i)
		case !errors.Is(err, ErrConsoleSetupDone):
			t.Fatalf("caller %d: %v", i, err)
		}
	}
	if won == -1 {
		t.Fatal("no caller created the administrator")
	}
	if rows, admins, audits := setupCounts(t, a); rows != 1 || admins != 1 || audits != 1 {
		t.Fatalf("rows=%d admins=%d audits=%d, want one of each", rows, admins, audits)
	}
	var userID, requestID string
	if err := a.pool.QueryRow(ctx, `SELECT user_id,request_id FROM gateway_console_setup WHERE id=1`).Scan(&userID, &requestID); err != nil || userID != users[won].ID || requestID != fmt.Sprintf("req-setup-%d", won) {
		t.Fatal("the setup row names another call", userID, requestID, err)
	}
	// The credential that won signs in as a global administrator; no other does.
	if u, err := b.LookupConsoleUserByToken(ctx, setupDigest(fmt.Sprint(won))); err != nil || u.ID != userID || u.Role != "admin" || len(u.TeamIDs) != 0 {
		t.Fatalf("winner lookup: %+v %v", u, err)
	}
	if _, err := b.LookupConsoleUserByToken(ctx, setupDigest(fmt.Sprint((won+1)%callers))); !errors.Is(err, ErrIdentityNotFound) {
		t.Fatal("a refused call left a credential", err)
	}
	// A repeat of any call, the winner's included, writes nothing.
	for _, s := range []*Store{a, b} {
		if _, err := s.CompleteConsoleSetup(ctx, "Again", setupDigest(fmt.Sprint(won)), "req-again"); !errors.Is(err, ErrConsoleSetupDone) {
			t.Fatal("reuse:", err)
		}
		if done, err := s.ConsoleSetupDone(ctx); err != nil || !done {
			t.Fatal("done", done, err)
		}
	}
	// The state outlives the administrator: disabled, the token stays spent.
	if _, err := a.pool.Exec(ctx, `UPDATE gateway_console_users SET disabled_at=now() WHERE id=$1`, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.CompleteConsoleSetup(ctx, "After", setupDigest("after"), "req-after"); !errors.Is(err, ErrConsoleSetupDone) {
		t.Fatal("after the administrator was disabled:", err)
	}
	if rows, admins, audits := setupCounts(t, a); rows != 1 || admins != 1 || audits != 1 {
		t.Fatalf("after reuse: rows=%d admins=%d audits=%d", rows, admins, audits)
	}
}

// An administrator created any other way closes setup too, and the refused
// call leaves no setup row behind.
func TestConsoleSetupRefusedOnceAnAdministratorExistsPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.CreateConsoleUser(ctx, "Existing admin", "admin", nil, setupDigest("existing"), "bootstrap_admin", "req-existing"); err != nil {
		t.Fatal(err)
	}
	if done, err := s.ConsoleSetupDone(ctx); err != nil || !done {
		t.Fatal("an administrator exists", done, err)
	}
	if _, err := s.CompleteConsoleSetup(ctx, "Late", setupDigest("late"), "req-late"); !errors.Is(err, ErrConsoleSetupDone) {
		t.Fatal(err)
	}
	if rows, admins, audits := setupCounts(t, s); rows != 0 || admins != 1 || audits != 0 {
		t.Fatalf("rows=%d admins=%d audits=%d", rows, admins, audits)
	}
	// A viewer is not an administrator: a gateway with only viewers waits.
	v, vctx := inventoryTestStore(t)
	if _, err := v.CreateConsoleUser(vctx, "Viewer", "viewer", nil, setupDigest("viewer"), "bootstrap_admin", "req-viewer"); err != nil {
		t.Fatal(err)
	}
	if done, err := v.ConsoleSetupDone(vctx); err != nil || done {
		t.Fatal("a viewer closed setup", done, err)
	}
}

// Migration 435: a fresh database has the table; an upgrade creates it; a
// second run changes nothing; the table holds one row at most.
func TestConsoleSetupMigrationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_console_setup(id,user_id) VALUES(2,'usr_x')`); err == nil {
		t.Fatal("a second setup row was accepted")
	}
	if _, err := s.pool.Exec(ctx, `DROP TABLE gateway_console_setup; DELETE FROM gateway_schema_migrations WHERE version=435`); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = migrateConsoleSetup(ctx, tx); err != nil {
			t.Fatal("run", run, err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if run == 1 {
			if _, err := s.CompleteConsoleSetup(ctx, "Upgraded", setupDigest("upgraded"), "req-upgraded"); err != nil {
				t.Fatal(err)
			}
		}
		var versions int
		if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_schema_migrations WHERE version=435`).Scan(&versions); err != nil || versions != 1 {
			t.Fatal("run", run, versions, err)
		}
		if rows, admins, _ := setupCounts(t, s); rows != 1 || admins != 1 {
			t.Fatal("run", run, "lost the setup state", rows, admins)
		}
	}
}

// The last-administrator guard: with it, the only active global
// administrator is neither disabled nor demoted, two administrators who
// disable each other at the same moment leave one, and without it (a
// gateway with a shared admin token) nothing changes.
func TestLastAdministratorGuardPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	other := secondReplica(t, s)
	guarded := WithLastAdministratorGuard(ctx)
	create := func(name string) ConsoleUser {
		t.Helper()
		u, err := s.CreateConsoleUser(ctx, name, "admin", nil, setupDigest(name), "test", "req-"+name)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	active := func() int {
		t.Helper()
		_, n, err := s.ConsoleAdministrators(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	only := create("only")
	if err := s.DisableConsoleUser(guarded, only.ID, "test", "req-d1"); !errors.Is(err, ErrLastAdministrator) {
		t.Fatal("disable the only administrator:", err)
	}
	if _, err := s.UpdateConsoleUser(guarded, only.ID, "Only", "viewer", nil, 0, "test", "req-u1"); !errors.Is(err, ErrLastAdministrator) {
		t.Fatal("demote the only administrator:", err)
	}
	// An edit that keeps the role is not a demotion.
	renamed, err := s.UpdateConsoleUser(guarded, only.ID, "Renamed", "admin", nil, 0, "test", "req-u2")
	if err != nil || renamed.Version != 1 {
		t.Fatal("rename the only administrator:", err)
	}
	// A viewer is never the last administrator.
	viewer, err := s.CreateConsoleUser(ctx, "viewer", "viewer", nil, setupDigest("guard-viewer"), "test", "req-v")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DisableConsoleUser(guarded, viewer.ID, "test", "req-d2"); err != nil {
		t.Fatal("disable a viewer:", err)
	}
	// Two administrators disabling each other through two replicas, many
	// times: one always remains.
	for round := range 8 {
		second := create(fmt.Sprintf("second-%d", round))
		pair := []string{only.ID, second.ID}
		errs := make([]error, 2)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i, st := range []*Store{s, other} {
			wg.Go(func() {
				<-start
				errs[i] = st.DisableConsoleUser(guarded, pair[i], "test", fmt.Sprintf("req-race-%d-%d", round, i))
			})
		}
		close(start)
		wg.Wait()
		refused := 0
		for i, err := range errs {
			switch {
			case errors.Is(err, ErrLastAdministrator):
				refused++
				only.ID = pair[i]
			case err != nil:
				t.Fatalf("round %d caller %d: %v", round, i, err)
			}
		}
		if refused != 1 || active() != 1 {
			t.Fatalf("round %d: refused=%d active=%d, want one of each", round, refused, active())
		}
	}
	// Without the guard the last administrator can be disabled, as before.
	if err := s.DisableConsoleUser(ctx, only.ID, "test", "req-d3"); err != nil || active() != 0 {
		t.Fatal("unguarded disable:", err, active())
	}
	if ever, _, err := s.ConsoleAdministrators(ctx); err != nil || !ever {
		t.Fatal("a disabled administrator still counts as having existed", ever, err)
	}
}
