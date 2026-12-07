package config

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// DatabaseEngine names what serves storage.database. The key names
// the function and this value names the engine, so a second engine adds a
// value and its row in databaseEngines, never a new block or key.
type DatabaseEngine string

// DatabaseEnginePostgres is the only database engine today, and the default.
const DatabaseEnginePostgres DatabaseEngine = "postgres"

// Validate accepts an omitted engine (postgres) or an engine with a row in
// databaseEngines.
func (e DatabaseEngine) Validate() error {
	if e == "" {
		return nil
	}
	if _, ok := databaseEngines[e]; ok {
		return nil
	}
	return fmt.Errorf("storage.database.engine %q is not supported: the database engines are %s", string(e), databaseEngineNames())
}

func databaseEngineNames() string {
	names := make([]string, 0, len(databaseEngines))
	for e := range databaseEngines {
		names = append(names, string(e))
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// databaseEngineSupport is what one engine reads from storage.database.
type databaseEngineSupport struct {
	// keys are the storage.database keys the engine accepts, nested keys
	// written with dots (tls.mode); engine itself is always accepted.
	keys []string
	// tlsModes are the storage.database.tls.mode values it accepts.
	tlsModes []string
}

// databaseEngines is the engine → supported keys table. A setting only one
// engine has stays under storage.database and is listed only in that
// engine's row, so a configuration that selects another engine and still
// sets it is refused with the key named (checkDatabaseEngineKeys). With
// postgres alone every key is listed; these are the PostgreSQL-only ones a
// future engine must leave out unless it implements them:
//   - statement_timeout, idle_in_transaction_timeout and lock_timeout:
//     PostgreSQL session parameters (statement_timeout,
//     idle_in_transaction_session_timeout, lock_timeout);
//   - tls.mode dsn: keeps the sslmode of the PostgreSQL connection URL.
//
// A test fails when a DatabaseConfig field is missing from the postgres row,
// so a new key is classified when it is added.
var databaseEngines = map[DatabaseEngine]databaseEngineSupport{
	DatabaseEnginePostgres: {
		keys: []string{
			"max_connections", "min_connections", "max_connection_lifetime", "max_connection_idle_time", "health_check_period",
			"connect_timeout", "acquire_timeout", "startup_timeout", "migration_timeout", "migration_lock_timeout", "migration_lock_attempts", "admission_timeout",
			"admin_timeout", "background_timeout", "admission_reserved_connections", "admin_max_connections", "background_max_connections",
			"statement_timeout", "idle_in_transaction_timeout", "lock_timeout",
			"tls", "tls.mode", "tls.root_cert_file_env", "tls.client_cert_file_env", "tls.client_key_file_env",
			"auto_migrate",
		},
		tlsModes: []string{"dsn", "verify_full", "disable"},
	},
}

// checkDatabaseEngineKeys refuses a declared storage.database key, or a
// tls.mode value, that the selected engine does not support. The block is
// decoded into a map so merge keys and aliases count as declared.
func checkDatabaseEngineKeys(doc *yaml.Node, engines map[DatabaseEngine]databaseEngineSupport) error {
	var selected struct {
		Storage struct {
			Database map[string]any `yaml:"database"`
		} `yaml:"storage"`
	}
	if err := doc.Decode(&selected); err != nil {
		return fmt.Errorf("storage.database is not a mapping")
	}
	engine := DatabaseEnginePostgres
	if raw, ok := selected.Storage.Database["engine"].(string); ok && raw != "" {
		engine = DatabaseEngine(raw)
	}
	support, ok := engines[engine]
	if !ok {
		return engine.Validate()
	}
	var declared []string
	for key, value := range selected.Storage.Database {
		if key == "engine" {
			continue
		}
		declared = append(declared, key)
		if nested, ok := value.(map[string]any); ok {
			for sub := range nested {
				declared = append(declared, key+"."+sub)
			}
		}
	}
	sort.Strings(declared)
	for _, key := range declared {
		if !slices.Contains(support.keys, key) {
			return fmt.Errorf("storage.database.%s is not supported by the database engine %s; remove it or select an engine that supports it", key, engine)
		}
	}
	if tls, ok := selected.Storage.Database["tls"].(map[string]any); ok {
		if mode, ok := tls["mode"].(string); ok && mode != "" && !slices.Contains(support.tlsModes, mode) && validSchemaEnum("storage.database.tls.mode", mode) {
			return fmt.Errorf("storage.database.tls.mode %s is not supported by the database engine %s", mode, engine)
		}
	}
	return nil
}

// EngineSource is where the effective engine came from: yaml when
// storage.database.engine was written, default otherwise.
func (p DatabaseConfig) EngineSource() string {
	if p.settings.engineExplicit || (!p.settings.originKnown && p.Engine != "") {
		return "yaml"
	}
	return "default"
}
