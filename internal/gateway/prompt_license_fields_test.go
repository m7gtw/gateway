package gateway

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"net/http/httptest"
	"testing"
	"testing/synctest"
)

func TestPromptDelegationCoarseLicenseDefersOnlyNewFieldGuards(t *testing.T) {
	c := config.EnterpriseCatalog{Version: 1, Features: map[string][]string{"prompt_scoped_write": {"prompts:manage"}, "prompt_scoped_publish": {"prompts:manage"}, "prompt_delegation_management": {"prompts:manage"}, "prompt_management": {"prompts:manage"}, "unrelated": {"prompts:manage"}}}
	for _, path := range []string{"PUT /api/admin/prompts/{id}", "POST /api/admin/prompts/{id}/publish", "DELETE /api/admin/prompts/{id}", "PUT /api/v1/admin/prompt-delegations", "DELETE /api/admin/prompt-delegations", "POST /api/admin/prompt-delegations/adopt-base"} {
		got := promptFieldScopedCatalog(c, path)
		if len(got.Features) != 2 || !got.Protects("prompts:manage") {
			t.Fatal("unrelated or existing management classification changed", path)
		}
		for _, id := range []string{"prompt_scoped_write", "prompt_scoped_publish", "prompt_delegation_management"} {
			if _, ok := got.Features[id]; ok {
				t.Fatal("body-aware field blocked before inspection", id)
			}
		}
	}
	if len(promptFieldScopedCatalog(c, "PUT /api/admin/models/{id}").Features) != 5 {
		t.Fatal("unrelated route classification altered")
	}
	child := config.EnterpriseCatalog{Version: 1, Features: map[string][]string{"prompt_scoped_publish": {"prompts:manage"}}}
	if promptFieldScopedCatalog(child, "PUT /api/admin/prompts/{id}").Protects("prompts:manage") {
		t.Fatal("child-only classification froze draft author")
	}
	guard := entitlementLicenseGuard(&config.Config{}, child)
	if e := guard(nil, []string{"prompt_delegation_management", "prompt_scoped_write"}); e != nil {
		t.Fatal("free author guard", e)
	}
	if e := guard(nil, []string{"prompt_scoped_write", "prompt_scoped_publish"}); !errors.Is(e, store.ErrEntitlementLicense) {
		t.Fatal("actual publisher action lost full classification", e)
	}
}
func TestPromptDelegationContextDoesNotWaitBehindHeldControlRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := adminFixture(t)
		s.controlMu.Lock()
		defer s.controlMu.Unlock()
		done := make(chan bool, 1)
		go func() {
			r := httptest.NewRequest("PUT", "/api/v1/admin/prompt-delegations", nil)
			r.Pattern = "PUT /api/admin/prompt-delegations"
			ctx, cancel, ok := s.entitlementWriteContext(httptest.NewRecorder(), r)
			defer cancel()
			done <- ok && ctx != nil
		}()
		synctest.Wait()
		select {
		case ok := <-done:
			if !ok {
				t.Fatal("conservative current snapshot unavailable")
			}
		default:
			t.Fatal("new prompt context blocked on held control mutex")
		}
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		r := httptest.NewRequest("PUT", "/api/admin/prompts/test", nil).WithContext(canceled)
		r.Pattern = "PUT /api/admin/prompts/{id}"
		ctx, stop, ok := s.entitlementWriteContext(httptest.NewRecorder(), r)
		defer stop()
		if !ok || !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatal("caller cancellation was lost")
		}
	})
}

func TestPromptDelegationExactRouteAndCustomRoleIntersection(t *testing.T) {
	author := adminSession{Role: "user", CustomRoleID: "prompt-author", CustomPermissions: []string{"session:read", "prompts:write"}}
	for _, tc := range []struct {
		pattern string
		allowed bool
	}{{"PUT /api/admin/prompts/{id}", true}, {"POST /api/admin/prompts/{id}/publish", false}, {"DELETE /api/admin/prompts/{id}", false}, {"POST /api/admin/prompts/{id}/render", false}, {"PUT /api/admin/prompt-delegations", false}, {"PUT /api/admin/models/{id}", false}} {
		r := httptest.NewRequest("PUT", "/", nil)
		r.Pattern = tc.pattern
		if got := consoleRouteAllowed(author.Role, r) && customRouteAllowed(author, r); got != tc.allowed {
			t.Fatal("wrong qualified route ceiling", tc.pattern, got)
		}
	}
	for _, role := range []string{"team_viewer", "viewer", "operator"} {
		r := httptest.NewRequest("PUT", "/", nil)
		r.Pattern = "PUT /api/admin/prompts/{id}"
		if consoleRouteAllowed(role, r) {
			t.Fatal("unqualified builtin writer", role)
		}
	}
	permissions := effectiveConsolePermissions(author)
	if permissions["prompts:manage"] || !permissions["prompts:write"] || permissions["prompts:publish"] {
		t.Fatal("fine action became coarse grant")
	}
}
