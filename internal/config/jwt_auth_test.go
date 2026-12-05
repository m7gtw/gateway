package config

import "testing"

func validJWTConfig() *Config {
	return &Config{Features: map[string]bool{"identity_management": true, "jwt_inference": true}, Storage: Storage{DatabaseURLEnv: "TEST_DB"}, JWTAuth: &JWTAuthConfig{IssuerURL: "https://issuer.example", Audience: "gateway-inference", JWKSURL: "https://issuer.example/jwks", AllowedOrigins: []string{"https://issuer.example"}, Algorithms: []string{"RS256", "ES256"}, MaxTTLSeconds: 900, ClockSkewSeconds: 30}}
}
func TestJWTBootTrustValidationAndFingerprint(t *testing.T) {
	if err := validJWTConfig().ValidateJWTAuth(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Config){
		"missing": func(c *Config) { c.JWTAuth = nil }, "identity-dependency": func(c *Config) { c.Features["identity_management"] = false }, "symmetric": func(c *Config) { c.JWTAuth.Algorithms = []string{"HS256"} }, "none": func(c *Config) { c.JWTAuth.Algorithms = []string{"none"} }, "duplicate-alg": func(c *Config) { c.JWTAuth.Algorithms = []string{"ES256", "ES256"} }, "audience-confusion": func(c *Config) { c.Admin.OIDC = &OIDC{ClientID: c.JWTAuth.Audience} }, "redirect-origin": func(c *Config) { c.JWTAuth.JWKSURL = "https://other.example/jwks" }, "metadata": func(c *Config) { c.JWTAuth.JWKSURL = "http://169.254.169.254/key" }, "userinfo": func(c *Config) { c.JWTAuth.JWKSURL = "https://secret@issuer.example/jwks" }, "query": func(c *Config) { c.JWTAuth.JWKSURL += "?token=secret" }, "ttl": func(c *Config) { c.JWTAuth.MaxTTLSeconds = 86400 }, "skew": func(c *Config) { c.JWTAuth.ClockSkewSeconds = 900 }, "duplicate-subject": func(c *Config) {
			c.JWTAuth.Bindings = []JWTSubjectBinding{{Subject: "a", KeyID: "key_one"}, {Subject: "a", KeyID: "key_two"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := validJWTConfig()
			mutate(c)
			if err := c.ValidateJWTAuth(); err == nil {
				t.Fatal("unsafe JWT boot trust accepted")
			}
		})
	}
	c := validJWTConfig()
	before := c.JWTAuth.TrustFingerprint()
	c.JWTAuth.Bindings = []JWTSubjectBinding{{Subject: "explicit", KeyID: "key_one"}}
	c.JWTAuth.Algorithms = []string{"ES256", "RS256"}
	if c.JWTAuth.TrustFingerprint() != before {
		t.Fatal("binding/order changed trust revision")
	}
	c.JWTAuth.Audience = "different-resource"
	if c.JWTAuth.TrustFingerprint() == before {
		t.Fatal("trust change retained bindings implicitly")
	}
}

func TestBootstrapJWTRequiredTrustPoliciesRemainLatent(t *testing.T) {
	base := JWTAuthConfig{IssuerURL: "https://issuer.example", Audience: "gateway", JWKSURL: "https://issuer.example/jwks", AllowedOrigins: []string{"https://issuer.example"}, Algorithms: []string{"RS256"}, MaxTTLSeconds: 60}
	for _, p := range []struct {
		ttl, skew int
		ok        bool
	}{{60, 0, true}, {3600, 60, true}, {0, 0, false}, {59, 0, false}, {3601, 0, false}, {60, -1, false}, {60, 61, false}} {
		j := base
		j.MaxTTLSeconds = p.ttl
		j.ClockSkewSeconds = p.skew
		c := Config{JWTAuth: &j}
		if (c.ValidateJWTAuth() == nil) != p.ok {
			t.Fatal("latent trust bound")
		}
	}
	if (Config{}).JWTAuth != nil {
		t.Fatal("nil trust default invented")
	}
}
