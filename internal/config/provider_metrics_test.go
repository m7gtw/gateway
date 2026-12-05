package config

import (
	"strings"
	"testing"
	"time"
)

func TestProviderMetricsDefaultsAndBounds(t *testing.T) {
	var m ProviderMetricsConfig
	if m.IntervalDuration() != 15*time.Second || m.TimeoutDuration() != 2*time.Second || m.SeriesLimit() != 500 || strings.Join(m.AllowedPrefixes(), ",") != "vllm:,llamacpp:" {
		t.Fatalf("defaults: %v %v %d %v", m.IntervalDuration(), m.TimeoutDuration(), m.SeriesLimit(), m.AllowedPrefixes())
	}
	for name, bad := range map[string]ProviderMetricsConfig{
		"interval low":      {Interval: "1s"},
		"interval high":     {Interval: "10m"},
		"timeout low":       {Timeout: "1ms"},
		"timeout over":      {Interval: "5s", Timeout: "10s"},
		"series low":        {MaxSeries: 10},
		"series high":       {MaxSeries: 5001},
		"empty prefix":      {Allow: []string{""}},
		"bad prefix":        {Allow: []string{"vllm:*"}},
		"gateway prefix":    {Allow: []string{"gateway_requests"}},
		"gateway by prefix": {Allow: []string{"gate"}},
		"twice":             {Allow: []string{"vllm:", "vllm:"}},
		"too many":          {Allow: strings.Split(strings.Repeat("p,", 17), ",")[:17]},
	} {
		c := Config{ProviderMetrics: bad}
		if c.ValidateProviderMetrics() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	ok := Config{ProviderMetrics: ProviderMetricsConfig{Interval: "30s", Timeout: "5s", MaxSeries: 2000, Allow: []string{"vllm:", "llamacpp:", "tgi_"}}}
	if err := ok.ValidateProviderMetrics(); err != nil {
		t.Fatal(err)
	}
}

func TestProviderMetricsTarget(t *testing.T) {
	base := Provider{ID: "vr1", Protocol: "openai", BaseURL: "http://10.0.0.5:8001/v1", APIKeyEnv: "K"}
	with := func(edit func(*Provider)) Provider { p := base; edit(&p); return p }
	if err := ValidateProviderMetricsTarget(base); err != nil {
		t.Fatal(err)
	}
	scraped := with(func(p *Provider) { p.MetricsPath = "/metrics" })
	if err := ValidateProviderMetricsTarget(scraped); err != nil {
		t.Fatal(err)
	}
	// The origin of base_url, not its /v1 path, and never another host.
	if got, err := ProviderMetricsURL(scraped); err != nil || got != "http://10.0.0.5:8001/metrics" {
		t.Fatalf("%q %v", got, err)
	}
	for _, path := range []string{"metrics", "//other.example/metrics", "/a/../b", "/./metrics", "/metrics?x=1", "/metrics#f", "http://other.example/metrics", "/m etrics", "/" + strings.Repeat("a", 256), "/a//b", "/a\\b", "/@other.example"} {
		if ValidateProviderMetricsTarget(with(func(p *Provider) { p.MetricsPath = path })) == nil {
			t.Errorf("path %q accepted", path)
		}
	}
	if ValidateProviderMetricsTarget(with(func(p *Provider) { p.MetricsPath, p.BaseURL = "/metrics", "http://user:pw@host/v1" })) == nil {
		t.Error("userinfo in base_url accepted")
	}
	if ValidateProviderMetricsTarget(with(func(p *Provider) { p.MetricsCredential = true })) == nil {
		t.Error("metrics_credential without metrics_path accepted")
	}
	if err := ValidateProviderMetricsTarget(with(func(p *Provider) { p.MetricsPath, p.MetricsCredential = "/metrics", true })); err != nil {
		t.Fatal(err)
	}
	// Only one static bearer secret may go to a metrics endpoint.
	if ValidateProviderMetricsTarget(with(func(p *Provider) {
		p.MetricsPath, p.MetricsCredential, p.Auth = "/metrics", true, &ProviderAuth{Type: "none"}
	})) == nil {
		t.Error("metrics_credential without a static secret accepted")
	}
	if ValidateProviderMetricsTarget(with(func(p *Provider) {
		p.MetricsPath, p.MetricsCredential, p.Credentials, p.PrimaryCredentialID = "/metrics", true, []ProviderCredential{{ID: "one"}, {ID: "two"}}, "one"
	})) == nil {
		t.Error("metrics_credential with a credential pool accepted")
	}
	c := Config{}
	for i := 0; i <= MaxProviderMetricsTargets; i++ {
		p := scraped
		p.ID = "p" + strings.Repeat("x", i)
		c.Providers = append(c.Providers, p)
	}
	if c.ValidateProviderMetrics() == nil {
		t.Error("65 scraped providers accepted")
	}
}
