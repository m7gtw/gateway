package gateway

import (
	"bytes"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"slices"
	"testing"
)

// This independent test uses actual dispatch capture and current-status
// namespace helpers. No database or network service is needed to witness
// private generation/account consistency.
func TestValidatorPoolCaptureNamespacesAreCurrentAndImmutable(t *testing.T) {
	t.Setenv("POOL_CAPTURE_PRIMARY", "synthetic-primary-old")
	t.Setenv("POOL_CAPTURE_SECONDARY", "synthetic-secondary")
	s := fixture(t, "http://origin.invalid")
	c := s.config.Load()
	original := &c.Providers[0]
	original.APIKey, original.APIKeyEnv = "", ""
	original.PrimaryCredentialID = "primary"
	original.Credentials = []config.ProviderCredential{
		{ID: "primary", APIKeyEnv: "POOL_CAPTURE_PRIMARY"},
		{ID: "secondary", APIKeyEnv: "POOL_CAPTURE_SECONDARY"},
	}
	target := c.Models[0].Targets[0]
	primary, signature, err := primaryCredentialCapture(original)
	if err != nil {
		t.Fatal(err)
	}
	if len(signature) == 0 || !bytes.Equal(signature, primary.CredentialPoolIdentity()) {
		t.Fatal("primary dispatch lost pool capture identity")
	}
	nativeAgain, err := primaryCredentialProvider(primary)
	if err != nil || nativeAgain != primary {
		t.Fatal("captured primary was re-resolved")
	}
	primaryDestination := s.resilienceDestination(c, target, primary, "/native", primary.CredentialPoolIdentity())
	resolved, full, err := resolveProviderCredentials(original)
	if err != nil {
		t.Fatal(err)
	}
	secondary := credentialProvider(original, resolved[1], full[:])
	secondaryDestination := s.resilienceDestination(c, target, secondary, "/chat", secondary.CredentialPoolIdentity())
	if primaryDestination.Namespace != secondaryDestination.Namespace {
		t.Fatal("selected whole-pool scope split by member")
	}
	namespaces, err := s.currentCircuitNamespaces(c)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(namespaces, primaryDestination.Namespace) || !slices.Contains(namespaces, secondaryDestination.Namespace) {
		t.Fatal("current V2 status hides an admitted pool namespace")
	}
	detached := primary.CredentialPoolIdentity()
	detached[0] ^= 0xff
	if !bytes.Equal(primary.CredentialPoolIdentity(), signature) {
		t.Fatal("capture identity getter aliases immutable handle")
	}
	t.Setenv("POOL_CAPTURE_PRIMARY", "synthetic-primary-new")
	repeated := s.resilienceDestination(c, target, primary, "/native", primary.CredentialPoolIdentity())
	if repeated.Namespace != primaryDestination.Namespace {
		t.Fatal("old captured namespace re-resolved rotated material")
	}
	namespaces, err = s.currentCircuitNamespaces(c)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(namespaces, primaryDestination.Namespace) {
		t.Fatal("new capture status still includes obsolete material")
	}
	encoded, err := json.Marshal(primary)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte("credentialPoolIdentity")) || bytes.Contains(encoded, signature) {
		t.Fatal("private pool capture exported")
	}
}
