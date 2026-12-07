package config

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// Storage.database names the function and engine names what serves it.
func TestDatabaseEngineDefaultsToPostgresAndRefusesOthers(t *testing.T) {
	for _, raw := range []string{"storage: {}", "storage: {database: {}}", "storage: {database: {engine: postgres}}", "storage: {database: {engine: ''}}"} {
		c, err := decodeConfig([]byte(raw), true)
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if err := c.Storage.Validate(); err != nil || c.Storage.Database.Normalized().Engine != DatabaseEnginePostgres {
			t.Fatalf("%s: engine %q %v", raw, c.Storage.Database.Normalized().Engine, err)
		}
		want := "default"
		if strings.Contains(raw, "engine: postgres") {
			want = "yaml"
		}
		if c.Storage.Database.EngineSource() != want {
			t.Fatalf("%s: engine source %q", raw, c.Storage.Database.EngineSource())
		}
	}
	for _, engine := range []string{"mysql", "PostgreSQL", "postgresql", "Postgres"} {
		_, err := decodeConfig([]byte("storage: {database: {engine: "+engine+"}}"), true)
		if err == nil || !strings.Contains(err.Error(), "storage.database.engine") || !strings.Contains(err.Error(), "postgres") {
			t.Fatalf("%s accepted or unclear: %v", engine, err)
		}
		if (Storage{Database: DatabaseConfig{Engine: DatabaseEngine(engine)}}).Validate() == nil {
			t.Fatalf("%s accepted by Validate", engine)
		}
	}
}

// A configuration with a retired key is refused, not aliased, and the refusal names the
// new key; any other unknown key keeps the generic message.
func TestRetiredStoragePostgresIsRefusedWithTheNewName(t *testing.T) {
	for _, raw := range []string{
		"storage: {postgres: {max_connections: 4}}",
		"storage:\n  postgres:\n    tls:\n      mode: disable\n",
		"storage: {postgres: null}",
		"storage: {database: {max_connections: 4}, postgres: {max_connections: 4}}",
	} {
		_, err := decodeConfig([]byte(raw), true)
		if err == nil || !strings.Contains(err.Error(), "storage.postgres was renamed to storage.database") {
			t.Fatalf("%q: %v", raw, err)
		}
	}
	_, err := decodeConfig([]byte("storage: {database: {private-canary: 1}}"), true)
	if err == nil || strings.Contains(err.Error(), "renamed") || strings.Contains(err.Error(), "private-canary") {
		t.Fatalf("unrelated unknown key: %v", err)
	}
	// postgres elsewhere is not the retired key.
	if retiredConfigKeyError(yamlDoc(t, "postgres: {}\nread_store: {postgres: 1}")) != nil {
		t.Fatal("unrelated postgres key reported as retired")
	}
}

func TestRetiredAutoMigrateEnvironmentIsRefusedWithTheNewName(t *testing.T) {
	for _, value := range []string{"true", "false", "x"} {
		_, err := (DatabaseConfig{}).CaptureAutoMigrate(func(name string) string {
			if name == "GATEWAY_POSTGRES_AUTO_MIGRATE" {
				return value
			}
			return ""
		})
		if err == nil || !strings.Contains(err.Error(), "GATEWAY_DATABASE_AUTO_MIGRATE") {
			t.Fatalf("%q: %v", value, err)
		}
	}
	p, err := (DatabaseConfig{}).CaptureAutoMigrate(func(name string) string {
		if name == "GATEWAY_DATABASE_AUTO_MIGRATE" {
			return "false"
		}
		return ""
	})
	if err != nil || p.AutoMigrateEnabled() {
		t.Fatal("new variable not applied", err)
	}
}

// Every storage.database key is classified in the engine table, so a new key
// cannot slip in without deciding which engines read it.
func TestDatabaseEngineTableCoversEveryKey(t *testing.T) {
	var keys []string
	var walk func(reflect.Type, string)
	walk = func(rt reflect.Type, prefix string) {
		for i := 0; i < rt.NumField(); i++ {
			f := rt.Field(i)
			tag := strings.Split(f.Tag.Get("yaml"), ",")[0]
			if !f.IsExported() || tag == "" || tag == "engine" {
				continue
			}
			keys = append(keys, prefix+tag)
			if f.Type.Kind() == reflect.Struct {
				walk(f.Type, prefix+tag+".")
			}
		}
	}
	walk(reflect.TypeOf(DatabaseConfig{}), "")
	postgres := databaseEngines[DatabaseEnginePostgres]
	slices.Sort(keys)
	listed := slices.Clone(postgres.keys)
	slices.Sort(listed)
	if !slices.Equal(keys, listed) {
		t.Fatalf("engine table keys %v, configuration keys %v", listed, keys)
	}
	if !slices.Equal(postgres.tlsModes, schemaEnum("storage.database.tls.mode").Values) {
		t.Fatal("postgres TLS modes differ from the schema enum")
	}
}

// The hook a second engine uses: a key, or a tls.mode value, only another
// engine supports is refused with the key and the engine named.
func TestDatabaseEngineRefusesKeysItDoesNotSupport(t *testing.T) {
	engines := map[DatabaseEngine]databaseEngineSupport{
		DatabaseEnginePostgres: databaseEngines[DatabaseEnginePostgres],
		"synthetic":            {keys: []string{"max_connections", "tls", "tls.mode"}, tlsModes: []string{"verify_full", "disable"}},
	}
	for raw, want := range map[string]string{
		"storage: {database: {engine: synthetic, statement_timeout: 5s}}":                "storage.database.statement_timeout is not supported by the database engine synthetic",
		"storage: {database: {engine: synthetic, tls: {root_cert_file_env: CA}}}":        "storage.database.tls.root_cert_file_env is not supported",
		"storage: {database: {engine: synthetic, tls: {mode: dsn}}}":                     "storage.database.tls.mode dsn is not supported by the database engine synthetic",
		"storage: {database: {engine: synthetic, <<: {idle_in_transaction_timeout: 0}}}": "storage.database.idle_in_transaction_timeout",
	} {
		err := checkDatabaseEngineKeys(yamlDoc(t, raw), engines)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	for _, raw := range []string{
		"storage: {database: {engine: synthetic, max_connections: 4, tls: {mode: verify_full}}}",
		"storage: {database: {statement_timeout: 5s, tls: {mode: dsn}}}",
		"storage: {}",
	} {
		if err := checkDatabaseEngineKeys(yamlDoc(t, raw), engines); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
	}
}

func yamlDoc(t *testing.T, raw string) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	return &doc
}
