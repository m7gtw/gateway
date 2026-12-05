package gateway

import (
	"github.com/m7gtw/gateway/internal/eehooks"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFederatedMFAAdminRoutesNoStorageOrCSRFBypass(t *testing.T) {
	s, cookie := adminFixture(t)
	mux := http.NewServeMux()
	for _, route := range eehooks.SSORoutes {
		if strings.Contains(route.Pattern, "/security/federated-mfa") {
			mux.HandleFunc(route.Pattern, route.Handler(serverHost{s}))
		}
	}
	for _, prefix := range []string{"/api/admin"} {
		for _, method := range []string{"GET", "PUT", "DELETE", "POST"} {
			path := prefix + "/security/federated-mfa"
			if method == "POST" {
				path += "/adopt-base"
			}
			for _, authenticated := range []bool{false, true} {
				r := httptest.NewRequest(method, path, strings.NewReader(`{}`))
				if authenticated {
					r.Header.Set("Cookie", cookie)
				}
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, r)
				want := 401
				if authenticated {
					want = 503
					if method != "GET" {
						want = 403
					}
				}
				if w.Code != want {
					t.Fatalf("%s auth%t status=%d want%d", method, authenticated, w.Code, want)
				}
				if !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
					t.Fatal("missing no-store")
				}
			}
		}
	}
}
