package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"sync"
	"testing"
	"time"
)

func customRoleFixture(t *testing.T) (*Store, context.Context, config.CustomRolesConfig, string, string) {
	t.Helper()
	s := validatorStore(t)
	ctx := t.Context()
	if _, e := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source)VALUES('custom-team','Custom roles','console')`); e != nil {
		t.Fatal(e)
	}
	first := ownershipUser(t, s, ctx, "team_admin", "custom-team")
	second := ownershipUser(t, s, ctx, "team_admin", "custom-team")
	role := config.CustomRole{ID: "key-operator", Name: "Key operator", BaseRole: "team_admin", Permissions: []string{"session:read", "config:read", "keys:read", "keys:create", "keys:rotate"}}
	base := config.CustomRolesConfig{Roles: []config.CustomRole{role}, Bindings: []config.CustomRoleBinding{{UserID: first, RoleID: role.ID}, {UserID: second, RoleID: role.ID}}}
	if e := s.EnsureCustomRoleBase(ctx, base); e != nil {
		t.Fatal(e)
	}
	ctx = WithCustomRoleManagement(WithCustomRoleContext(ctx, base, true), true)
	return s, ctx, base, first, second
}
func customRoleControl(t *testing.T, s *Store, ctx context.Context) int64 {
	t.Helper()
	var v int64
	if e := s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&v); e != nil {
		t.Fatal(e)
	}
	return v
}
func customRoleUserVersion(t *testing.T, s *Store, ctx context.Context, user string) int64 {
	t.Helper()
	var v int64
	if e := s.pool.QueryRow(ctx, `SELECT version FROM gateway_console_users WHERE id=$1`, user).Scan(&v); e != nil {
		t.Fatal(e)
	}
	return v
}
func customRoleCreate(s *Store, ctx context.Context, user, id string, v int64) error {
	d := sha256.Sum256([]byte(id))
	return s.CreateManagedKey(ctx, ManagedKey{ID: id, Alias: id, Principal: "app", Kind: "virtual", Team: "custom-team", AllowedModels: []string{"public"}, Scopes: []string{"route:chat"}}, d[:], "request-"+id, v, user)
}
func TestCustomRoleLiveAuthorityCASAndRawReferencesPostgres(t *testing.T) {
	s, ctx, base, user, _ := customRoleFixture(t)
	current := func() *ConsoleUser {
		t.Helper()
		u, e := s.GetActiveConsoleUser(ctx, user)
		if e != nil || u == nil {
			t.Fatal("user lookup", e)
		}
		return u
	}
	if u := current(); !u.CustomRoleValid || u.CustomRoleID != "key-operator" {
		t.Fatal("missing initial proof", u)
	}
	// A console clearing mask is explicit authority, unlike corrupt declared NULL.
	if _, e := s.SetUserCustomRole(ctx, user, nil, 0, customRoleControl(t, s, ctx), "clear"); e != nil {
		t.Fatal(e)
	}
	if u := current(); !u.CustomRoleValid || u.CustomRoleID != "" {
		t.Fatal("valid console mask did not clear", u)
	}
	role := config.CustomRole{ID: "key-operator", Name: "Override", BaseRole: "team_admin", Permissions: []string{"keys:rotate"}}
	v, e := s.UpsertCustomRole(ctx, role, customRoleControl(t, s, ctx), "role-set")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.UpsertCustomRole(ctx, role, v-1, "stale"); !errors.Is(e, ErrConflict) {
		t.Fatal("stale control accepted", e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_custom_role_base SET body=jsonb_set(body,ARRAY['bindings',$1::text],'null'::jsonb)WHERE id=1`, user); e != nil {
		t.Fatal(e)
	}
	if u := current(); u.CustomRoleValid || u.CustomRoleID == "" {
		t.Fatal("corrupt declared NULL restored builtin authority", u)
	}
	// Restore original trusted declaration with its exact fingerprint unchanged.
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_custom_role_base SET body=jsonb_set(body,ARRAY['bindings',$1::text],to_jsonb('key-operator'::text))WHERE id=1`, user); e != nil {
		t.Fatal(e)
	}
	if u := current(); !u.CustomRoleValid || u.CustomRoleID != "" {
		t.Fatal("mask should remain an authorized clear", u)
	}
	// Both declared users are masked; raw references still prevent base-role edits.
	catalog, e := s.CustomRoleCatalog(ctx, base)
	if e != nil {
		t.Fatal(e)
	}
	for _, b := range catalog.Bindings {
		if b.UserID == user {
			continue
		}
		if _, e = s.SetUserCustomRole(ctx, b.UserID, nil, b.UserVersion, customRoleControl(t, s, ctx), "clear-second"); e != nil {
			t.Fatal(e)
		}
	}
	changed := role
	changed.BaseRole = "viewer"
	changed.Permissions = []string{"config:read"}
	if _, e = s.UpsertCustomRole(ctx, changed, customRoleControl(t, s, ctx), "bad-base"); !errors.Is(e, ErrCustomRoleInvalid) {
		t.Fatal("masked YAML reference lost base-role protection", e)
	}
	if _, e = s.UpdateConsoleUser(ctx, user, "Changed", "viewer", nil, customRoleUserVersion(t, s, ctx, user), "admin", "bad-user-base"); !errors.Is(e, ErrCustomRoleInvalid) {
		t.Fatal("masked user base-role edit accepted", e)
	}
	if _, e = s.DeleteUserCustomRoleOverride(ctx, user, customRoleUserVersion(t, s, ctx, user), customRoleControl(t, s, ctx), "revert-user"); e != nil {
		t.Fatal(e)
	}
	role.Disabled = true
	if _, e = s.UpsertCustomRole(ctx, role, customRoleControl(t, s, ctx), "disable"); e != nil {
		t.Fatal(e)
	}
	if u := current(); u.CustomRoleValid || u.CustomRoleID == "" {
		t.Fatal("disabled restored builtin", u)
	}
	role.Disabled = false
	if _, e = s.UpsertCustomRole(ctx, role, customRoleControl(t, s, ctx), "enable"); e != nil {
		t.Fatal(e)
	}
	if _, e = s.pool.Exec(ctx, `INSERT INTO gateway_feature_overrides(id,enabled)VALUES('custom_roles',false)`); e != nil {
		t.Fatal(e)
	}
	if u := current(); u.CustomRoleValid || u.CustomRoleID == "" {
		t.Fatal("flag OFF restored builtin", u)
	}
	if _, e = s.pool.Exec(ctx, `DELETE FROM gateway_feature_overrides WHERE id='custom_roles'`); e != nil {
		t.Fatal(e)
	}
	removed := config.CloneCustomRoles(base)
	removed.Bindings = nil
	driftCtx := WithCustomRoleManagement(WithCustomRoleContext(ctx, removed, true), true)
	if u, e := s.GetActiveConsoleUser(driftCtx, user); e != nil || u.CustomRoleValid || u.CustomRoleID == "" {
		t.Fatal("unadopted YAML removal restored builtin", e)
	}
	// Console-only role remains in use via the remaining raw YAML bindings.
	if _, e = s.DeleteCustomRoleOverride(ctx, role.ID, customRoleControl(t, s, ctx), "revert-role"); e != nil {
		t.Fatal("same-base YAML revert should succeed", e)
	}
	if _, e = s.AdoptCustomRoleBase(driftCtx, removed, customRoleControl(t, s, ctx), "adopt-removal"); e != nil {
		t.Fatal(e)
	}
	if u, e := s.GetActiveConsoleUser(driftCtx, user); e != nil || !u.CustomRoleValid || u.CustomRoleID != "" {
		t.Fatal("explicit adoption did not remove binding", e)
	}
	// A console-only role cannot be deleted while an adopted YAML reference remains,
	// even if the effective assignment is explicitly cleared.
	console := role
	console.ID = "console-only"
	if _, e = s.UpsertCustomRole(driftCtx, console, customRoleControl(t, s, ctx), "new-role"); e != nil {
		t.Fatal(e)
	}
	declaration := config.CloneCustomRoles(removed)
	declaration.Bindings = []config.CustomRoleBinding{{UserID: user, RoleID: console.ID}}
	declarationCtx := WithCustomRoleManagement(WithCustomRoleContext(ctx, declaration, true), true)
	if _, e = s.AdoptCustomRoleBase(declarationCtx, declaration, customRoleControl(t, s, ctx), "declare-ref"); e != nil {
		t.Fatal(e)
	}
	if _, e = s.SetUserCustomRole(declarationCtx, user, nil, customRoleUserVersion(t, s, ctx, user), customRoleControl(t, s, ctx), "mask-ref"); e != nil {
		t.Fatal(e)
	}
	if _, e = s.DeleteCustomRoleOverride(declarationCtx, console.ID, customRoleControl(t, s, ctx), "delete-referenced"); !errors.Is(e, ErrCustomRoleReferenced) {
		t.Fatal("masked YAML ref permitted role deletion", e)
	}
	if _, e = s.AdoptCustomRoleBase(driftCtx, removed, customRoleControl(t, s, ctx), "remove-declared-ref"); e != nil {
		t.Fatal(e)
	}
	if _, e = s.DeleteCustomRoleOverride(driftCtx, console.ID, customRoleControl(t, s, ctx), "delete-unreferenced"); e != nil {
		t.Fatal(e)
	}
}

func TestCustomRoleLockedRevocationAndConcurrentKeyWritersPostgres(t *testing.T) {
	s, ctx, base, first, second := customRoleFixture(t)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Two distinct user locks serialize at control without a SHARE→UPDATE upgrade.
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	version := customRoleControl(t, s, ctx)
	for i, user := range []string{first, second} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results <- customRoleCreate(s, ctx, user, fmt.Sprintf("parallel-key-%d", i), version)
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	for e := range results {
		if e != nil {
			t.Fatal("concurrent writer", e)
		}
	}
	blocker, e := s.pool.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer blocker.Rollback(context.Background())
	var pid int
	if e = blocker.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); e != nil {
		t.Fatal(e)
	}
	if _, e = blocker.Exec(ctx, `SELECT id FROM gateway_console_users WHERE id=$1 FOR UPDATE`, first); e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() { done <- customRoleCreate(s, ctx, first, "revoked-while-waiting", version) }()
	// Positive DB witness of the actual create waiting on the user lock, not a sleep.
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		if e = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1::integer=ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting); e != nil {
			t.Fatal(e)
		}
		if waiting {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("writer never reached lock", ctx.Err())
		case <-ticker.C:
		}
	}
	role := config.CloneCustomRole(base.Roles[0])
	role.Permissions = []string{"session:read", "keys:rotate"}
	if _, e = s.UpsertCustomRole(ctx, role, version, "remove-create"); e != nil {
		t.Fatal(e)
	}
	if e = blocker.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	if e = <-done; !errors.Is(e, ErrCustomRoleDenied) {
		t.Fatal("waiting writer retained revoked permission", e)
	}
	var count int
	if e = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_managed_keys WHERE id='revoked-while-waiting'`).Scan(&count); e != nil || count != 0 {
		t.Fatal("denied writer persisted key", count, e)
	}
}

func TestCustomRoleScheduledRotationRechecksWithdrawnActionPostgres(t *testing.T) {
	s, ctx, base, user, _ := customRoleFixture(t)
	v := customRoleControl(t, s, ctx)
	if e := customRoleCreate(s, ctx, user, "scheduled-custom", v); e != nil {
		t.Fatal(e)
	}
	c := &config.Config{Features: map[string]bool{"scheduled_key_rotation": true}}
	c.KeySecurityBaseFingerprint = c.Security.KeySecurityFingerprint()
	secure := WithKeySecurityContext(ctx, c, v)
	var now time.Time
	if e := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		t.Fatal(e)
	}
	digest := sha256.Sum256([]byte("custom-prepared"))
	nonce := sha256.Sum256([]byte("custom-confirm"))
	p, e := s.PrepareManagedKeyRotation(secure, PrepareManagedKeyRotationInput{KeyID: "scheduled-custom", UserID: user, ActivateAt: now.Add(time.Hour), Digest: digest[:], ConfirmationDigest: nonce[:], RequestID: "prepare-custom"})
	if e != nil {
		t.Fatal(e)
	}
	_, e = s.ConfirmManagedKeyRotation(secure, ConfirmManagedKeyRotationInput{KeyID: "scheduled-custom", UserID: user, Version: p.Version, Digest: nonce[:], RequestID: "confirm-custom"})
	if e != nil {
		t.Fatal(e)
	}
	role := config.CloneCustomRole(base.Roles[0])
	role.Permissions = []string{"keys:read"}
	if _, e = s.UpsertCustomRole(ctx, role, v, "withdraw-rotate"); e != nil {
		t.Fatal(e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_key_rotation_schedules SET activate_at=clock_timestamp()-interval '1 second' WHERE key_id='scheduled-custom'`); e != nil {
		t.Fatal(e)
	}
	result, e := s.RunKeyLifecycle(WithKeySecurityContext(ctx, c, customRoleControl(t, s, ctx)))
	if e != nil || result.Blocked != 1 || result.Activated != 0 {
		t.Fatal("revoked action did not terminally block", result, e)
	}
	var state, code string
	var current int64
	if e = s.pool.QueryRow(ctx, `SELECT r.status,r.last_error,k.credential_version FROM gateway_key_rotation_schedules r JOIN gateway_managed_keys k ON k.id=r.key_id WHERE r.key_id='scheduled-custom'`).Scan(&state, &code, &current); e != nil || state != "blocked" || code != "custom_role_denied" || current != 0 {
		t.Fatal("wrong denied state", state, code, current, e)
	}
	if key, e := s.lookupManagedCredential(ctx, digest[:]); e != nil || key != nil {
		t.Fatal("blocked staged credential authenticates", e)
	}
	original := sha256.Sum256([]byte("scheduled-custom"))
	if key, e := s.lookupManagedCredential(ctx, original[:]); e != nil || key == nil {
		t.Fatal("old credential was retired on denial", e)
	}
}
