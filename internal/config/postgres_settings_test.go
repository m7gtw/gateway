package config

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func postgresDefaultFacts() PostgresApplied {
	return PostgresApplied{MaxConnectionLifetime: 30 * time.Minute, MaxConnectionIdleTime: 5 * time.Minute, HealthCheckPeriod: time.Minute, ConnectTimeout: 5 * time.Second, AcquireTimeout: 2 * time.Second, StartupTimeout: 10 * time.Second, MigrationTimeout: time.Minute, StatementTimeout: time.Minute, IdleInTransactionTimeout: time.Minute, AdmissionTimeout: 2 * time.Second, LockTimeout: time.Minute, TLSMode: "dsn", AutoMigrate: true, SessionDefaults: [2]PostgresSessionSelection{{time.Minute, "policy"}, {time.Minute, "policy"}}, LockSession: PostgresSessionSelection{time.Minute, "policy"}}
}

func TestPostgresSettingsOriginsAndImmutableCapture(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		explicit  bool
		statement time.Duration
	}{
		{"omitted", "version: 1", false, time.Minute},
		{"null", "storage: {database: {max_connection_lifetime: null, max_connection_idle_time: null, health_check_period: null, connect_timeout: null, acquire_timeout: null, startup_timeout: null, migration_timeout: null, statement_timeout: null, idle_in_transaction_timeout: null, admission_timeout: null, tls: {mode: null}, auto_migrate: null}}", false, time.Minute},
		{"empty", "storage: {database: {max_connection_lifetime: '', max_connection_idle_time: '', health_check_period: '', connect_timeout: '', acquire_timeout: '', startup_timeout: '', migration_timeout: '', statement_timeout: '', idle_in_transaction_timeout: '', admission_timeout: '', tls: {mode: ''}}}", false, time.Minute},
		{"defaults", "storage: {database: {max_connection_lifetime: 1800s, max_connection_idle_time: 5m, health_check_period: 60s, connect_timeout: 5s, acquire_timeout: 2s, startup_timeout: 10s, migration_timeout: 1m, statement_timeout: 1m, idle_in_transaction_timeout: 1m, admission_timeout: 2000ms, tls: {mode: dsn}, auto_migrate: true}}", true, time.Minute},
		{"numericzero", "storage: {database: {max_connection_lifetime: 30m, max_connection_idle_time: 5m, health_check_period: 1m, connect_timeout: 5s, acquire_timeout: 2s, startup_timeout: 10s, migration_timeout: 1m, statement_timeout: 0, idle_in_transaction_timeout: 1m, admission_timeout: 2000ms, tls: {mode: dsn}, auto_migrate: true}}", true, 0},
		{"zero", "storage: {database: {max_connection_lifetime: 30m, max_connection_idle_time: 5m, health_check_period: 1m, connect_timeout: 5s, acquire_timeout: 2s, startup_timeout: 10s, migration_timeout: 1m, statement_timeout: 0s, idle_in_transaction_timeout: 1m, admission_timeout: 2000ms, tls: {mode: dsn}, auto_migrate: true}}", true, 0},
		{"mergealias", "storage:\n  database:\n    <<: {max_connection_lifetime: 30m, max_connection_idle_time: 5m, health_check_period: &minute 1m, connect_timeout: 5s, acquire_timeout: 2s, startup_timeout: 10s, migration_timeout: *minute, statement_timeout: 0s, idle_in_transaction_timeout: *minute, admission_timeout: 2s, tls: {mode: dsn}, auto_migrate: true}\n    statement_timeout: 1.5ms\n", true, 1500 * time.Microsecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := decodeConfig([]byte(tc.raw), true)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range c.Storage.Database.Settings().Configured {
				if row.Value != nil || row.Source != nil {
					t.Fatal("decode invented opened pool")
				}
			}
			actual := postgresDefaultFacts()
			actual.StatementTimeout = tc.statement
			actual.SessionDefaults[0].Value = tc.statement.Truncate(time.Millisecond)
			c.Storage.Database, err = c.Storage.Database.CaptureSettings(actual)
			if err != nil {
				t.Fatal(err)
			}
			summary := c.Storage.Database.Settings()
			if len(summary.Configured) != 12 || !summary.RestartRequired || summary.Configured[11].Key != "storage.database.admission_timeout" || *summary.Configured[11].Value != "2s" || summary.Configured[11].Default != "2s" {
				t.Fatal("bounded policy schema changed")
			}
			for _, row := range summary.Configured {
				source := "default"
				if tc.explicit {
					source = "yaml"
				}
				if row.Value == nil || row.Source == nil || *row.Source != source || row.Group != "database" || !row.RestartRequired {
					t.Fatal("typed policy provenance changed")
				}
			}
			if *summary.SessionDefaults.StatementTimeout.Source != "policy" || *summary.SessionDefaults.StatementTimeout.Value != httpDurationString(tc.statement.Truncate(time.Millisecond)) {
				t.Fatal("selected whole-millisecond policy changed")
			}
			if summary.Configured[7].Default != "60s" || summary.Configured[8].Default != "60s" {
				t.Fatal("session fallback default spelling changed")
			}
			before := c.Storage.Database.Settings()
			c.Storage.Database.StatementTimeout = "2s"
			c.Storage.Database.TLS.Mode = "disable"
			*summary.Configured[0].Value = "tampered"
			*summary.SessionDefaults.StatementTimeout.Source = "private-canary"
			if !reflect.DeepEqual(before, c.Storage.Database.Settings()) {
				t.Fatal("raw edit/DTO alias rewrote captured snapshot")
			}
			raw, _ := json.Marshal(c)
			if strings.Contains(string(raw), "private-canary") || strings.Contains(string(raw), "originKnown") || strings.Contains(string(raw), "SessionDefaults") {
				t.Fatal("private capture serialized")
			}
		})
	}
}

func TestPostgresSettingsUnknownAndInvalidFacts(t *testing.T) {
	p, err := (DatabaseConfig{}).CaptureSettings(postgresDefaultFacts())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range p.Settings().Configured {
		if row.Value != nil || row.Source != nil {
			t.Fatal("programmatic factory invented source")
		}
	}
	if p.Settings().SessionDefaults.StatementTimeout.Value != nil {
		t.Fatal("programmatic factory invented selected session")
	}
	for _, mutate := range []func(*PostgresApplied){
		func(v *PostgresApplied) { v.ConnectTimeout = time.Second },
		func(v *PostgresApplied) { v.AdmissionTimeout = time.Second },
		func(v *PostgresApplied) { v.SessionDefaults[0].Source = "private-canary" },
		func(v *PostgresApplied) { v.SessionDefaults[0] = PostgresSessionSelection{time.Second, ""} },
		func(v *PostgresApplied) {
			v.SessionDefaults[0] = PostgresSessionSelection{25 * time.Hour, "connection"}
		},
		func(v *PostgresApplied) {
			v.SessionDefaults[0] = PostgresSessionSelection{1500 * time.Microsecond, "connection"}
		},
		func(v *PostgresApplied) { v.SessionDefaults[0] = PostgresSessionSelection{time.Second, "policy"} },
	} {
		v := postgresDefaultFacts()
		mutate(&v)
		if _, err := (DatabaseConfig{}).CaptureSettings(v); err == nil || strings.Contains(err.Error(), "private-canary") {
			t.Fatal("invalid facts accepted or disclosed")
		}
	}
	for _, raw := range []string{"storage: {database: {private-canary: 1}}", "storage: {database: {max_connections: 1.0}}", "storage: {database: {tls: {private-canary: true}}}", "storage: {}\n---\n{}"} {
		if _, err := decodeConfig([]byte(raw), true); err == nil || strings.Contains(err.Error(), "private-canary") {
			t.Fatal("strict primary decoder weakened")
		}
	}
}

func TestBootstrapUnknownTLSFactoryRemainsUnavailable(t *testing.T) {
	s := (DatabaseConfig{}).Settings()
	if len(s.Configured) != 12 || len(DatabaseConfig{}.SettingsForCatalog(25).Configured) != 11 || len(DatabaseConfig{}.SettingsForCatalog(26).Configured) != 12 || s.Configured[9].Default != "dsn" || s.Configured[9].Value != nil || s.Configured[9].Source != nil {
		t.Fatal("schema is not capture")
	}
}

// storage.database.admission_timeout: 250ms to 30s, default 2s; a
// configuration built in code with a value outside the bounds never gives a
// request an unbounded or zero admission.
func TestDatabaseAdmissionTimeoutBounds(t *testing.T) {
	for raw, want := range map[string]time.Duration{"": 2 * time.Second, "250ms": 250 * time.Millisecond, "5s": 5 * time.Second, "30s": 30 * time.Second} {
		p := DatabaseConfig{AdmissionTimeout: raw}
		if err := (Storage{Database: p}).Validate(); err != nil {
			t.Fatal(raw, err)
		}
		if got := p.AdmissionBound(); got != want {
			t.Fatal(raw, got)
		}
	}
	for _, raw := range []string{"249ms", "31s", "0", "0s", "-1s", "soon"} {
		p := DatabaseConfig{AdmissionTimeout: raw}
		err := (Storage{Database: p}).Validate()
		if err == nil || !strings.Contains(err.Error(), "storage.database.admission_timeout must be a duration from 250ms to 30s") {
			t.Fatal(raw, err)
		}
		if p.AdmissionBound() != 2*time.Second {
			t.Fatal("an invalid value must fall back to the default bound", raw)
		}
	}
	if c, err := decodeConfig([]byte("storage: {database: {admission_timeout: 45s}}"), true); err != nil || c.Storage.Validate() == nil {
		t.Fatal("validation accepted an admission_timeout above 30s", err)
	}
	d := ParameterDefinitionsV26()
	last := d.Parameters[len(d.Parameters)-1].(ParameterDefinition)
	if d.Version != 26 || len(d.Parameters) != len(ParameterDefinitionsV25().Parameters)+1 || last.Key != "storage.database.admission_timeout" || last.Group != "database" || last.Kind != "duration" || last.Default != "2s" || last.Minimum != "250ms" || last.Maximum != "30s" || !last.RestartRequired {
		t.Fatal("V26 descriptor", last)
	}
}

// A failover URL is risky when connect_timeout does not fit the request
// bound, the smaller of acquire_timeout and admission_timeout.
func TestDatabaseFailoverTimeoutRisk(t *testing.T) {
	for _, tc := range []struct {
		connect, acquire, admission string
		hosts                       int
		risky                       bool
		bound                       string
	}{
		{"5s", "2s", "2s", 2, true, "2s"},
		{"3s", "5s", "2s", 2, true, "2s"},
		{"2s", "5s", "2s", 3, true, "2s"},
		{"1s", "2s", "2s", 2, false, ""},
		{"1s", "5s", "2s", 2, false, ""},
		{"5s", "2s", "2s", 1, false, ""},
	} {
		p := DatabaseConfig{ConnectTimeout: tc.connect, AcquireTimeout: tc.acquire, AdmissionTimeout: tc.admission}
		facts := postgresAppliedPolicy(p)
		facts.Hosts = tc.hosts
		captured, err := p.CaptureSettings(facts)
		if err != nil {
			t.Fatal(err)
		}
		w, risky := captured.FailoverTimeoutRisk()
		if risky != tc.risky || risky && (w.Hosts != tc.hosts || w.ConnectTimeout != tc.connect || w.RequestBound != tc.bound || w.AdmissionTimeout != tc.admission || w.AcquireTimeout != tc.acquire) {
			t.Fatal(tc, w, risky)
		}
	}
	if _, risky := (DatabaseConfig{}).FailoverTimeoutRisk(); risky {
		t.Fatal("an uncaptured configuration invented a warning")
	}
	facts := postgresAppliedPolicy(DatabaseConfig{})
	facts.Hosts = 65
	if _, err := (DatabaseConfig{}).CaptureSettings(facts); err == nil {
		t.Fatal("invalid endpoint count accepted")
	}
}

// GATEWAY_DATABASE_MIGRATION_TIMEOUT replaces migration_timeout within the
// YAML field's bounds, and the settings row names the environment as its
// source. An image with its built-in configuration has no other way to give
// a slow database more time.
func TestMigrationTimeoutEnvironmentOverridesTheYAMLWithinItsBounds(t *testing.T) {
	env := func(value string) func(string) string {
		return func(name string) string {
			if name == "GATEWAY_DATABASE_MIGRATION_TIMEOUT" {
				return value
			}
			return ""
		}
	}
	for _, bad := range []string{"3", "three minutes", "0s", "-1s", "24h1s", " 3m", "500us"} {
		if _, err := (DatabaseConfig{}).CaptureMigrationTimeout(env(bad)); err == nil || !strings.Contains(err.Error(), "GATEWAY_DATABASE_MIGRATION_TIMEOUT must be a duration from 1ms to 24h") {
			t.Fatalf("%q accepted: %v", bad, err)
		}
	}
	for _, raw := range []string{"version: 1", "storage: {database: {migration_timeout: 90s}}"} {
		c, err := decodeConfig([]byte(raw), true)
		if err != nil {
			t.Fatal(err)
		}
		yaml := c.Storage.Database.Normalized().MigrationTimeout
		// Empty and absent leave the YAML or the default in effect.
		for _, getenv := range []func(string) string{nil, env("")} {
			kept, err := c.Storage.Database.CaptureMigrationTimeout(getenv)
			if err != nil || kept.Normalized().MigrationTimeout != yaml || kept.settings.migrationTimeoutEnvironment {
				t.Fatalf("%s: an unset variable changed the timeout: %v", raw, err)
			}
		}
		database, err := c.Storage.Database.CaptureMigrationTimeout(env("3m"))
		if err != nil {
			t.Fatal(err)
		}
		if err := (Storage{Database: database}).Validate(); err != nil {
			t.Fatal(err)
		}
		applied := postgresAppliedPolicy(database)
		if applied.MigrationTimeout != 3*time.Minute {
			t.Fatalf("%s: the store would migrate with %v", raw, applied.MigrationTimeout)
		}
		facts := postgresDefaultFacts()
		facts.MigrationTimeout = applied.MigrationTimeout
		database, err = database.CaptureSettings(facts)
		if err != nil {
			t.Fatal(err)
		}
		for i, row := range database.Settings().Configured {
			if i == 6 {
				if row.Key != "storage.database.migration_timeout" || *row.Value != "3m" || *row.Source != "environment" || row.Default != "1m" {
					t.Fatalf("%s: row is %+v value %s source %s", raw, row, *row.Value, *row.Source)
				}
			} else if *row.Source == "environment" {
				t.Fatalf("%s: %s also claims the environment", raw, row.Key)
			}
		}
	}
}
