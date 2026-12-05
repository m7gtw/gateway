package gateway

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestFederatedMFANamedMissingPrecedesAssurance(t *testing.T) {
	s, _ := adminFixture(t)
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.Admin.OIDCProviders = []config.NamedOIDCProvider{{ID: "disabled", Disabled: true}}
	})
	for _, id := range []string{"missing", "disabled", "oidc"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "http://localhost/api/v1/admin/auth/oidc/"+id+"/start", nil)
		s.Handler().ServeHTTP(w, r)
		if w.Code != 404 || !strings.Contains(w.Body.String(), `"code":"not_found"`) || len(w.Result().Cookies()) != 0 {
			t.Fatalf("unavailable named ID exposed assurance error: %d %s", w.Code, w.Body.String())
		}
	}
}
