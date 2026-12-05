package config

import (
	"strings"
	"testing"
)

func TestStorageBoundsAndSecretReferences(t *testing.T) {
	zero := int32(0)
	valid := Storage{DatabaseURLEnv: "DATABASE_URL", Database: DatabaseConfig{MaxConns: 20, MinConns: &zero, TLS: DatabaseTLS{Mode: "verify_full", RootCertFileEnv: "PG_CA_FILE"}}}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Storage){
		"secret literal":              func(s *Storage) { s.DatabaseURLEnv = "postgres://secret@host/db" },
		"too many connections":        func(s *Storage) { s.Database.MaxConns = 1001 },
		"negative pool":               func(s *Storage) { s.Database.MaxConns = -1 },
		"min exceeds max":             func(s *Storage) { v := int32(21); s.Database.MinConns = &v },
		"unbounded acquisition":       func(s *Storage) { s.Database.AcquireTimeout = "0s" },
		"bad timeout":                 func(s *Storage) { s.Database.StartupTimeout = "tomorrow" },
		"oversized timeout":           func(s *Storage) { s.Database.MigrationTimeout = "25h" },
		"insecure TLS alias":          func(s *Storage) { s.Database.TLS.Mode = "require" },
		"unpaired client certificate": func(s *Storage) { s.Database.TLS.ClientCertFileEnv = "CERT_FILE" },
		"CA ignored by disable":       func(s *Storage) { s.Database.TLS.Mode = "disable" },
	} {
		t.Run(name, func(t *testing.T) {
			c := valid
			mutate(&c)
			if c.Validate() == nil {
				t.Fatal("invalid storage configuration accepted")
			}
		})
	}
}

func TestPoolRegistryPreservesConsumedPostgresDefaultsAndZeroMinimum(t *testing.T) {
	zero, one, thousand, eleven := int32(0), int32(1), int32(1000), int32(11)
	for _, tc := range []struct {
		raw      DatabaseConfig
		max, min int32
	}{
		{DatabaseConfig{}, 10, 1}, {DatabaseConfig{MaxConns: 0, MinConns: &zero}, 10, 0},
		{DatabaseConfig{MaxConns: 1, MinConns: &one}, 1, 1}, {DatabaseConfig{MaxConns: 1000, MinConns: &thousand}, 1000, 1000},
	} {
		if err := (Storage{Database: tc.raw}).Validate(); err != nil {
			t.Fatal("valid count rejected", err)
		}
		applied := tc.raw.Normalized()
		if applied.MaxConns != tc.max || applied.MinConns == nil || *applied.MinConns != tc.min {
			t.Fatal("actual normalization changed")
		}
	}
	if err := (Storage{Database: DatabaseConfig{MaxConns: 0, MinConns: &eleven}}).Validate(); err == nil {
		t.Fatal("minimum above normalized maximum accepted")
	}
	a, b := (DatabaseConfig{}).Normalized(), (DatabaseConfig{}).Normalized()
	*a.MinConns = 0
	if *b.MinConns != 1 {
		t.Fatal("default pointer shared")
	}
}

func TestPostgresDurationRegistryActualNormalizedAndValidationBoundaries(t *testing.T) {
	fields := []struct {
		fallback string
		get      func(*DatabaseConfig) *string
		zero     bool
	}{
		{"30m", func(p *DatabaseConfig) *string { return &p.MaxConnLifetime }, false},
		{"5m", func(p *DatabaseConfig) *string { return &p.MaxConnIdleTime }, false},
		{"1m", func(p *DatabaseConfig) *string { return &p.HealthCheckPeriod }, false},
		{"5s", func(p *DatabaseConfig) *string { return &p.ConnectTimeout }, false},
		{"2s", func(p *DatabaseConfig) *string { return &p.AcquireTimeout }, false},
		{"10s", func(p *DatabaseConfig) *string { return &p.StartupTimeout }, false},
		{"1m", func(p *DatabaseConfig) *string { return &p.MigrationTimeout }, false},
		{"60s", func(p *DatabaseConfig) *string { return &p.StatementTimeout }, true},
		{"60s", func(p *DatabaseConfig) *string { return &p.IdleInTransactionTimeout }, true},
	}
	for _, f := range fields {
		p := (DatabaseConfig{}).Normalized()
		if *f.get(&p) != f.fallback {
			t.Fatal("consumed fallback text changed")
		}
		valid := []string{"1ms", "1.5ms", "24h"}
		if f.zero {
			valid = append(valid, "0", "0s", "0ms")
		}
		for _, raw := range valid {
			p := DatabaseConfig{}
			*f.get(&p) = raw
			if (Storage{Database: p}).Validate() != nil {
				t.Fatal("valid typed value refused", raw)
			}
			n := p.Normalized()
			if *f.get(&n) != raw {
				t.Fatal("explicit spelling changed")
			}
		}
		invalid := []string{"999999ns", "24h1ns", "-1ns", "PRIVATE_DURATION_CANARY"}
		if !f.zero {
			invalid = append(invalid, "0s")
		}
		for _, raw := range invalid {
			p := DatabaseConfig{}
			*f.get(&p) = raw
			err := (Storage{Database: p}).Validate()
			if err == nil || strings.Contains(err.Error(), "PRIVATE_DURATION_CANARY") {
				t.Fatal("invalid typed duration accepted/disclosed")
			}
		}
	}
}

func TestBootstrapTLSEnumAndPrivatePairRules(t *testing.T) {
	for _, mode := range []string{"", "dsn", "verify_full", "disable"} {
		c := Storage{Database: DatabaseConfig{TLS: DatabaseTLS{Mode: mode}}}
		if c.Validate() != nil {
			t.Fatal("valid mode")
		}
		if mode == "" && c.Database.Normalized().TLS.Mode != "dsn" {
			t.Fatal("empty default")
		}
	}
	for _, mode := range []string{"auto", "VERIFY_FULL", "private"} {
		if (Storage{Database: DatabaseConfig{TLS: DatabaseTLS{Mode: mode}}}).Validate() == nil {
			t.Fatal("unknown TLS mode")
		}
	}
}
