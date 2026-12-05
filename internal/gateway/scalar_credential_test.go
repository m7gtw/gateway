package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestScalarCredentialInvalidMaterialNeverStartsAttempt(t *testing.T) {
	s := fixture(t, "http://unused.invalid")
	for _, auth := range []*config.ProviderAuth{nil, {Type: "header", Header: "api-key"}} {
		for b := 0; b <= 0x7f; b++ {
			if b >= 0x20 && b != 0x7f || b == '\t' {
				continue
			}
			p := &config.Provider{ID: "legacy", Protocol: "openai", BaseURL: "http://unused.invalid", APIKey: "synthetic" + string(rune(b)) + "secret", Auth: auth}
			u := &usageState{durable: &durableReceipt{requestContext: context.Background()}}
			ctx := context.WithValue(context.Background(), usageContextKey{}, u)
			if _, err := s.forward(ctx, p, "/chat/completions", "application/json", []byte(`{}`)); credentialUnavailable(err) == nil {
				t.Fatalf("byte%x was not denied before transport", b)
			}
			if attempts, _, _ := u.durable.snapshot(); attempts != 0 || u.durable.indeterminate() {
				t.Fatalf("byte%x caused a durable send", b)
			}
			req := httptest.NewRequest("POST", "http://unused.invalid", nil)
			if err := s.authorizeUpstream(ctx, req, p, nil); credentialUnavailable(err) == nil || len(req.Header) != 0 {
				t.Fatalf("byte%x reached direct authorization", b)
			}
		}
	}
}

func TestScalarCredentialCapturedOnceAndRuntimeRotation(t *testing.T) {
	var sends atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		if r.Header.Get("Authorization") != "Bearer original-synthetic" {
			t.Error("captured account changed")
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	p := &config.Provider{ID: "legacy", Protocol: "openai", BaseURL: upstream.URL, APIKeyEnv: "SCALAR_ROTATED"}
	t.Setenv("SCALAR_ROTATED", "original-synthetic")
	captured, _, err := primaryCredentialCapture(p)
	if err != nil || captured == p || captured.APIKeyEnv != "" {
		t.Fatal("scalar handle was not captured")
	}
	t.Setenv("SCALAR_ROTATED", "invalid\x01secret")
	if _, _, err = primaryCredentialCapture(p); credentialUnavailable(err) == nil {
		t.Fatal("rotated invalid material accepted")
	}
	response, err := s.forward(context.Background(), captured, "/chat/completions", "application/json", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if sends.Load() != 1 || p.APIKey != "" || p.APIKeyEnv != "SCALAR_ROTATED" {
		t.Fatal("capture mutated original or sent twice")
	}
	t.Setenv("SCALAR_ROTATED", "")
	if _, _, err = primaryCredentialCapture(p); credentialUnavailable(err) == nil {
		t.Fatal("missing runtime secret accepted")
	}
}

func TestScalarCredentialValidHeadersAndNonstaticCompatibility(t *testing.T) {
	s := fixture(t, "http://unused.invalid")
	for _, value := range []string{"synthetic\tkey", "chave-á", strings.Repeat("x", 4096), string([]byte{0xff})} {
		p := &config.Provider{ID: "legacy", Protocol: "openai", APIKey: value}
		req := httptest.NewRequest("POST", "http://unused.invalid", nil)
		if err := s.authorizeUpstream(context.Background(), req, p, nil); err != nil || req.Header.Get("Authorization") != "Bearer "+value {
			t.Fatal("valid historical field value changed")
		}
	}
	for _, kind := range []string{"none", "aws_sigv4", "gcp_adc", "azure_entra", "oci_api_key"} {
		p := &config.Provider{ID: "legacy", Auth: &config.ProviderAuth{Type: kind}, APIKey: "inactive\x01secret"}
		captured, _, err := primaryCredentialCapture(p)
		if err != nil || captured != p {
			t.Fatalf("nonstatic%s affected", kind)
		}
	}
	p := &config.Provider{ID: "legacy", APIKey: "synthetic"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := s.selectProviderCredential(ctx, p, nil); err != context.Canceled {
		t.Fatal("cancellation not preserved")
	}
}

func TestScalarCredentialCapturePreservesSelectedPoolReceipt(t *testing.T) {
	s, p, ctx := credentialPoolFixture(t, "http://unused.invalid")
	captured, receipt, err := s.selectProviderCredential(ctx, p, []byte(credentialChatFixture))
	if err != nil || receipt == nil {
		t.Fatal("no weighted handle")
	}
	again, _, err := s.selectProviderCredential(ctx, captured, []byte(credentialChatFixture))
	if err != nil || again != captured || receipt.handle != again {
		t.Fatal("immutable pool handle lost its cooldown receipt")
	}
}
