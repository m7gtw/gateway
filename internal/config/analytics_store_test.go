package config

import (
	"strings"
	"testing"
	"time"
)

func TestAnalyticsStoreConfigDefaultsBoundsAndView(t *testing.T) {
	ck := AnalyticsStoreEngineClickHouse
	var off AnalyticsStoreConfig
	e := off.Effective()
	if e.Configured || e.Database != "gateway" || e.TLSMode != "verify_full" || e.BatchSize != 5000 || e.MaxLag != 5*time.Minute || e.GapGrace != 10*time.Minute || e.Interval != 2*time.Second || e.MaxOpenConnections != 8 {
		t.Fatalf("defaults %+v", e)
	}
	ok := AnalyticsStoreConfig{Engine: ck, Addresses: []string{"ch.internal:9440"}, Database: "analytics", UsernameEnv: "CH_USER", PasswordEnv: "CH_PASSWORD", TLS: AnalyticsStoreTLS{RootCertFileEnv: "CH_CA"}, Copy: AnalyticsStoreCopy{BatchSize: 100, MaxLag: "10s", GapGrace: "1m", Interval: "200ms"}}
	c := &Config{AnalyticsStore: ok}
	if err := c.ValidateAnalyticsStore(); err != nil {
		t.Fatal(err)
	}
	view := ok.Settings()
	body := strings.ToLower(strings.Join([]string{view["database"].(string), view["tls_mode"].(string)}, " "))
	if strings.Contains(body, "ch.internal") || view["custom_ca_configured"] != true || view["credentials_configured"] != true {
		t.Fatal("view", view)
	}
	for name, bad := range map[string]AnalyticsStoreConfig{
		"scheme":        {Engine: ck, Addresses: []string{"tcp://ch:9000"}},
		"two servers":   {Engine: ck, Addresses: []string{"a:9000", "b:9000"}},
		"no port":       {Engine: ck, Addresses: []string{"ch"}},
		"port range":    {Engine: ck, Addresses: []string{"ch:70000"}},
		"database":      {Engine: ck, Addresses: []string{"ch:9000"}, Database: "1bad-name"},
		"env name":      {Engine: ck, Addresses: []string{"ch:9000"}, PasswordEnv: "not a name"},
		"tls mode":      {Engine: ck, Addresses: []string{"ch:9000"}, TLS: AnalyticsStoreTLS{Mode: "prefer"}},
		"ca plain":      {Engine: ck, Addresses: []string{"ch:9000"}, TLS: AnalyticsStoreTLS{Mode: "disable", RootCertFileEnv: "CA"}},
		"batch":         {Engine: ck, Addresses: []string{"ch:9000"}, Copy: AnalyticsStoreCopy{BatchSize: 99}},
		"connections":   {Engine: ck, Addresses: []string{"ch:9000"}, MaxOpenConnections: 129},
		"lag":           {Engine: ck, Addresses: []string{"ch:9000"}, Copy: AnalyticsStoreCopy{MaxLag: "1s"}},
		"grace":         {Engine: ck, Addresses: []string{"ch:9000"}, Copy: AnalyticsStoreCopy{GapGrace: "25h"}},
		"dial duration": {Engine: ck, Addresses: []string{"ch:9000"}, DialTimeout: "soon"},
	} {
		c := &Config{AnalyticsStore: bad}
		if c.ValidateAnalyticsStore() == nil {
			t.Error(name, "accepted")
		}
	}
}
