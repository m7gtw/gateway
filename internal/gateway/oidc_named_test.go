package gateway

import (
	"context"
	"net/http/httptest"
	"testing"
	"testing/synctest"
)

func TestNamedOIDCManagementContextDoesNotWaitForControlMutex(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := adminFixture(t)
		s.controlMu.Lock()
		defer s.controlMu.Unlock()
		for _, pattern := range []string{"PUT /api/admin/oidc-providers/{id}", "DELETE /api/v1/admin/oidc-providers/{id}", "POST /api/admin/oidc-providers/adopt-base"} {
			done := make(chan bool, 1)
			go func() {
				r := httptest.NewRequest("PUT", "/", nil)
				r.Pattern = pattern
				ctx, cancel, ok := s.entitlementWriteContext(httptest.NewRecorder(), r)
				defer cancel()
				done <- ok && ctx != nil
			}()
			synctest.Wait()
			select {
			case ok := <-done:
				if !ok {
					t.Fatal("current version unavailable")
				}
			default:
				t.Fatal("new management context blocked on held control mutex")
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		r := httptest.NewRequest("PUT", "/", nil).WithContext(ctx)
		r.Pattern = "PUT /api/admin/oidc-providers/{id}"
		_, stop, ok := s.entitlementWriteContext(httptest.NewRecorder(), r)
		defer stop()
		if ok {
			t.Fatal("canceled named mutation admitted")
		}
		if namedOIDCMutationRoute("PUT /api/admin/providers/{id}") || namedOIDCMutationRoute("GET /api/admin/oidc-providers") {
			t.Fatal("unrelated route broadened")
		}
	})
}
