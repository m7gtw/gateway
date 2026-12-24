package config

import (
	"strings"
	"testing"
)

func TestScalarCredentialHTTPFieldValueAdmission(t *testing.T) {
	c := &Config{Version: 1, Keys: fixtureKeys(Key{ID: "test", Kind: "virtual", Principal: "test", SHA256: strings.Repeat("aa", 32), AllowedModels: []string{"model"}}), Models: []Model{{ID: "model", Targets: []Target{{Provider: "legacy", Model: "synthetic"}}}}, Providers: []Provider{{ID: "legacy", Protocol: "openai", BaseURL: "https://example.org/v1", APIKeyEnv: "SCALAR_BOOT_SECRET"}}}
	t.Setenv("SCALAR_BOOT_SECRET", "synthetic")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for b := 0; b <= 0x7f; b++ {
		value := "synthetic" + string(rune(b)) + "key"
		want := b >= 0x20 && b != 0x7f || b == '\t'
		if ValidProviderCredentialHeaderValue(value) != want {
			t.Fatalf("field byte%x", b)
		}
		c.Providers[0].APIKey = value
		err := c.Validate()
		if (err == nil) != want {
			t.Fatalf("managed boot byte%x accepted=%v", b, err == nil)
		}
		if err != nil && strings.Contains(err.Error(), value) {
			t.Fatal("validation disclosed credential")
		}
		c.Providers[0].APIKey = ""
		// The OS itself excludes NUL from environment values; private/API
		// admission above still proves that byte explicitly.
		if b != 0 {
			t.Setenv("SCALAR_BOOT_SECRET", value)
			err = c.Validate()
			if (err == nil) != want {
				t.Fatalf("environment boot byte%x accepted=%v", b, err == nil)
			}
		}
	}
	for _, value := range []string{strings.Repeat("x", 4096), string([]byte{0xff}), "valid\tkey"} {
		t.Setenv("SCALAR_BOOT_SECRET", value)
		if err := c.Validate(); err != nil {
			t.Fatal("historically valid header rejected", err)
		}
	}
	c.Providers[0].APIKey = "managed\x7fsecret"
	t.Setenv("SCALAR_BOOT_SECRET", "valid")
	if c.Validate() == nil {
		t.Fatal("private managed secret not checked")
	}
	c.Providers[0].Auth = &ProviderAuth{Type: "none"}
	c.Providers[0].APIKey = ""
	c.Providers[0].APIKeyEnv = ""
	t.Setenv("SCALAR_BOOT_SECRET", "inactive\x01secret")
	if c.Validate() != nil {
		t.Fatal("none auth read inactive secret")
	}
}
