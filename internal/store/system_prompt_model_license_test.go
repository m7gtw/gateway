package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"slices"
	"strings"
	"testing"
)

func TestSystemPromptModelPolicyRightsPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	operator, e := s.CreateConsoleUser(ctx, "Prompt model operator", "operator", nil, []byte(strings.Repeat("o", 32)), "bootstrap_admin", "create-op")
	if e != nil {
		t.Fatal(e)
	}
	var version int64
	if e = s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&version); e != nil {
		t.Fatal(e)
	}
	ref := &config.SystemPromptPolicy{PromptID: "policy.static", OwnerTeam: "platform", Revision: 1}
	model := config.Model{ID: "bound", Capabilities: []string{"chat"}, SystemPrompt: ref, Targets: []config.Target{{Provider: "openai", Model: "exact"}}}
	version, e = s.UpsertModel(ctx, model, version, "seed")
	if e != nil {
		t.Fatal(e)
	}
	presence := func(p *config.SystemPromptPolicy) ModelPolicyPresence { return ModelPolicyPresence{SystemPrompt: p} }
	guard := func(actor string, before, after *config.SystemPromptPolicy, deny bool) context.Context {
		g := WithEntitlementGrantGuard(WithAuditActor(ctx, actor), func(_, actions []string) error {
			if deny && slices.Contains(actions, "system_prompt") {
				return ErrEntitlementLicense
			}
			return nil
		})
		return WithModelPolicyMutation(WithEntitlementGrantVersion(g, version, "", "system_prompt"), version, presence(before), presence(after))
	}
	normalized := *ref
	normalized.Position = "replace"
	model.SystemPrompt = &normalized
	version, e = s.UpsertModel(guard(operator.ID, ref, &normalized, false), model, version, "operator-preserve")
	if e != nil {
		t.Fatal("operator normalized preservation", e)
	}
	changed := normalized
	changed.Revision = 2
	model.SystemPrompt = &changed
	if _, e = s.UpsertModel(guard(operator.ID, &normalized, &changed, false), model, version, "operator-change"); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("operator binding change", e)
	}
	model.SystemPrompt = nil
	if _, e = s.UpsertModel(guard(operator.ID, &normalized, nil, false), model, version, "operator-remove"); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("operator remove", e)
	}
	if _, e = s.UpsertModel(guard("bootstrap_admin", &normalized, nil, true), model, version, "readonly-remove"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("license removal union", e)
	}
	model.SystemPrompt = &normalized
	if _, e = s.UpsertModel(guard(operator.ID, &normalized, &normalized, true), model, version, "readonly-preserve"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("strict unchanged license union", e)
	}
	if _, e = s.DeleteModelOverride(guard(operator.ID, nil, &normalized, false), model.ID, version, false, "operator-yaml-restore"); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("operator restore", e)
	}
	// The effective guard also protects alias rewiring and exact wildcard shadows.
	for _, id := range []string{"public_alias", "prefix/name"} {
		unbound := model
		unbound.ID = id
		unbound.SystemPrompt = nil
		if _, e = s.UpsertModel(guard(operator.ID, &normalized, nil, false), unbound, version, "effective-remove"); !errors.Is(e, ErrTeamForbidden) {
			t.Fatal("effective policy bypass", id, e)
		}
	}
	model.SystemPrompt = nil
	version, e = s.UpsertModel(guard("bootstrap_admin", &normalized, nil, false), model, version, "admin-clear")
	if e != nil {
		t.Fatal(e)
	}
	var actual int64
	if e = s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&actual); e != nil || actual != version {
		t.Fatal("denial changed CAS", e)
	}
}
