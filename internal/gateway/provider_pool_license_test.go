package gateway

import (
	"context"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/controlrepo"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestProviderPoolLicenseCapabilitiesAndBroadDeferral(t *testing.T) {
	c := &config.Config{Features: map[string]bool{}}
	catalog := config.EnterpriseCatalog{Version: 1, Features: map[string][]string{"provider_credential_cooldowns": {"providers:manage"}}}
	a := providerCredentialAccessFor(c, catalog, true)
	if !a.PoolWrite || a.CooldownWrite {
		t.Fatal("free parent/paid child")
	}
	catalog.Features["provider_credential_pools"] = []string{"features:manage"}
	a = providerCredentialAccessFor(c, catalog, true)
	if a.PoolWrite || a.CooldownWrite {
		t.Fatal("parent prerequisite")
	}
	if a = providerCredentialAccessFor(c, config.EnterpriseCatalog{}, false); a.PoolWrite || a.CooldownWrite {
		t.Fatal("RBAC")
	}
	s, _ := adminFixture(t)
	r := httptest.NewRequest("PUT", "/api/v1/admin/providers/scalar", nil)
	r.Pattern = "PUT /api/admin/providers/{id}"
	w := httptest.NewRecorder()
	if !s.requireLicenseCatalogWrite(w, r, catalog) {
		t.Fatal("field classifications blocked scalar")
	}
	catalog.Features["provider_management"] = []string{"providers:manage"}
	if caps := providerCredentialAccessFor(c, catalog, true); caps.PoolWrite || caps.CooldownWrite {
		t.Fatal("broad license policy omitted from capabilities")
	}
	w = httptest.NewRecorder()
	if s.requireLicenseCatalogWrite(w, r, catalog) || w.Code != 403 {
		t.Fatal("other classification bypass")
	}
	// Explicit V13 access is a safe finite DTO, not license material.
	s, cookie := adminFixture(t)
	response := adminGet(s, "/api/v1/admin/config", cookie)
	var body struct {
		Access map[string]bool `json:"provider_credential_access"`
	}
	if json.Unmarshal(response.Body.Bytes(), &body) != nil || len(body.Access) != 2 || !body.Access["pool_write"] || !body.Access["cooldown_write"] {
		t.Fatal("safe capability view")
	}
}

type providerDeadlineRepository struct {
	controlrepo.Repository
	deadline time.Duration
}

func (p *providerDeadlineRepository) ControlSnapshot(ctx context.Context) (controlrepo.Snapshot, error) {
	if deadline, ok := ctx.Deadline(); ok {
		p.deadline = deadline.Sub(time.Now())
	}
	<-ctx.Done()
	return controlrepo.Snapshot{}, ctx.Err()
}
func TestProviderPoolMutationRefreshHasBoundedContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := adminFixture(t)
		repository := &providerDeadlineRepository{}
		s.SetControlRepository(repository)
		r := httptest.NewRequest("PUT", "/api/v1/admin/providers/p", nil)
		// The console step's own 5 s, or admin_timeout when larger.
		want := max(5*time.Second, s.adminBound())
		start := time.Now()
		_, cancel, ok := s.providerPoolWriteContext(httptest.NewRecorder(), r, "p")
		cancel()
		if ok || repository.deadline != want || time.Since(start) != want {
			t.Fatal("refresh deadline", ok, repository.deadline, time.Since(start))
		}
	})
}
