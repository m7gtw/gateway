package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"runtime"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type promptDelegationFixture struct {
	s                   *Store
	c                   *config.Config
	base                config.PromptDelegations
	user, other, viewer string
	ctx                 context.Context
}

func delegatedPromptFixture(t *testing.T) promptDelegationFixture {
	t.Helper()
	s := validatorStore(t)
	ctx := t.Context()
	if _, e := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source)VALUES('prompt-one','One','console'),('prompt-two','Two','console'),('prompt-three','Three','console')`); e != nil {
		t.Fatal(e)
	}
	f := promptDelegationFixture{s: s, ctx: ctx}
	f.user = ownershipUser(t, s, ctx, "user", "prompt-one")
	f.other = ownershipUser(t, s, ctx, "team_admin", "prompt-two")
	f.viewer = ownershipUser(t, s, ctx, "team_viewer", "prompt-one")
	f.base = config.PromptDelegations{{Team: "prompt-one", Actions: config.PromptDelegationActions()}, {Team: "prompt-two", Actions: config.PromptDelegationActions()}}
	f.c = &config.Config{Features: map[string]bool{"prompt_registry": true, "prompt_management": true, "prompt_scoped_read": true, "prompt_scoped_write": true, "prompt_scoped_publish": true, "prompt_delegation_management": true, "console_users": true, "granular_rbac": true, "custom_roles": true}}
	if e := s.EnsurePromptDelegationBase(ctx, f.base); e != nil {
		t.Fatal(e)
	}
	if e := s.EnsureCustomRoleBase(ctx, config.CustomRolesConfig{}); e != nil {
		t.Fatal(e)
	}
	return f
}
func (f promptDelegationFixture) version(t *testing.T) int64 {
	t.Helper()
	var v int64
	if e := f.s.pool.QueryRow(f.ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&v); e != nil {
		t.Fatal(e)
	}
	return v
}
func (f promptDelegationFixture) actor(t *testing.T, user string) context.Context {
	t.Helper()
	ctx := WithCustomRoleContext(WithAuditActor(f.ctx, user), config.CustomRolesConfig{}, true)
	return WithPromptDelegationContext(ctx, f.c, f.version(t), f.base)
}
func delegatedDefinition(id, team string) config.PromptDefinition {
	return config.PromptDefinition{ID: id, Team: team, Name: "Delegated fixture", SchemaProfile: config.PromptSchemaProfile, Messages: []config.PromptMessage{{Role: "system", Content: "synthetic static instruction"}}, Variables: map[string]config.PromptVariable{}}
}
func delegatedBase(t *testing.T, p *config.PromptDefinition) PromptBase {
	t.Helper()
	base := PromptBase{}
	if p != nil {
		fp, e := config.PromptFingerprint(*p)
		if e != nil {
			t.Fatal(e)
		}
		base.Definition = p
		base.Fingerprint = fp
		base.IDs = []string{p.ID}
	}
	fp := base.Fingerprint
	base.ExpectedFingerprint = &fp
	return base
}
func promptMetadataSnapshot(t *testing.T, f promptDelegationFixture, id string) string {
	t.Helper()
	var raw string
	if e := f.s.pool.QueryRow(f.ctx, `SELECT json_build_object('state',(SELECT jsonb_build_array(version,current_revision,published_revision,disabled,deleted,base_fingerprint)FROM gateway_prompt_states WHERE id=$1),'revisions',(SELECT count(*)FROM gateway_prompt_revisions WHERE prompt_id=$1),'audit',(SELECT count(*)FROM gateway_control_audit),'control',(SELECT version FROM gateway_control_state WHERE id=1))::text`, id).Scan(&raw); e != nil {
		t.Fatal(e)
	}
	return raw
}
func waitPromptSQLBlock(t *testing.T, s *Store, ctx context.Context, blocker int, fragment string, excluded ...int) int {
	t.Helper()
	ignored := 0
	if len(excluded) > 0 {
		ignored = excluded[0]
	}
	deadline, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		var pid int
		e := s.pool.QueryRow(deadline, `SELECT pid FROM pg_stat_activity WHERE pid<>$3 AND ($1::integer=ANY(pg_blocking_pids(pid)) OR EXISTS(SELECT 1 FROM unnest(pg_blocking_pids(pid)) b WHERE $1::integer=ANY(pg_blocking_pids(b)))) AND query LIKE $2 ORDER BY pid LIMIT 1`, blocker, "%"+fragment+"%", ignored).Scan(&pid)
		if e == nil {
			return pid
		}
		if !errors.Is(e, pgx.ErrNoRows) {
			t.Fatal("lock witness", e)
		}
		if deadline.Err() != nil {
			t.Fatal("expected live SQL lock waiter absent", deadline.Err())
		}
		runtime.Gosched()
	}
}
func TestPromptDelegationDraftPrivacyAndOperatorPinsPostgres(t *testing.T) {
	f := delegatedPromptFixture(t)
	p := delegatedDefinition("owned", "prompt-one")
	base := delegatedBase(t, nil)
	state, e := f.s.SavePrompt(f.actor(t, f.user), p, 0, base, "draft-one")
	if e != nil {
		t.Fatal(e)
	}
	noPublisher := *f.c
	noPublisher.Features = map[string]bool{}
	for k, v := range f.c.Features {
		noPublisher.Features[k] = v
	}
	noPublisher.Features["prompt_scoped_publish"] = false
	deniedCtx := WithPromptDelegationContext(f.actor(t, f.user), &noPublisher, f.version(t), f.base)
	before := promptMetadataSnapshot(t, f, p.ID)
	if _, e = f.s.PublishPrompt(deniedCtx, p.ID, state.Version, 1, base, "no-publish"); !errors.Is(e, ErrPromptDelegationDenied) {
		t.Fatal("publisher flag bypass", e)
	}
	if _, e = f.s.PublishPrompt(f.actor(t, f.user), p.ID, state.Version, 0, base, "no-materialize"); !errors.Is(e, ErrPromptDraftOnly) {
		t.Fatal("scoped materialization", e)
	}
	if before != promptMetadataSnapshot(t, f, p.ID) {
		t.Fatal("denied publish mutated history")
	}
	oldGlobal := f.version(t)
	state, e = f.s.PublishPrompt(f.actor(t, f.user), p.ID, state.Version, 1, base, "publish-one")
	if e != nil || f.version(t) != oldGlobal+1 {
		t.Fatal("publication did not advance global fence", e)
	}
	p.Messages = []config.PromptMessage{{Role: "system", Content: "second immutable fixture"}}
	state, e = f.s.SavePrompt(f.actor(t, f.user), p, state.Version, base, "draft-two")
	if e != nil || state.PublishedRevision == nil || *state.PublishedRevision != 1 {
		t.Fatal("draft changed publication", e)
	}
	disabled := p
	disabled.Disabled = true
	before = promptMetadataSnapshot(t, f, p.ID)
	if _, e = f.s.SavePrompt(f.actor(t, f.user), disabled, state.Version, base, "no-disable"); !errors.Is(e, ErrPromptDraftOnly) {
		t.Fatal("author disabled active prompt", e)
	}
	if before != promptMetadataSnapshot(t, f, p.ID) {
		t.Fatal("denied disabled save mutated state")
	}
	foreign := delegatedDefinition("foreign", "prompt-two")
	if _, e = f.s.SavePrompt(WithAuditActor(f.ctx, "bootstrap_admin"), foreign, 0, PromptBase{}, "foreign-admin"); e != nil {
		t.Fatal(e)
	}
	bad := base
	wrong := "unreviewed"
	bad.ExpectedFingerprint = &wrong
	spoof := foreign
	spoof.Team = "prompt-one"
	if _, e = f.s.SavePrompt(f.actor(t, f.user), spoof, 999, bad, "foreign-collision"); !errors.Is(e, ErrPromptNotFound) {
		t.Fatal("foreign collision leaked CAS/base diagnostics", e)
	}
	foreignBase := delegatedBase(t, &foreign)
	foreignBase.ExpectedFingerprint = &wrong
	if _, e = f.s.PublishPrompt(f.actor(t, f.user), foreign.ID, 999, 1, foreignBase, "foreign-publish"); !errors.Is(e, ErrPromptNotFound) {
		t.Fatal("foreign YAML diagnostics", e)
	}
	if _, e = f.s.SavePrompt(f.actor(t, f.viewer), p, state.Version, base, "viewer-write"); !errors.Is(e, ErrPromptDelegationDenied) {
		t.Fatal("team viewer became writer", e)
	}
	// Pinning is an operator configuration fact, including disabled/staged models.
	pinned := *f.c
	pinned.Models = []config.Model{{ID: "policy/*", Disabled: true, SystemPrompt: &config.SystemPromptPolicy{PromptID: p.ID, OwnerTeam: p.Team, Revision: 1}}}
	pinnedCtx := WithPromptDelegationContext(f.actor(t, f.user), &pinned, f.version(t), f.base)
	before = promptMetadataSnapshot(t, f, p.ID)
	if _, e = f.s.PublishPrompt(pinnedCtx, p.ID, state.Version, 2, base, "no-unpin"); !errors.Is(e, ErrPromptProtected) {
		t.Fatal("scoped publication invalidated operator pin", e)
	}
	if _, e = f.s.RevertPrompt(pinnedCtx, p.ID, state.Version, base, "no-delete-pin"); !errors.Is(e, ErrPromptProtected) {
		t.Fatal("scoped destructive pin bypass", e)
	}
	if before != promptMetadataSnapshot(t, f, p.ID) {
		t.Fatal("protected refusal mutated history")
	}
	oldGlobal = f.version(t)
	state, e = f.s.PublishPrompt(pinnedCtx, p.ID, state.Version, 1, base, "same-pin")
	if e != nil || f.version(t) != oldGlobal {
		t.Fatal("compatible unchanged pin publish rejected/advanced fence", e)
	}
	tomb := delegatedDefinition("tombstone", "prompt-one")
	dead, e := f.s.SavePrompt(WithAuditActor(f.ctx, "bootstrap_admin"), tomb, 0, PromptBase{}, "seed-tomb")
	if e != nil {
		t.Fatal(e)
	}
	_, e = f.s.RevertPrompt(WithAuditActor(f.ctx, "bootstrap_admin"), tomb.ID, dead.Version, PromptBase{}, "delete-tomb")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.s.SavePrompt(f.actor(t, f.user), tomb, 0, base, "no-resurrect"); !errors.Is(e, ErrPromptNotFound) {
		t.Fatal("scoped resurrection", e)
	}
	declared := delegatedDefinition("yaml-drift", "prompt-one")
	oldBase := delegatedBase(t, &declared)
	st, e := f.s.SavePrompt(WithAuditActor(f.ctx, "bootstrap_admin"), declared, 0, oldBase, "seed-yaml")
	if e != nil {
		t.Fatal(e)
	}
	declared.Description = "new declared base"
	newBase := delegatedBase(t, &declared)
	if _, e = f.s.SavePrompt(f.actor(t, f.user), declared, st.Version, newBase, "no-reconcile"); !errors.Is(e, ErrPromptBaseChanged) {
		t.Fatal("scoped base reconciliation", e)
	}
	access, e := f.s.PromptWriteAccess(f.actor(t, f.user), []string{"prompt-one"}, []config.PromptDefinition{declared, tomb})
	if e != nil || access.Prompts[declared.ID].Write || access.Prompts[tomb.ID].Write {
		t.Fatal("hidden persisted state became bare YAML write capability", e)
	}
}

func TestPromptDelegationLockWaitsRecheckCurrentAuthorityPostgres(t *testing.T) {
	f := delegatedPromptFixture(t)
	p := delegatedDefinition("locked-draft", "prompt-one")
	base := delegatedBase(t, nil)
	state, e := f.s.SavePrompt(f.actor(t, f.user), p, 0, base, "seed-lock")
	if e != nil {
		t.Fatal(e)
	}
	// A real user-row waiter observes membership removal committed by its blocker.
	hold, e := f.s.pool.Begin(f.ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer hold.Rollback(f.ctx)
	var pid int
	if e = hold.QueryRow(f.ctx, `SELECT pg_backend_pid()`).Scan(&pid); e != nil {
		t.Fatal(e)
	}
	if _, e = hold.Exec(f.ctx, `SELECT id FROM gateway_console_users WHERE id=$1 FOR UPDATE`, f.user); e != nil {
		t.Fatal(e)
	}
	before := promptMetadataSnapshot(t, f, p.ID)
	done := make(chan error, 1)
	ctx := f.actor(t, f.user)
	go func() { _, err := f.s.SavePrompt(ctx, p, state.Version, base, "removed-member"); done <- err }()
	waitPromptSQLBlock(t, f.s, f.ctx, pid, "SELECT role FROM gateway_console_users")
	if _, e = hold.Exec(f.ctx, `DELETE FROM gateway_console_user_teams WHERE user_id=$1 AND team_id='prompt-one'`, f.user); e != nil {
		t.Fatal(e)
	}
	if e = hold.Commit(f.ctx); e != nil {
		t.Fatal(e)
	}
	if e = <-done; !errors.Is(e, ErrPromptNotFound) {
		t.Fatal("removed membership retained write", e)
	}
	if before != promptMetadataSnapshot(t, f, p.ID) {
		t.Fatal("membership denial changed prompt/audit")
	}
	if _, e = f.s.pool.Exec(f.ctx, `INSERT INTO gateway_console_user_teams(user_id,team_id)VALUES($1,'prompt-one')`, f.user); e != nil {
		t.Fatal(e)
	}
	// Custom role definitions use the shared control fence but never lock assigned users.
	admin := WithCustomRoleManagement(WithCustomRoleContext(f.ctx, config.CustomRolesConfig{}, true), true)
	role := config.CustomRole{ID: "prompt-author", Name: "Prompt author", BaseRole: "user", Permissions: []string{"prompts:read", "prompts:write"}}
	if _, e = f.s.UpsertCustomRole(admin, role, f.version(t), "role-author"); e != nil {
		t.Fatal(e)
	}
	if _, e = f.s.SetUserCustomRole(admin, f.user, &role.ID, 0, f.version(t), "bind-author"); e != nil {
		t.Fatal(e)
	}
	hold, e = f.s.pool.Begin(f.ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer hold.Rollback(f.ctx)
	if e = hold.QueryRow(f.ctx, `SELECT pg_backend_pid()`).Scan(&pid); e != nil {
		t.Fatal(e)
	}
	if _, e = hold.Exec(f.ctx, `SELECT id FROM gateway_console_users WHERE id=$1 FOR UPDATE`, f.user); e != nil {
		t.Fatal(e)
	}
	ctx = f.actor(t, f.user)
	go func() { _, err := f.s.SavePrompt(ctx, p, state.Version, base, "withdrawn-custom-action"); done <- err }()
	waitPromptSQLBlock(t, f.s, f.ctx, pid, "SELECT role FROM gateway_console_users")
	role.Permissions = []string{"prompts:read"}
	if _, e = f.s.UpsertCustomRole(admin, role, f.version(t), "remove-custom-write"); e != nil {
		t.Fatal(e)
	}
	if e = hold.Commit(f.ctx); e != nil {
		t.Fatal(e)
	}
	if e = <-done; !errors.Is(e, ErrConflict) {
		t.Fatal("waiter used old global role snapshot", e)
	}
	before = promptMetadataSnapshot(t, f, p.ID)
	if _, e = f.s.SavePrompt(f.actor(t, f.user), p, state.Version, base, "fresh-withdrawn-custom"); !errors.Is(e, ErrPromptDelegationDenied) {
		t.Fatal("fresh role ceiling bypass", e)
	}
	if before != promptMetadataSnapshot(t, f, p.ID) {
		t.Fatal("custom denial mutated prompt")
	}
	// Clear the restriction deliberately, then test current live plan ceilings.
	var uv int64
	if e = f.s.pool.QueryRow(f.ctx, `SELECT version FROM gateway_console_users WHERE id=$1`, f.user).Scan(&uv); e != nil {
		t.Fatal(e)
	}
	if _, e = f.s.SetUserCustomRole(admin, f.user, nil, uv, f.version(t), "clear-custom"); e != nil {
		t.Fatal(e)
	}
	f.c.Features["plan_entitlements"] = true
	f.c.Features["feature_plan_entitlements"] = true
	f.c.PlanEntitlements = config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "prompt-plan", Name: "Prompt plan", Rights: []string{"prompt_registry", "prompt_scoped_read", "prompt_scoped_write", "prompt_scoped_publish"}}}, TeamBindings: []config.TeamPlanBinding{{TeamID: "prompt-one", PlanID: "prompt-plan"}}}
	hold, e = f.s.pool.Begin(f.ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer hold.Rollback(f.ctx)
	if e = hold.QueryRow(f.ctx, `SELECT pg_backend_pid()`).Scan(&pid); e != nil {
		t.Fatal(e)
	}
	if _, e = hold.Exec(f.ctx, `SELECT id FROM gateway_console_users WHERE id=$1 FOR UPDATE`, f.user); e != nil {
		t.Fatal(e)
	}
	ctx = f.actor(t, f.user)
	go func() { _, err := f.s.SavePrompt(ctx, p, state.Version, base, "revoked-plan"); done <- err }()
	waitPromptSQLBlock(t, f.s, f.ctx, pid, "SELECT role FROM gateway_console_users")
	reduced := f.c.PlanEntitlements.Plans[0]
	reduced.Rights = []string{"prompt_registry", "prompt_scoped_read"}
	if _, e = f.s.SetEntitlementPlan(WithAuditActor(f.ctx, "bootstrap_admin"), f.c.PlanEntitlements, reduced, 0, false, "", "remove-plan-write"); e != nil {
		t.Fatal(e)
	}
	if e = hold.Commit(f.ctx); e != nil {
		t.Fatal(e)
	}
	before = promptMetadataSnapshot(t, f, p.ID)
	if e = <-done; !errors.Is(e, ErrPromptDelegationDenied) {
		t.Fatal("waiter ignored plan revocation", e)
	}
	if before != promptMetadataSnapshot(t, f, p.ID) {
		t.Fatal("plan denial changed prompt")
	}
	f.c.Features["feature_plan_entitlements"] = false
	f.c.Features["plan_entitlements"] = false
	// A terminal trial is read in the actual write transaction after the wait.
	if _, e = f.s.pool.Exec(f.ctx, `INSERT INTO gateway_license_trials(license_id,fingerprint,activated_at,expires_at,last_seen_at,status)VALUES('prompt-trial',repeat('a',64),1,1209601,1,'valid')`); e != nil {
		t.Fatal(e)
	}
	hold, e = f.s.pool.Begin(f.ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer hold.Rollback(f.ctx)
	if e = hold.QueryRow(f.ctx, `SELECT pg_backend_pid()`).Scan(&pid); e != nil {
		t.Fatal(e)
	}
	if _, e = hold.Exec(f.ctx, `SELECT id FROM gateway_console_users WHERE id=$1 FOR UPDATE`, f.user); e != nil {
		t.Fatal(e)
	}
	ctx = WithEntitlementGrantVersion(WithEntitlementGrantGuard(f.actor(t, f.user), func(_, _ []string) error { return nil }), f.version(t), "prompt-trial", "prompt_scoped_write")
	go func() { _, err := f.s.SavePrompt(ctx, p, state.Version, base, "terminal-trial"); done <- err }()
	waitPromptSQLBlock(t, f.s, f.ctx, pid, "SELECT role FROM gateway_console_users")
	if _, e = f.s.pool.Exec(f.ctx, `UPDATE gateway_license_trials SET status='expired' WHERE license_id='prompt-trial'`); e != nil {
		t.Fatal(e)
	}
	if e = hold.Commit(f.ctx); e != nil {
		t.Fatal(e)
	}
	before = promptMetadataSnapshot(t, f, p.ID)
	if e = <-done; !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("terminal trial ignored after lockwait", e)
	}
	if before != promptMetadataSnapshot(t, f, p.ID) {
		t.Fatal("license denial changed prompt")
	}
}

func TestPromptDelegationPublicationFencesModelAndPlanWritersPostgres(t *testing.T) {
	f := delegatedPromptFixture(t)
	p := delegatedDefinition("fenced", "prompt-one")
	base := delegatedBase(t, nil)
	state, e := f.s.SavePrompt(f.actor(t, f.user), p, 0, base, "seed-fence")
	if e != nil {
		t.Fatal(e)
	}
	state, e = f.s.PublishPrompt(f.actor(t, f.user), p.ID, state.Version, 1, base, "publish-first")
	if e != nil {
		t.Fatal(e)
	}
	state, e = f.s.SavePrompt(f.actor(t, f.user), p, state.Version, base, "next-draft")
	if e != nil {
		t.Fatal(e)
	}
	hold, e := f.s.pool.Begin(f.ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer hold.Rollback(f.ctx)
	var blocker int
	if e = hold.QueryRow(f.ctx, `SELECT pg_backend_pid()`).Scan(&blocker); e != nil {
		t.Fatal(e)
	}
	if _, e = hold.Exec(f.ctx, `SELECT pg_advisory_xact_lock(hashtextextended('gateway-prompts:' || $1,0))`, p.ID); e != nil {
		t.Fatal(e)
	}
	oldVersion := f.version(t)
	published := make(chan error, 1)
	ctx := f.actor(t, f.user)
	go func() {
		_, err := f.s.PublishPrompt(ctx, p.ID, state.Version, 2, base, "publish-second")
		published <- err
	}()
	publisherPID := waitPromptSQLBlock(t, f.s, f.ctx, blocker, "gateway-prompts:")
	model := config.Model{ID: "fenced-model", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "origin", Model: "model"}}, SystemPrompt: &config.SystemPromptPolicy{PromptID: p.ID, OwnerTeam: p.Team, Revision: 1}}
	modeled := make(chan error, 1)
	modelContext := WithModelPolicyMutation(WithAuditActor(f.ctx, "bootstrap_admin"), oldVersion, ModelPolicyPresence{}, ModelPolicyPresence{SystemPrompt: model.SystemPrompt})
	go func() { _, err := f.s.UpsertModel(modelContext, model, oldVersion, "stale-model-pin"); modeled <- err }()
	modelPID := waitPromptSQLBlock(t, f.s, f.ctx, publisherPID, "SELECT version FROM gateway_control_state")
	// Bootstrap plan mutation is the other writer of the same live authority.
	planned := make(chan error, 1)
	go func() {
		_, err := f.s.SetEntitlementPlan(WithAuditActor(f.ctx, "bootstrap_admin"), config.PlanEntitlementsConfig{}, config.EntitlementPlan{ID: "fenced-plan", Name: "Fenced plan", Rights: []string{"prompt_scoped_read"}}, 0, false, "", "plan-waits-control")
		planned <- err
	}()
	waitPromptSQLBlock(t, f.s, f.ctx, publisherPID, "SELECT version FROM gateway_control_state", modelPID)
	if e = hold.Commit(f.ctx); e != nil {
		t.Fatal(e)
	}
	if e = <-published; e != nil {
		t.Fatal("publication", e)
	}
	if e = <-modeled; !errors.Is(e, ErrConflict) {
		t.Fatal("old model candidate bound stale publication", e)
	}
	if e = <-planned; e != nil {
		t.Fatal("serialized bootstrap plan writer", e)
	}
	var count int
	if e = f.s.pool.QueryRow(f.ctx, `SELECT count(*)FROM gateway_model_overrides WHERE id=$1`, model.ID).Scan(&count); e != nil || count != 0 {
		t.Fatal("stale model persisted", e)
	}
	if f.version(t) != oldVersion+1 {
		t.Fatal("availability did not advance exact global fence")
	}
	// A freshly reviewed administrator candidate remains the existing operator workflow.
	if _, e = f.s.UpsertModel(WithModelPolicyMutation(WithAuditActor(f.ctx, "bootstrap_admin"), f.version(t), ModelPolicyPresence{}, ModelPolicyPresence{SystemPrompt: model.SystemPrompt}), model, f.version(t), "fresh-admin-pin"); e != nil {
		t.Fatal("fresh admin behavior changed", e)
	}
}

func TestPromptDelegationPolicyCASAdoptionLicenseAndStoredAuthorityPostgres(t *testing.T) {
	f := delegatedPromptFixture(t)
	admin := f.actor(t, "bootstrap_admin")
	guarded := WithEntitlementGrantGuard(admin, func(_, after []string) error {
		for _, a := range after {
			if a == "prompt_scoped_publish" {
				return ErrEntitlementLicense
			}
		}
		return nil
	})
	edited := f.base.Clone()
	edited[0].Actions = []string{"prompts:write", "prompts:publish"}
	initial := f.version(t)
	v, e := f.s.SetPromptDelegations(guarded, &edited, initial, "free-author-edit")
	if e != nil {
		t.Fatal("unchanged publishers froze author edit", e)
	}
	cat, e := f.s.PromptDelegationCatalog(f.ctx, f.base)
	if e != nil || cat.Version != v || cat.Source != "console" || cat.Override == nil {
		t.Fatal("catalog source/version", e)
	}
	if _, e = f.s.SetPromptDelegations(f.actor(t, "bootstrap_admin"), &edited, initial, "stale-cas"); !errors.Is(e, ErrConflict) {
		t.Fatal("stale CAS accepted", e)
	}
	moved := edited.Clone()
	moved[0].Actions = []string{"prompts:write"}
	guarded = WithEntitlementGrantGuard(f.actor(t, "bootstrap_admin"), func(_, after []string) error {
		for _, a := range after {
			if a == "prompt_scoped_publish" {
				return ErrEntitlementLicense
			}
		}
		return nil
	})
	if _, e = f.s.SetPromptDelegations(guarded, &moved, v, "readonly-remove-publisher"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("publisher removal bypass", e)
	}
	changedBase := config.PromptDelegations{{Team: "prompt-three", Actions: []string{"prompts:publish"}}}
	driftCtx := WithPromptDelegationContext(WithAuditActor(f.ctx, "bootstrap_admin"), f.c, v, changedBase)
	cat, e = f.s.PromptDelegationCatalog(f.ctx, changedBase)
	if e != nil || !cat.BaseMismatch || !cat.AdoptRequiresPublish {
		t.Fatal("hidden publisher adoption capability", e)
	}
	guarded = WithEntitlementGrantGuard(driftCtx, func(_, after []string) error {
		for _, a := range after {
			if a == "prompt_scoped_publish" {
				return ErrEntitlementLicense
			}
		}
		return nil
	})
	if _, e = f.s.AdoptPromptDelegationBase(guarded, changedBase, v, "readonly-adopt"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("adopt bypassed changed publisher set", e)
	}
	p := delegatedDefinition("drift-blocked", "prompt-one")
	writerDrift := WithPromptDelegationContext(f.actor(t, f.user), f.c, v, changedBase)
	if _, e = f.s.SavePrompt(writerDrift, p, 0, delegatedBase(t, nil), "unadopted-authority"); !errors.Is(e, ErrPromptDelegationBaseChanged) {
		t.Fatal("drift restored captured delegation", e)
	}
	// Adopt an author-only declaration while an unchanged publication override
	// masks it. The server-only capability uses the same stored-base union.
	authorBase := f.base.Clone()
	for i := range authorBase {
		authorBase[i].Actions = []string{"prompts:write"}
	}
	cat, e = f.s.PromptDelegationCatalog(f.ctx, authorBase)
	if e != nil || cat.AdoptRequiresPublish {
		t.Fatal("unchanged effective publishers overclassified", e)
	}
	authorCtx := WithPromptDelegationContext(WithAuditActor(f.ctx, "bootstrap_admin"), f.c, v, authorBase)
	guarded = WithEntitlementGrantGuard(authorCtx, func(_, after []string) error {
		for _, a := range after {
			if a == "prompt_scoped_publish" {
				return ErrEntitlementLicense
			}
		}
		return nil
	})
	v, e = f.s.AdoptPromptDelegationBase(guarded, authorBase, v, "author-only-adopt")
	if e != nil {
		t.Fatal("free author adoption", e)
	}
	authorCtx = WithPromptDelegationContext(WithAuditActor(f.ctx, "bootstrap_admin"), f.c, v, authorBase)
	guarded = WithEntitlementGrantGuard(authorCtx, func(_, after []string) error {
		for _, a := range after {
			if a == "prompt_scoped_publish" {
				return ErrEntitlementLicense
			}
		}
		return nil
	})
	if _, e = f.s.SetPromptDelegations(guarded, nil, v, "readonly-revert-publishers"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("revert publisher reduction bypass", e)
	}
	// Initialization/adoption fingerprints attest the actual stored base body.
	if _, e = f.s.pool.Exec(f.ctx, `UPDATE gateway_prompt_delegation_policy SET base_body='[]'::jsonb WHERE id=1`); e != nil {
		t.Fatal(e)
	}
	if _, e = f.s.PromptDelegationCatalog(f.ctx, authorBase); !errors.Is(e, errPromptDelegationAuthority) {
		t.Fatal("malformed stored authority became client input error/fallback", e)
	}
	invalid := config.PromptDelegations{{Team: "prompt-one", Actions: []string{"unknown"}}}
	if _, e = f.s.SetPromptDelegations(authorCtx, &invalid, v, "invalid-input"); !errors.Is(e, ErrPromptDelegationInvalid) {
		t.Fatal("invalid new input not distinguished", e)
	}
}
