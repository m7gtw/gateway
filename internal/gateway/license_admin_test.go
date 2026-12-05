package gateway

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestLicenseAdminDenialCanonicalInputAndNoMutationPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	t.Setenv("TEST_LICENSE_DB", url)
	t.Setenv("TEST_LICENSE_ENCRYPTION", strings.Repeat("ab", 32))
	s.base.Storage.DatabaseURLEnv = "TEST_LICENSE_DB"
	s.base.Storage.ProviderEncryptionKeyEnv = "TEST_LICENSE_ENCRYPTION"
	s.base.Features["enterprise_license"], s.base.Features["license_management"] = true, true
	s.SetStore(db, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if e := s.RefreshControl(ctx); e != nil {
		t.Fatal(e)
	}
	csrf := strings.Split(cookie, ".")[1]
	version := s.version.Load()
	for _, body := range []string{fmt.Sprintf(`{"version":%d,"key":"invalid"}`, version), fmt.Sprintf(`{"Version":%d,"key":"invalid"}`, version), fmt.Sprintf(`{"version":%d,"key":null}`, version), fmt.Sprintf(`{"version":%d,"key":"invalid","key":"other"}`, version)} {
		got := adminProviderRequest(s, "PUT", "/api/v1/admin/license", cookie, csrf, body)
		if got.Code != 400 && got.Code != 422 {
			t.Fatalf("invalid mutation %d %s", got.Code, got.Body.String())
		}
		if s.version.Load() != version {
			t.Fatal("invalid license mutated state")
		}
	}
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/license", cookie, "wrong", fmt.Sprintf(`{"version":%d,"key":"invalid"}`, version)); got.Code != 403 {
		t.Fatal("CSRF bypass")
	}
	if got := adminGet(s, "/api/v1/admin/license", cookie); got.Code != 200 || strings.Contains(got.Body.String(), "ciphertext") {
		t.Fatal("unsafe GET")
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["license_management"] = false })
	if got := adminGet(s, "/api/v1/admin/license", cookie); got.Code != 404 {
		t.Fatal("flag bypass")
	}
}
