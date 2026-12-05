package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"slices"
	"testing"
)

func TestPromptDelegationPublisherTransitionLicense(t *testing.T) {
	pub := config.PromptDelegations{{Team: "team-one", Actions: []string{"prompts:publish"}}}
	edited := config.PromptDelegations{{Team: "team-one", Actions: []string{"prompts:publish", "prompts:write"}}}
	ctx := WithEntitlementGrantGuard(context.Background(), func(before, after []string) error {
		if slices.Contains(after, "prompt_scoped_publish") {
			return ErrEntitlementLicense
		}
		if !slices.Contains(after, "prompt_delegation_management") || !slices.Contains(after, "prompt_scoped_write") {
			t.Fatal("missing parent/management classification")
		}
		return nil
	})
	if e := promptDelegationPolicyLicense(ctx, nil, pub, edited); e != nil {
		t.Fatal("unchanged publication set froze author-only edit", e)
	}
	for _, next := range []config.PromptDelegations{{}, {{Team: "team-two", Actions: []string{"prompts:publish"}}}} {
		if e := promptDelegationPolicyLicense(ctx, nil, pub, next); !errors.Is(e, ErrEntitlementLicense) {
			t.Fatal("publication transition skipped child grant", e)
		}
	}
	if e := promptDelegationPolicyLicense(ctx, nil, nil, pub); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("new publisher skipped child grant", e)
	}
}
func TestPromptDelegationProtectsEveryConfiguredOperatorPin(t *testing.T) {
	c := &config.Config{Models: []config.Model{{ID: "wild/*", Disabled: true, SystemPrompt: &config.SystemPromptPolicy{PromptID: "policy", OwnerTeam: "team-one", Revision: 1}}, {ID: "alias", AliasOf: "wild/*"}}}
	if promptOperatorProtected(c, "policy", "team-one", 1, false) {
		t.Fatal("exact compatible revision should remain publishable")
	}
	if !promptOperatorProtected(c, "policy", "team-one", 2, false) || !promptOperatorProtected(c, "policy", "team-one", 0, true) {
		t.Fatal("staged/disabled operator reference was bypassed")
	}
	c.Models = append(c.Models, config.Model{ID: "other", SystemPrompt: &config.SystemPromptPolicy{PromptID: "policy", OwnerTeam: "team-one", Revision: 2}})
	if !promptOperatorProtected(c, "policy", "team-one", 1, false) {
		t.Fatal("one compatible reference hid another incompatible reference")
	}
	if promptOperatorProtected(c, "unrelated", "team-one", 1, true) {
		t.Fatal("unrelated prompt blocked")
	}
}
