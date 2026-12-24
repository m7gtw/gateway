package main

import (
	"bytes"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Actual run must attempt its database even when license
// management is the only persistence feature. The owned listener never speaks
// PG: a handshake failure must happen before the deliberately invalid HTTP bind.
func TestLicenseManagementInitializesStorageAtActualStartup(t *testing.T) {
	for _, feature := range []string{"license_management", "enterprise_trial"} {
		t.Run(feature, func(t *testing.T) { testLicenseStorageStartup(t, feature) })
	}
}
func testLicenseStorageStartup(t *testing.T, feature string) {
	previous := slog.Default()
	defer slog.SetDefault(previous)
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	attempted := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, e := listener.Accept()
			if e != nil {
				return
			}
			select {
			case attempted <- struct{}{}:
			default:
			}
			c.Close()
		}
	}()
	defer func() { listener.Close(); <-done }()
	t.Setenv("LICENSE_STARTUP_DB", "postgres://synthetic:synthetic@"+listener.Addr().String()+"/synthetic?sslmode=disable")
	t.Setenv("LICENSE_STARTUP_ADMIN", strings.Repeat("a", 64))
	t.Setenv("LICENSE_STARTUP_SESSION", strings.Repeat("b", 40))
	t.Setenv("LICENSE_STARTUP_ENCRYPTION", strings.Repeat("ab", 32))
	profile := fmt.Sprintf(`version: 1
listen: invalid-bind
features: {ui: true, enterprise_license: true, %s: true}
storage: {database_url_env: LICENSE_STARTUP_DB, provider_encryption_key_env: LICENSE_STARTUP_ENCRYPTION}
admin: {token_sha256_env: LICENSE_STARTUP_ADMIN, session_key_env: LICENSE_STARTUP_SESSION, allow_insecure_http: true}
keys: [{id: test, team: platform, principal: synthetic, kind: virtual, sha256: %q, allowed_models: [public], scopes: [route:chat]}]
providers: [{id: provider, protocol: openai, base_url: "http://127.0.0.1:1/v1", auth: {type: none}}]
models: [{id: public, targets: [{provider: provider, model: exact-model}]}]
`, feature, strings.Repeat("c", 64))
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	if e = os.WriteFile(path, []byte(profile), 0600); e != nil {
		t.Fatal(e)
	}
	var stdout, stderr bytes.Buffer
	code := run(nil, envOf(map[string]string{"GATEWAY_CONFIG": path}), &stdout, &stderr)
	if code != 1 || !strings.Contains(stdout.String(), `"stage":"database unavailable"`) {
		t.Fatalf("database was not initialized before HTTP: code=%d %s %s", code, stdout.String(), stderr.String())
	}
	select {
	case <-attempted:
	default:
		t.Fatal("actual startup never contacted its configured database")
	}
}
