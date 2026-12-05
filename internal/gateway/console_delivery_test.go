package gateway

import (
	"net/http/httptest"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// The console page's delivery follows console_compression and
// console_revalidation on the live configuration, switched at run time.
func TestConsoleDeliveryFollowsItsFlags(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	get := func() *httptest.ResponseRecorder {
		request := httptest.NewRequest("GET", "/ui/", nil)
		request.Header.Set("Accept-Encoding", "gzip")
		recorder := httptest.NewRecorder()
		s.Handler().ServeHTTP(recorder, request)
		return recorder
	}
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.Features["ui"] = true
		delete(cfg.Features, "console_compression")
		delete(cfg.Features, "console_revalidation")
	})
	// Omitted, both take their compiled default: on.
	on := get()
	if on.Code != 200 || on.Header().Get("Content-Encoding") != "gzip" || on.Header().Get("Cache-Control") != "no-cache" || on.Header().Get("ETag") == "" || on.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("defaults: %d %v", on.Code, on.Header())
	}
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.Features["console_compression"] = false
		cfg.Features["console_revalidation"] = false
	})
	off := get()
	if off.Code != 200 || off.Header().Get("Content-Encoding") != "" || off.Header().Get("Cache-Control") != "no-store" || off.Header().Get("ETag") != "" || off.Header().Get("Vary") != "" {
		t.Fatalf("flags off: %d %v", off.Code, off.Header())
	}
	editLiveConfig(s, func(cfg *config.Config) { cfg.Features["ui"] = false })
	if disabled := get(); disabled.Code != 404 {
		t.Fatalf("ui off: %d", disabled.Code)
	}
}
