package gateway

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestProviderCredentialFromSecretFile(t *testing.T) {
	var seen atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	path := filepath.Join(t.TempDir(), "provider-key")
	if err := os.WriteFile(path, []byte("file-mounted-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_PROVIDER_KEY", "")
	t.Setenv("TEST_PROVIDER_KEY_FILE", path)
	c := s.config.Load()
	c.Features["secret_files"] = true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	defer func() { c.Features["secret_files"] = false; _ = c.Validate() }()
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 200 || seen.Load() != "Bearer file-mounted-secret" {
		t.Fatal(got.Code, got.Body.String(), seen.Load())
	}
	if strings.Contains(got.Body.String(), "file-mounted-secret") {
		t.Fatal("secret echoed")
	}
}
