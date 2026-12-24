package config

import (
	"strings"
	"testing"
)

func TestRequestBodyLimitsDefaultsOverridesAndBounds(t *testing.T) {
	c := &Config{Models: []Model{{ID: "public"}, {ID: "vision", MaxRequestBodyMiB: 16}}}
	if c.Network.RequestBodyBytes(true) != 1<<20 || c.Network.RequestBodyBytes(false) != 8<<20 || c.Network.RequestBodySource() != "default" {
		t.Fatal("route defaults changed")
	}
	if c.RequestBodyLimit(&c.Models[0], true) != 1<<20 || c.RequestBodyLimit(&c.Models[1], true) != 16<<20 || c.RequestBodyLimit(nil, false) != 8<<20 {
		t.Fatal("alias override")
	}
	if c.RequestBodyCeiling(true) != 16<<20 || c.RequestBodyCeiling(false) != 16<<20 {
		t.Fatal("ceiling must cover the largest override")
	}
	c.Network.MaxRequestBodyMiB = 32
	if c.RequestBodyLimit(&c.Models[0], true) != 32<<20 || c.RequestBodyLimit(&c.Models[1], false) != 16<<20 || c.RequestBodyCeiling(true) != 32<<20 || c.Network.RequestBodySource() != "yaml" {
		t.Fatal("network limit replaces both route defaults; a smaller override still wins for its alias")
	}
	for _, tc := range []struct {
		network, model, buffer int
		want                   string
	}{
		{0, 0, 0, ""},
		{1, 64, 0, ""},
		{64, 1, 64, ""},
		{65, 0, 0, "network.max_request_body_mib"},
		{-1, 0, 0, "network.max_request_body_mib"},
		// An explicit buffer smaller than the largest accepted body.
		{0, 16, 8, "max_buffered_request_mib"},
		{32, 0, 16, "max_buffered_request_mib"},
		{0, 16, 16, ""},
	} {
		v := &Config{Network: Network{MaxRequestBodyMiB: tc.network, MaxBufferedRequestMiB: tc.buffer}, Models: []Model{{ID: "m", MaxRequestBodyMiB: tc.model}}}
		err := v.validateRequestBodyLimits()
		if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
}

func TestRequestBodyLimitValidatedInFullConfigAndRefusedOnAliasOf(t *testing.T) {
	base := func() *Config {
		t.Setenv("TEST_BODY_PROVIDER_KEY", "secret")
		return &Config{Version: 1, Features: map[string]bool{"model_aliases": true}, Keys: fixtureKeys(Key{ID: "k", Principal: "app", Kind: "virtual", SHA256: strings.Repeat("a", 64), AllowedModels: []string{"public"}}), Providers: []Provider{{ID: "a", Protocol: "openai", BaseURL: "https://example.org/v1", APIKeyEnv: "TEST_BODY_PROVIDER_KEY"}}, Models: []Model{{ID: "public", Targets: []Target{{Provider: "a", Model: "m"}}, MaxRequestBodyMiB: 4}}}
	}
	if err := base().Validate(); err != nil {
		t.Fatal(err)
	}
	c := base()
	c.Models[0].MaxRequestBodyMiB = 65
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "max_request_body_mib") {
		t.Fatal("out-of-range override accepted", err)
	}
	c.Models[0].MaxRequestBodyMiB = -2
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "max_request_body_mib") {
		t.Fatal("negative override accepted", err)
	}
	c = base()
	c.Network.MaxRequestBodyMiB = 100
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "network.max_request_body_mib") {
		t.Fatal("out-of-range network limit accepted", err)
	}
	// An alias_of entry shares its canonical model's limit.
	c = base()
	c.Models = append(c.Models, Model{ID: "public-legacy", AliasOf: "public", MaxRequestBodyMiB: 8})
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "declares only id, alias_of and disabled") {
		t.Fatal("override on an alias_of entry accepted", err)
	}
	c.Models[1].MaxRequestBodyMiB = 0
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if m, _ := c.ResolveModel("public-legacy"); c.RequestBodyLimit(m, true) != 4<<20 {
		t.Fatal("alias_of entry must use the canonical limit")
	}
}
