package config

import (
	"strings"
	"testing"

	bundledconfig "github.com/m7gtw/gateway/config"
)

func env(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestListenAddressTakesThePlatformPort(t *testing.T) {
	for _, tc := range []struct{ listen, port, address, source string }{
		{":8080", "", ":8080", "yaml"},
		{"", "", ":8080", "yaml"},
		{":8080", "10000", ":10000", "environment"},
		{"127.0.0.1:8080", "5000", "127.0.0.1:5000", "environment"},
		{"[::1]:8080", "5000", "[::1]:5000", "environment"},
	} {
		address, source, err := ListenAddress(tc.listen, env(map[string]string{"PORT": tc.port}))
		if err != nil || address != tc.address || source != tc.source {
			t.Fatalf("listen %q PORT %q = %q %q %v, want %q %q", tc.listen, tc.port, address, source, err, tc.address, tc.source)
		}
	}
	// A value that is not a port never starts a listener somewhere else.
	for _, bad := range []string{"0", "65536", "-1", "8080 ", "http", "tcp://10.0.0.1:8080", "08080", "+80"} {
		if _, _, err := ListenAddress(":8080", env(map[string]string{"PORT": bad})); err == nil || !strings.Contains(err.Error(), "PORT") {
			t.Fatalf("PORT=%q was accepted: %v", bad, err)
		}
	}
}

func TestCaptureListenReportsTheAddressAndItsSource(t *testing.T) {
	if summary := (ServerConfig{}).ListenSummary(); summary.Address != nil || summary.Source != nil || summary.Default != ":8080" || !summary.RestartRequired {
		t.Fatalf("before the capture: %+v", summary)
	}
	server, address, err := ServerConfig{}.CaptureListen(":8080", env(map[string]string{"PORT": "5000"}))
	if err != nil || address != ":5000" {
		t.Fatal(address, err)
	}
	if summary := server.ListenSummary(); *summary.Address != ":5000" || *summary.Source != "environment" {
		t.Fatalf("%+v", summary)
	}
}

// shippedEnvironment is what the image's built-in configuration needs.
func shippedEnvironment(t *testing.T) {
	t.Helper()
	hash := func(seed string) string { return strings.Repeat(seed, 64) }
	t.Setenv("GATEWAY_DATABASE_URL", "postgres://gateway:secret@db.internal:5432/gateway")
	t.Setenv("GATEWAY_UI_ADMIN_SHA256", hash("a"))
	t.Setenv("GATEWAY_UI_VIEWER_SHA256", hash("b"))
	t.Setenv("GATEWAY_CLIENT_KEY_SHA256", hash("c"))
	t.Setenv("GATEWAY_UI_SESSION_KEY", hash("d"))
	t.Setenv("GATEWAY_PROVIDER_ENCRYPTION_KEY", hash("e"))
	t.Setenv("OPENAI_API_KEY", "sk-test")
	t.Setenv(InsecureHTTPEnvironment, "")
}

func loadShipped(t *testing.T) (*Config, error) {
	t.Helper()
	raw, err := BundledProfileYAML(bundledconfig.YAML())
	if err != nil {
		t.Fatal(err)
	}
	return LoadRaw(raw)
}

func TestInsecureHTTPEnvironmentOverridesTheShippedDefault(t *testing.T) {
	shippedEnvironment(t)
	c, err := loadShipped(t)
	if err != nil || !c.Admin.AllowInsecureHTTP || c.Admin.AllowInsecureHTTPSource() != "yaml" {
		t.Fatalf("the shipped default changed: %v %+v", err, c)
	}
	t.Setenv(InsecureHTTPEnvironment, "false")
	c, err = loadShipped(t)
	if err != nil || c.Admin.AllowInsecureHTTP || c.Admin.AllowInsecureHTTPSource() != "environment" {
		t.Fatalf("false did not require HTTPS: %v", err)
	}
	// A candidate built from the running configuration keeps the override.
	if err := c.ValidateCandidate(); err != nil || c.Admin.AllowInsecureHTTP {
		t.Fatalf("a candidate lost the override: %v", err)
	}
	for _, bad := range []string{"0", "no", "False", "off"} {
		t.Setenv(InsecureHTTPEnvironment, bad)
		if _, err := loadShipped(t); err == nil || !strings.Contains(err.Error(), InsecureHTTPEnvironment) {
			t.Fatalf("%q was accepted: %v", bad, err)
		}
	}
}

func TestAProviderWithoutItsKeyStartsAndIsReported(t *testing.T) {
	shippedEnvironment(t)
	c, err := loadShipped(t)
	if err != nil || len(c.ProvidersMissingCredential()) != 0 {
		t.Fatalf("with the key: %v %v", err, c.ProvidersMissingCredential())
	}
	t.Setenv("OPENAI_API_KEY", "")
	c, err = loadShipped(t)
	if err != nil {
		t.Fatalf("the shipped configuration does not start without a provider key: %v", err)
	}
	if missing := c.ProvidersMissingCredential(); len(missing) != 1 || missing[0] != "openai" {
		t.Fatalf("missing = %v", missing)
	}
	// A provider that names no variable and carries no key is still an error.
	c.Providers[0].APIKeyEnv = ""
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "missing environment secret reference") {
		t.Fatalf("a provider without any credential reference was accepted: %v", err)
	}
	// A key that cannot be an HTTP header value is still refused.
	c.Providers[0].APIKeyEnv = "OPENAI_API_KEY"
	t.Setenv("OPENAI_API_KEY", "bad\nkey")
	if err := c.Validate(); err == nil {
		t.Fatal("an invalid key was accepted")
	}
}
